package history

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"testing"
)

func TestHeadsReadsWhatHeadReads(t *testing.T) {
	ctx := context.Background()
	repo, err := Open(ctx, filepath.Join(t.TempDir(), "history.git"))
	if err != nil {
		t.Fatal(err)
	}
	commit := func(content string) string {
		oid, err := repo.Commit(ctx, fixture(map[string][]byte{"a.txt": []byte(content)}), nil, "test", func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader([]byte(content))), nil })
		if err != nil {
			t.Fatal(err)
		}
		return oid
	}
	// Each ref is at a commit of its own, so a Heads that pairs a ref with
	// the commit of another one does not pass.
	want := map[string]string{"refs/heads/main": commit("main"), "refs/heads/work": commit("work"), "refs/heads/nested/two": commit("nested")}
	for ref, oid := range want {
		if err := repo.CompareAndSwap(ctx, ref, "", oid); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.CompareAndSwap(ctx, "refs/prepared/one", "", want["refs/heads/main"]); err != nil {
		t.Fatal(err)
	}
	heads, err := repo.Heads(ctx, "refs/heads")
	if err != nil {
		t.Fatal(err)
	}
	if len(heads) != len(want) {
		t.Fatalf("heads: %v", heads)
	}
	for ref, oid := range want {
		head, err := repo.Head(ctx, ref)
		if err != nil || head != oid || heads[ref] != oid {
			t.Fatalf("%s: Head %s %v, Heads %s", ref, head, err, heads[ref])
		}
		if found, err := HeadOf(heads, ref); err != nil || found != oid {
			t.Fatalf("%s: HeadOf %s %v", ref, found, err)
		}
	}
	if _, err := HeadOf(heads, "refs/heads/missing"); err == nil {
		t.Fatal("a ref that Heads did not read was not a fault")
	}
	// A prefix with no ref under it is an empty map, not a fault.
	none, err := repo.Heads(ctx, "refs/heads/none")
	if err != nil || len(none) != 0 {
		t.Fatalf("empty prefix: %v %v", none, err)
	}
	if _, err := repo.Heads(ctx, "refs/heads/.."); err == nil {
		t.Fatal("an invalid prefix was accepted")
	}
}
