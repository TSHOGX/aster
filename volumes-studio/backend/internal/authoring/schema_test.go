package authoring

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"volume-studio/backend/internal/database"
)

// previousReleaseSchema is the content library schema of the release before
// library claims and run result claims were recorded in it. That release's
// schema file is the start of the current one: this release appended the two
// tables and changed nothing before them.
//
// The number is checked against the comment that opens the appended part, so
// that a change above it is noticed here rather than turning this into a
// second copy of the schema.
const previousReleaseLines = 240

const claimsComment = "-- A library's ownership is claimed centrally before the library exists here."

func previousReleaseSchema(t *testing.T) string {
	t.Helper()
	lines := strings.SplitAfter(schema, "\n")
	if len(lines) <= previousReleaseLines || !strings.HasPrefix(lines[previousReleaseLines+1], claimsComment) {
		t.Fatalf("the content library schema no longer starts with %d lines followed by the library claims comment", previousReleaseLines)
	}
	return strings.Join(lines[:previousReleaseLines], "")
}

// A content library is never migrated. One written by another release has
// another structure, and the store refuses it. What it leaves behind must
// still be the library of that release, so that the operator can go back to
// it. The second half of the test shows that: the earlier schema opens the
// file again and finds the row written to it.
func TestStoreRefusesALibraryOfAnotherReleaseAndLeavesItsRows(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "authoring.db")
	previous := previousReleaseSchema(t)
	old, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	old.SetMaxOpenConns(1)
	if _, err = old.ExecContext(ctx, previous); err != nil {
		t.Fatal(err)
	}
	if _, err = old.ExecContext(ctx, "INSERT INTO libraries(id,name,description,profile,issuer,subject,created_at) VALUES('library','name','','authored-v1','issuer','subject',1)"); err != nil {
		t.Fatal(err)
	}
	if _, err = old.ExecContext(ctx, "PRAGMA user_version=1"); err != nil {
		t.Fatal(err)
	}
	if err = old.Close(); err != nil {
		t.Fatal(err)
	}

	if db, err := database.Open(ctx, path, schema); err == nil {
		db.Close()
		t.Fatal("a library of another release was opened")
	} else if !strings.Contains(err.Error(), "unsupported Studio schema structure") {
		t.Fatalf("unexpected error: %v", err)
	}

	// The release the library belongs to still opens it, with its row.
	reopened, err := database.Open(ctx, path, previous)
	if err != nil {
		t.Fatal("the previous release no longer opens its own library", err)
	}
	defer reopened.Close()
	var count int
	if err = reopened.QueryRowContext(ctx, "SELECT count(*) FROM libraries WHERE id='library'").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("the library of the previous release holds %d rows, want 1", count)
	}
}
