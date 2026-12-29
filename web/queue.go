package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/mux"
	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"

	"github.com/kretto-io/kretto/internal/contracts"
	redisclient "github.com/kretto-io/kretto/redis"
)

// docgent:audience frontend
func (s *WebServer) queueLenHandler(w http.ResponseWriter, r *http.Request) {
	queueType := r.URL.Query().Get("type")
	action := r.URL.Query().Get("action")

	if queueType == "" {
		s.respondWithError(w, r, http.StatusBadRequest, "Missing required parametr: type")
		return
	}

	if !redisclient.ValidateQueueType(queueType) {
		s.respondWithError(w, r, http.StatusBadRequest, "Invalid queue type")
		return
	}

	if queueType == redisclient.DelayJobs && action == "" {
		s.respondWithError(w, r, http.StatusBadRequest, "Parameter action is required for DelayJobs queue")
		return
	}

	span := s.httpTracing.GetSpanFromContext(r.Context())
	s.httpTracing.SetSpanAttributes(span,
		semconv.MessagingDestinationName(queueType),
		attribute.String("queue.action", action),
	)

	queueLen, err := s.actionProvider.GetQueueLength(r.Context(), queueType, action)
	if err != nil {
		s.logger.ErrorwCtx(r.Context(), "", "Failed to get queue length", "queue_type", queueType, "action", action, "error", err)

		if s.respondWithRedis(w, r, err) {
			return
		}

		s.respondWithError(w, r, http.StatusInternalServerError, fmt.Sprintf("Failed to get queue length: %v", err))

		return
	}

	response := contracts.QueueLengthResponse{
		QueueType: queueType,
		JobType:   action,
		Length:    queueLen,
		Timestamp: time.Now().Format(time.RFC3339),
	}

	s.respondWithJson(w, http.StatusOK, response)
}

// docgent:audience frontend
func (s *WebServer) messagesHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	queueType := vars["queueType"]
	action := r.URL.Query().Get("action")

	if !redisclient.ValidateQueueType(queueType) {
		s.logger.WarnwCtx(r.Context(), "", "Invalid queue type in messages request", "queue_type", queueType)
		s.respondWithError(w, r, http.StatusBadRequest, "Invalid queue type")

		return
	}

	limit, err := queueMessagesLimit(r.URL.Query().Get("limit"))
	if err != nil {
		s.logger.WarnwCtx(r.Context(), "", "Invalid limit in messages request", "queue_type", queueType, "limit", limit, "error", err)
		s.respondWithErrorReason(w, r, http.StatusBadRequest, "invalid_limit", err.Error())

		return
	}

	cursor := r.URL.Query().Get("cursor")

	page, err := s.actionProvider.GetQueueMessages(r.Context(), queueType, action, limit, cursor)
	if err != nil {
		if errors.Is(err, contracts.ErrInvalidQueueMessagesCursor) {
			s.logger.WarnwCtx(r.Context(), "", "Invalid cursor in messages request", "queue_type", queueType, "cursor", cursor)
			s.respondWithErrorReason(w, r, http.StatusBadRequest, "invalid_cursor", err.Error())

			return
		}
		s.logger.ErrorwCtx(r.Context(), "", "Failed to get queue messages", "queue_type", queueType, "action", action, "error", err)

		if s.respondWithRedis(w, r, err) {
			return
		}

		s.respondWithError(w, r, http.StatusInternalServerError, err.Error())

		return
	}

	s.respondWithJson(w, http.StatusOK, page)
}

// docgent:audience frontend
func (s *WebServer) messagesDeleteHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	queueType := vars["queueType"]
	action := r.URL.Query().Get("action")

	if !redisclient.ValidateQueueType(queueType) {
		s.logger.WarnwCtx(r.Context(), "", "Invalid queue type in delete request", "queue_type", queueType)
		s.respondWithError(w, r, http.StatusBadRequest, "Invalid queue type")
		return
	}

	var req contracts.QueueDeleteRequest

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.logger.WarnwCtx(r.Context(), "", "Invalid JSON in delete messages request", "error", err)
		s.respondWithError(w, r, http.StatusBadRequest, "Invalid request body")
		return
	}

	if len(req.IDs) == 0 {
		s.logger.WarnwCtx(r.Context(), "", "No IDs provided for delete messages", "queue_type", queueType, "action", action)
		s.respondWithError(w, r, http.StatusBadRequest, "No IDs provided")
		return
	}

	deleted, err := s.actionProvider.DeleteQueueMessages(r.Context(), queueType, action, req.IDs)
	if err != nil {
		s.logger.ErrorwCtx(r.Context(), "", "Failed to delete queue messages", "queue_type", queueType, "action", action, "ids_count", len(req.IDs), "error", err)

		if s.respondWithRedis(w, r, err) {
			return
		}

		s.respondWithError(w, r, http.StatusInternalServerError, err.Error())

		return
	}

	s.respondWithJson(w, http.StatusOK, contracts.QueueDeleteResponse{Deleted: deleted})
}

