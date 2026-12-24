package authoring

import (
	"context"
	"errors"
	"testing"

	"aster/contracts/evolution"
)

// unavailable stands for an owner service that cannot be reached, as
// distinct from one that refuses a claim.
var errOwnersUnavailable = errors.New("owner service unavailable")

// claimRecorder records each owner claim it is asked for and answers with
// the error set, or with success when it is nil. hold, when not nil, is
// called at the start of a claim and must return before the claim proceeds,
// so a test can keep a request at that point.
type claimRecorder struct {
	claims []string
	fail   error
	hold   func()
}

func (o *claimRecorder) ClaimLibrary(_ context.Context, principal evolution.Principal, library string) error {
	if o.hold != nil {
		o.hold()
	}
	o.claims = append(o.claims, principal.Subject+":"+library)
	if o.fail != nil {
		return o.fail
	}
	return nil
}

func claimsFor(t *testing.T, s *Store, state string) []string {
	t.Helper()
	rows, err := s.db.Query("SELECT library_id FROM library_claims WHERE state=? ORDER BY library_id", state)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

// A claim the owner service refuses leaves no library and no receipt. The
// request keeps its library ID: when it is retried while the name is still
// free, that one library is claimed and created. The refusal frees the name,
// so another request may take it meanwhile; that case is the next test.
func TestCreateRetriesARefusedClaimWithTheSameLibraryID(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	owners := &claimRecorder{fail: ErrAuthority}
	s.config.Owners = owners
	if _, err := s.Create(ctx, testActor, CreateInput{RequestID: "create", Name: "Library"}); !errors.Is(err, ErrAuthority) {
		t.Fatal("a refused claim did not fail the request", err)
	}
	refused := claimsFor(t, s, "refused")
	if len(refused) != 1 || claimsFor(t, s, "claiming") != nil {
		t.Fatalf("a refused claim is not marked as refused: refused %v, claiming %v", refused, claimsFor(t, s, "claiming"))
	}
	var libraries, receipts int
	if err := s.db.QueryRow("SELECT (SELECT count(*) FROM libraries),(SELECT count(*) FROM receipts)").Scan(&libraries, &receipts); err != nil || libraries != 0 || receipts != 0 {
		t.Fatal("a refused claim left a library or a receipt", libraries, receipts, err)
	}
	owners.fail = nil
	l, err := s.Create(ctx, testActor, CreateInput{RequestID: "create", Name: "Library"})
	if err != nil {
		t.Fatal("the retry of a refused claim failed", err)
	}
	if len(owners.claims) != 2 || owners.claims[0] != owners.claims[1] || owners.claims[1] != testActor.Subject+":"+l.ID || l.ID != refused[0] {
		t.Fatalf("the retry did not reclaim the same library: claims %v, refused %v, created %s", owners.claims, refused, l.ID)
	}
	if ids := claimsFor(t, s, "claimed"); len(ids) != 1 || ids[0] != l.ID {
		t.Fatal("the created library is not the claimed one", ids, l.ID)
	}
}

// A refused claim keeps its request's library ID, but it does not keep its
// name. When another request takes the name first, the retry of the refused
// request is refused for the name: it makes no owner claim and creates
// nothing.
func TestCreateRetriesARefusedClaimWhoseNameWasTaken(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	owners := &claimRecorder{fail: ErrAuthority}
	s.config.Owners = owners
	s.config.Authority = &branchAuthority{true}
	if _, err := s.Create(ctx, testActor, CreateInput{RequestID: "first", Name: "Library"}); !errors.Is(err, ErrAuthority) {
		t.Fatal(err)
	}
	refused := claimsFor(t, s, "refused")
	theirOwners := &claimRecorder{}
	s.config.Owners = theirOwners
	other := Actor{Issuer: testActor.Issuer, Subject: "someone-else"}
	if _, err := s.Create(ctx, other, CreateInput{RequestID: "theirs", Name: "Library"}); err != nil {
		t.Fatal("a refused claim kept its name taken", err)
	}
	s.config.Owners = owners
	owners.fail = nil
	if l, err := s.Create(ctx, testActor, CreateInput{RequestID: "first", Name: "Library"}); !errors.Is(err, ErrConflict) || l.ID != "" {
		t.Fatalf("the retry of a refused request was not refused for the name: %+v, %v", l, err)
	}
	if len(owners.claims) != 1 {
		t.Fatalf("a retry refused for the name made an owner claim: %v", owners.claims)
	}
	if ids := claimsFor(t, s, "refused"); len(ids) != 1 || ids[0] != refused[0] || claimsFor(t, s, "claiming") != nil {
		t.Fatalf("the refused claim was reopened: refused %v, claiming %v", ids, claimsFor(t, s, "claiming"))
	}
	var libraries int
	if err := s.db.QueryRow("SELECT count(*) FROM libraries WHERE name='Library'").Scan(&libraries); err != nil || libraries != 1 {
		t.Fatal("a retry of a refused claim changed the libraries", libraries, err)
	}
}

// A rename does not wait for an open claim, so another library can be renamed
// to a name whose claim is in progress. The name is checked again when the
// library row is written, so the in-progress request then ends without a
// library, and the name belongs to the renamed library alone.
func TestCreateRefusesANameTakenByARenameWhileItsClaimIsInProgress(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	owners := &claimRecorder{}
	s.config.Owners = owners
	other := Actor{Issuer: testActor.Issuer, Subject: "someone-else"}
	existing, err := s.Create(ctx, other, CreateInput{RequestID: "existing", Name: "Existing"})
	if err != nil {
		t.Fatal(err)
	}
	claiming, proceed := make(chan struct{}), make(chan struct{})
	var held bool
	owners.hold = func() {
		if held {
			return
		}
		held = true
		close(claiming)
		<-proceed
	}
	first := make(chan error, 1)
	go func() {
		_, err := s.Create(ctx, testActor, CreateInput{RequestID: "first", Name: "Library"})
		first <- err
	}()
	<-claiming
	if _, err := s.Update(ctx, other, existing.ID, MetadataInput{RequestID: "rename", ExpectedRevision: existing.MetadataRevision, Name: "Library"}); err != nil {
		t.Fatal("a library could not be renamed to a name whose claim is in progress", err)
	}
	close(proceed)
	if err := <-first; !errors.Is(err, ErrConflict) {
		t.Fatalf("a claim whose name was taken by a rename was not refused: %v", err)
	}
	if ids := claimsFor(t, s, "abandoned"); len(ids) != 1 || claimsFor(t, s, "claiming") != nil {
		t.Fatalf("the claim was not abandoned: abandoned %v, claiming %v", ids, claimsFor(t, s, "claiming"))
	}
	var libraries int
	if err := s.db.QueryRow("SELECT count(*) FROM libraries WHERE name='Library' AND id<>?", existing.ID).Scan(&libraries); err != nil || libraries != 0 {
		t.Fatal("a second library was written under the renamed name", libraries, err)
	}
}

// Two requests for the same name that overlap in time result in one library
// and one owner claim. The owner claim is made with the store lock released,
// so a second request can begin while the first is claiming. It is refused
// then, on the name, before it claims anything of its own. Were it allowed
// to claim, the owner service would hold a grant for the library of the
// request that loses, and nothing releases such a grant.
func TestCreateRefusesANameHeldByAClaimInProgress(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	owners := &claimRecorder{}
	s.config.Owners = owners
	// The first request records its claim and then calls the owner service,
	// where it is held until the test lets it go on. A claim for any other
	// request is recorded and answered at once.
	claiming, proceed := make(chan struct{}), make(chan struct{})
	var held bool
	owners.hold = func() {
		if held {
			return
		}
		held = true
		close(claiming)
		<-proceed
	}
	first := make(chan error, 1)
	go func() {
		_, err := s.Create(ctx, testActor, CreateInput{RequestID: "first", Name: "Library"})
		first <- err
	}()
	<-claiming
	other := Actor{Issuer: testActor.Issuer, Subject: "someone-else"}
	_, err := s.Create(ctx, other, CreateInput{RequestID: "second", Name: "Library"})
	close(proceed)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("a name held by a claim in progress was not refused: %v", err)
	}
	if err = <-first; err != nil {
		t.Fatal("the first request failed", err)
	}
	if len(owners.claims) != 1 {
		t.Fatalf("two requests for one name made %d owner claims: %v", len(owners.claims), owners.claims)
	}
	var libraries int
	if err = s.db.QueryRow("SELECT count(*) FROM libraries WHERE name='Library'").Scan(&libraries); err != nil || libraries != 1 {
		t.Fatal("the name does not belong to exactly one library", libraries, err)
	}
}

