package projections

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"aster/contracts/evolution"
)

// exampleWorkflow is a workflow an example can be built from, read from the
// contract's test data.
func exampleWorkflow(t *testing.T, id string) evolution.Workflow {
	t.Helper()
	raw, err := os.ReadFile("../../../../contracts/evolution/testdata/skills.valid.json")
	if err != nil {
		t.Fatal(err)
	}
	workflow, err := evolution.DecodeWorkflow(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	workflow.ID = id
	return workflow
}

// exampleTemplate is a template that binds the given workflows. It has the
// shape a published template has.
func exampleTemplate(t *testing.T, id string, workflows ...evolution.Workflow) evolution.Template {
	t.Helper()
	template := evolution.Template{Ref: evolution.Revision{ID: id, Revision: 1}, Goal: "Extract skills", ParametersSchema: json.RawMessage(`{"type":"object"}`), Inputs: workflows[0].Inputs, Outputs: workflows[0].Outputs, Profile: "authored-v1", SuggestedPrefix: "skills", Evaluation: evolution.EvaluationPolicy{Mode: "disabled", ReferenceStrategy: "none"}}
	for _, workflow := range workflows {
		canonical, err := workflow.Canonical()
		if err != nil {
			t.Fatal(err)
		}
		template.Workflows = append(template.Workflows, evolution.Revision{ID: workflow.ID, Revision: 1, Digest: evolution.Digest(canonical)})
	}
	digest, err := evolution.DefinitionDigest(template)
	if err != nil {
		t.Fatal(err)
	}
	template.Ref.Digest = digest
	return template
}

func catalogRows(t *testing.T, store *Store) (workflows, templates int) {
	t.Helper()
	if err := store.db.QueryRow("SELECT (SELECT count(*) FROM workflow_revisions),(SELECT count(*) FROM catalog_definitions WHERE kind='template')").Scan(&workflows, &templates); err != nil {
		t.Fatal(err)
	}
	return workflows, templates
}

// An example is installed as a whole. When one of its workflows is already
// published with different content, nothing is installed: the workflows
// before it are not left in the catalog.
func TestExampleIsInstalledAsAWholeOrNotAtAll(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "space.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	// An earlier install, for another model, published the second of the
	// example's workflows with different content.
	earlier := exampleWorkflow(t, "second")
	earlier.Limits.MaxTotalAttempts++
	canonical, err := earlier.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	if err = store.PublishWorkflow(ctx, evolution.Revision{ID: "second", Revision: 1, Digest: evolution.Digest(canonical)}, canonical); err != nil {
		t.Fatal(err)
	}
	example := Example{
		Workflows: []ExampleWorkflow{
			{Ref: evolution.Revision{ID: "first", Revision: 1}, Workflow: exampleWorkflow(t, "first")},
			{Ref: evolution.Revision{ID: "second", Revision: 1}, Workflow: exampleWorkflow(t, "second")},
		},
		Template: exampleTemplate(t, "example", exampleWorkflow(t, "first"), exampleWorkflow(t, "second")),
	}
	if err = store.InstallExample(ctx, example); !errors.Is(err, ErrConflict) {
		t.Fatalf("an example whose workflow conflicts with an earlier install was not refused: %v", err)
	}
	workflows, templates := catalogRows(t, store)
	if workflows != 1 || templates != 0 {
		t.Fatalf("a refused install left %d workflows and %d templates; the catalog had one workflow and no template", workflows, templates)
	}
	// The workflow that was not in conflict was not published.
	var first int
	if err = store.db.QueryRow("SELECT count(*) FROM workflow_revisions WHERE id='first'").Scan(&first); err != nil || first != 0 {
		t.Fatalf("a workflow of a refused install is in the catalog: %d rows, %v", first, err)
	}
}

// An example whose items are all already published, with the same content,
// is installed again without change and without error.
func TestExampleIsInstalledAgainWithoutChange(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "space.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	example := Example{
		Workflows: []ExampleWorkflow{{Ref: evolution.Revision{ID: "first", Revision: 1}, Workflow: exampleWorkflow(t, "first")}},
		Template:  exampleTemplate(t, "example", exampleWorkflow(t, "first")),
	}
	if err = store.InstallExample(ctx, example); err != nil {
		t.Fatal(err)
	}
	workflows, templates := catalogRows(t, store)
	if workflows != 1 || templates != 1 {
		t.Fatalf("an installed example has %d workflows and %d templates; want one of each", workflows, templates)
	}
	if err = store.InstallExample(ctx, example); err != nil {
		t.Fatalf("installing an example again failed: %v", err)
	}
	if againWorkflows, againTemplates := catalogRows(t, store); againWorkflows != workflows || againTemplates != templates {
		t.Fatalf("installing an example again changed the catalog: %d workflows, %d templates", againWorkflows, againTemplates)
	}
}