// docgent:audience frontend
func (s *WebServer) messagesRequeueHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	queueType := vars["queueType"]
	action := r.URL.Query().Get("action")

	if !redisclient.ValidateQueueType(queueType) {
		s.logger.WarnwCtx(r.Context(), "", "Invalid queue type in requeue request", "queue_type", queueType)
		s.respondWithError(w, r, http.StatusBadRequest, "Invalid queue type")

		return
	}

	var req contracts.QueueRequeueRequest

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.logger.WarnwCtx(r.Context(), "", "Invalid JSON in requeue messages request", "error", err)
		s.respondWithError(w, r, http.StatusBadRequest, "Invalid request body")

		return
	}

	if len(req.IDs) == 0 && !req.All {
		s.logger.WarnwCtx(r.Context(), "", "Requeue without ids and without all flag", "queue_type", queueType)
		s.respondWithErrorReason(w, r, http.StatusBadRequest, "ids_required", "Provide message ids, or {\"all\":true} to requeue the whole queue")

		return
	}

	if req.All {
		s.requeueWholeQueue(w, r, queueType, action)

		return
	}

	requeued, skipped, err := s.actionProvider.RequeueQueueMessages(r.Context(), queueType, redisclient.QueueJobs, action, req.IDs)
	if err != nil {
		s.logger.ErrorwCtx(r.Context(), "", "Failed to requeue messages", "queue_type", queueType, "action", action, "ids_count", len(req.IDs), "error", err)

		if s.respondWithRedis(w, r, err) {
			return
		}

		s.respondWithError(w, r, http.StatusInternalServerError, err.Error())

		return
	}

	s.respondWithJson(w, http.StatusOK, contracts.QueueRequeueResponse{
		Requeued: requeued,
		Skipped:  contracts.NormalizeSkips(skipped),
	})
}

// docgent:audience frontend
func (s *WebServer) updateMessageHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	queueType := vars["queueType"]
	messageID := vars["id"]
	action := r.URL.Query().Get("action")

	if !redisclient.ValidateQueueType(queueType) {
		s.logger.WarnwCtx(r.Context(), "", "Invalid queue type in update request", "queue_type", queueType)
		s.respondWithError(w, r, http.StatusBadRequest, "Invalid queue type")
		return
	}

	// Editing is allowed for the Dead Letter Queue only
	if queueType != redisclient.DeadLetterJobs {
		s.logger.WarnwCtx(r.Context(), "", "Edit not allowed for this queue type", "queue_type", queueType)
		s.respondWithError(w, r, http.StatusBadRequest, "Editing is only allowed for Dead Letter Queue")

		return
	}

	var newData json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&newData); err != nil {
		s.logger.WarnwCtx(r.Context(), "", "Invalid JSON in update message request", "error", err)
		s.respondWithError(w, r, http.StatusBadRequest, "Invalid request body")

		return
	}

	if !json.Valid(newData) {
		s.respondWithError(w, r, http.StatusBadRequest, "Invalid JSON in request body")

		return
	}

	if err := s.actionProvider.UpdateQueueMessage(r.Context(), queueType, action, messageID, newData); err != nil {
		// A validation refusal is a data error, not a server error
		if contracts.IsValidationError(err) {
			s.logger.WarnwCtx(r.Context(), "", "Invalid DLQ message update", "queue_type", queueType, "message_id", messageID, "error", err)
			s.respondWithErrorReason(w, r, http.StatusBadRequest, string(contracts.DeadLetterReasonFromError(err, contracts.DeadLetterReasonValidationFailed)), err.Error())

			return
		}

		s.logger.ErrorwCtx(r.Context(), "", "Failed to update queue message", "queue_type", queueType, "message_id", messageID, "error", err)

		if s.respondWithRedis(w, r, err) {
			return
		}

		s.respondWithError(w, r, http.StatusInternalServerError, err.Error())

		return
	}

	s.respondWithJson(w, http.StatusOK, contracts.QueueMessageUpdateResponse{Status: "updated"})
}

// requeueWholeQueue — an explicit full pass over the queue
func (s *WebServer) requeueWholeQueue(w http.ResponseWriter, r *http.Request, queueType, action string) {
	requeued, skipped, remaining, err := s.actionProvider.RequeueAllQueueMessages(r.Context(), queueType, redisclient.QueueJobs, action)
	if err != nil {
		s.logger.ErrorwCtx(r.Context(), "", "Failed to requeue the whole queue", "queue_type", queueType, "action", action, "error", err)

		if s.respondWithRedis(w, r, err) {
			return
		}

		s.respondWithError(w, r, http.StatusInternalServerError, err.Error())

		return
	}

	s.respondWithJson(w, http.StatusOK, contracts.QueueRequeueResponse{
		Requeued:  requeued,
		Skipped:   contracts.NormalizeSkips(skipped),
		Remaining: &remaining,
	})
}

// queueMessagesLimit parses the `?limit=` of the messages route
func queueMessagesLimit(raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return contracts.QueueMessagesLimitDefault, nil
	}

	limit, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("limit must be an integer")
	}

	return contracts.NormalizeQueueMessagesLimit(limit)
}
