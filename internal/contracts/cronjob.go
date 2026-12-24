package contracts

import "time"

type CronJobResponse struct {
	Name             string     `json:"name"`
	Action           string     `json:"action"`
	Schedule         string     `json:"schedule"`
	Suspend          bool       `json:"suspend"`
	LastScheduleTime *time.Time `json:"last_schedule_time,omitempty"`
	State            string     `json:"state"`
}

// CronJobListFilter filters the CronJob list
type CronJobListFilter struct {
	// Action filters by action name (the job_type label)
	Action string

	// State filters by CronJob state (Active/Suspended)
	State string

	// Page is the page number (1-based)
	Page int

	// PageSize is the number of items per page
	PageSize int
}

// CronJobPage is a page of the CronJob list
type CronJobPage struct {
	// Items holds the current page
	Items []CronJobResponse `json:"items"`

	// Total is the number of records matching the filter
	Total int `json:"total"`

	// Page is the current page
	Page int `json:"page"`

	// PageSize is the page size
	PageSize int `json:"page_size"`
}

// RunCronJobResponse is the POST /api/v1/cronjobs/{name}/run response
type RunCronJobResponse struct {
	ID          string    `json:"id"`
	CronJob     string    `json:"cronjob"`
	Type        string    `json:"type"`
	RequestedAt time.Time `json:"requestedAt"`
	Status      string    `json:"status"`
	Message     string    `json:"message"`
}
