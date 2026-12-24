package runner

import (
	"context"
	"errors"
	"testing"
	"time"

	"aster/contracts/evolution"
	"aster/evolution-space/internal/projections"
)

// A run that is waiting on a model call it has dispatched gives up its lease
// at once instead of holding its worker until the lease runs out. The run is
// offered again shortly, and when it is taken its call is looked up and not
// dispatched again.
//
// A yielded lease lasts a third of the lease, and never less than the
// shortest lease the store accepts, one second. The worker accepts leases
// from one second, so for the two shortest leases the yielded lease is that
// second and not a third.
func TestWorkerYieldsARunWhoseModelCallIsPending(t *testing.T) {
	for _, lease := range []time.Duration{time.Second, 2 * time.Second, 3 * time.Second} {
		t.Run(lease.String(), func(t *testing.T) {
			store, path := workerStoreAt(t)
			want := lease / 3
			if want < time.Second {
				want = time.Second
			}
			worker := Worker{Store: store, ID: "worker", Authority: &authorityFixture{}, LeaseDuration: lease, Executor: executorFixture{execute: func(context.Context, projections.RunLease, evolution.Run) (string, error) {
				return "", ErrModelPending
			}}}
			before := time.Now()
			err := worker.Step(context.Background())
			// The error reports the pending call alone: a yield that was
			// refused would be reported with it.
			if !errors.Is(err, ErrModelPending) || err.Error() != ErrModelPending.Error() {
				t.Fatalf("a pending model call was not reported as pending alone: %v", err)
			}
			// The lease was shortened to the yielded length from now, and not
			// left to run out after the whole lease.
			if until := leaseUntil(t, path); until.Before(before.Add(want-200*time.Millisecond)) || until.After(before.Add(want+300*time.Millisecond)) {
				t.Fatalf("the lease runs out %s after the step began; want about %s", until.Sub(before).Round(100*time.Millisecond), want)
			}
			// The run is still in progress and was not settled.
			run, err := store.Run(context.Background(), "group", "run")
			if err != nil || run.State != "running" {
				t.Fatalf("a yielded run was settled or changed: %+v, %v", run, err)
			}
			// Its lease has not run out yet, so it is not offered.
			page, err := store.RunnableRuns(context.Background(), "", 10)
			if err != nil || len(page.Runs) != 0 {
				t.Fatalf("a yielded run was offered before its lease ran out: %+v, %v", page.Runs, err)
			}
			time.Sleep(time.Until(leaseUntil(t, path)) + 100*time.Millisecond)
			page, err = store.RunnableRuns(context.Background(), "", 10)
			if err != nil || len(page.Runs) != 1 {
				t.Fatalf("a yielded run was not offered once its lease ran out: %+v, %v", page.Runs, err)
			}
			// Taken again, the run gets a new fence, as a run taken over
			// always does.
			second, err := store.ClaimRun(context.Background(), "run", "other-worker", lease)
			if err != nil || second.Fence != 2 {
				t.Fatalf("the yielded run was not taken over with a new fence: %+v, %v", second, err)
			}
		})
	}
}

// A run that fails for a reason other than a pending call keeps its lease.
// Only a run that waits on dispatched work has nothing to gain from it.
func TestWorkerKeepsTheLeaseOfARunThatFailedForAnotherReason(t *testing.T) {
	store, path := workerStoreAt(t)
	const lease = 3 * time.Second
	failed := errors.New("executor failed")
	worker := Worker{Store: store, ID: "worker", Authority: &authorityFixture{}, LeaseDuration: lease, Executor: executorFixture{execute: func(context.Context, projections.RunLease, evolution.Run) (string, error) {
		return "", failed
	}}}
	before := time.Now()
	if err := worker.Step(context.Background()); !errors.Is(err, failed) {
		t.Fatalf("the executor's failure was not returned: %v", err)
	}
	if until := leaseUntil(t, path); until.Before(before.Add(lease - 300*time.Millisecond)) {
		t.Fatalf("the lease of a failed run was shortened to %s; it keeps the full lease", until.Sub(before).Round(100*time.Millisecond))
	}
}

// A lease that has already run out cannot be yielded: it belongs to the
// worker that takes the run next.
func TestYieldRunRefusesALeaseThatHasRunOut(t *testing.T) {
	store := workerStore(t)
	ctx := context.Background()
	const lease = time.Second
	leaseValue, err := store.ClaimRun(ctx, "run", "worker", lease)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.YieldRun(ctx, leaseValue, lease); err != nil {
		t.Fatal("a live lease could not be yielded:", err)
	}
	leaseValue.Fence++
	if err = store.YieldRun(ctx, leaseValue, lease); !errors.Is(err, projections.ErrConflict) {
		t.Fatal("a lease was yielded by a worker and fence that do not hold it:", err)
	}
	// Let the shortened lease run out.
	time.Sleep(lease + 200*time.Millisecond)
	if err = store.YieldRun(ctx, projections.RunLease{RunID: "run", WorkerID: "worker", Fence: 1}, lease); !errors.Is(err, projections.ErrConflict) {
		t.Fatal("a lease that had run out was yielded:", err)
	}
}
