package actions

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/serverpulse/backend/internal/auth"
	"github.com/serverpulse/backend/internal/servers"
)

const maxRequestBodyBytes = 1 << 20 // 1 MiB

// Handler exposes HTTP endpoints for operational actions, approvals, and agent task reporting.
type Handler struct {
	svc *Service
}

// NewHandler creates a new actions HTTP Handler.
func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

type createActionRequest struct {
	Action string         `json:"action"`
	Params map[string]any `json:"params,omitempty"`
}

type reportTaskResultRequest struct {
	Status string          `json:"status"`
	Result json.RawMessage `json:"result,omitempty"`
}

// CreateAction handles POST /api/v1/servers/{id}/actions.
func (h *Handler) CreateAction(w http.ResponseWriter, r *http.Request) {
	if h.svc == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "actions service not configured"})
		return
	}

	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	actorID, err := uuid.Parse(strings.TrimSpace(claims.Subject))
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid user subject"})
		return
	}

	serverID, err := parsePathUUID(r, "id")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid server id"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var req createActionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body too large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	created, err := h.svc.CreateManualAction(r.Context(), CreateActionInput{
		ServerID:    serverID,
		Action:      strings.TrimSpace(req.Action),
		Params:      req.Params,
		RequestedBy: &actorID,
	})
	if err != nil {
		switch {
		case errors.Is(err, servers.ErrServerNotFound):
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "server not found"})
		case errors.Is(err, ErrUnknownAction),
			errors.Is(err, ErrInvalidTarget),
			errors.Is(err, ErrTargetNotAllowed),
			errors.Is(err, ErrInvalidParams):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		default:
			slog.ErrorContext(r.Context(), "failed to create action task", "server_id", serverID, "action", req.Action, "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create action task"})
		}
		return
	}

	writeJSON(w, http.StatusCreated, created)
}

// ListTasks handles GET /api/v1/tasks.
func (h *Handler) ListTasks(w http.ResponseWriter, r *http.Request) {
	if h.svc == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "actions service not configured"})
		return
	}

	q := r.URL.Query()
	filter := ListTasksFilter{
		Status: strings.TrimSpace(q.Get("status")),
		Source: strings.TrimSpace(q.Get("source")),
	}
	if rawServerID := strings.TrimSpace(q.Get("server_id")); rawServerID != "" {
		sid, err := uuid.Parse(rawServerID)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid server_id"})
			return
		}
		filter.ServerID = &sid
	}
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		n, err := strconv.Atoi(rawLimit)
		if err != nil || n < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid limit"})
			return
		}
		filter.Limit = n
	}
	if rawOffset := strings.TrimSpace(q.Get("offset")); rawOffset != "" {
		n, err := strconv.Atoi(rawOffset)
		if err != nil || n < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid offset"})
			return
		}
		filter.Offset = n
	}

	tasks, err := h.svc.ListTasks(r.Context(), filter)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to list tasks", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list tasks"})
		return
	}
	if tasks == nil {
		tasks = []Task{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"items": tasks,
		"count": len(tasks),
	})
}

// ApproveTask handles POST /api/v1/tasks/{id}/approve.
func (h *Handler) ApproveTask(w http.ResponseWriter, r *http.Request) {
	if h.svc == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "actions service not configured"})
		return
	}

	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}

	taskID, err := parsePathUUID(r, "id")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid task id"})
		return
	}

	updated, err := h.svc.ApproveTask(r.Context(), taskID, claims)
	if err != nil {
		switch {
		case errors.Is(err, ErrSelfApprovalForbidden), errors.Is(err, ErrApprovalForbidden):
			writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
		case errors.Is(err, ErrTaskNotFound):
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "task not found"})
		case errors.Is(err, ErrInvalidTaskState):
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		default:
			slog.ErrorContext(r.Context(), "failed to approve task", "task_id", taskID, "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to approve task"})
		}
		return
	}

	writeJSON(w, http.StatusOK, updated)
}

// RejectTask handles POST /api/v1/tasks/{id}/reject.
func (h *Handler) RejectTask(w http.ResponseWriter, r *http.Request) {
	if h.svc == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "actions service not configured"})
		return
	}

	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}

	taskID, err := parsePathUUID(r, "id")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid task id"})
		return
	}

	updated, err := h.svc.RejectTask(r.Context(), taskID, claims)
	if err != nil {
		switch {
		case errors.Is(err, ErrApprovalForbidden):
			writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
		case errors.Is(err, ErrTaskNotFound):
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "task not found"})
		case errors.Is(err, ErrInvalidTaskState):
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		default:
			slog.ErrorContext(r.Context(), "failed to reject task", "task_id", taskID, "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to reject task"})
		}
		return
	}

	writeJSON(w, http.StatusOK, updated)
}

// ReportTaskResult handles POST /api/v1/agent/tasks/{id}/result.
func (h *Handler) ReportTaskResult(w http.ResponseWriter, r *http.Request) {
	if h.svc == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "actions service not configured"})
		return
	}

	agentID := strings.TrimSpace(r.Header.Get("X-Agent-ID"))
	agentSecret := r.Header.Get("X-Agent-Secret")
	serverID, err := h.svc.VerifyAgent(r.Context(), agentID, agentSecret)
	if err != nil {
		if errors.Is(err, servers.ErrInvalidAgentSecret) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid agent credentials"})
			return
		}
		slog.ErrorContext(r.Context(), "failed to verify agent for task result", "agent_id", agentID, "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to verify agent"})
		return
	}

	taskID, err := parsePathUUID(r, "id")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid task id"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var req reportTaskResultRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body too large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	updated, err := h.svc.ReportTaskResult(r.Context(), taskID, serverID, strings.TrimSpace(req.Status), req.Result)
	if err != nil {
		switch {
		case errors.Is(err, ErrInvalidParams):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		case errors.Is(err, ErrTaskForbidden):
			writeJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
		case errors.Is(err, ErrTaskNotFound):
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "task not found"})
		case errors.Is(err, ErrInvalidTaskState):
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		default:
			slog.ErrorContext(r.Context(), "failed to report task result", "task_id", taskID, "server_id", serverID, "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to report task result"})
		}
		return
	}

	writeJSON(w, http.StatusOK, updated)
}

func parsePathUUID(r *http.Request, name string) (uuid.UUID, error) {
	raw := strings.TrimSpace(r.PathValue(name))
	if raw == "" {
		return uuid.Nil, errors.New("missing path parameter")
	}
	return uuid.Parse(raw)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
