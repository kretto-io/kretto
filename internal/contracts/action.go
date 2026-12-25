package contracts

import (
	"github.com/kretto-io/kretto/api/actions/v1alpha1"
	"github.com/kretto-io/kretto/internal/actionrules"
)

const (
	// ActionViewSummary is the default list view
	ActionViewSummary = "summary"
	// ActionViewFull adds the domain spec to every list item (the web console uses it)
	ActionViewFull = "full"
)

// ActionResponse is the domain view of an Action for the API and internal consumers.
// It carries the name and the domain spec (ActionSpec), without Kubernetes bookkeeping fields
type ActionResponse struct {
	Name string              `json:"name"`
	Spec v1alpha1.ActionSpec `json:"spec"`
}

// ActionListFilter filters the Action list
type ActionListFilter struct {
	Enabled *bool

	// Name restricts the list to one Action by its exact name
	Name string

	// Page is the page number (1-based)
	Page int

	// PageSize is the number of items per page; 0 returns everything (for internal consumers)
	PageSize int
}

// ActionPage is a page of the Action list
type ActionPage struct {
	// Items holds the current page
	Items []ActionResponse `json:"items"`

	// Total is the number of records matching the filter
	Total int `json:"total"`

	// Page is the current page
	Page int `json:"page"`

	// PageSize is the page size
	PageSize int `json:"page_size"`
}

// ActionSummary is an Action as the API list shows it by default
type ActionSummary struct {
	// Name is the Action name (the job type)
	Name string `json:"name"`

	// Enabled reports whether the Action accepts new tasks
	Enabled bool `json:"enabled"`

	// ManualRun reports whether a manual run of the Action is allowed
	ManualRun bool `json:"manual_run"`

	// Limit is the effective task limiter window of the Action
	Limit int32 `json:"limit"`

	// Schedule is the cron schedule of the Action; empty for a non-cron Action
	Schedule string `json:"schedule,omitempty"`

	// PayloadFields are the payload JSON paths the Action extracts into env or labels
	// (params.extractFields[].fieldPaths)
	PayloadFields []string `json:"payload_fields,omitempty"`

	// Spec is the full domain spec; it is present only when the list is requested with view=full
	Spec *v1alpha1.ActionSpec `json:"spec,omitempty"`
}

// ActionSummaryPage is a page of the Action list in the summary view
type ActionSummaryPage struct {
	// Items holds the current page
	Items []ActionSummary `json:"items"`

	// Total is the number of records matching the filter
	Total int `json:"total"`

	// Page is the current page
	Page int `json:"page"`

	// PageSize is the page size
	PageSize int `json:"page_size"`
}

// ActionSummaryFrom converts an Action into the summary view; full=true attaches the domain spec
func ActionSummaryFrom(action ActionResponse, full bool) ActionSummary {
	summary := ActionSummary{
		Name:  action.Name,
		Limit: actionrules.ParamsLimitOrDefault(action.Spec.Params),
	}

	if params := action.Spec.Params; params != nil {
		summary.Enabled = params.Enabled
		summary.ManualRun = params.ManualRun
		summary.PayloadFields = actionPayloadFields(params.ExtractFields)
	}

	if cron := action.Spec.Cron; cron != nil {
		summary.Schedule = cron.Schedule
	}

	if full {
		spec := action.Spec
		summary.Spec = &spec
	}

	return summary
}

// ActionSummaryPageFrom converts the domain page into the summary view
func ActionSummaryPageFrom(page ActionPage, full bool) ActionSummaryPage {
	items := make([]ActionSummary, 0, len(page.Items))
	for _, item := range page.Items {
		items = append(items, ActionSummaryFrom(item, full))
	}

	return ActionSummaryPage{
		Items:    items,
		Total:    page.Total,
		Page:     page.Page,
		PageSize: page.PageSize,
	}
}

// actionPayloadFields collects the payload JSON paths the Action extracts (params.extractFields)
// without duplicates, keeping the declaration order
func actionPayloadFields(fields []v1alpha1.ExtractConfig) []string {
	var paths []string

	seen := make(map[string]bool)
	for _, field := range fields {
		for _, path := range field.FieldPaths {
			if path == "" || seen[path] {
				continue
			}

			seen[path] = true
			paths = append(paths, path)
		}
	}

	return paths
}
