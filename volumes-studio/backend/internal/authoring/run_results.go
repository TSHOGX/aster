package authoring

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"aster/contracts/evolution"
	manifest "aster/contracts/volumemanifest"
	"volume-studio/backend/internal/history"
)

// RunResultAuthority checks current run/effect authority and the exact retained
// patch. It is distinct from human library grants and never impersonates an author.
type RunResultAuthority interface {
	AuthorizeRunResult(context.Context, evolution.RunResultScope) error
}

// fetchedArtifact is a run result artifact that has been transferred from
// Evolution Space into a temporary file. Its content has not been checked
// yet: materialize checks it against the entry when the content is installed.
type fetchedArtifact struct {
	path string
}

// discard removes the temporary file. It is safe to call more than once.
func (f *fetchedArtifact) discard() {
	if f.path != "" {
		_ = os.Remove(f.path)
		f.path = ""
	}
}

// fetchRunResultArtifact transfers one artifact of a run result into a
// temporary file. It is a network transfer, so it is called with the store
// lock released; the artifact is installed under the lock from the file
// afterwards. The run's authority is checked first, as it was when the
// transfer was made under the lock.
func (s *Store) fetchRunResultArtifact(ctx context.Context, scope evolution.RunResultScope, artifact evolution.ArtifactRef) (fetched *fetchedArtifact, err error) {
	if s.config.RunArtifacts == nil {
		return nil, ErrAuthority
	}
	if err = s.resultAuthority(ctx, scope); err != nil {
		return nil, err
	}
	file, err := os.CreateTemp(filepath.Join(s.config.Directory, "tmp"), "result-")
	if err != nil {
		return nil, err
	}
	fetched = &fetchedArtifact{path: file.Name()}
	// The size is bounded here as well as by materialize, so a stream longer
	// than its manifest entry does not fill the disk while it is fetched.
	s.noteRemoteCall()
	reader, err := s.config.RunArtifacts.ReadRunResultArtifact(ctx, scope, artifact)
	if err != nil {
		fetched.discard()
		file.Close()
		return nil, err
	}
	defer reader.Close()
	_, err = io.Copy(file, io.LimitReader(reader, artifact.Size+1))
	err = errors.Join(err, file.Close())
	if err != nil {
		fetched.discard()
		return nil, err
	}
	return fetched, nil
}

// copyTo writes a fetched artifact's content to w.
func (f *fetchedArtifact) copyTo(w io.Writer) error {
	file, err := os.Open(f.path)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = io.Copy(w, file)
	return err
}

type RunResultArtifacts interface {
	ReadRunResultArtifact(context.Context, evolution.RunResultScope, evolution.ArtifactRef) (io.ReadCloser, error)
}

func (s *Store) resultAuthority(ctx context.Context, scope evolution.RunResultScope) error {
	if scope.Validate() != nil {
		return ErrInvalid
	}
	if s.config.RunResults == nil {
		return ErrAuthority
	}
	s.noteRemoteCall()
	return s.config.RunResults.AuthorizeRunResult(ctx, scope)
}

// runResultReader is the store or a transaction on it.
type runResultReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// readRunResult returns the result recorded for a run, and ErrNotFound when
// there is none. The store has one database connection, so a read made while
// a transaction is open must go through that transaction, which is why the
// reader is given.
func (s *Store) readRunResult(ctx context.Context, q runResultReader, scope evolution.RunResultScope) (evolution.RunResultReceipt, error) {
	var receipt evolution.RunResultReceipt
	var stored []byte
	err := q.QueryRowContext(ctx, "SELECT scope,run_id,patch_digest,state,coalesce(branch_id,''),commit_id FROM run_results WHERE group_id=? AND run_id=?", scope.GroupID, scope.RunID).Scan(&stored, &receipt.RunID, &receipt.PatchDigest, &receipt.State, &receipt.BranchID, &receipt.CommitID)
	if err != nil {
		return receipt, normalizeDB(err)
	}
	expected, _ := json.Marshal(scope)
	if !bytes.Equal(expected, stored) {
		return evolution.RunResultReceipt{}, ErrConflict
	}
	return receipt, nil
}

