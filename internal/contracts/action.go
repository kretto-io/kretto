package contracts

import "github.com/kretto-io/kretto/api/actions/v1alpha1"

// ActionResponse is the domain view of an Action for the API and internal consumers.
// It carries the name and the domain spec (ActionSpec), without Kubernetes bookkeeping fields
type ActionResponse struct {
	Name string              `json:"name"`
	Spec v1alpha1.ActionSpec `json:"spec"`
}

// ActionListFilter filters the Action list
type ActionListFilter struct {
	Enabled *bool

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
