package runner

import (
	"aster/contracts/evolution"
	"aster/evolution-space/internal/projections"
	"aster/evolution-space/internal/workflow"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

type Authority interface {
	AuthorizeRun(context.Context, evolution.Run, bool) error
}
type ClaimAuthority interface {
	AuthorizeClaim(context.Context, projections.RunLease, evolution.Run, bool) error
}
type Executor interface {
	Execute(context.Context, projections.RunLease, evolution.Run) (string, error)
	Cleanup(context.Context, projections.RunLease, evolution.Run) error
}
type Worker struct {
	Store         *projections.Store
	ID            string
	Authority     Authority
	Executor      Executor
	LeaseDuration time.Duration
	cursor        string
}

// Step handles one discovered run. Executor errors leave durable work unsettled;
// only explicit terminal results are settled after live authority/fence checks.
func (w *Worker) Step(ctx context.Context) error {
	if w.Store == nil || w.Authority == nil || w.Executor == nil {
		return fmt.Errorf("run worker dependencies required")
	}
	duration := w.leaseDuration()
	if duration < time.Second || duration > 5*time.Minute {
		return fmt.Errorf("invalid worker lease duration")
	}
	page, err := w.Store.RunnableRuns(ctx, w.cursor, 1)
	if err != nil {
		return err
	}
	if len(page.Runs) == 0 {
		w.cursor = ""
		return nil
	}
	item := page.Runs[0]
	w.cursor = page.NextAfter
	run, err := w.Store.Run(ctx, item.GroupID, item.RunID)
	if err != nil {
		return err
	}
	cleanup := run.State == "cancelling"
	if err = w.authorizeWithin(ctx, run, cleanup); err != nil {
		return err
	}
	lease, err := w.Store.ClaimRun(ctx, run.ID, w.ID, duration)
	if err != nil {
		return err
	}
	run, err = w.Store.Run(ctx, item.GroupID, item.RunID)
	if err != nil {
		return err
	}
	cleanup = run.State == "cancelling"
	if authority, ok := w.Authority.(ClaimAuthority); ok {
		if err = authority.AuthorizeClaim(ctx, lease, run, cleanup); err != nil {
			return err
		}
	}
	// work is the context of the executor and of the authority checks made
	// while it runs. It is cancelled when the run is stopped, and when the
	// executor has returned.
	//
	// Renewal runs on its own timer and does nothing else, so a renewal is
	// never late because something else waited. The authority is checked
	// beside it, one check at a time, the check before the executor included.
	// A check that answers revokes the run at once. A check that does not
	// answer says nothing, so the run is stopped once a full lease has passed
	// without a confirming answer. Each check runs apart from the timer that
	// starts it, so a check that never returns holds up neither the timer nor
	// the renewal.
	//
	// Once the executor has returned, a check's answer no longer matters: the
	// authorization made before the settlement decides whether the run is
	// settled, as it did before. The lease is renewed until then, because that
	// authorization and the settlement need a live lease as much as the
	// executor does.
	work, cancelWork := context.WithCancel(ctx)
	defer cancelWork()
	renewal, stopRenewal := context.WithCancel(ctx)
	defer stopRenewal()
	// stopMu decides, for the loops and the worker together, whether the run
	// was stopped while the executor ran. A loop records its cause only if no
	// other has, and only until the executor has returned: the worker ends
	// that time when it takes the record over. A renewal that fails after
	// that is kept apart, to be reported with the settlement's own result.
	var (
		stopMu        sync.Mutex
		stopped       bool
		cause         error
		renewalFailed error
	)
	// stop ends a run whose executor is running. It reports whether it did:
	// once the executor has returned, there is nothing left to stop.
	stop := func(err error) bool {
		stopMu.Lock()
		defer stopMu.Unlock()
		if stopped {
			return false
		}
		stopped = true
		cause = err
		cancelWork()
		return true
	}
	// endRenewal records why the renewal ended, and ends it.
	endRenewal := func(err error) {
		stopMu.Lock()
		defer stopMu.Unlock()
		renewalFailed = err
		stopRenewal()
	}
	go func() {
		ticker := time.NewTicker(duration / 3)
		defer ticker.Stop()
		for {
			select {
			case <-renewal.Done():
				return
			case <-ticker.C:
				if _, err := w.Store.RenewRun(renewal, lease, duration); err != nil && renewal.Err() == nil {
					// The lease was lost: the run was taken over, or the lease
					// had run out. While the executor runs, that stops the run.
					// After it has returned, the settlement reports the lost
					// lease.
					if !stop(err) {
						endRenewal(err)
					}
					return
				}
			}
		}
	}()
	// admitted is closed when the check made before the executor has
	// returned. The authority loop makes no check before that, so the two are
	// never in progress together.
	admitted := make(chan struct{})
	go func() {
		ticker := time.NewTicker(duration / 3)
		defer ticker.Stop()
		// confirmed is when the authority was last found to hold.
		confirmed := time.Now()
		// answer is the result of the check in progress, and nil when there is
		// none.
		var answer chan error
		for {
			select {
			case <-work.Done():
				return
			case <-admitted:
				// The check before the executor confirmed the run, or stopped
				// it. Its answer counts as the loop's first confirmation, so the
				// loop's own first check is due one interval later and not at
				// once.
				confirmed = time.Now()
				admitted = nil
			case err := <-answer:
				answer = nil
				if err != nil {
					stop(err)
					return
				}
				confirmed = time.Now()
			case <-ticker.C:
				// A full lease without a confirming answer ends the run, whether
				// a check is in progress or not. This is evaluated on every tick,
				// before the check in progress is considered: a check that never
				// returns must not keep the run alive.
				if time.Since(confirmed) >= duration {
					stop(errAuthorityUnchecked)
					return
				}
				if answer != nil || admitted != nil {
					// One check at a time, and none beside the check before the
					// executor.
					continue
				}
				answer = make(chan error, 1)
				go func(done chan error) { done <- w.Authority.AuthorizeRun(work, run, cleanup) }(answer)
			}
		}
	}()
	// The check before the executor is made here, and the authority loop is
	// told when it has returned.
	err = w.authorizeWithin(work, run, cleanup)
	close(admitted)
	var state string
	if err == nil {
		if cleanup {
			err = w.Executor.Cleanup(work, lease, run)
			state = "cancelled"
		} else {
			state, err = w.Executor.Execute(work, lease, run)
		}
	}
	// The executor has returned. From here the run is not stopped for its
	// authority: an answer that arrives now is dropped, and the authorization
	// before the settlement decides whether the run is settled. The lease is
	// renewed until then.
	stopMu.Lock()
	stoppedByLoop, cause := stopped, cause
	stopped = true
	stopMu.Unlock()
	cancelWork()
	if stoppedByLoop {
		stopRenewal()
		return errors.Join(err, cause)
	}
	if err != nil {
		if errors.Is(err, ErrModelPending) {
			// The run is waiting on a model call it has already dispatched,
			// whose answer has not arrived. Nothing can be done for it until the
			// answer exists, so the lease is given up now: the worker is free for
			// other runs at once, and this run is offered again shortly. When it
			// is taken, its provider call is looked up and not dispatched a
			// second time.
			//
			// The renewal is stopped before the lease is shortened, so that no
			// renewal pushes the lease out again after it has been shortened. If
			// the lease has already run out it cannot be yielded, and the run is
			// offered as any run with an expired lease is.
			stopRenewal()
			return errors.Join(ErrModelPending, w.Store.YieldRun(ctx, lease, yieldWithin(duration)))
		}
		stopRenewal()
		return err
	}
	// settled is returned by every path from here on. It stops the renewal and
	// reports a failure it reached while the run was being settled, such as a
	// lease that could not be renewed.
	settled := func(err error) error {
		stopRenewal()
		stopMu.Lock()
		defer stopMu.Unlock()
		return errors.Join(err, renewalFailed)
	}
	if ctx.Err() != nil {
		return settled(ctx.Err())
	}
	if state != "completed" && state != "failed" && state != "cancelled" && state != "paused" {
		return settled(fmt.Errorf("executor did not return terminal state"))
	}
	if err = w.authorizeWithin(ctx, run, cleanup); err != nil {
		return settled(err)
	}
	if state != "paused" {
		err = w.Store.SettleRun(ctx, lease, state)
		if !errors.Is(err, workflow.ErrPauseRequested) {
			return settled(err)
		}
	}
	if err = w.Store.AcknowledgeRunPause(ctx, lease); err != nil {
		return settled(err)
	}
	if observer, ok := w.Authority.(interface {
		ReconcilePause(context.Context, evolution.Run) error
	}); ok {
		run, err = w.Store.Run(ctx, run.GroupID, run.ID)
		if err != nil {
			return settled(err)
		}
		return settled(observer.ReconcilePause(ctx, run))
	}
	return settled(nil)
}

// yieldWithin is how long a yielded lease lasts: a third of the lease, and
// never less than the shortest lease the store accepts.
func yieldWithin(duration time.Duration) time.Duration {
	if duration/3 < time.Second {
		return time.Second
	}
	return duration / 3
}

// errAuthorityUnchecked is returned when a run went a full lease without its
// authority being confirmed.
var errAuthorityUnchecked = errors.New("run authority could not be checked")

// authorizeWithin asks the authority about a run and waits for an answer for
// at most one lease. Step's own authorizations need a definite answer before
// the run goes on, so unlike the checks made while a run is in progress they
// cannot wait for a later attempt. While the run holds a lease its renewal
// continues, so the wait does not cost the run its lease.
func (w *Worker) authorizeWithin(ctx context.Context, run evolution.Run, cleanup bool) error {
	bounded, cancel := context.WithTimeout(ctx, w.leaseDuration())
	defer cancel()
	if err := w.Authority.AuthorizeRun(bounded, run, cleanup); err != nil {
		// A check cut short by a context that was cancelled, and not by its
		// own deadline, is reported as that cancellation: the worker is
		// stopping, and the authority was not found to be unchecked.
		if bounded.Err() != nil && errors.Is(err, bounded.Err()) {
			if ctx.Err() != nil && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return ctx.Err()
			}
			return errAuthorityUnchecked
		}
		return err
	}
	return nil
}

// leaseDuration is the lease a worker gives a run when none is configured.
func (w *Worker) leaseDuration() time.Duration {
	if w.LeaseDuration == 0 {
		return 30 * time.Second
	}
	return w.LeaseDuration
}