// RunResult returns a durable acceptance receipt under current exact run authority.
// Recovery finishes before the store opens, so prepared state is never success.
func (s *Store) RunResult(ctx context.Context, scope evolution.RunResultScope) (evolution.RunResultReceipt, error) {
	if err := s.resultAuthority(ctx, scope); err != nil {
		return evolution.RunResultReceipt{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.poisoned {
		return evolution.RunResultReceipt{}, ErrBusy
	}
	receipt, err := s.readRunResult(ctx, s.db, scope)
	if err == nil && receipt.State == "prepared" {
		return evolution.RunResultReceipt{}, ErrBusy
	}
	if errors.Is(err, ErrNotFound) {
		// A submission of this run is transferring its artifacts. The result
		// does not exist yet, and reporting it as missing would have the
		// caller submit the run again only to be told it is busy.
		claimed, claimErr := s.runResultClaimed(ctx, scope)
		if claimErr != nil {
			return evolution.RunResultReceipt{}, claimErr
		}
		if claimed {
			return evolution.RunResultReceipt{}, ErrBusy
		}
	}
	return receipt, err
}

// runResultClaimed reports whether a submission currently holds a run.
func (s *Store) runResultClaimed(ctx context.Context, scope evolution.RunResultScope) (bool, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM run_result_claims WHERE group_id=? AND run_id=?", scope.GroupID, scope.RunID).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// SubmitRunResult materializes only verified scoped artifacts and commits a new
// isolated branch. It never edits main, merges, publishes or rewrites a run result.
// The accepted intent, draft pins and lineage precede the Git ref side effect.
func (s *Store) SubmitRunResult(ctx context.Context, scope evolution.RunResultScope, patch evolution.Patch) (evolution.RunResultReceipt, error) {
	var receipt evolution.RunResultReceipt
	if scope.Matches(patch) != nil {
		return receipt, ErrInvalid
	}
	if err := s.resultAuthority(ctx, scope); err != nil {
		return receipt, err
	}
	// Under the lock: a result already recorded for this run is returned as
	// it was recorded, and otherwise the run is claimed for this submission.
	// The claim keeps a second submission of the same run from transferring
	// the artifacts and committing a second branch while this one is between
	// the claim and its own commit.
	s.mu.Lock()
	if s.poisoned {
		s.mu.Unlock()
		return receipt, ErrBusy
	}
	var claimed bool
	// installsNothing is decided under the first lock, and only says whether the
	// artifacts need to be transferred. The result itself is decided again
	// when it is recorded.
	var installsNothing bool
	receipt, claimed, err := s.claimRunResult(ctx, scope)
	if err == nil && claimed {
		// A result that leaves the tree as it is installs no file, so it
		// needs none of the artifacts the patch refers to. Whether it does is
		// known from the patch and the base commit alone, so it is decided
		// here, under the lock: a result that changes nothing is recorded
		// whether the artifact service can be reached or not.
		installsNothing, err = s.resultLeavesTreeUnchanged(ctx, scope, patch)
	}
	s.mu.Unlock()
	if err != nil || !claimed {
		return receipt, err
	}
	defer s.releaseRunResultClaim(ctx, scope)
	// With the lock released: the artifacts the patch refers to are
	// transferred into temporary files. Each transfer is a network round
	// trip, and made under the lock they held it for their whole duration,
	// stalling every other Studio request. The content is checked when it is
	// installed, under the lock, by materialize.
	fetched := map[string]*fetchedArtifact{}
	defer func() {
		for _, artifact := range fetched {
			artifact.discard()
		}
	}()
	for _, entry := range patch.Entries {
		if entry.Artifact == nil || installsNothing {
			continue
		}
		artifact, err := s.fetchRunResultArtifact(ctx, scope, *entry.Artifact)
		if err != nil {
			return receipt, err
		}
		fetched[entry.Path] = artifact
	}
	// The authority is checked after the transfers and before the lock is
	// taken under which the result is prepared and recorded. It is not checked
	// again under that lock, because nothing under the lock calls out. What
	// stands between this check and the recording of the result is the wait
	// for the lock and the preparation of the result, which writes its files
	// and commits its tree; an authority withdrawn in that time is learned of
	// at the next check of any run. This is no narrower than before, when the
	// last check was made before the last artifact was read.
	if err = s.resultAuthority(ctx, scope); err != nil {
		return receipt, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.poisoned {
		return receipt, ErrBusy
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return receipt, err
	}
	err = checkEvolutionOutput(ctx, tx, scope.GroupID, scope.BindingID, scope.Output)
	if err == nil {
		// The claim recorded that this submission has the run. A result
		// recorded meanwhile belongs to another submission, and this one
		// must not record a second.
		var recorded evolution.RunResultReceipt
		recorded, err = s.readRunResult(ctx, tx, scope)
		if err == nil && recorded.State != "" {
			err = ErrConflict
		} else if errors.Is(err, ErrNotFound) {
			err = nil
		}
	}
	_ = tx.Rollback()
	if err != nil {
		return receipt, err
	}
	repo, err := s.historyRepository(ctx, scope.Output.LibraryID)
	if err != nil {
		return receipt, err
	}
	base, err := repo.Snapshot(ctx, scope.Base.CommitID)
	if err != nil {
		return receipt, err
	}
	if base.Profile != scope.Base.Profile || base.TreeDigest() != scope.Base.TreeDigest {
		return receipt, ErrConflict
	}
	tree, err := patch.ApplyTree(scope.Output, base.Entries)
	if err != nil {
		return receipt, errors.Join(ErrInvalid, err)
	}
	noChange := manifest.TreeDigest(tree) == base.TreeDigest()
	receipt = evolution.RunResultReceipt{RunID: scope.RunID, PatchDigest: scope.PatchDigest, State: "no_change", CommitID: scope.Base.CommitID}
	if !noChange {
		descriptor, err := manifest.NewProfile(s.config.PublisherID, scope.Output.LibraryID, "run-result", scope.Output.Profile, tree)
		if err != nil {
			return receipt, errors.Join(ErrInvalid, err)
		}
		for _, entry := range tree {
			if entry.Kind != "file" {
				continue
			}
			entry := entry
			// An entry the patch supplies as an artifact is installed from
			// the fetched file. Any other file is taken from the base commit.
			if fetchedArtifact := fetched[entry.Path]; fetchedArtifact != nil {
				err = s.materialize(ctx, entry, fetchedArtifact.copyTo)
			} else {
				err = s.materialize(ctx, entry, func(w io.Writer) error { return repo.ExportFile(ctx, scope.Base.CommitID, entry.Path, w) })
			}
			if err != nil {
				return receipt, err
			}
		}
		if err = s.validateProfileContent(descriptor); err != nil {
			return receipt, errors.Join(ErrInvalid, err)
		}
		entries := map[string]manifest.Entry{}
		for _, entry := range tree {
			entries[entry.Path] = entry
		}
		commit, err := repo.Commit(ctx, history.Snapshot{Profile: scope.Output.Profile, Entries: tree}, []string{scope.Base.CommitID}, "Generated result for run "+scope.RunID, func(path string) (io.ReadCloser, error) {
			return os.OpenFile(s.blobPath(entries[path].Digest), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		})
		if err != nil {
			return receipt, err
		}
		receipt.BranchID = randomID()
		receipt.CommitID = commit
		receipt.State = "prepared"
	}
	// Between the claim and this lock the run's result may have been recorded
	// by a submission that took the run over, and the output binding may have
	// been withdrawn. Both are checked again inside the transaction below,
	// before anything is written.
	tx, err = s.db.BeginTx(ctx, nil)
	if err != nil {
		return receipt, err
	}
	defer tx.Rollback()
	if err = checkEvolutionOutput(ctx, tx, scope.GroupID, scope.BindingID, scope.Output); err != nil {
		return receipt, err
	}
	var branch any
	if !noChange {
		branch = receipt.BranchID
		if _, err = tx.ExecContext(ctx, "INSERT INTO branches(id,library_id,name,initial_base,issuer,subject,created_at) VALUES(?,?,?,?,?,?,?)", receipt.BranchID, scope.Output.LibraryID, "run-"+scope.RunID, scope.Base.CommitID, "evolution-space", scope.RunID, s.now().Unix()); err != nil {
			return receipt, err
		}
		for _, entry := range tree {
			size, _ := strconv.ParseInt(entry.Size, 10, 64)
			var blob any
			if entry.Kind == "file" {
				blob = entry.Digest
			}
			if _, err = tx.ExecContext(ctx, "INSERT INTO branch_entries VALUES(?,?,?,?,?)", receipt.BranchID, entry.Path, entry.Kind, size, blob); err != nil {
				return receipt, err
			}
		}
	}
	scopeRaw, _ := json.Marshal(scope)
	patchRaw, _ := json.Marshal(patch)
	if _, err = tx.ExecContext(ctx, "INSERT INTO run_results(group_id,run_id,library_id,scope,patch,patch_digest,branch_id,commit_id,state,created_at) VALUES(?,?,?,?,?,?,?,?,?,?)", scope.GroupID, scope.RunID, scope.Output.LibraryID, scopeRaw, patchRaw, scope.PatchDigest, branch, receipt.CommitID, receipt.State, s.now().Unix()); err != nil {
		return receipt, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO audit(issuer,subject,action,library_id,request_id,revision,created_at) VALUES('evolution-space',?,'run.result',?,?,?,?)", scope.RunID, scope.Output.LibraryID, scope.RunID, scope.Fence, s.now().Unix()); err != nil {
		return receipt, err
	}
	if err = tx.Commit(); err != nil {
		return receipt, err
	}
	if s.branchCrash != nil {
		if err = s.branchCrash("result_after_intent"); err != nil {
			s.poisoned = true
			return receipt, err
		}
	}
	if !noChange {
		if err = settle(ctx, func(ctx context.Context) error { return s.settleRunResult(ctx, scope.Output.LibraryID, receipt) }); err != nil {
			s.poisoned = true
			return receipt, err
		}
		receipt.State = "submitted"
	}
	return receipt, nil
}
func (s *Store) settleRunResult(ctx context.Context, library string, receipt evolution.RunResultReceipt) error {
	repo, err := s.historyRepository(ctx, library)
	if err != nil {
		return err
	}
	coordinator, err := history.Coordinate(ctx, repo)
	if err != nil {
		return err
	}
	defer coordinator.Close()
	operation, err := coordinator.Update(ctx, "result-"+receipt.BranchID, "refs/heads/"+receipt.BranchID, "", receipt.CommitID)
	if err != nil {
		return err
	}
	if operation.State != "settled" {
		return ErrConflict
	}
	if s.branchCrash != nil {
		if err = s.branchCrash("result_after_ref"); err != nil {
			return err
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "UPDATE branches SET state='ready' WHERE id=?", receipt.BranchID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE run_results SET state='submitted' WHERE branch_id=? AND state='prepared'", receipt.BranchID); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) reconcileRunResults(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, "SELECT library_id,run_id,patch_digest,branch_id,commit_id FROM run_results WHERE state='prepared' ORDER BY group_id,run_id")
	if err != nil {
		return err
	}
	type pending struct {
		library string
		receipt evolution.RunResultReceipt
	}
	items := []pending{}
	for rows.Next() {
		var item pending
		if err = rows.Scan(&item.library, &item.receipt.RunID, &item.receipt.PatchDigest, &item.receipt.BranchID, &item.receipt.CommitID); err != nil {
			rows.Close()
			return err
		}
		items = append(items, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, item := range items {
		if err = s.settleRunResult(ctx, item.library, item.receipt); err != nil {
			return err
		}
	}
	return nil
}

// resultLeavesTreeUnchanged reports whether a run's patch, applied to the
// commit it was made from, leaves every entry as it is. Such a result is
// recorded without a branch, and installs no file. It is called with the
// store lock held, and reads the base commit from the library's history,
// which is local.
func (s *Store) resultLeavesTreeUnchanged(ctx context.Context, scope evolution.RunResultScope, patch evolution.Patch) (bool, error) {
	repo, err := s.historyRepository(ctx, scope.Output.LibraryID)
	if err != nil {
		return false, err
	}
	base, err := repo.Snapshot(ctx, scope.Base.CommitID)
	if err != nil {
		return false, err
	}
	if base.Profile != scope.Base.Profile || base.TreeDigest() != scope.Base.TreeDigest {
		return false, ErrConflict
	}
	tree, err := patch.ApplyTree(scope.Output, base.Entries)
	if err != nil {
		return false, errors.Join(ErrInvalid, err)
	}
	return manifest.TreeDigest(tree) == base.TreeDigest(), nil
}

// claimRunResult returns the result already recorded for a run. When the run
// has none, it records that this submission has the run and reports claimed.
// It is called with the store lock held.
//
// A run whose result is being fetched by another submission has a claim and
// no result; that is reported as busy, so the caller tries again later
// instead of transferring the artifacts a second time.
func (s *Store) claimRunResult(ctx context.Context, scope evolution.RunResultScope) (receipt evolution.RunResultReceipt, claimed bool, err error) {
	// A result already recorded for the run is returned as it was recorded,
	// so a retried submission does no work twice. It is read before the
	// transaction below is opened: the store has one database connection,
	// which the transaction holds while it is open.
	receipt, err = s.readRunResult(ctx, s.db, scope)
	if err == nil {
		if receipt.State == "prepared" {
			return receipt, false, ErrBusy
		}
		return receipt, false, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return receipt, false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return receipt, false, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, "INSERT INTO run_result_claims(group_id,run_id,created_at) VALUES(?,?,?) ON CONFLICT DO NOTHING", scope.GroupID, scope.RunID, s.now().Unix())
	if err != nil {
		return receipt, false, err
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return receipt, false, err
	}
	if inserted != 1 {
		return evolution.RunResultReceipt{}, false, ErrBusy
	}
	if err = tx.Commit(); err != nil {
		return receipt, false, err
	}
	return receipt, true, nil
}

// releaseRunResultClaim removes the claim a submission took on its run. It is
// called when the submission ends, whether or not it recorded a result. It
// is made outside the store lock.
//
// The removal is detached from the request. A client that disconnects
// cancels the request, and that is most likely to happen while the artifacts
// are being transferred. A claim that stayed because the request that should
// have removed it was cancelled would report the run busy to every later
// submission until the store was reopened.
//
// A claim that could not be removed is removed when the store is next
// opened, and until then the run is reported as busy.
func (s *Store) releaseRunResultClaim(ctx context.Context, scope evolution.RunResultScope) {
	_ = settle(ctx, func(ctx context.Context) error {
		_, err := s.db.ExecContext(ctx, "DELETE FROM run_result_claims WHERE group_id=? AND run_id=?", scope.GroupID, scope.RunID)
		return err
	})
}

// reconcileRunResultClaims removes the claims left by submissions that
// stopped while fetching a run's artifacts. Nothing durable is written
// before the fetch ends, so a claim with no recorded result behind it
// belongs to a submission that is no longer running.
func (s *Store) reconcileRunResultClaims(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM run_result_claims WHERE NOT EXISTS(SELECT 1 FROM run_results r WHERE r.group_id=run_result_claims.group_id AND r.run_id=run_result_claims.run_id)")
	return err
}
