package authoring

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"aster/contracts/evolution"
)

func claimsForRun(t *testing.T, s *Store, scope evolution.RunResultScope) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow("SELECT count(*) FROM run_result_claims WHERE group_id=? AND run_id=?", scope.GroupID, scope.RunID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A submission that is transferring a run's artifacts keeps other
// submissions of the same run out: they are reported busy and do not
// transfer the artifacts or commit a branch a second time. The submission
// that holds the run finishes, and the result is recorded once.
func TestRunResultSubmissionInProgessReportsTheRunBusy(t *testing.T) {
	s, _, scope, patch, _, artifacts := resultFixture(t)
	ctx := context.Background()
	entered := make(chan struct{})
	release := make(chan struct{})
	artifacts.afterRead = func() {
		close(entered)
		<-release
	}
	// Because the transfer is made with the store lock released, the store
	// answers other requests while a submission is in progress. That is the
	// property the claim protects.
	done := make(chan error, 1)
	var first evolution.RunResultReceipt
	go func() {
		var err error
		first, err = s.SubmitRunResult(ctx, scope, patch)
		done <- err
	}()
	<-entered
	// The lock is free, so a request that needs it is answered now. It would
	// block until the transfer ended if the transfer were made under the lock.
	answered := make(chan error, 1)
	go func() {
		_, err := s.MainCommit(ctx, testActor, scope.Output.LibraryID)
		answered <- err
	}()
	select {
	case err := <-answered:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a request that needs the store lock waited for an artifact transfer to end")
	}
	if _, err := s.SubmitRunResult(ctx, scope, patch); !errors.Is(err, ErrBusy) {
		t.Fatalf("a second submission of a run already being submitted was not reported busy: %v", err)
	}
	// A lookup of the run's result reports the run busy as well, so a caller
	// that asks before submitting is not sent on to submit.
	if _, err := s.RunResult(ctx, scope); !errors.Is(err, ErrBusy) {
		t.Fatalf("a lookup of a run being submitted did not report it busy: %v", err)
	}
	if artifacts.reads != 1 {
		t.Fatalf("the artifacts were read %d times; a busy submission read them again", artifacts.reads)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if claimsForRun(t, s, scope) != 0 {
		t.Fatal("a finished submission left its claim on the run")
	}
	again, err := s.SubmitRunResult(ctx, scope, patch)
	if err != nil || again != first {
		t.Fatalf("a submission after a finished one did not return the recorded result: %+v, %+v, %v", again, first, err)
	}
	if artifacts.reads != 1 {
		t.Fatalf("a retried submission read the artifacts again: %d reads", artifacts.reads)
	}
}

// A submission whose artifact transfer fails leaves nothing behind: no
// result, no branch and no claim. The run can be submitted again.
func TestRunResultSubmissionWhoseTransferFailsLeavesNothingBehind(t *testing.T) {
	s, _, scope, patch, _, _ := resultFixture(t)
	ctx := context.Background()
	s.config.RunArtifacts = failingArtifacts{}
	if _, err := s.SubmitRunResult(ctx, scope, patch); err == nil {
		t.Fatal("a submission whose transfer failed was accepted")
	}
	if claimsForRun(t, s, scope) != 0 {
		t.Fatal("a failed submission left its claim on the run")
	}
	var results, branches int
	if err := s.db.QueryRow("SELECT (SELECT count(*) FROM run_results),(SELECT count(*) FROM branches)").Scan(&results, &branches); err != nil || results != 0 || branches != 0 {
		t.Fatal("a failed submission recorded a result or a branch", results, branches, err)
	}
	// No fetched file is left in the store's temporary directory.
	entries, err := os.ReadDir(filepath.Join(s.config.Directory, "tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		names := []string{}
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("a failed submission left temporary files: %v", names)
	}
}

type failingArtifacts struct{}

func (failingArtifacts) ReadRunResultArtifact(context.Context, evolution.RunResultScope, evolution.ArtifactRef) (io.ReadCloser, error) {
	return nil, errors.New("artifact unavailable")
}

// A client that disconnects while its run result is being submitted cancels
// the request, and the transfer of the artifacts stops with it. The claim on
// the run must still be released: it is released on a context of its own, as
// the durable steps of a request are. A claim left here would report the run
// busy to every later submission until the store was reopened, and a
// disconnect during a transfer is a common event, not a crash.
func TestRunResultSubmissionCancelledDuringTransferReleasesTheRun(t *testing.T) {
	s, _, scope, patch, _, artifacts := resultFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan struct{})
	artifacts.afterRead = func() {
		close(entered)
		<-ctx.Done()
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.SubmitRunResult(ctx, scope, patch)
		done <- err
	}()
	<-entered
	cancel()
	if err := <-done; err == nil {
		t.Fatal("a cancelled submission was accepted")
	}
	if claimsForRun(t, s, scope) != 0 {
		t.Fatal("a cancelled submission left its claim on the run")
	}
	// With the artifacts available again, a new request records the result.
	artifacts.afterRead = nil
	receipt, err := s.SubmitRunResult(context.Background(), scope, patch)
	if err != nil || receipt.State != "submitted" {
		t.Fatalf("the run could not be submitted after a cancelled submission: %+v, %v", receipt, err)
	}
}

// A submission that stops while transferring a run's artifacts leaves its
// claim on the run. Nothing durable was written, so the claim is removed
// when the store is next opened and the run can be submitted again.
func TestOpenRemovesTheClaimOfASubmissionThatStopped(t *testing.T) {
	s, c, scope, patch, _, _ := resultFixture(t)
	ctx := context.Background()
	s.mu.Lock()
	if _, claimed, err := s.claimRunResult(ctx, scope); err != nil || !claimed {
		s.mu.Unlock()
		t.Fatal("the run was not claimed", claimed, err)
	}
	s.mu.Unlock()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// A claim left behind keeps the run busy until the store is reopened.
	reopened, err := Open(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if claimsForRun(t, reopened, scope) != 0 {
		t.Fatal("a claim left by a stopped submission was not removed at open")
	}
	receipt, err := reopened.SubmitRunResult(ctx, scope, patch)
	if err != nil || receipt.State != "submitted" {
		t.Fatalf("the run could not be submitted after a stopped submission: %+v, %v", receipt, err)
	}
}
