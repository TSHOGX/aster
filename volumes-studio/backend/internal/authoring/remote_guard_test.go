package authoring

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"aster/contracts/evolution"
)

// remoteCallPattern matches a direct call on one of the store's remote
// dependencies. A dependency reached any other way is not covered by the
// guard, so the store keeps to this one spelling.
var remoteCallPattern = regexp.MustCompile(`s\.config\.(RunResults|RunArtifacts|Evaluator|Authority|Owners)\.[A-Za-z]+\(`)

// A store function reaches a remote dependency only through the store's
// accessor for it, which counts the call when the lock is held. A call made
// through config directly would not be counted, so there may be none.
func TestRemoteDependenciesAreReachedOnlyThroughTheStore(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	direct := []string{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		for n, line := range strings.Split(mustRead(name), "\n") {
			if remoteCallPattern.MatchString(line) {
				direct = append(direct, name+":"+itoa(n+1))
			}
		}
	}
	if len(direct) > 0 {
		t.Fatalf("a remote dependency is called through config, where a call under the lock is not counted:\n  %s", strings.Join(direct, "\n  "))
	}
}

// The store paths changed to call out with the lock released are driven once
// each with dependencies that answer, and the guard reports how many of
// their remote calls were made under the lock.
//
// Every one is at zero and must stay there. A store function that takes the
// lock and then calls out holds the lock for a network round trip, so a slow
// identity or artifact service stalls every other Studio request.
//
// The paths that call out with the lock released are driven here, the
// uploads and the catalog among them. An upload write authorizes before it
// takes the lock. Which library an upload belongs to and who owns it are
// fixed when it is created, so the answer holds under the lock, where the
// upload's state is read again.
//
// Three paths still call out under the lock and are not driven here; each
// would be counted. Of the twelve places that take a remote dependency in
// this package, the other nine run with the lock released.
//   - Integration, Review and Merge call evaluationCheckPassed, which asks
//     the evaluation service to confirm the grant of an evaluation that
//     passed. Whether the service still answers that grant is not held by
//     the store lock: it can change while a request waits. Review and Merge
//     write, so each confirms the grant under the lock, as it does the rest
//     of what its write depends on. Integration is a read; it could confirm
//     before the lock, at the cost of a page that shows an evaluation as
//     passed a moment after the service stopped answering for it.
//   - Merge also authorizes each reviewer. The approvals that still stand
//     are counted together with the list of reviews and the merge policy,
//     which both change, so the count is taken under the lock.

