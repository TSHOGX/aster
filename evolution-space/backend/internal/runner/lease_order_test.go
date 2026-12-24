package runner

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aster/contracts/evolution"
	"aster/evolution-space/internal/projections"
)

// leaseUntil reads when a run's lease runs out, from the store's database
// file. The store does not expose the lease's deadline, so the file is read
// directly, as workerStore writes the run's row directly.
func leaseUntil(t *testing.T, path string) time.Time {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var until int64
	if err = db.QueryRow("SELECT lease_until FROM runs WHERE id='run'").Scan(&until); err != nil {
		t.Fatal(err)
	}
	if until == 0 {
		return time.Time{}
	}
	return time.Unix(0, until)
}

// slowAuthority answers every authorization, but only after a delay. It
// stands for an identity service that is reachable and slow. checking is
// closed when the first authorization made while the executor runs has begun,
// so a test can look at the run while an answer is outstanding.
type slowAuthority struct {
	delay    time.Duration
	checking chan struct{}
	calls    atomic.Int64
	once     sync.Once
}

// checksBeforeExecution is how many authorizations Step makes before the
// executor starts: one to find the run's work and one right before it.
const checksBeforeExecution = 2

func (a *slowAuthority) AuthorizeRun(ctx context.Context, _ evolution.Run, _ bool) error {
	if a.calls.Add(1) > checksBeforeExecution {
		a.once.Do(func() { close(a.checking) })
	}
	select {
	case <-time.After(a.delay):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// A run's lease is renewed while the identity service is slow. Renewal runs
// on its own timer, so a renewal is made while an authority check is waiting
// for its answer. Were each renewal made after a check instead, none would be
// made until the answer came, and the lease would run down by the length of
// the answer's delay.
func TestWorkerRenewsTheLeaseWhileAnAuthorityCheckIsWaiting(t *testing.T) {
	store, path := workerStoreAt(t)
	// The lease lasts 3s and is renewed every 1s. An authorization takes
	// 1.9s. The first check made while the executor runs begins at 1s and
	// ends at 2.9s, within one lease of the run's start, so the run is not
	// stopped as unconfirmed. The renewal due at 2s falls inside that check.
	const lease = 3 * time.Second
	authority := &slowAuthority{delay: 1900 * time.Millisecond, checking: make(chan struct{})}
	worker := Worker{Store: store, ID: "worker", Authority: authority, LeaseDuration: lease, Executor: executorFixture{execute: func(ctx context.Context, _ projections.RunLease, _ evolution.Run) (string, error) {
		select {
		case <-time.After(4 * lease):
			return "completed", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}}}
	finished := make(chan error, 1)
	go func() { finished <- worker.Step(context.Background()) }()
	<-authority.checking
	// The lease as it was when the check began, with two thirds of its
	// length left.
	before := leaseUntil(t, path)
	// The renewal due one interval after the check began, with time to
	// spare.
	time.Sleep(lease/3 + 300*time.Millisecond)
	during := leaseUntil(t, path)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if !during.After(before) {
		t.Fatalf("the lease was not renewed while an authority check was waiting: it still runs out at %s", before.Format("15:04:05.000"))
	}
	run, err := store.Run(context.Background(), "group", "run")
	if err != nil || run.State != "completed" {
		t.Fatalf("the run did not complete: %+v, %v", run, err)
	}
}

// fallingSilentAuthority answers a run's first authorizations and then stops
// replying. It stands for an identity service that becomes unreachable while
// a run is in progress.
type fallingSilentAuthority struct {
	// answers is how many authorizations are answered before it falls silent.
	answers int64
	calls   atomic.Int64
}

// authorizationsBeforeExecution is how many authorizations Step makes before
// the executor starts: one to find the run's work, and one right before the
// executor.
const authorizationsBeforeExecution = 2

func (a *fallingSilentAuthority) AuthorizeRun(ctx context.Context, _ evolution.Run, _ bool) error {
	if a.calls.Add(1) <= a.answers {
		return nil
	}
	<-ctx.Done()
	return ctx.Err()
}

// A run is not started when its authority cannot be confirmed before the
// executor would start. The worker gives up on the run after about one lease,
// so a run is never left claimed and unstarted, and the run is not settled:
// it can be taken over once the authority answers again.
func TestWorkerDoesNotStartARunWhoseAuthorityIsNeverConfirmed(t *testing.T) {
	store := workerStore(t)
	const lease = 3 * time.Second
	started := time.Now()
	executed := atomic.Int64{}
	authority := &fallingSilentAuthority{answers: 1}
	worker := Worker{Store: store, ID: "worker", Authority: authority, LeaseDuration: lease, Executor: executorFixture{execute: func(context.Context, projections.RunLease, evolution.Run) (string, error) {
		executed.Add(1)
		return "completed", nil
	}}}
	if err := worker.Step(context.Background()); !errors.Is(err, errAuthorityUnchecked) {
		t.Fatalf("the run was not stopped for an unconfirmed authority: %v", err)
	}
	// The authorization before the executor starts waits for an answer for
	// one lease and no longer.
	if waited := time.Since(started); waited < lease-200*time.Millisecond || waited > 2*lease {
		t.Fatalf("the worker gave up after %s; want about one lease of %s", waited.Round(100*time.Millisecond), lease)
	}
	if n := executed.Load(); n != 0 {
		t.Fatalf("the executor was started %d times without the authority confirmed", n)
	}
	run, err := store.Run(context.Background(), "group", "run")
	if err != nil || run.State != "running" {
		t.Fatalf("a run stopped for its authority was settled: %+v, %v", run, err)
	}
}

// A run is stopped when the authority stops answering while it is in
// progress, even though no check ever returns. The worker gives up on the
// run after about one lease without a confirming answer, and does not go on
// renewing the lease of a run whose authority is unknown.
func TestWorkerStopsARunWhenTheAuthorityStopsAnswering(t *testing.T) {
	store := workerStore(t)
	const lease = 3 * time.Second
	started := time.Now()
	authority := &fallingSilentAuthority{answers: authorizationsBeforeExecution}
	worker := Worker{Store: store, ID: "worker", Authority: authority, LeaseDuration: lease, Executor: executorFixture{execute: func(ctx context.Context, _ projections.RunLease, _ evolution.Run) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}}}
	if err := worker.Step(context.Background()); !errors.Is(err, errAuthorityUnchecked) {
		t.Fatalf("the run was not stopped for an authority that stopped answering: %v", err)
	}
	// The authority was last confirmed when the run began, so the run is
	// stopped at the first tick after one full lease without another answer.
	if waited := time.Since(started); waited < lease-200*time.Millisecond || waited > 2*lease {
		t.Fatalf("the worker gave up after %s; want about %s", waited.Round(100*time.Millisecond), lease)
	}
	// The lease is no longer renewed, so the run is offered to a worker that
	// can confirm its authority as soon as the lease has run out.
	run, err := store.Run(context.Background(), "group", "run")
	if err != nil || run.State != "running" {
		t.Fatalf("a run stopped for its authority was settled: %+v, %v", run, err)
	}
}

// A worker that is stopped while it waits for an authority answer reports
// that it was stopped, and not that the authority could not be checked: the
// answer was not waited for to the end of its time.
func TestWorkerReportsItsOwnCancellationWhileWaitingForTheAuthority(t *testing.T) {
	store := workerStore(t)
	const lease = 3 * time.Second
	waiting := make(chan struct{})
	authority := authorityFunc(func(ctx context.Context, _ evolution.Run, _ bool) error {
		close(waiting)
		<-ctx.Done()
		return ctx.Err()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	worker := Worker{Store: store, ID: "worker", Authority: authority, LeaseDuration: lease, Executor: executorFixture{execute: func(context.Context, projections.RunLease, evolution.Run) (string, error) {
		return "completed", nil
	}}}
	finished := make(chan error, 1)
	go func() { finished <- worker.Step(ctx) }()
	select {
	case <-waiting:
	case err := <-finished:
		t.Fatalf("the worker stopped before it asked the authority: %v", err)
	}
	cancel()
	if err := <-finished; !errors.Is(err, context.Canceled) || errors.Is(err, errAuthorityUnchecked) {
		t.Fatalf("a worker stopped while waiting for the authority reported %v; want %v", err, context.Canceled)
	}
}

// A run's lease is kept until it is settled. The authorization made before
// the settlement can wait for its answer for most of a lease, and the
// settlement needs a live lease: the lease is renewed while that
// authorization waits, and the run is settled when the answer comes.
func TestWorkerKeepsTheLeaseUntilTheRunIsSettled(t *testing.T) {
	store := workerStore(t)
	// The lease lasts 3s. The executor returns just before a renewal falls
	// due, so little of the lease is left when the final authorization
	// begins. Its answer takes 2.5s, longer than what is left, and the
	// settlement needs a live lease after that.
	const lease = 3 * time.Second
	returned := make(chan struct{})
	authority := authorityFunc(func(ctx context.Context, _ evolution.Run, _ bool) error {
		// The authorization before the settlement is the first one made
		// after the executor has returned.
		select {
		case <-returned:
		default:
			return nil
		}
		select {
		case <-time.After(2500 * time.Millisecond):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	worker := Worker{Store: store, ID: "worker", Authority: authority, LeaseDuration: lease, Executor: executorFixture{execute: func(ctx context.Context, _ projections.RunLease, _ evolution.Run) (string, error) {
		// The lease is renewed at 1s and 2s, so it runs out at 5s. The
		// executor returns at 4.9s, with a tenth of a lease left.
		select {
		case <-time.After(4900 * time.Millisecond):
			close(returned)
			return "completed", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}}}
	if err := worker.Step(context.Background()); err != nil {
		t.Fatalf("a run that completed was not settled while its final authorization was slow: %v", err)
	}
	run, err := store.Run(context.Background(), "group", "run")
	if err != nil || run.State != "completed" {
		t.Fatalf("the run was not settled as completed: %+v, %v", run, err)
	}
}

// One authority check is in progress at a time, the one before the executor
// included. A slow answer does not make the worker ask again beside it: the
// identity service is asked about a running run by one request at a time.
func TestWorkerMakesOneAuthorityCheckAtATime(t *testing.T) {
	store := workerStore(t)
	// The lease lasts 3s and the authority loop ticks every second. Every
	// check takes 2.2s, so the two ticks after a check begins fall inside it.
	const lease = 3 * time.Second
	var concurrent, most atomic.Int64
	authority := authorityFunc(func(ctx context.Context, _ evolution.Run, _ bool) error {
		n := concurrent.Add(1)
		for {
			m := most.Load()
			if n <= m || most.CompareAndSwap(m, n) {
				break
			}
		}
		defer concurrent.Add(-1)
		select {
		case <-time.After(2200 * time.Millisecond):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	worker := Worker{Store: store, ID: "worker", Authority: authority, LeaseDuration: lease, Executor: executorFixture{execute: func(ctx context.Context, _ projections.RunLease, _ evolution.Run) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}}}
	// The worker is stopped by cancelling its context after the check before
	// the executor and the loop's first check have both been in progress.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- worker.Step(ctx) }()
	time.Sleep(4500 * time.Millisecond)
	cancel()
	<-finished
	if n := most.Load(); n != 1 {
		t.Fatalf("%d authority checks were in progress together; want 1", n)
	}
}

// A check that reports a revocation after the executor has returned does not
// change the outcome. By then the run is on its way to being settled, and the
// authorization made before the settlement is the one that decides. The
// result and the error agree: a run settled as completed is not reported as
// revoked.
func TestWorkerIgnoresARevocationThatArrivesAfterTheExecutorReturned(t *testing.T) {
	store := workerStore(t)
	const lease = 3 * time.Second
	// The authority loop's first check begins one renewal interval after the
	// run starts. The executor returns while that check is in progress, and
	// the check reports a revocation only after the executor has returned.
	checked, returned := make(chan struct{}), make(chan struct{})
	var calls atomic.Int64
	authority := authorityFunc(func(context.Context, evolution.Run, bool) error {
		if calls.Add(1) == 3 {
			close(checked)
			<-returned
			return errors.New("run authority revoked")
		}
		return nil
	})
	worker := Worker{Store: store, ID: "worker", Authority: authority, LeaseDuration: lease, Executor: executorFixture{execute: func(context.Context, projections.RunLease, evolution.Run) (string, error) {
		<-checked
		close(returned)
		return "completed", nil
	}}}
	err := worker.Step(context.Background())
	run, readErr := store.Run(context.Background(), "group", "run")
	if err != nil || run.State != "completed" {
		t.Fatalf("a run whose executor completed was not settled as completed: state %q, %v", run.State, errors.Join(err, readErr))
	}
}