// A request retried after its library was created replays it and claims
// nothing again.
func TestCreateReplayClaimsNothingAgain(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	owners := &claimRecorder{}
	s.config.Owners = owners
	first, err := s.Create(ctx, testActor, CreateInput{RequestID: "create", Name: "Library"})
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.Create(ctx, testActor, CreateInput{RequestID: "create", Name: "Library"})
	if err != nil || again.ID != first.ID {
		t.Fatal("create replay changed", again, first, err)
	}
	if len(owners.claims) != 1 {
		t.Fatalf("a replayed request claimed again: %v", owners.claims)
	}
}

// A name taken by another library after a claim was refused is reported,
// and is not bypassed by the request's open claim.
func TestCreateRetriesStillRefuseATakenName(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	owners := &claimRecorder{fail: ErrAuthority}
	s.config.Owners = owners
	s.config.Authority = &branchAuthority{true}
	if _, err := s.Create(ctx, testActor, CreateInput{RequestID: "first", Name: "Library"}); !errors.Is(err, ErrAuthority) {
		t.Fatal(err)
	}
	other := Actor{Issuer: testActor.Issuer, Subject: "someone-else"}
	theirOwners := &claimRecorder{}
	s.config.Owners = theirOwners
	if _, err := s.Create(ctx, other, CreateInput{RequestID: "theirs", Name: "Library"}); err != nil {
		t.Fatal(err)
	}
	s.config.Owners = owners
	owners.fail = nil
	if _, err := s.Create(ctx, testActor, CreateInput{RequestID: "first", Name: "Library"}); !errors.Is(err, ErrConflict) {
		t.Fatal("an open claim bypassed the name check", err)
	}
	var count int
	if err := s.db.QueryRow("SELECT count(*) FROM libraries").Scan(&count); err != nil || count != 1 {
		t.Fatal("a second library with the same name exists", count, err)
	}
}

