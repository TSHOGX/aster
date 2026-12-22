// Package authoring owns Studio drafts and immutable source versions. Browser
// paths occur only in relational metadata; blob storage uses generated digests.
package authoring

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"aster/contracts/evolution"
	"aster/contracts/volumemanifest"
	"volume-studio/backend/internal/database"
)

var (
	ErrInvalid   = errors.New("invalid_input")
	ErrConflict  = errors.New("revision_or_request_conflict")
	ErrNotFound  = errors.New("not_found")
	ErrQuota     = errors.New("storage_quota_exceeded")
	ErrBusy      = errors.New("unfinished_work")
	ErrAuthority = errors.New("principal_authority_required")
)

// schema is the current content library schema. A database is created with
// it or verified against the exact text of it; one written by another
// release is refused and not converted.
//
//go:embed schema.sql
var schema string

type Actor struct {
	Issuer  string `json:"issuer"`
	Subject string `json:"subject"`
}

func (a Actor) valid() bool {
	return a.Issuer != "" && len(a.Issuer) <= 2048 && a.Subject != "" && len(a.Subject) <= 128
}

type Config struct {
	RunResults   RunResultAuthority
	RunArtifacts RunResultArtifacts
	Evaluator    Evaluator
	Authority    evolution.Authority
	// Owners records the creator's library grants centrally. Without it, a new
	// library is only reachable after an administrator grants access manually.
	Owners           LibraryOwners
	SeedSharedAssets bool
	Directory        string
	PublisherID      string
	QuotaBytes       int64
}
type LibraryOwners interface {
	ClaimLibrary(context.Context, evolution.Principal, string) error
}
type Store struct {
	branchCrash func(string) error
	mu          sync.Mutex
	db          *database.Database
	config      Config
	readers     map[string]int
	validations map[string]int
	poisoned    bool
	now         func() time.Time
}
type Library struct {
	Builtin          bool   `json:"builtin"`
	ID               string `json:"id"`
	Name             string `json:"name"`
	Description      string `json:"description"`
	Profile          string `json:"profile"`
	MetadataRevision int64  `json:"metadata_revision"`
	Archived         bool   `json:"archived"`
}
type Version struct {
	AcceptedCommit   string `json:"accepted_commit"`
	Generation       int64  `json:"generation"`
	PublisherID      string `json:"publisher_id"`
	ID               string `json:"id"`
	LibraryID        string `json:"library_id"`
	Profile          string `json:"profile"`
	Label            string `json:"label"`
	Note             string `json:"note"`
	DescriptorDigest string `json:"descriptor_digest"`
	State            string `json:"state"`
	Publisher        Actor  `json:"publisher"`
	Error            string `json:"error,omitempty"`
}

