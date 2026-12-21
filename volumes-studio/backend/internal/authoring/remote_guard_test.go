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
// Only the paths that were moved are driven here. The store's other paths
// that authorize under the lock, such as the catalogs, uploads, reviews and
// merges, still do so: they are outside this change, and each would be
// counted here.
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
