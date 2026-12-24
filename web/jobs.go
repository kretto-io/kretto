package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/gorilla/mux"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/kretto-io/kretto/internal/contracts"
	redisclient "github.com/kretto-io/kretto/redis"
)

// docgent:audience external
func (s *WebServer) getAllJobsHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case "GET":
		filter := contracts.JobListFilter{
			Action:  r.URL.Query().Get("action"),
			State:   r.URL.Query().Get("state"),
			ID:      r.URL.Query().Get("id"),
			Trigger: r.URL.Query().Get("trigger"),
		}

		page, pageSize, ok := s.parsePageParams(w, r)
		if !ok {
			return
		}

		filter.Page = page
		filter.PageSize = pageSize

		pageResult, err := s.actionProvider.GetAllJobs(r.Context(), filter)
		if err != nil {
			s.logger.ErrorwCtx(r.Context(), "", "Failed to get all jobs", "error", err)
			s.respondWithError(w, r, http.StatusInternalServerError, err.Error())
			return
		}

		s.respondWithJson(w, http.StatusOK, pageResult)

	default:
		s.respondWithError(w, r, http.StatusMethodNotAllowed, "")
	}
}

// docgent:audience external
func (s *WebServer) jobHandler(w http.ResponseWriter, r *http.Request) {
	id := mux.Vars(r)["id"]

	if id == "" {
		s.respondWithError(w, r, http.StatusBadRequest, "Param job id not found")
		return
	}

	span := s.httpTracing.GetSpanFromContext(r.Context())
	s.httpTracing.SetSpanAttributes(span, semconv.MessagingMessageID(id))

	switch r.Method {
	case "GET":
		responce, err := s.actionProvider.GetJob(r.Context(), id)
		if err != nil {
			if k8s_errors.IsNotFound(err) {
				s.logger.WarnwCtx(r.Context(), "", "Job not found", "task_id", id)
				s.respondWithError(w, r, http.StatusNotFound, "Job not found")
				return
			}

			s.logger.ErrorwCtx(r.Context(), "", "Failed to get job", "task_id", id, "error", err)
			s.respondWithError(w, r, http.StatusInternalServerError, err.Error())
			return
		}
		s.respondWithJson(w, http.StatusOK, responce)

	case "DELETE":
		err := s.actionProvider.DeleteJob(r.Context(), id)
		if err != nil {
			if k8s_errors.IsNotFound(err) {
				s.logger.WarnwCtx(r.Context(), "", "Job not found for deletion", "task_id", id)
				s.respondWithError(w, r, http.StatusNotFound, "Job not found")
				return
			}

			s.logger.ErrorwCtx(r.Context(), "", "Failed to delete job", "task_id", id, "error", err)
			s.respondWithError(w, r, http.StatusInternalServerError, err.Error())
			return
		}
		s.respondWithJson(w, http.StatusOK, "")
	}
}

// docgent:audience external
func (s *WebServer) suspendJobHandler(w http.ResponseWriter, r *http.Request) {
	id := mux.Vars(r)["id"]
	if id == "" {
		s.respondWithError(w, r, http.StatusBadRequest, "Param job id not found")
		return
	}

	span := s.httpTracing.GetSpanFromContext(r.Context())
	s.httpTracing.SetSpanAttributes(span, semconv.MessagingMessageID(id))

	if err := s.actionProvider.SuspendJob(r.Context(), id); err != nil {
		if k8s_errors.IsNotFound(err) {
			s.logger.WarnwCtx(r.Context(), "", "Job not found for suspend", "task_id", id)
			s.respondWithError(w, r, http.StatusNotFound, "Job not found")

			return
		}

		if errors.Is(err, contracts.ErrJobTerminal) {
			s.logger.WarnwCtx(r.Context(), "", "Cannot suspend job in terminal state", "task_id", id)
			s.respondWithError(w, r, http.StatusConflict, fmt.Sprintf("job %q is in terminal state", id))

			return
		}

		s.logger.ErrorwCtx(r.Context(), "", "Failed to suspend job", "task_id", id, "error", err)
		s.respondWithError(w, r, http.StatusInternalServerError, err.Error())

		return
	}

	s.respondWithJson(w, http.StatusOK, "")
}

