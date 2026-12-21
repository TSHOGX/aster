package projections

import (
	"context"
	"testing"

	"aster/contracts/evolution"
)

// settlementCandidates returns the jobs UnsettledEvaluations offers, walking
// the cursor until a page comes back empty.
func settlementCandidates(t *testing.T, store *Store, page int) []EvaluationWork {
	t.Helper()
	var all []EvaluationWork
	after := ""
	for {
		items, err := store.UnsettledEvaluations(context.Background(), after, page)
		if err != nil {
			t.Fatal(err)
		}
		if len(items) == 0 {
			return all
		}
		all = append(all, items...)
		after = items[len(items)-1].JobID
	}
}

func TestEvaluationSettlementSkipsGrantlessTerminalJobs(t *testing.T) {
	store, _, input := evaluationAdmissionFixture(t)
	profile := readDefinitionForTest(t, store, "profile", input.Prepared.Checks[0].Profile).(evolution.EvaluationProfile)
	// More than one settlement page of grantless terminal jobs sort first.
	for i := 0; i < 12; i++ {
		cancelledWithoutGrant(t, store, input, "cancelled-"+string(rune('a'+i)))
	}
	cancelledWithGrant(t, store, input, profile, "z-settleable")

	page, err := store.UnsettledEvaluations(context.Background(), "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != 1 || page[0].JobID != "z-settleable" {
		t.Fatalf("a settleable job is hidden behind grantless ones: %+v", page)
	}
}

func TestEvaluationSettlementCursorReachesEveryCandidate(t *testing.T) {
	store, _, input := evaluationAdmissionFixture(t)
	profile := readDefinitionForTest(t, store, "profile", input.Prepared.Checks[0].Profile).(evolution.EvaluationProfile)
	for i := 0; i < 12; i++ {
		cancelledWithGrant(t, store, input, profile, "job-"+string(rune('a'+i)))
	}
	all := settlementCandidates(t, store, 5)
	if len(all) != 12 {
		t.Fatalf("the cursor reached %d of 12 candidates", len(all))
	}
}
