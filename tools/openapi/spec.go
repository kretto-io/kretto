package main

import (
	"encoding/json"

	"github.com/kretto-io/kretto/internal/contracts"
	redisclient "github.com/kretto-io/kretto/redis"
)

const (
	audiencePublic   = "public"
	audienceExternal = "external"
	audienceFrontend = "frontend"

	tagAuth             = "auth"
	tagJobs             = "jobs"
	tagExecutions       = "executions"
	tagCronJobs         = "cronjobs"
	tagActions          = "actions"
	tagActionExecutions = "action-executions"
	tagQueue            = "queue"
)

// Parameter is one path or query parameter of an operation
type Parameter struct {
	Name        string
	In          string // path or query
	Description string
	Required    bool
	Schema      map[string]any
}

// RequestBody describes the JSON request body; Body is a zero value of a DTO type
type RequestBody struct {
	Body        any
	Description string
	Required    bool
}

// Response is one documented status code of an operation
type Response struct {
	Status      string
	Description string
	Body        any
	Headers     map[string]any
}

// Operation is one HTTP operation of the kretto API: the OpenAPI source of truth
type Operation struct {
	Method      string
	Path        string
	OperationID string
	Tag         string
	Audience    string // public, external (Bearer or session) or frontend (session only)
	Summary     string
	Description string
	Parameters  []Parameter
	RequestBody *RequestBody
	Responses   []Response
}

// apiTag is a tag declared in the document
type apiTag struct {
	Name        string
	Description string
}

var (
	actionQueryParam = queryParam("action", "Action (job_type) name", false, map[string]any{
		"type": "string",
	})

	apiTags = []apiTag{
		{
			Name:        tagAuth,
			Description: "Sign-in and session state of the web console",
		},
		{
			Name:        tagJobs,
			Description: "Task admission, job status and management",
		},
		{
			Name:        tagExecutions,
			Description: "Polling of the execution result by task id",
		},
		{
			Name:        tagCronJobs,
			Description: "CronJobs built from the Actions",
		},
		{
			Name:        tagActions,
			Description: "Actions of the web console",
		},
		{
			Name:        tagActionExecutions,
			Description: "ActionExecution records and webhook delivery control",
		},
		{
			Name:        tagQueue,
			Description: "Queue state and Dead Letter Queue operations",
		},
	}

	pageParam = queryParam("page", "Page number (1-based)", false, map[string]any{
		"type":    "integer",
		"minimum": 1,
		"default": contracts.DefaultPage,
	})

	pageSizeParam = queryParam("page_size", "Entries per page; values above 100 are clamped to 100", false, map[string]any{
		"type":    "integer",
		"minimum": 1,
		"default": contracts.DefaultPageSize,
	})

	responseUnauthorized = errorResponse("401", "Authorization is missing or invalid: neither a Bearer token nor a session cookie was accepted")
	responseForbiddenUI  = errorResponse("403", "The endpoint is available to the web console only: a Bearer-only request is rejected")
	responseInternal     = errorResponse("500", "Internal error")

	queueTypePathParam = pathParam("queueType", "Queue type", map[string]any{
		"type": "string",
		"enum": []string{redisclient.QueueJobs, redisclient.DelayJobs, redisclient.DeadLetterJobs},
	})
)

func queryParam(name, description string, required bool, schema map[string]any) Parameter {
	return Parameter{
		Name:        name,
		In:          "query",
		Description: description,
		Required:    required,
		Schema:      schema,
	}
}

func pathParam(name, description string, schema map[string]any) Parameter {
	return Parameter{
		Name:        name,
		In:          "path",
		Description: description,
		Required:    true,
		Schema:      schema,
	}
}

func okResponse(body any, description string) Response {
	return Response{
		Status:      "200",
		Description: description,
		Body:        body,
	}
}

func createdResponse(body any, description string) Response {
	return Response{
		Status:      "201",
		Description: description,
		Body:        body,
	}
}

func errorResponse(status, description string) Response {
	return Response{
		Status:      status,
		Description: description,
		Body:        contracts.ErrorResponse{},
	}
}

