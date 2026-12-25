package web

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gorilla/mux"
	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/kretto-io/kretto/internal/contracts"
)

// docgent:audience external
func (s *WebServer) getAllCronJobsHandler(w http.ResponseWriter, r *http.Request) {
	filter := contracts.CronJobListFilter{
		Action: r.URL.Query().Get("action"),
		State:  r.URL.Query().Get("state"),
	}

	page, pageSize, ok := s.parsePageParams(w, r)
	if !ok {
		return
	}

	filter.Page = page
	filter.PageSize = pageSize

	pageResult, err := s.actionProvider.GetAllCronJobs(r.Context(), filter)
	if err != nil {
		s.logger.ErrorwCtx(r.Context(), "", "Failed to get cronjobs", "error", err)
		s.respondWithError(w, r, http.StatusInternalServerError, err.Error())

		return
	}

	s.respondWithJson(w, http.StatusOK, pageResult)
}

// docgent:audience external
func (s *WebServer) runCronJobHandler(w http.ResponseWriter, r *http.Request) {
	name := mux.Vars(r)["name"]
	if name == "" {
		s.respondWithError(w, r, http.StatusBadRequest, "Param cronjob name not found")

		return
	}

	span := s.httpTracing.GetSpanFromContext(r.Context())
	s.httpTracing.SetSpanAttributes(span, semconv.K8SCronJobName(name))

	task, err := s.actionProvider.RunCronJob(r.Context(), name)
	if err != nil {
		switch {
		case k8s_errors.IsNotFound(err):
			s.logger.WarnwCtx(r.Context(), "", "CronJob not found", "name", name)
			s.respondWithError(w, r, http.StatusNotFound, "CronJob not found")

		case errors.Is(err, contracts.ErrDisableManualRunCronJob):
			s.logger.WarnwCtx(r.Context(), "", "Manual run disabled for CronJob", "name", name)
			s.respondWithErrorReason(w, r, http.StatusBadRequest, "disable_manual_run", err.Error())

		case errors.Is(err, contracts.ErrCronJobConcurrencyBlocked):
			s.logger.WarnwCtx(r.Context(), "", "Cronjob run blocked by concurrency policy", "name", name)
			s.respondWithErrorReason(w, r, http.StatusConflict, "cronjob_concurrency_blocked", err.Error())

		default:
			s.logger.ErrorwCtx(r.Context(), "", "Failed to run cronjob", "name", name, "error", err)
			s.respondWithError(w, r, http.StatusInternalServerError, err.Error())
		}

		return
	}

	s.respondWithJson(w, http.StatusCreated, contracts.RunCronJobResponse{
		ID:          task.ID,
		CronJob:     name,
		Type:        task.Type,
		RequestedAt: time.Now().UTC(),
		Status:      "queued",
		Message:     "CronJob successfully triggered",
	})
}

// docgent:audience external
func (s *WebServer) getAllActionsHandler(w http.ResponseWriter, r *http.Request) {
	filter := contracts.ActionListFilter{
		Name: r.URL.Query().Get("name"),
	}

	if raw := r.URL.Query().Get("enabled"); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			s.respondWithError(w, r, http.StatusBadRequest, "Invalid enabled parameter")
			return
		}

		filter.Enabled = &v
	}

	// The summary view is the default
	view := r.URL.Query().Get("view")
	if view == "" {
		view = contracts.ActionViewSummary
	}

	if view != contracts.ActionViewSummary && view != contracts.ActionViewFull {
		s.respondWithError(w, r, http.StatusBadRequest, "Invalid view parameter: valid values are summary and full")
		return
	}

	page, pageSize, ok := s.parsePageParams(w, r)
	if !ok {
		return
	}

	filter.Page = page
	filter.PageSize = pageSize

	pageResult, err := s.actionProvider.GetAllActions(r.Context(), filter)
	if err != nil {
		s.logger.ErrorwCtx(r.Context(), "", "Failed to get Actions", "error", err)
		s.respondWithError(w, r, http.StatusInternalServerError, err.Error())

		return
	}

	s.respondWithJson(w, http.StatusOK, contracts.ActionSummaryPageFrom(pageResult, view == contracts.ActionViewFull))
}

// docgent:audience frontend
func (s *WebServer) getActionHandler(w http.ResponseWriter, r *http.Request) {
	name := mux.Vars(r)["name"]

	action, err := s.actionProvider.GetAction(r.Context(), name)
	if err != nil {
		if k8s_errors.IsNotFound(err) {
			s.logger.WarnwCtx(r.Context(), "", "Action not found", "name", name)
			s.respondWithError(w, r, http.StatusNotFound, "Action not found")

			return
		}

		s.logger.ErrorwCtx(r.Context(), "", "Failed to get Actions", "error", err)
		s.respondWithError(w, r, http.StatusInternalServerError, err.Error())

		return
	}

	s.respondWithJson(w, http.StatusOK, action)
}