// openClaimLeavesCrash records a claim for a create request and then stops
// before the claim is made, as a crash between the first two steps of Create
// would. The owners answer with the error given.
func openClaimLeavesCrash(t *testing.T, owners *claimRecorder) (dir string) {
	t.Helper()
	s, c := testStore(t)
	c.Owners = owners
	c.Authority = &branchAuthority{true}
	s.config.Owners = owners
	ctx := context.Background()
	input := CreateInput{RequestID: "create", Name: "Library"}
	if _, done, err := s.beginClaim(ctx, testActor, input, requestDigest("create", "", input)); err != nil || done {
		t.Fatal("the claim was not recorded", done, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return c.Directory
}

// A library whose claim was recorded but never made, because the process
// stopped in between, is completed when the store is next opened. The owner
// service ends with one claim for it.
func TestOpenCompletesAClaimInterruptedBeforeTheLibraryWasWritten(t *testing.T) {
	ctx := context.Background()
	owners := &claimRecorder{}
	dir := openClaimLeavesCrash(t, owners)
	s, err := Open(ctx, Config{Directory: dir, PublisherID: "publisher-fixture", QuotaBytes: 32 << 20, Owners: owners, Authority: &branchAuthority{true}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if len(owners.claims) != 1 {
		t.Fatalf("the interrupted claim was made %d times, want once: %v", len(owners.claims), owners.claims)
	}
	claimed := claimsFor(t, s, "claimed")
	if len(claimed) != 1 || owners.claims[0] != testActor.Subject+":"+claimed[0] {
		t.Fatalf("the completed library is not the claimed one: claims %v, libraries %v", owners.claims, claimed)
	}
	libraries, err := s.Libraries(ctx, testActor, "")
	if err != nil || len(libraries) != 1 || libraries[0].ID != claimed[0] || libraries[0].Name != "Library" {
		t.Fatal("the completed library is missing or wrong", libraries, err)
	}
	// The request itself replays as if it had succeeded.
	replay, err := s.Create(ctx, testActor, CreateInput{RequestID: "create", Name: "Library"})
	if err != nil || replay.ID != claimed[0] {
		t.Fatal("the interrupted request does not replay its library", replay, err)
	}
	if len(owners.claims) != 1 {
		t.Fatalf("the replay claimed again: %v", owners.claims)
	}
}

// When the owner service refuses the claim of an interrupted request, the
// claim is abandoned and the store still opens. One request that can no
// longer succeed must not keep the store from starting.
func TestOpenAbandonsAClaimTheOwnerServiceRefuses(t *testing.T) {
	ctx := context.Background()
	owners := &claimRecorder{}
	dir := openClaimLeavesCrash(t, owners)
	owners.fail = ErrAuthority
	s, err := Open(ctx, Config{Directory: dir, PublisherID: "publisher-fixture", QuotaBytes: 32 << 20, Owners: owners})
	if err != nil {
		t.Fatalf("a refused claim stopped the store from opening: %v", err)
	}
	defer s.Close()
	if ids := claimsFor(t, s, "abandoned"); len(ids) != 1 {
		t.Fatal("the refused claim was not abandoned", ids)
	}
	var libraries int
	if err = s.db.QueryRow("SELECT count(*) FROM libraries").Scan(&libraries); err != nil || libraries != 0 {
		t.Fatal("an abandoned claim left a library", libraries, err)
	}
	// The next open does not ask for the abandoned claim again.
	owners.claims = nil
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, Config{Directory: dir, PublisherID: "publisher-fixture", QuotaBytes: 32 << 20, Owners: owners})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if len(owners.claims) != 0 {
		t.Fatalf("an abandoned claim was retried: %v", owners.claims)
	}
}

// When the owner service cannot be reached, the claim stays open and the
// store does not open with a library missing.
func TestOpenRetriesAClaimWhenTheOwnerServiceIsUnavailable(t *testing.T) {
	ctx := context.Background()
	owners := &claimRecorder{}
	dir := openClaimLeavesCrash(t, owners)
	owners.fail = errOwnersUnavailable
	config := Config{Directory: dir, PublisherID: "publisher-fixture", QuotaBytes: 32 << 20, Owners: owners}
	if s, err := Open(ctx, config); err == nil {
		s.Close()
		t.Fatal("the store opened with a library missing")
	}
	owners.fail = nil
	s, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if ids := claimsFor(t, s, "claimed"); len(ids) != 1 {
		t.Fatal("the claim was not completed once the owner service answered", ids)
	}
}

// A claim that failed because the owner service could not be reached may have
// been granted, so its library ID is kept and its name stays taken until the
// store is opened again, which completes the library. Another request for the
// name is refused meanwhile, and the request itself finds its open claim
// again and is answered as before.
func TestCreateKeepsAClaimThatFailedForAnotherReason(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	owners := &claimRecorder{fail: errOwnersUnavailable}
	s.config.Owners = owners
	if _, err := s.Create(ctx, testActor, CreateInput{RequestID: "create", Name: "Library"}); !errors.Is(err, errOwnersUnavailable) {
		t.Fatal("a claim that failed for another reason did not fail the request", err)
	}
	open := claimsFor(t, s, "claiming")
	if len(open) != 1 || claimsFor(t, s, "refused") != nil {
		t.Fatalf("a claim of unknown outcome is not open: claiming %v, refused %v", open, claimsFor(t, s, "refused"))
	}
	other := Actor{Issuer: testActor.Issuer, Subject: "someone-else"}
	if l, err := s.Create(ctx, other, CreateInput{RequestID: "theirs", Name: "Library"}); !errors.Is(err, ErrConflict) || l.ID != "" {
		t.Fatalf("a name whose claim is still open was not refused: %+v, %v", l, err)
	}
	if _, err := s.Create(ctx, testActor, CreateInput{RequestID: "create", Name: "Library"}); !errors.Is(err, errOwnersUnavailable) {
		t.Fatalf("the request did not fail as before: %v", err)
	}
	if ids := claimsFor(t, s, "claiming"); len(ids) != 1 || ids[0] != open[0] || claimsFor(t, s, "refused") != nil {
		t.Fatalf("the retry changed the open claim: claiming %v", ids)
	}
	owners.fail = nil
	if l, err := s.Create(ctx, testActor, CreateInput{RequestID: "create", Name: "Library"}); err != nil || l.ID != open[0] {
		t.Fatalf("the request did not complete its library once the owner service answered: %+v, %v", l, err)
	}
	if len(owners.claims) != 3 || owners.claims[0] != owners.claims[1] || owners.claims[1] != owners.claims[2] {
		t.Fatalf("the retries did not claim the same library: %v", owners.claims)
	}
}