func Open(ctx context.Context, c Config) (*Store, error) {
	if !filepath.IsAbs(c.Directory) || c.Directory == "/" || !manifest.ValidID(c.PublisherID) || c.QuotaBytes < 1<<20 {
		return nil, ErrInvalid
	}
	if _, err := os.Lstat(filepath.Join(c.Directory, "backup.incomplete")); err == nil {
		return nil, fmt.Errorf("incomplete backup cannot be opened")
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, dir := range []string{c.Directory, filepath.Join(c.Directory, "blobs"), filepath.Join(c.Directory, "tmp"), filepath.Join(c.Directory, "uploads")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
	}
	db, err := database.Open(ctx, filepath.Join(c.Directory, "authoring.db"), schema)
	if err != nil {
		return nil, err
	}
	s := &Store{db: db, config: c, readers: map[string]int{}, validations: map[string]int{}, now: time.Now}
	fail := func(err error) (*Store, error) { s.Close(); return nil, err }
	var publisher string
	err = db.QueryRowContext(ctx, "SELECT value FROM metadata WHERE key='publisher_id'").Scan(&publisher)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = db.ExecContext(ctx, "INSERT INTO metadata VALUES('publisher_id',?)", c.PublisherID)
	} else if err == nil && publisher != c.PublisherID {
		err = fmt.Errorf("publisher identity differs from retained database")
	}
	if err != nil {
		return fail(err)
	}
	// Acquiring the exclusive process lock proves old HTTP readers no longer own
	// this store. Their durable pins can now be reconciled, never by TTL alone.
	if _, err = db.ExecContext(ctx, "DELETE FROM reader_pins"); err != nil {
		return fail(err)
	}
	if err = s.reconcile(ctx); err != nil {
		return fail(err)
	}
	if err = s.reconcileUploads(ctx); err != nil {
		return fail(err)
	}
	if err = s.reconcileRunResultClaims(ctx); err != nil {
		return fail(err)
	}
	if err = s.reconcileRunResults(ctx); err != nil {
		return fail(err)
	}
	if err = s.reconcileBranches(ctx); err != nil {
		return fail(err)
	}
	if err = s.reconcileCheckpoints(ctx); err != nil {
		return fail(err)
	}
	if err = s.reconcileMerges(ctx); err != nil {
		return fail(err)
	}
	if c.SeedSharedAssets {
		if err = s.seedSharedAssets(ctx); err != nil {
			return fail(err)
		}
	}
	if err = s.reconcileClaims(ctx); err != nil {
		return fail(err)
	}
	if err = s.reconcileLibraryHistory(ctx); err != nil {
		return fail(err)
	}
	if err = s.reconcileConflictPins(ctx); err != nil {
		return fail(err)
	}
	if err = s.reconcilePreparedPins(ctx); err != nil {
		return fail(err)
	}
	return s, nil
}
func (s *Store) Close() error { return s.db.Close() }
func randomID() string        { var b [16]byte; _, _ = rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func digestBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}
func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}
func (s *Store) blobPath(digest string) string {
	return filepath.Join(s.config.Directory, "blobs", digest[7:])
}
func (s *Store) usage(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, "SELECT (SELECT coalesce(sum(size),0) FROM blobs)+(SELECT coalesce(sum(reserved_bytes),0) FROM uploads)").Scan(&n)
	return n, err
}
func (s *Store) checkQuota(ctx context.Context, extra int64) error {
	if s.poisoned {
		return ErrBusy
	}
	used, err := s.usage(ctx)
	if err != nil {
		return err
	}
	if extra < 0 || used > s.config.QuotaBytes-extra {
		return ErrQuota
	}
	return nil
}