// docgent:audience frontend
func (s *WebServer) getAllActionExecutionHandler(w http.ResponseWriter, r *http.Request) {
	filter := contracts.ActionExecutionListFilter{
		Action: r.URL.Query().Get("action"),
		State:  r.URL.Query().Get("state"),
		ID:     r.URL.Query().Get("id"),
	}

	if delivery := r.URL.Query().Get("delivery"); delivery != "" {
		if delivery != contracts.DeliveryFilterFailed {
			s.respondWithError(w, r, http.StatusBadRequest, "Invalid delivery parameter")

			return
		}

		filter.Delivery = delivery
	}

	page, pageSize, ok := s.parsePageParams(w, r)
	if !ok {
		return
	}

	filter.Page = page
	filter.PageSize = pageSize

	pageResult, err := s.actionProvider.GetAllActionExecutions(r.Context(), filter)
	if err != nil {
		s.logger.ErrorwCtx(r.Context(), "", "Failed to get action executions", "error", err)
		s.respondWithError(w, r, http.StatusInternalServerError, err.Error())

		return
	}

	s.respondWithJson(w, http.StatusOK, pageResult)
}

// docgent:audience frontend
func (s *WebServer) getActionExecutionHandler(w http.ResponseWriter, r *http.Request) {
	id := mux.Vars(r)["id"]

	execution, err := s.actionProvider.GetActionExecution(r.Context(), id)
	if err != nil {
		if k8s_errors.IsNotFound(err) {
			s.logger.WarnwCtx(r.Context(), "", "Action execution not found", "task_id", id)
			s.respondWithError(w, r, http.StatusNotFound, "Action execution not found")

			return
		}

		s.logger.ErrorwCtx(r.Context(), "", "Failed to get action execution", "task_id", id, "error", err)
		s.respondWithError(w, r, http.StatusInternalServerError, err.Error())

		return
	}

	s.respondWithJson(w, http.StatusOK, execution)
}

// getExecutionResultHandler is the external (poll) access to an execution result by job id
func (s *WebServer) getExecutionResultHandler(w http.ResponseWriter, r *http.Request) {
	id := mux.Vars(r)["id"]
	if id == "" {
		s.respondWithError(w, r, http.StatusBadRequest, "Param task id not found")

		return
	}

	result, err := s.actionProvider.GetExecutionResult(r.Context(), id)
	if err != nil {
		if k8s_errors.IsNotFound(err) {
			s.logger.WarnwCtx(r.Context(), "", "Execution result not found", "task_id", id)
			s.respondWithError(w, r, http.StatusNotFound, "Execution not found")

			return
		}

		s.logger.ErrorwCtx(r.Context(), "", "Failed to get execution result", "task_id", id, "error", err)
		s.respondWithError(w, r, http.StatusInternalServerError, err.Error())

		return
	}

	s.respondWithJson(w, http.StatusOK, result)
}

func (s *WebServer) replayDeliveryHandler(w http.ResponseWriter, r *http.Request) {
	id := mux.Vars(r)["id"]
	if id == "" {
		s.respondWithError(w, r, http.StatusBadRequest, "Param action execution id not found")

		return
	}

	span := s.httpTracing.GetSpanFromContext(r.Context())
	s.httpTracing.SetSpanAttributes(span, attribute.String("actionexecution.name", id))

	if err := s.actionProvider.ReplayDelivery(r.Context(), id); err != nil {
		switch {
		case k8s_errors.IsNotFound(err):
			s.logger.WarnwCtx(r.Context(), "", "Action execution not found for delivery replay", "name", id)
			s.respondWithError(w, r, http.StatusNotFound, "Action execution not found")

		case errors.Is(err, contracts.ErrDeliveryNotFailed):
			s.logger.WarnwCtx(r.Context(), "", "Delivery replay is not allowed", "name", id, "error", err)
			s.respondWithError(w, r, http.StatusConflict, err.Error())

		default:
			s.logger.ErrorwCtx(r.Context(), "", "Failed to replay delivery", "name", id, "error", err)
			s.respondWithError(w, r, http.StatusInternalServerError, err.Error())
		}

		return
	}

	s.respondWithJson(w, http.StatusOK, contracts.ReplayDeliveryResponse{
		ActionExecution: id,
		Status:          "replay_requested",
		Message:         "Delivery replay requested",
		RequestedAt:     time.Now().UTC(),
	})
}
