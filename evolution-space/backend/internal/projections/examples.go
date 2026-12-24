package projections

import (
	"context"
	"encoding/json"
	"fmt"

	"aster/contracts/evolution"
)

// ExampleWorkflow is one workflow an example is built from, with the revision
// it is published as.
type ExampleWorkflow struct {
	Ref      evolution.Revision
	Workflow evolution.Workflow
}

// Example is the content an example installs: the workflows it is built from
// and the template that binds them.
type Example struct {
	Workflows []ExampleWorkflow
	Template  evolution.Template
}

// InstallExample publishes an example's workflows and its template as one
// change. Either all of them are published, or none is and the catalog is as
// it was.
//
// Installing an example one item at a time left the items published before a
// conflict in the catalog when a later item met one, so a group that could
// not install an example still received part of it.
//
// An item whose current revision is already published with different content
// reports ErrConflict and nothing is installed. That is the case of an
// example installed earlier for another model, whose workflows have the same
// IDs and different content.
func (s *Store) InstallExample(ctx context.Context, example Example) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, item := range example.Workflows {
		canonical, err := item.Workflow.Canonical()
		if err != nil {
			return fmt.Errorf("invalid example workflow")
		}
		ref := item.Ref
		ref.Digest = evolution.Digest(canonical)
		if err = publishWorkflow(ctx, tx, ref, canonical); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(example.Template)
	if err != nil {
		return err
	}
	if err = s.publishDefinitionIn(ctx, tx, "", "template", raw); err != nil {
		return err
	}
	return tx.Commit()
}
