package testutil

import (
	"encoding/json"
	"fmt"

	actiondiff "github.com/kretto-io/kretto/internal/actiondiff"
)

// ActionDiffBuilder builds an ActionCRDDiff through JSON serialization to work around the
// unexported fields of the nested structs
type ActionDiffBuilder struct {
	actionName string
	changes    []fieldChangeJSON
}

type fieldChangeJSON struct {
	Field    string      `json:"field"`
	Action   string      `json:"action"`
	OldValue interface{} `json:"old,omitempty"`
	NewValue interface{} `json:"new,omitempty"`
}

// NewActionDiffBuilder creates a new builder
func NewActionDiffBuilder(actionName string) *ActionDiffBuilder {
	return &ActionDiffBuilder{
		actionName: actionName,
	}
}

// WithAddedAction sets the Action added event
func (b *ActionDiffBuilder) WithAddedAction() *actiondiff.ActionCRDDiff {
	return &actiondiff.ActionCRDDiff{
		AddedAction: b.actionName,
	}
}

// WithRemovedAction sets the Action removed event
func (b *ActionDiffBuilder) WithRemovedAction() *actiondiff.ActionCRDDiff {
	return &actiondiff.ActionCRDDiff{
		RemovedAction: b.actionName,
	}
}

// WithTTLChange adds a TTL change (tightened or loosened)
func (b *ActionDiffBuilder) WithTTLChange(oldMaxAge string, oldMaxItems int, newMaxAge string, newMaxItems int) *ActionDiffBuilder {
	b.changes = append(b.changes,
		fieldChangeJSON{
			Field:    "ttl.maxAge",
			Action:   "modified",
			OldValue: oldMaxAge,
			NewValue: newMaxAge,
		},
		fieldChangeJSON{
			Field:    "ttl.maxItems",
			Action:   "modified",
			OldValue: oldMaxItems,
			NewValue: newMaxItems,
		},
	)

	return b
}

// WithFieldChange adds a change of an arbitrary field
func (b *ActionDiffBuilder) WithFieldChange(field, action string, oldValue, newValue interface{}) *ActionDiffBuilder {
	b.changes = append(b.changes, fieldChangeJSON{
		Field:    field,
		Action:   action,
		OldValue: oldValue,
		NewValue: newValue,
	})

	return b
}

// WithChangedAction builds an ActionCRDDiff with changes
func (b *ActionDiffBuilder) WithChangedAction() *actiondiff.ActionCRDDiff {
	if len(b.changes) == 0 {
		return &actiondiff.ActionCRDDiff{
			ChangedAction: &actiondiff.ActionDiff{
				Action: b.actionName,
			},
		}
	}

	// Build the JSON paramChanges
	paramsJSON, _ := json.Marshal(map[string]interface{}{
		"changedFields": b.changes,
	})

	fullJSON := fmt.Sprintf(`{"changesAction": {"action": "%s", "params": %s}}`, b.actionName, string(paramsJSON))

	var diff actiondiff.ActionCRDDiff
	if err := json.Unmarshal([]byte(fullJSON), &diff); err != nil {
		panic(fmt.Sprintf("failed to build ActionCRDDiff: %v", err))
	}

	return &diff
}

// BuildEmptyDiff returns an empty Diff
func BuildEmptyDiff() *actiondiff.ActionCRDDiff {
	return &actiondiff.ActionCRDDiff{}
}