func TestRemoteCallsUnderTheLockByPath(t *testing.T) {
	ctx := context.Background()
	t.Run("Create", func(t *testing.T) {
		s, c := testStore(t)
		c.Owners = claimOwners{}
		s.config.Owners = c.Owners
		count := s.resetRemoteCallCount()
		if _, err := s.Create(ctx, testActor, CreateInput{RequestID: "create", Name: "Library"}); err != nil {
			t.Fatal(err)
		}
		// The ownership claim is a remote call made with the lock released.
		// The library ID it claims is recorded under the lock beforehand.
		assertCount(t, "Create", 0, count())
	})
	t.Run("Libraries", func(t *testing.T) {
		s, _ := testStore(t)
		s.config.Authority = &branchAuthority{true}
		count := s.resetRemoteCallCount()
		if _, err := s.Libraries(ctx, testActor, ""); err != nil {
			t.Fatal(err)
		}
		// Libraries authorizes row by row, but with the lock released.
		assertCount(t, "Libraries", 0, count())
	})
	t.Run("WorkbenchCatalog", func(t *testing.T) {
		s, _ := testStore(t)
		library(t, s)
		s.config.Authority = &branchAuthority{true}
		count := s.resetRemoteCallCount()
		page, err := s.WorkbenchCatalog(ctx, testActor, Query{})
		if err != nil {
			t.Fatal(err)
		}
		// The library is authorized to be read with the lock released. Its
		// summaries are read under it.
		assertCount(t, "WorkbenchCatalog", 0, count())
		if len(page.Items) != 1 {
			t.Fatalf("the page lists %d libraries; want the one the actor may read", len(page.Items))
		}
	})
	t.Run("SubmitRunResult", func(t *testing.T) {
		s, _, scope, patch, _, _ := resultFixture(t)
		count := s.resetRemoteCallCount()
		if _, err := s.SubmitRunResult(ctx, scope, patch); err != nil {
			t.Fatal(err)
		}
		// The artifacts are transferred and the authority is checked with the
		// lock released. Under the lock only the fetched files are installed.
		assertCount(t, "SubmitRunResult", 0, count())
	})
	t.Run("EvolutionOutputCatalog", func(t *testing.T) {
		s, _ := testStore(t)
		l := library(t, s)
		s.config.Authority = &branchAuthority{true}
		count := s.resetRemoteCallCount()
		page, err := s.EvolutionOutputCatalog(ctx, testActor, evolution.OutputCatalogQuery{GroupID: "group", Limit: 25})
		if err != nil {
			t.Fatal(err)
		}
		// The library is authorized to be read and to be configured, two calls,
		// both made with the lock released.
		assertCount(t, "EvolutionOutputCatalog", 0, count())
		if len(page.Items) != 1 || page.Items[0].ID != l.ID || !page.Items[0].CanConfigure {
			t.Fatalf("the page lists %d libraries; want the one that may be configured: %+v", len(page.Items), page.Items)
		}
	})
	t.Run("EvolutionOutputLibrary", func(t *testing.T) {
		s, _ := testStore(t)
		l := library(t, s)
		s.config.Authority = &branchAuthority{true}
		count := s.resetRemoteCallCount()
		detail, err := s.EvolutionOutputLibrary(ctx, testActor, evolution.OutputCatalogQuery{GroupID: "group", LibraryID: l.ID, Limit: 25})
		if err != nil {
			t.Fatal(err)
		}
		// The library is authorized to be read and to be configured with the
		// lock released. Its row, reservations and published version are read
		// under it.
		assertCount(t, "EvolutionOutputLibrary", 0, count())
		if detail.Library.ID != l.ID || !detail.Library.CanConfigure {
			t.Fatalf("the detail is of %q and may be configured: %v", detail.Library.ID, detail.Library.CanConfigure)
		}
	})
	t.Run("Chunk", func(t *testing.T) {
		s, _ := testStore(t)
		l := library(t, s)
		data := []byte("hello")
		u := upload(t, s, l.ID, "chunked", 1, data)
		count := s.resetRemoteCallCount()
		if _, err := s.Chunk(ctx, testActor, u.ID, 0, data, digestBytes(data)); err != nil {
			t.Fatal(err)
		}
		assertCount(t, "Chunk", 0, count())
	})
	t.Run("CompleteUpload", func(t *testing.T) {
		s, _ := testStore(t)
		l := library(t, s)
		data := []byte("hello")
		u := upload(t, s, l.ID, "completed", 1, data)
		u = chunk(t, s, u.ID, 0, data)
		count := s.resetRemoteCallCount()
		if _, err := s.CompleteUpload(ctx, testActor, u.ID, CompleteInput{RequestID: "complete", ExpectedRevision: 1}); err != nil {
			t.Fatal(err)
		}
		assertCount(t, "CompleteUpload", 0, count())
	})
	t.Run("CancelUpload", func(t *testing.T) {
		s, _ := testStore(t)
		l := library(t, s)
		u := upload(t, s, l.ID, "cancelled", 1, []byte("hello"))
		count := s.resetRemoteCallCount()
		if err := s.CancelUpload(ctx, testActor, u.ID, "cancel"); err != nil {
			t.Fatal(err)
		}
		assertCount(t, "CancelUpload", 0, count())
	})
}

func assertCount(t *testing.T, path string, want, got int64) {
	t.Helper()
	if got != want {
		t.Fatalf("%s made %d remote calls under the store lock, want %d", path, got, want)
	}
}

type claimOwners struct{}

func (claimOwners) ClaimLibrary(context.Context, evolution.Principal, string) error { return nil }

func mustRead(name string) string {
	raw, err := os.ReadFile(name)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func itoa(n int) string {
	digits := ""
	for n > 0 {
		digits = string(rune('0'+n%10)) + digits
		n /= 10
	}
	return digits
}