// reconcile records durable orphans left before metadata commit, completes GC
// deletion claims, and removes private temporaries before accepting new work.
func (s *Store) reconcile(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, "SELECT digest FROM blobs WHERE state='deleting'")
	if err != nil {
		return err
	}
	var deleting []string
	for rows.Next() {
		var d string
		if err = rows.Scan(&d); err != nil {
			rows.Close()
			return err
		}
		deleting = append(deleting, d)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, d := range deleting {
		if !manifest.ValidDigest(d) {
			return ErrInvalid
		}
		if err = os.Remove(s.blobPath(d)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err = syncDir(filepath.Join(s.config.Directory, "blobs")); err != nil {
			return err
		}
		if _, err = s.db.ExecContext(ctx, "DELETE FROM blobs WHERE digest=? AND state='deleting'", d); err != nil {
			return err
		}
	}
	files, err := os.ReadDir(filepath.Join(s.config.Directory, "blobs"))
	if err != nil {
		return err
	}
	for _, file := range files {
		digest := "sha256:" + file.Name()
		if !manifest.ValidDigest(digest) || !file.Type().IsRegular() {
			return fmt.Errorf("invalid blob store entry")
		}
		info, err := file.Info()
		if err != nil {
			return err
		}
		if info.Size() > manifest.MaxFileBytes {
			return ErrInvalid
		}
		var size int64
		err = s.db.QueryRowContext(ctx, "SELECT size FROM blobs WHERE digest=?", digest).Scan(&size)
		if errors.Is(err, sql.ErrNoRows) {
			if err = s.verifyFile(digest, info.Size()); err != nil {
				return err
			}
			_, err = s.db.ExecContext(ctx, "INSERT INTO blobs(digest,size) VALUES(?,?)", digest, info.Size())
		} else if err == nil && size != info.Size() {
			return fmt.Errorf("retained blob length changed")
		}
		if err != nil {
			return err
		}
	}
	// Missing referenced files fail startup instead of becoming an apparently
	// healthy source that can freeze or export dangling metadata.
	rows, err = s.db.QueryContext(ctx, "SELECT digest,size FROM blobs WHERE state='live'")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var digest string
		var size int64
		if err = rows.Scan(&digest, &size); err != nil {
			return err
		}
		if !manifest.ValidDigest(digest) {
			return ErrInvalid
		}
		info, err := os.Lstat(s.blobPath(digest))
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() != size {
			return fmt.Errorf("retained blob unavailable")
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	temps, err := os.ReadDir(filepath.Join(s.config.Directory, "tmp"))
	if err != nil {
		return err
	}
	for _, f := range temps {
		if !f.Type().IsRegular() {
			return ErrInvalid
		}
		if err = os.Remove(filepath.Join(s.config.Directory, "tmp", f.Name())); err != nil {
			return err
		}
	}
	return nil
}
func (s *Store) verifyFile(digest string, size int64) error {
	f, err := os.OpenFile(s.blobPath(digest), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return ErrInvalid
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, size+1))
	if err != nil {
		return err
	}
	if n != size || "sha256:"+hex.EncodeToString(h.Sum(nil)) != digest {
		return fmt.Errorf("source blob integrity mismatch")
	}
	return nil
}

// install holds Store.mu. Immutable bytes are synced and installed before their
// row, and the row before any file-tree reference. A metadata failure fences this
// process until startup orphan accounting has reconciled the durable directory.
func (s *Store) install(ctx context.Context, data []byte) (string, error) {
	digest := digestBytes(data)
	entry := manifest.Entry{Kind: "file", Path: "blob", Size: strconv.Itoa(len(data)), Digest: digest}
	err := s.materialize(ctx, entry, func(w io.Writer) error { _, err := io.Copy(w, bytes.NewReader(data)); return err })
	return digest, err
}

func normalizeDB(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}
func validText(value string, max int) bool {
	return utf8.ValidString(value) && len(value) <= max && !strings.ContainsRune(value, 0)
}

const libraryColumns = "id,name,description,profile,metadata_revision,archived"

type scanner interface{ Scan(...any) error }

func scanLibrary(row scanner) (Library, error) {
	var l Library
	err := row.Scan(&l.ID, &l.Name, &l.Description, &l.Profile, &l.MetadataRevision, &l.Archived)
	l.Builtin = l.ID == "aster-shared-assets"
	return l, normalizeDB(err)
}
func (s *Store) Library(ctx context.Context, id string) (Library, error) {
	return scanLibrary(s.db.QueryRowContext(ctx, "SELECT "+libraryColumns+" FROM libraries WHERE id=?", id))
}
func (s *Store) Libraries(ctx context.Context, a Actor, after string) ([]Library, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+libraryColumns+" FROM libraries WHERE id>? ORDER BY id", after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Library{}
	for rows.Next() {
		l, err := scanLibrary(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	visible := []Library{}
	for _, library := range out {
		if err := s.authorizeLibrary(ctx, a, library.ID, "volume.read"); err != nil {
			if errors.Is(err, ErrAuthority) {
				continue
			}
			return nil, err
		}
		visible = append(visible, library)
		if len(visible) == 200 {
			break
		}
	}
	return visible, nil
}
func requestDigest(action, library string, body any) string {
	raw, _ := json.Marshal(struct {
		Action  string
		Library string
		Body    any
	}{action, library, body})
	return digestBytes(raw)
}
func receipt(ctx context.Context, tx *sql.Tx, a Actor, request, body string, out any) (bool, error) {
	if !a.valid() || !manifest.ValidID(request) {
		return false, ErrInvalid
	}
	var digest string
	var raw []byte
	err := tx.QueryRowContext(ctx, "SELECT body_digest,response FROM receipts WHERE issuer=? AND subject=? AND request_id=?", a.Issuer, a.Subject, request).Scan(&digest, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if digest != body {
		return false, ErrConflict
	}
	return true, json.Unmarshal(raw, out)
}
func (s *Store) record(ctx context.Context, tx *sql.Tx, a Actor, request, body, action, library string, revision int64, out any) error {
	raw, err := json.Marshal(out)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO receipts VALUES(?,?,?,?,?)", a.Issuer, a.Subject, request, body, raw); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO audit(issuer,subject,action,library_id,request_id,revision,created_at) VALUES(?,?,?,?,?,?,?)", a.Issuer, a.Subject, action, library, request, revision, s.now().Unix())
	return err
}

type CreateInput struct {
	RequestID   string `json:"request_id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Profile     string `json:"profile,omitempty"`
}

// Create adds a library and records its creator as its owner centrally.
//
// The owner claim is a remote call, so it is made with the store lock
// released: holding the lock across it would stall every other Studio
// request for as long as the identity service takes to answer.
//
// The library ID is decided and recorded before the claim is made. A
// request that is retried after a failed claim or a crash therefore
// claims the same ID again instead of creating a second central owner
// grant for a library that was never created. A claim row that is still
// open when the store is next opened is completed by reconcileClaims.
func (s *Store) Create(ctx context.Context, a Actor, input CreateInput) (Library, error) {
	if !validText(input.Name, 200) || strings.TrimSpace(input.Name) == "" || strings.TrimSpace(input.Name) != input.Name || !validText(input.Description, 4000) || input.Profile != "" && input.Profile != manifest.Profile && input.Profile != manifest.SharedAssetsProfile {
		return Library{}, ErrInvalid
	}
	body := requestDigest("create", "", input)
	if !a.valid() || !manifest.ValidID(input.RequestID) {
		return Library{}, ErrInvalid
	}
	principal := evolution.Principal{Issuer: a.Issuer, Subject: a.Subject, Kind: "human"}
	// Step one, under the lock: the result of an earlier attempt of this
	// request, or a library ID for it recorded as an open claim.
	s.mu.Lock()
	if s.poisoned {
		s.mu.Unlock()
		return Library{}, ErrBusy
	}
	l, done, err := s.beginClaim(ctx, a, input, body)
	s.mu.Unlock()
	if err != nil || done {
		return l, err
	}
	if l.Profile == "" {
		l.Profile = manifest.Profile
	}
	// Step two, with the lock released: the owner claim.
	if s.config.Owners != nil {
		s.noteRemoteCall()
		if err = s.config.Owners.ClaimLibrary(ctx, principal, l.ID); err != nil {
			// The row is marked by how the claim ended, which decides whether
			// the name is free again. If the update fails, the row keeps
			// saying the claim is in progress, and the name stays taken until
			// the store is next opened, which finishes the claim either way.
			// The update is detached from the request, so a client that
			// disconnects cannot leave the name taken for that reason.
			_ = settle(ctx, func(ctx context.Context) error {
				return s.endClaim(ctx, a, input.RequestID, err)
			})
			return Library{}, err
		}
	}
	// Step three, under the lock: the library itself.
	return s.finishClaim(ctx, a, input, body, l)
}

// beginClaim decides the library ID for a create request and records it as
// an open claim. It reports done=true when an earlier attempt of the request
// has already created the library, and returns that library.
func (s *Store) beginClaim(ctx context.Context, a Actor, input CreateInput, body string) (l Library, done bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Library{}, false, err
	}
	defer tx.Rollback()
	if replay, err := receipt(ctx, tx, a, input.RequestID, body, &l); err != nil || replay {
		return l, true, err
	}
	// The name is checked before an open claim is reused, so a request whose
	// first attempt failed does not take a name another library has taken
	// since.
	var exists int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM libraries WHERE name=?", input.Name).Scan(&exists); err != nil {
		return Library{}, false, err
	}
	if exists != 0 {
		return Library{}, false, ErrConflict
	}
	// A name is also taken while a claim for it is open: while the request
	// is waiting on the owner service, or after the store stopped before the
	// library was written. The owner claim is made with the lock released, so
	// a second request for the same name can begin before the first has
	// written its library. It is refused here, before it claims anything of
	// its own: were it allowed to claim, the owner service would hold a
	// grant for the library of the request that loses, and nothing releases
	// such a grant. The request's own claim is not in its way, as a request
	// that is retried finds it below.
	var claiming int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM library_claims WHERE state='claiming' AND json_extract(request,'$.name')=? AND NOT (issuer=? AND subject=? AND request_id=?)", input.Name, a.Issuer, a.Subject, input.RequestID).Scan(&claiming); err != nil {
		return Library{}, false, err
	}
	if claiming != 0 {
		return Library{}, false, ErrConflict
	}
	// An earlier attempt of this request may have recorded an ID before the
	// claim failed or the process stopped. Reuse it, so one request owns one
	// library ID. The request is stored with the ID, so the library can be
	// completed from the claim row alone after a crash. A row that is not
	// claiming is claiming again from here.
	var id string
	err = tx.QueryRowContext(ctx, "SELECT library_id FROM library_claims WHERE issuer=? AND subject=? AND request_id=?", a.Issuer, a.Subject, input.RequestID).Scan(&id)
	switch {
	case err == nil:
		if _, err = tx.ExecContext(ctx, "UPDATE library_claims SET state='claiming' WHERE issuer=? AND subject=? AND request_id=? AND state<>'claimed' AND state<>'claiming'", a.Issuer, a.Subject, input.RequestID); err != nil {
			return Library{}, false, err
		}
	case errors.Is(err, sql.ErrNoRows):
		raw, err := json.Marshal(input)
		if err != nil {
			return Library{}, false, err
		}
		id = randomID()
		if _, err = tx.ExecContext(ctx, "INSERT INTO library_claims(issuer,subject,request_id,library_id,request,state,created_at) VALUES(?,?,?,?,?,'claiming',?)", a.Issuer, a.Subject, input.RequestID, id, raw, s.now().Unix()); err != nil {
			return Library{}, false, err
		}
	default:
		return Library{}, false, err
	}
	l = Library{ID: id, Name: input.Name, Description: input.Description, Profile: input.Profile, MetadataRevision: 1}
	if err = tx.Commit(); err != nil {
		return Library{}, false, err
	}
	return l, false, nil
}

// reconcileClaims completes the libraries whose owner claim was made but
// whose row was not written, because the process stopped between the two.
// The owner claim is idempotent for one library ID and one owner, so the
// claim is made again for each open claim before its library is written.
// Like Create, it makes the remote call with the lock released and writes
// under the lock.
//
// A claim the owner service refuses is abandoned, so one request that can no
// longer succeed does not stop the store from opening. A claim the owner
// service could not be reached for stays open and is retried at the next open.
func (s *Store) reconcileClaims(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, "SELECT issuer,subject,request_id,library_id,request FROM library_claims WHERE state='claiming' ORDER BY created_at,library_id")
	if err != nil {
		return err
	}
	type openClaim struct {
		actor   Actor
		request string
		library string
		input   CreateInput
	}
	open := []openClaim{}
	for rows.Next() {
		var c openClaim
		var raw []byte
		if err = rows.Scan(&c.actor.Issuer, &c.actor.Subject, &c.request, &c.library, &raw); err != nil {
			rows.Close()
			return err
		}
		if err = json.Unmarshal(raw, &c.input); err != nil {
			rows.Close()
			return err
		}
		open = append(open, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, c := range open {
		if c.input.RequestID != c.request {
			return fmt.Errorf("library claim %s does not match its request", c.request)
		}
		if s.config.Owners != nil {
			s.noteRemoteCall()
			err = s.config.Owners.ClaimLibrary(ctx, evolution.Principal{Issuer: c.actor.Issuer, Subject: c.actor.Subject, Kind: "human"}, c.library)
			if errors.Is(err, ErrAuthority) {
				if err = s.abandonClaim(ctx, c.actor, c.request); err != nil {
					return err
				}
				continue
			}
			if err != nil {
				return err
			}
		}
		l := Library{ID: c.library, Name: c.input.Name, Description: c.input.Description, Profile: c.input.Profile, MetadataRevision: 1}
		if l.Profile == "" {
			l.Profile = manifest.Profile
		}
		// A name taken since the claim was opened, by a library renamed to it,
		// abandons the claim in finishClaim.
		if _, err = s.finishClaim(ctx, c.actor, c.input, requestDigest("create", "", c.input), l); err != nil && !errors.Is(err, ErrConflict) {
			return err
		}
	}
	return nil
}

// endClaim records how the owner claim of a request ended without a library.
// It runs after the claim call returned an error, outside the store lock.
//
// A claim the owner service refused is over: the row is marked refused, so the
// name is free for other requests, and it stays so that a retry of the request
// claims the same library ID and no other. A claim that failed for any other
// reason, such as an unreachable owner service or a cancelled request, may
// have been granted. Its row is left open: the name stays taken, and the
// library is completed, or the claim is found refused, when the store is next
// opened.
func (s *Store) endClaim(ctx context.Context, a Actor, request string, cause error) error {
	if !errors.Is(cause, ErrAuthority) {
		return nil
	}
	_, err := s.db.ExecContext(ctx, "UPDATE library_claims SET state='refused' WHERE issuer=? AND subject=? AND request_id=? AND state='claiming'", a.Issuer, a.Subject, request)
	return err
}

// abandonClaim keeps a claim whose library cannot be completed and stops
// retrying it. The row stays, so its request ID is never given a second
// library ID.
func (s *Store) abandonClaim(ctx context.Context, a Actor, request string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE library_claims SET state='abandoned' WHERE issuer=? AND subject=? AND request_id=? AND state='claiming'", a.Issuer, a.Subject, request)
	return err
}

// finishClaim inserts the library an open claim reserved and records its
// receipt. It is the last step of Create and of reconcileClaims, so a library
// is completed the same way whether its request is still running or was
// interrupted before this step.
func (s *Store) finishClaim(ctx context.Context, a Actor, input CreateInput, body string, l Library) (Library, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.poisoned {
		return Library{}, ErrBusy
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Library{}, err
	}
	defer tx.Rollback()
	var replay Library
	if done, err := receipt(ctx, tx, a, input.RequestID, body, &replay); err != nil || done {
		return replay, err
	}
	// The name is checked here as well as when the claim is opened. This is the
	// one place a library row is written. Another library may have taken the
	// name by being renamed to it, which does not wait for an open claim. The
	// claim is abandoned with the refusal, in the same transaction, so it does
	// not keep the name taken.
	var taken int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM libraries WHERE name=? AND id<>?", l.Name, l.ID).Scan(&taken); err != nil {
		return Library{}, err
	}
	if taken != 0 {
		if _, err = tx.ExecContext(ctx, "UPDATE library_claims SET state='abandoned' WHERE issuer=? AND subject=? AND request_id=? AND library_id=? AND state='claiming'", a.Issuer, a.Subject, input.RequestID, l.ID); err != nil {
			return Library{}, err
		}
		return Library{}, errors.Join(ErrConflict, tx.Commit())
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO libraries(id,name,description,profile,issuer,subject,created_at) VALUES(?,?,?,?,?,?,?)", l.ID, l.Name, l.Description, l.Profile, a.Issuer, a.Subject, s.now().Unix()); err != nil {
		return Library{}, err
	}
	changed, err := tx.ExecContext(ctx, "UPDATE library_claims SET state='claimed' WHERE issuer=? AND subject=? AND request_id=? AND library_id=?", a.Issuer, a.Subject, input.RequestID, l.ID)
	if err != nil {
		return Library{}, err
	}
	if count, err := changed.RowsAffected(); err != nil || count != 1 {
		return Library{}, ErrConflict
	}
	if err = s.record(ctx, tx, a, input.RequestID, body, "library.create", l.ID, 1, l); err != nil {
		return Library{}, err
	}
	if err = initializeMergePolicy(ctx, tx, l.ID); err != nil {
		return Library{}, err
	}
	if err = tx.Commit(); err != nil {
		return Library{}, err
	}
	if err = settle(ctx, func(ctx context.Context) error { _, err := s.bootstrapHistory(ctx, l.ID, l.Profile); return err }); err != nil {
		s.poisoned = true
		return l, err
	}
	if err = settle(ctx, func(ctx context.Context) error {
		_, err := s.db.ExecContext(ctx, "UPDATE libraries SET history_state='ready' WHERE id=?", l.ID)
		return err
	}); err != nil {
		s.poisoned = true
		return l, err
	}
	return l, nil
}
func entries(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, table, key, id string) ([]manifest.Entry, error) {
	rows, err := q.QueryContext(ctx, "SELECT path,kind,size,coalesce(digest,'') FROM "+table+" WHERE "+key+"=? ORDER BY path", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []manifest.Entry{}
	for rows.Next() {
		var e manifest.Entry
		var size int64
		if err = rows.Scan(&e.Path, &e.Kind, &size, &e.Digest); err != nil {
			return nil, err
		}
		e.Size = strconv.FormatInt(size, 10)
		out = append(out, e)
	}
	return out, rows.Err()
}