// docgent:audience external
func (s *WebServer) resumeJobHandler(w http.ResponseWriter, r *http.Request) {
	id := mux.Vars(r)["id"]
	if id == "" {
		s.respondWithError(w, r, http.StatusBadRequest, "Param job id not found")
		return
	}

	span := s.httpTracing.GetSpanFromContext(r.Context())
	s.httpTracing.SetSpanAttributes(span, semconv.MessagingMessageID(id))

	if err := s.actionProvider.ResumeJob(r.Context(), id); err != nil {
		if k8s_errors.IsNotFound(err) {
			s.logger.WarnwCtx(r.Context(), "", "Job not found for resume", "task_id", id)
			s.respondWithError(w, r, http.StatusNotFound, "Job not found")

			return
		}

		if errors.Is(err, contracts.ErrJobTerminal) {
			s.logger.WarnwCtx(r.Context(), "", "Cannot resume job in terminal state", "task_id", id)
			s.respondWithError(w, r, http.StatusConflict, fmt.Sprintf("job %q is in terminal state", id))

			return
		}

		s.logger.ErrorwCtx(r.Context(), "", "Failed to resume job", "task_id", id, "error", err)
		s.respondWithError(w, r, http.StatusInternalServerError, err.Error())

		return
	}

	s.respondWithJson(w, http.StatusOK, "")
}

// docgent:audience external
func (s *WebServer) createJobHandler(w http.ResponseWriter, r *http.Request) {
	var jobTask contracts.JobTask

	// Decode the JSON request body
	if err := json.NewDecoder(r.Body).Decode(&jobTask); err != nil {
		s.logger.WarnwCtx(r.Context(), "", "Invalid JSON in create job request", "error", err)
		s.respondWithErrorReason(w, r, http.StatusBadRequest, "invalid_json", fmt.Sprintf("Invalid JSON: %v", err))

		return
	}

	jobTask.Source = contracts.TriggerAPI

	// Validate the task
	if err := jobTask.Validate(); err != nil {
		s.logger.WarnwCtx(r.Context(), "", "Job validation failed", "error", err)

		reason := "invalid_task"
		if contracts.IsInvalidIDError(err) {
			reason = "invalid_id"
		}

		s.respondWithErrorReason(w, r, http.StatusBadRequest, reason, err.Error())

		return
	}

	jobData, err := json.Marshal(jobTask)
	if err != nil {
		s.logger.ErrorwCtx(r.Context(), "", "Failed to marshal job", "error", err)
		s.respondWithError(w, r, http.StatusInternalServerError, fmt.Sprintf("Failed to marshal job: %v", err))

		return
	}

	ctx := r.Context()

	// 1. Synchronous admission: everything decided without creating k8s objects
	if err := s.actionProvider.AdmitJob(ctx, jobTask, jobData); err != nil {
		if s.respondWithAdmissionError(w, r, jobTask, err) {
			return
		}
	}

	// 2. Id occupancy: the same id under another action breaks the uniqueness contract, the
	//    same action is a repeat of an already accepted task
	duplicate, ok := s.checkJobIDOwnership(w, r, jobTask)
	if !ok {
		return
	}

	if err := s.actionProvider.EnqueueJob(ctx, redisclient.QueueJobs, jobTask.Type, jobData); err != nil {
		s.logger.ErrorwCtx(r.Context(), "", "Failed to enqueue job", "job_id", jobTask.ID, "job_type", jobTask.Type, "error", err)

		// Redis unavailability → 503 + Retry-After (a retry is safe: the Job name is deterministic,
		// name = task id, so the worker skips an existing Job), access denied → 500; an
		// application error falls through to the generic 500 below.
		if s.respondWithRedis(w, r, err) {
			return
		}

		s.respondWithError(w, r, http.StatusInternalServerError, fmt.Sprintf("Failed to enqueue job: %v", err))

		return
	}

	response := contracts.CreateJobResponse{
		ID:        jobTask.ID,
		Type:      jobTask.Type,
		Status:    "queued",
		Message:   "Job successfully added to queue",
		Duplicate: duplicate,
	}

	s.respondWithJson(w, http.StatusCreated, response)
}

