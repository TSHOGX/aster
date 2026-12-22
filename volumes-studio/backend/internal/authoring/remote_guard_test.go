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

// A remote call under the store lock holds the lock for a network round trip.
// A store function notes its remote calls so that one made under the lock is
// counted. This test reads the store's own source and fails when a call has no
// note earlier in its function, or when the latest note before it was written
// with the lock in a different state. The second case is a note placed at a
// function entry whose body takes the lock later: the note reads as present
// while counting nothing. The test also fails when the pattern finds fewer
// calls than today, which means a call has moved out of its reach.
func TestEveryRemoteCallHasANoteInTheSameLockState(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	findings := []string{}
	found := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || name == "remote_guard.go" {
			continue
		}
		lines := strings.Split(mustRead(name), "\n")
		for n, line := range lines {
			if !remoteCallPattern.MatchString(line) || strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}
			found++
			note := latestNote(lines, n)
			if note < 0 {
				findings = append(findings, name+":"+itoa(n+1)+" is a remote call with no note earlier in its function")
				continue
			}
			if heldAt(lines, note) != heldAt(lines, n) {
				findings = append(findings, name+":"+itoa(n+1)+" is noted on line "+itoa(note+1)+" with the lock "+lockedWord(heldAt(lines, note))+", but the call is made with it "+lockedWord(heldAt(lines, n)))
			}
		}
	}
	if len(findings) > 0 {
		t.Fatalf("remote calls the guard would not count:\n  %s", strings.Join(findings, "\n  "))
	}
	if found < 11 {
		t.Fatalf("found %d remote calls, expected at least 11: a call moved out of the pattern's reach", found)
	}
}

// latestNote returns the line of the last note written before line n in the
// same function, or -1 when there is none.
func latestNote(lines []string, n int) int {
	for i := n - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], "func ") {
			return -1
		}
		if strings.Contains(lines[i], "s.noteRemoteCall()") {
			return i
		}
	}
	return -1
}

// heldAt reports whether the store lock was held on line n of the function
// that contains it. A deferred unlock releases the lock when the function
// returns, after every line of it, so only an unlock written as its own
// statement releases it earlier.
func heldAt(lines []string, n int) bool {
	held := false
	for i := n; i >= 0; i-- {
		line := lines[i]
		if strings.HasPrefix(line, "func ") {
			break
		}
		if strings.Contains(line, "s.mu.Unlock()") && !strings.HasPrefix(strings.TrimSpace(line), "defer") {
			held = false
		}
		if strings.Contains(line, "s.mu.Lock()") {
			held = true
		}
	}
	return held
}

func lockedWord(held bool) string {
	if held {
		return "held"
	}
	return "released"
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
