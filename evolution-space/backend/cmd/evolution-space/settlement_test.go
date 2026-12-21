package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"aster/contracts/evolution"
	"aster/evolution-space/internal/identity"
	"aster/evolution-space/internal/projections"
)

// A settlement page holds ten jobs. Fill one page and start a second, so the
// jobs past the page boundary can only be reached through the cursor.
var settlementJobs = []string{"job-a", "job-b", "job-c", "job-d", "job-e", "job-f", "job-g", "job-h", "job-i", "job-j", "job-k", "job-l"}

// settlementStore opens a store with one evaluation profile and service
// published, built with the same public calls the catalog tool uses.
func settlementStore(t *testing.T) (*projections.Store, evolution.EvaluationAssignment) {
	t.Helper()
	ctx := context.Background()
	store, err := projections.Open(ctx, filepath.Join(t.TempDir(), "space.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	ref := evolution.Revision{ID: "definition", Revision: 1, Digest: evolution.Digest([]byte("definition"))}
	dataset := evolution.ArtifactRef{ID: "dataset", GroupID: "group", SchemaDigest: evolution.Digest([]byte("schema")), Digest: evolution.Digest([]byte("data")), Size: 4, MediaType: "application/json", GrantID: "grant", PolicyRevision: 1}
	if err = store.SealArtifact(ctx, dataset, bytes.NewBufferString("data")); err != nil {
		t.Fatal(err)
	}
	profile := evolution.EvaluationProfile{Ref: ref, Dataset: dataset, Scorer: ref, Runtime: ref, Model: ref, Thresholds: []evolution.MetricThreshold{{Name: "accuracy", Unit: "ratio", Operator: "gte", Value: 0.9, MinimumSamples: 10, MinimumCoverage: 0.8}}}
	profile.Ref.Digest, _ = evolution.DefinitionDigest(profile)
	raw, _ := json.Marshal(profile)
	if err = store.PublishDefinition(ctx, "profile", raw); err != nil {
		t.Fatal(err)
	}
	service := evolution.Service{Ref: evolution.Revision{ID: "evaluator", Revision: 1}, Kind: "evaluation", Enabled: true, ConnectionID: "connection", RunnerDigest: evolution.Digest([]byte("runner")), Capabilities: evolution.Capabilities{ProtocolVersion: 1}}
	service.Ref.Digest, _ = evolution.DefinitionDigest(service)
	raw, _ = json.Marshal(service)
	if err = store.PublishDefinition(ctx, "service", raw); err != nil {
		t.Fatal(err)
	}
	check := evolution.CheckRequirement{PolicyID: "skills", PolicyRevision: 1, Path: "skills", Mode: "required", Profile: profile.Ref, Service: service.Ref, ReferenceStrategy: "none"}
	check.Digest, _ = check.IdentityDigest()
	content := func(char string) evolution.ContentRef {
		return evolution.ContentRef{LibraryID: "library", CommitID: strings.Repeat(char, 64), Profile: "authored-v1", TreeDigest: evolution.Digest([]byte(char))}
	}
	prepared := evolution.PreparedIdentity{LibraryID: "library", Main: content("a"), Sources: []evolution.ContentRef{content("b")}, Result: content("c"), PolicyRevision: 1, PolicyDigest: evolution.Digest([]byte("policy")), Checks: []evolution.CheckRequirement{check}}
	return store, evolution.EvaluationAssignment{GroupID: "group", Requester: evolution.Principal{Issuer: "issuer", Subject: "subject", Kind: "human"}, Prepared: prepared, RequirementDigest: check.Digest, Profile: profile, Budget: evolution.Budget{MaxTokens: 100, MaxCostMicros: 1000, MaxAttempts: 1, MaxArtifactBytes: 1024, TimeoutSeconds: 60}, Seed: 7}
}

// queueCancelled admits a job through the authorized admission path, the one
// production uses once central has approved the assignment, and cancels it
// while queued. Cancelled work keeps the grant central issued, so its zero
// spend still has to be settled and acknowledged.
func queueCancelled(t *testing.T, store *projections.Store, base evolution.EvaluationAssignment, id string) {
	t.Helper()
	ctx := context.Background()
	assignment := base
	assignment.JobID = id
	subject, check, err := assignment.Subject()
	if err != nil {
		t.Fatal(err)
	}
	subjectDigest, err := subject.Digest()
	if err != nil {
		t.Fatal(err)
	}
	assignmentDigest, err := assignment.Digest()
	if err != nil {
		t.Fatal(err)
	}
	grant := evolution.EvaluationGrant{ID: "grant-" + id, JobID: id, GroupID: assignment.GroupID, AssignmentDigest: assignmentDigest, SubjectDigest: subjectDigest, Service: check.Service}
	if _, err = store.AdmitAuthorizedEvaluation(ctx, grant, assignment); err != nil {
		t.Fatal(err)
	}
	if err := store.CancelEvaluation(ctx, assignment.GroupID, id); err != nil {
		t.Fatal(err)
	}
}

// The settlement loop must not let one job central cannot settle hold back the
// jobs behind it. Without the cursor the same page was offered again on every
// tick, and a job past the first page could never settle.
func TestSettlementPassesAJobCentralRefuses(t *testing.T) {
	store, assignment := settlementStore(t)
	for _, id := range settlementJobs {
		queueCancelled(t, store, assignment, id)
	}
	var mutex sync.Mutex
	attempts := map[string]int{}
	central := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Grant evolution.EvaluationGrant `json:"grant"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mutex.Lock()
		attempts[body.Grant.JobID]++
		refused := body.Grant.JobID == "job-c"
		mutex.Unlock()
		if refused {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer central.Close()
	authority, err := identity.NewProjectionAuthority(identity.ProjectionConfig{Endpoint: central.URL, ClientID: "evolution-space", ClientSecret: strings.Repeat("x", 32), CentralSecret: strings.Repeat("y", 32)})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// Page one (job-a..job-j), page two (job-k, job-l), then the empty page
	// that wraps the cursor, then page one again, which retries job-c.
	after := settleEvaluations(ctx, store, authority, "")
	if after != "job-j" {
		t.Fatalf("cursor after page one = %q, want job-j", after)
	}
	if after = settleEvaluations(ctx, store, authority, after); after != "job-l" {
		t.Fatalf("cursor after page two = %q, want job-l", after)
	}
	if after = settleEvaluations(ctx, store, authority, after); after != "" {
		t.Fatalf("cursor after the empty page = %q, want the start", after)
	}
	settleEvaluations(ctx, store, authority, after)

	mutex.Lock()
	defer mutex.Unlock()
	for _, id := range settlementJobs {
		want := 1
		if id == "job-c" {
			want = 2
		}
		if attempts[id] != want {
			t.Fatalf("%s: %d settlement attempts, want %d", id, attempts[id], want)
		}
	}
	// job-c is refused every time, so it alone stays pending.
	pending, err := store.UnsettledEvaluations(ctx, "", 10)
	if err != nil || len(pending) != 1 || pending[0].JobID != "job-c" {
		t.Fatalf("pending = %+v, %v; want only job-c", pending, err)
	}
}