// respondWithAdmissionError maps a synchronous admission error to an HTTP response
func (s *WebServer) respondWithAdmissionError(w http.ResponseWriter, r *http.Request, task contracts.JobTask, err error) bool {
	s.logger.WarnwCtx(r.Context(), "", "Job admission rejected", "job_id", task.ID, "job_type", task.Type, "error", err)

	switch {
	case errors.Is(err, contracts.ErrUndefinedTypeTask):
		s.respondWithErrorReason(w, r, http.StatusBadRequest, "unknown_action", err.Error())

	case errors.Is(err, contracts.ErrActionDisabled):
		s.respondWithErrorReason(w, r, http.StatusConflict, "action_disabled", err.Error())

	case errors.Is(err, contracts.ErrDisableManualRunCronJob):
		s.respondWithErrorReason(w, r, http.StatusBadRequest, "disable_manual_run", err.Error())

	case errors.Is(err, contracts.ErrCronJobConcurrencyBlocked):
		s.respondWithErrorReason(w, r, http.StatusConflict, "cronjob_concurrency_blocked", err.Error())

	case errors.Is(err, contracts.ErrJobManifestInvalid):
		s.respondWithErrorReason(w, r, http.StatusUnprocessableEntity, "k8s_validation_error", err.Error())

	case errors.Is(err, contracts.ErrJobForbidden):
		s.respondWithErrorReason(w, r, http.StatusForbidden, "k8s_forbidden", err.Error())

	case errors.Is(err, contracts.ErrAdmissionUnavailable):
		w.Header().Set("Retry-After", strconv.Itoa(admissionUnavailableRetryAfter))
		s.respondWithErrorReason(w, r, http.StatusServiceUnavailable, "admission_unavailable", err.Error())

	case errors.Is(err, contracts.ErrIDReused):
		s.respondWithErrorReason(w, r, http.StatusConflict, "id_reused", err.Error())

	default:
		s.logger.WarnwCtx(r.Context(), "", "Job admission failed, task is enqueued anyway (fail-open)", "job_id", task.ID, "job_type", task.Type, "error", err)

		return false
	}

	return true
}

// checkJobIDOwnership checks that the id is not taken by another action and reports whether
// the task is a repeat of an accepted one (a duplicate)
func (s *WebServer) checkJobIDOwnership(w http.ResponseWriter, r *http.Request, task contracts.JobTask) (duplicate bool, ok bool) {
	ctx := r.Context()

	existing, err := s.actionProvider.GetJob(ctx, task.ID)
	switch {
	case err == nil && existing.Name != "":
		if existing.Action != "" && existing.Action != task.Type {
			s.respondWithErrorReason(w, r, http.StatusConflict, "id_reused", fmt.Sprintf("%v: job %s, existing_action=%s, incoming_action=%s", contracts.ErrIDReused, task.ID, existing.Action, task.Type))

			return false, false
		}

		return true, true

	case err == nil:
		// The provider returned an empty answer: treat the Job as absent

	case !k8s_errors.IsNotFound(err):
		s.logger.WarnwCtx(ctx, "", "Failed to pre-check existing job", "job_id", task.ID, "error", err)

		return false, true
	}

	execution, execErr := s.actionProvider.GetActionExecution(ctx, task.ID)
	switch {
	case execErr == nil:
		if execution.Action != "" && execution.Action != task.Type {
			s.respondWithErrorReason(w, r, http.StatusConflict, "id_reused", fmt.Sprintf("%v: action execution %s, existing_action=%s, incoming_action=%s", contracts.ErrIDReused, task.ID, execution.Action, task.Type))

			return false, false
		}

		return execution.Action != "" && execution.Action == task.Type, true

	case k8s_errors.IsNotFound(execErr):
		return false, true

	default:
		s.logger.WarnwCtx(ctx, "", "Failed to pre-check existing job", "job_id", task.ID, "error", execErr)

		return false, true
	}
}