// retryAfterErrorResponse is an error response that carries the Retry-After header
func retryAfterErrorResponse(status, description string) Response {
	response := errorResponse(status, description)
	response.Headers = map[string]any{
		"Retry-After": map[string]any{
			"description": "Seconds to wait before the next attempt",
			"schema":      map[string]any{"type": "string"},
		},
	}

	return response
}

// operations is the table of the HTTP API operations. A new route in web/web.go must be added
// here: TestOpenAPI_RoutesMatchSpec compares this list with the mux router in both directions
func operations() []Operation {
	return []Operation{
		// Authentication: public, no auth middleware
		{
			Method:      "POST",
			Path:        "/api/v1/auth/login",
			OperationID: "login",
			Tag:         tagAuth,
			Audience:    audiencePublic,
			Summary:     "Sign in with a username and password",
			Description: "Verifies the credentials and sets the web session cookie. Available only when web auth is configured; an unconfigured instance answers 404. Repeated failures are rate-limited per client IP and per username.",
			RequestBody: &RequestBody{
				Body:        contracts.LoginRequest{},
				Description: "Web console credentials",
				Required:    true,
			},
			Responses: []Response{
				okResponse(contracts.LoginResponse{}, "Signed in; the session cookie is set in the response"),
				errorResponse("400", "Invalid request body or missing `username`/`password`"),
				errorResponse("401", "Invalid credentials"),
				errorResponse("404", "Web auth is not configured"),
				retryAfterErrorResponse("429", "Too many failed sign-in attempts"),
				errorResponse("500", "Failed to create a session"),
			},
		},
		{
			Method:      "POST",
			Path:        "/api/v1/auth/logout",
			OperationID: "logout",
			Tag:         tagAuth,
			Audience:    audiencePublic,
			Summary:     "Sign out and clear the session cookie",
			Description: "Deletes the session behind the request cookie, if any, and clears the cookie. `logoutURL` is present when an extension provides an external logout address.",
			Responses: []Response{
				okResponse(contracts.LogoutResponse{}, "Signed out"),
			},
		},
		{
			Method:      "GET",
			Path:        "/api/v1/auth/status",
			OperationID: "getAuthStatus",
			Tag:         tagAuth,
			Audience:    audiencePublic,
			Summary:     "Report whether auth is enabled and how the caller is authenticated",
			Description: "Checks the session cookie first, then the Bearer token, then the extension sign-in methods. Always answers 200: `authenticated` is false when no credential is accepted.",
			Responses: []Response{
				okResponse(contracts.AuthStatusResponse{}, "Current auth state of the caller"),
			},
		},

		// Jobs: external systems and the web console (Bearer token or session cookie)
		{
			Method:      "GET",
			Path:        "/api/v1/jobs",
			OperationID: "listJobs",
			Tag:         tagJobs,
			Audience:    audienceExternal,
			Summary:     "List jobs",
			Description: "Returns a page of jobs filtered by the query parameters. Without filters the first page of all jobs is returned.",
			Parameters: []Parameter{
				queryParam("action", "Action (job_type) filter", false, map[string]any{"type": "string"}),
				queryParam("state", "Job state filter", false, map[string]any{"type": "string"}),
				queryParam("id", "Task id filter (the job_id label)", false, map[string]any{"type": "string"}),
				queryParam("trigger", "Trigger filter: api, manual, schedule, redis", false, map[string]any{"type": "string"}),
				pageParam,
				pageSizeParam,
			},
			Responses: []Response{
				okResponse(contracts.JobPage{}, "A page of jobs"),
				errorResponse("400", "Invalid `page` or `page_size`: both must be positive integers"),
				responseUnauthorized,
				responseInternal,
			},
		},
		{
			Method:      "POST",
			Path:        "/api/v1/jobs",
			OperationID: "createJob",
			Tag:         tagJobs,
			Audience:    audienceExternal,
			Summary:     "Admit and enqueue a task",
			Description: "Synchronous admission (the Action exists and is enabled, cron gates, id ownership, dry-run Job) runs before the task is enqueued into Redis. A repeat of an accepted task with the same `id` and `type` answers 201 with `duplicate: true`. An admission error that is not classified lets the task through (fail-open).",
			RequestBody: &RequestBody{
				Body:        contracts.JobTask{},
				Description: "Task to execute",
				Required:    true,
			},
			Responses: []Response{
				createdResponse(contracts.CreateJobResponse{}, "Task accepted and enqueued"),
				errorResponse("400", "`invalid_json`, `invalid_task` or `invalid_id` (task validation), `unknown_action` (the Action does not exist), `disable_manual_run` (manual runs are disabled for the cron Action)"),
				responseUnauthorized,
				errorResponse("403", "`k8s_forbidden`: the operator has no rights to create the Job"),
				errorResponse("409", "`action_disabled`, `cronjob_concurrency_blocked`, `id_reused` (the id is already used by another Action)"),
				errorResponse("422", "`k8s_validation_error`: the Job manifest built from the task is rejected by the API server"),
				responseInternal,
				retryAfterErrorResponse("503", "`admission_unavailable`: the Kubernetes API or admission webhook is temporarily unavailable; or Redis is unavailable (the reason is empty for Redis)"),
			},
		},
		{
			Method:      "GET",
			Path:        "/api/v1/jobs/{id}",
			OperationID: "getJob",
			Tag:         tagJobs,
			Audience:    audienceExternal,
			Summary:     "Get a job by task id",
			Description: "Returns the current state of the Job created for the task id, including the duration in canonical text form (`duration_text`).",
			Parameters: []Parameter{
				pathParam("id", "Task id", map[string]any{"type": "string"}),
			},
			Responses: []Response{
				okResponse(contracts.JobResponse{}, "The job"),
				responseUnauthorized,
				errorResponse("404", "Job not found"),
				responseInternal,
			},
		},
		{
			Method:      "DELETE",
			Path:        "/api/v1/jobs/{id}",
			OperationID: "deleteJob",
			Tag:         tagJobs,
			Audience:    audienceExternal,
			Summary:     "Delete a job",
			Description: "Deletes the Job created for the task id.",
			Parameters: []Parameter{
				pathParam("id", "Task id", map[string]any{"type": "string"}),
			},
			Responses: []Response{
				okResponse("", "Job deleted; the response body is an empty JSON string"),
				responseUnauthorized,
				errorResponse("404", "Job not found"),
				responseInternal,
			},
		},
		{
			Method:      "POST",
			Path:        "/api/v1/jobs/{id}/suspend",
			OperationID: "suspendJob",
			Tag:         tagJobs,
			Audience:    audienceExternal,
			Summary:     "Suspend a running job",
			Description: "Suspends the Job (`.spec.suspend = true`). A job in a terminal state cannot be suspended.",
			Parameters: []Parameter{
				pathParam("id", "Task id", map[string]any{"type": "string"}),
			},
			Responses: []Response{
				okResponse("", "Job suspended; the response body is an empty JSON string"),
				responseUnauthorized,
				errorResponse("404", "Job not found"),
				errorResponse("409", "The job is in a terminal state"),
				responseInternal,
			},
		},
		{
			Method:      "POST",
			Path:        "/api/v1/jobs/{id}/resume",
			OperationID: "resumeJob",
			Tag:         tagJobs,
			Audience:    audienceExternal,
			Summary:     "Resume a suspended job",
			Description: "Resumes the suspended Job (`.spec.suspend = false`). A job in a terminal state cannot be resumed.",
			Parameters: []Parameter{
				pathParam("id", "Task id", map[string]any{"type": "string"}),
			},
			Responses: []Response{
				okResponse("", "Job resumed; the response body is an empty JSON string"),
				responseUnauthorized,
				errorResponse("404", "Job not found"),
				errorResponse("409", "The job is in a terminal state"),
				responseInternal,
			},
		},

		// Execution result: external poll API shared with the web console
		{
			Method:      "GET",
			Path:        "/api/v1/executions/{id}",
			OperationID: "getExecutionResult",
			Tag:         tagExecutions,
			Audience:    audienceExternal,
			Summary:     "Poll the execution result by task id",
			Description: "Returns the result passport of the task: state, duration, webhook delivery state and, for a dead task, the rejection record. An unknown id answers 404.",
			Parameters: []Parameter{
				pathParam("id", "Task id", map[string]any{"type": "string"}),
			},
			Responses: []Response{
				okResponse(contracts.ExecutionResultResponse{}, "Execution result"),
				responseUnauthorized,
				errorResponse("404", "Execution not found"),
				responseInternal,
			},
		},

		// CronJobs: shared subrouter
		{
			Method:      "GET",
			Path:        "/api/v1/cronjobs",
			OperationID: "listCronJobs",
			Tag:         tagCronJobs,
			Audience:    audienceExternal,
			Summary:     "List CronJobs",
			Description: "Returns a page of the CronJobs built from the cron Actions.",
			Parameters: []Parameter{
				queryParam("action", "Action filter (the job_type label)", false, map[string]any{"type": "string"}),
				queryParam("state", "CronJob state filter (Active/Suspended)", false, map[string]any{"type": "string"}),
				pageParam,
				pageSizeParam,
			},
			Responses: []Response{
				okResponse(contracts.CronJobPage{}, "A page of CronJobs"),
				errorResponse("400", "Invalid `page` or `page_size`: both must be positive integers"),
				responseUnauthorized,
				responseInternal,
			},
		},
		{
			Method:      "POST",
			Path:        "/api/v1/cronjobs/{name}/run",
			OperationID: "runCronJob",
			Tag:         tagCronJobs,
			Audience:    audienceExternal,
			Summary:     "Trigger a manual run of a CronJob",
			Description: "Creates a task from the CronJob template and enqueues it. Manual runs must be enabled on the Action, and the CronJob concurrency policy must allow a new run.",
			Parameters: []Parameter{
				pathParam("name", "CronJob name", map[string]any{"type": "string"}),
			},
			Responses: []Response{
				createdResponse(contracts.RunCronJobResponse{}, "The run is queued"),
				errorResponse("400", "`disable_manual_run`: manual runs are disabled for this CronJob"),
				responseUnauthorized,
				errorResponse("404", "CronJob not found"),
				errorResponse("409", "`cronjob_concurrency_blocked`: the CronJob concurrency policy forbids a new run"),
				responseInternal,
			},
		},
		// Actions: the list is shared with external systems; every item carries the summary view by
		// default and the domain spec only on an explicit view=full request, the details stay
		// frontend only
		{
			Method:      "GET",
			Path:        "/api/v1/actions",
			OperationID: "listActions",
			Tag:         tagActions,
			Audience:    audienceExternal,
			Summary:     "List Actions",
			Description: "Returns a page of the Actions visible in the namespace. Every item carries the summary view: the fields needed to choose an action and build a task payload (name, enabled, manual_run, limit, schedule, payload_fields). `view=full` adds the Action domain spec to every item: it contains the container, the environment, the volumes and the delivery configuration, so it is meant for the web console",
			Parameters: []Parameter{
				queryParam("name", "Exact Action name filter", false, map[string]any{"type": "string"}),
				queryParam("enabled", "Filter by the enabled flag", false, map[string]any{"type": "boolean"}),
				queryParam("view", "List view: summary (default) or full; full adds the Action domain spec to every item", false, map[string]any{
					"type":    "string",
					"enum":    []string{contracts.ActionViewSummary, contracts.ActionViewFull},
					"default": contracts.ActionViewSummary,
				}),
				pageParam,
				pageSizeParam,
			},
			Responses: []Response{
				okResponse(contracts.ActionSummaryPage{}, "A page of Actions"),
				errorResponse("400", "Invalid `name`, `enabled`, `view`, `page` or `page_size`"),
				responseUnauthorized,
				responseInternal,
			},
		},
		{
			Method:      "GET",
			Path:        "/api/v1/actions/{name}",
			OperationID: "getAction",
			Tag:         tagActions,
			Audience:    audienceFrontend,
			Summary:     "Get an Action by name",
			Description: "Returns the Action name and its domain spec.",
			Parameters: []Parameter{
				pathParam("name", "Action name", map[string]any{"type": "string"}),
			},
			Responses: []Response{
				okResponse(contracts.ActionResponse{}, "The Action"),
				responseUnauthorized,
				responseForbiddenUI,
				errorResponse("404", "Action not found"),
				responseInternal,
			},
		},

		// ActionExecutions: frontend only (session cookie)
		{
			Method:      "GET",
			Path:        "/api/v1/action-executions",
			OperationID: "listActionExecutions",
			Tag:         tagActionExecutions,
			Audience:    audienceFrontend,
			Summary:     "List ActionExecutions",
			Description: "Returns a page of the ActionExecution records filtered by the query parameters.",
			Parameters: []Parameter{
				queryParam("action", "Action name filter", false, map[string]any{"type": "string"}),
				queryParam("state", "Execution state filter", false, map[string]any{"type": "string"}),
				queryParam("id", "Task id filter", false, map[string]any{"type": "string"}),
				queryParam("delivery", "Filter by delivery state: only `failed` is accepted", false, map[string]any{"type": "string", "enum": []string{contracts.DeliveryFilterFailed}}),
				pageParam,
				pageSizeParam,
			},
			Responses: []Response{
				okResponse(contracts.ActionExecutionPage{}, "A page of ActionExecutions"),
				errorResponse("400", "Invalid `delivery`, `page` or `page_size`"),
				responseUnauthorized,
				responseForbiddenUI,
				responseInternal,
			},
		},
		{
			Method:      "GET",
			Path:        "/api/v1/action-executions/{id}",
			OperationID: "getActionExecution",
			Tag:         tagActionExecutions,
			Audience:    audienceFrontend,
			Summary:     "Get an ActionExecution by id",
			Description: "Returns the ActionExecution record with its outcome and webhook delivery state.",
			Parameters: []Parameter{
				pathParam("id", "ActionExecution name or task id", map[string]any{"type": "string"}),
			},
			Responses: []Response{
				okResponse(contracts.ActionExecutionResponse{}, "The ActionExecution"),
				responseUnauthorized,
				responseForbiddenUI,
				errorResponse("404", "Action execution not found"),
				responseInternal,
			},
		},
		{
			Method:      "POST",
			Path:        "/api/v1/action-executions/{id}/delivery/replay",
			OperationID: "replayDelivery",
			Tag:         tagActionExecutions,
			Audience:    audienceFrontend,
			Summary:     "Request a webhook delivery replay",
			Description: "Requests a new delivery attempt for an ActionExecution whose delivery is in the `Failed` state.",
			Parameters: []Parameter{
				pathParam("id", "ActionExecution name", map[string]any{"type": "string"}),
			},
			Responses: []Response{
				okResponse(contracts.ReplayDeliveryResponse{}, "Delivery replay requested"),
				responseUnauthorized,
				responseForbiddenUI,
				errorResponse("404", "Action execution not found"),
				errorResponse("409", "Delivery is not in the `Failed` state"),
				responseInternal,
			},
		},

		// Queue: frontend only (session cookie)
		{
			Method:      "GET",
			Path:        "/api/v1/queue/length",
			OperationID: "getQueueLength",
			Tag:         tagQueue,
			Audience:    audienceFrontend,
			Summary:     "Get the length of a queue",
			Description: "Returns the number of pending messages in the queue. `DelayJobs` requires `action`; the other queue types ignore it.",
			Parameters: []Parameter{
				queryParam("type", "Queue type", true, map[string]any{
					"type": "string",
					"enum": []string{redisclient.QueueJobs, redisclient.DelayJobs, redisclient.DeadLetterJobs},
				}),
				queryParam("action", "Action name; required for `DelayJobs`", false, map[string]any{"type": "string"}),
			},
			Responses: []Response{
				okResponse(contracts.QueueLengthResponse{}, "Queue length"),
				errorResponse("400", "Missing `type`, unknown queue type, or missing `action` for `DelayJobs`"),
				responseUnauthorized,
				responseForbiddenUI,
				responseInternal,
				retryAfterErrorResponse("503", "Redis is unavailable"),
			},
		},
		{
			Method:      "GET",
			Path:        "/api/v1/queue/{queueType}/messages",
			OperationID: "listQueueMessages",
			Tag:         tagQueue,
			Audience:    audienceFrontend,
			Summary:     "Read a page of queue messages",
			Description: "Returns up to `limit` raw messages of the queue without removing them; each message is the stored JSON task payload. Pagination uses `next_cursor` from the previous page.",
			Parameters: []Parameter{
				queueTypePathParam,
				actionQueryParam,
				queryParam("limit", "Maximum number of messages; values above 1000 are clamped to 1000", false, map[string]any{
					"type": "integer", "minimum": 1, "default": contracts.QueueMessagesLimitDefault,
				}),
				queryParam("cursor", "Opaque pagination cursor from `next_cursor`", false, map[string]any{"type": "string"}),
			},
			Responses: []Response{
				okResponse(contracts.QueueMessagesPage{}, "A page of queue messages"),
				errorResponse("400", "Unknown queue type, `invalid_limit` or `invalid_cursor`"),
				responseUnauthorized,
				responseForbiddenUI,
				responseInternal,
				retryAfterErrorResponse("503", "Redis is unavailable"),
			},
		},
		{
			Method:      "DELETE",
			Path:        "/api/v1/queue/{queueType}/messages",
			OperationID: "deleteQueueMessages",
			Tag:         tagQueue,
			Audience:    audienceFrontend,
			Summary:     "Delete queue messages by ids",
			Description: "Deletes the listed messages from the queue and reports how many were deleted.",
			Parameters: []Parameter{
				queueTypePathParam,
				actionQueryParam,
			},
			RequestBody: &RequestBody{
				Body:        contracts.QueueDeleteRequest{},
				Description: "Ids of the messages to delete",
				Required:    true,
			},
			Responses: []Response{
				okResponse(contracts.QueueDeleteResponse{}, "The messages are deleted"),
				errorResponse("400", "Unknown queue type or no `ids` provided"),
				responseUnauthorized,
				responseForbiddenUI,
				responseInternal,
				retryAfterErrorResponse("503", "Redis is unavailable"),
			},
		},
		{
			Method:      "PUT",
			Path:        "/api/v1/queue/{queueType}/messages/{id}",
			OperationID: "updateQueueMessage",
			Tag:         tagQueue,
			Audience:    audienceFrontend,
			Summary:     "Replace the payload of a Dead Letter Queue message",
			Description: "Replaces the stored payload of a DLQ message after validation. Editing is allowed only for the Dead Letter Queue; a validation refusal comes with the `DeadLetterReason` code in `reason`.",
			Parameters: []Parameter{
				queueTypePathParam,
				pathParam("id", "Message id", map[string]any{"type": "string"}),
				actionQueryParam,
			},
			RequestBody: &RequestBody{
				Body:        json.RawMessage{},
				Description: "New message payload: a JSON object with the task fields (`id`, `user_id`, `type`, `payload`, `meta`)",
				Required:    true,
			},
			Responses: []Response{
				okResponse(contracts.QueueMessageUpdateResponse{}, "The message payload is replaced"),
				errorResponse("400", "Unknown queue type, editing a non-DLQ queue, invalid JSON, or a validation rejection"),
				responseUnauthorized,
				responseForbiddenUI,
				responseInternal,
				retryAfterErrorResponse("503", "Redis is unavailable"),
			},
		},
		{
			Method:      "POST",
			Path:        "/api/v1/queue/{queueType}/requeue",
			OperationID: "requeueQueueMessages",
			Tag:         tagQueue,
			Audience:    audienceFrontend,
			Summary:     "Requeue Dead Letter Queue messages",
			Description: "Moves the listed `ids` from the Dead Letter Queue back to the main queue, or the whole queue when `all` is true. `skipped` is always present and lists the messages that could not be requeued with their machine reasons.",
			Parameters: []Parameter{
				queueTypePathParam,
				actionQueryParam,
			},
			RequestBody: &RequestBody{
				Body:        contracts.QueueRequeueRequest{},
				Description: "Message ids to requeue, or all=true for the whole queue",
				Required:    true,
			},
			Responses: []Response{
				okResponse(contracts.QueueRequeueResponse{}, "Requeued and skipped messages; `remaining` is present only when `all` is true"),
				errorResponse("400", "Unknown queue type, or neither `ids` nor `all` is given (`ids_required`)"),
				responseUnauthorized,
				responseForbiddenUI,
				responseInternal,
				retryAfterErrorResponse("503", "Redis is unavailable"),
			},
		},
	}
}
