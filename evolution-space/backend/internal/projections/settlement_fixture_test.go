package projections

import (
	"context"
	"database/sql"
	"testing"

	"aster/contracts/evolution"
)

// cancelledWithoutGrant admits a job that never held a grant and cancels it
// while it is still queued, as happens when an integration is abandoned
// before dispatch. Such a job reserved no spending and has nothing to settle.
func cancelledWithoutGrant(t *testing.T, store *Store, input EvaluationAdmission, id string) {
	t.Helper()
	input.ID = id
	ctx := context.Background()
	if _, err := store.AdmitEvaluation(ctx, input); err != nil {
		t.Fatal(err)
	}
	if err := store.CancelEvaluation(ctx, input.GroupID, id); err != nil {
		t.Fatal(err)
	}
}

// cancelledWithGrant queues a job through the authorized admission path, the
// one production uses once central has approved the assignment, and cancels
// it while queued. The grant's digests are derived from the assignment, so
// admission's own checks run for real: a forged grant is rejected as it would
// be in service.
func cancelledWithGrant(t *testing.T, store *Store, input EvaluationAdmission, profile evolution.EvaluationProfile, id string) {
	t.Helper()
	assignment := evolution.EvaluationAssignment{JobID: id, GroupID: input.GroupID, Requester: evolution.Principal{Issuer: "issuer", Subject: "subject", Kind: "human"}, Prepared: input.Prepared, RequirementDigest: input.RequirementDigest, Profile: profile, Budget: input.Budget, Seed: input.Seed}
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
	grant := evolution.EvaluationGrant{ID: "grant-" + id, JobID: id, GroupID: input.GroupID, AssignmentDigest: assignmentDigest, SubjectDigest: subjectDigest, Service: check.Service}
	ctx := context.Background()
	if _, err = store.AdmitAuthorizedEvaluation(ctx, grant, assignment); err != nil {
		t.Fatal(err)
	}
	if err := store.CancelEvaluation(ctx, input.GroupID, id); err != nil {
		t.Fatal(err)
	}
}

func readDefinitionForTest(t *testing.T, store *Store, kind string, ref evolution.Revision) any {
	t.Helper()
	tx, err := store.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	value, err := readDefinition(context.Background(), tx, kind, ref)
	if err != nil {
		t.Fatal(err)
	}
	return value
}
