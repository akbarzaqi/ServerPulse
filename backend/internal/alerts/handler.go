package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/serverpulse/backend/internal/audit"
	"github.com/serverpulse/backend/internal/auth"
)

const maxRequestBodyBytes = 1 << 20 // 1 MiB

// Handler exposes HTTP endpoints for alert rules CRUD and alert history queries.
type Handler struct {
	store Store
	audit audit.Logger
}

// NewHandler creates a new alerts HTTP Handler.
func NewHandler(store Store, auditLogger audit.Logger) *Handler {
	return &Handler{
		store: store,
		audit: auditLogger,
	}
}

type createRuleRequest struct {
	Name                string          `json:"name"`
	ServerID            *uuid.UUID      `json:"server_id,omitempty"`
	TagFilter           *string         `json:"tag_filter,omitempty"`
	Metric              string          `json:"metric"`
	Operator            string          `json:"operator"`
	Threshold           float64         `json:"threshold"`
	DurationSec         int             `json:"duration_sec"`
	CooldownSec         *int            `json:"cooldown_sec,omitempty"`
	Severity            string          `json:"severity"`
	Channel             string          `json:"channel,omitempty"`
	Enabled             *bool           `json:"enabled,omitempty"`
	AutoRemediateAction json.RawMessage `json:"auto_remediate_action,omitempty"`
}

// ListRules handles GET /api/v1/alerts/rules.
func (h *Handler) ListRules(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "alerts store not configured"})
		return
	}
	rules, err := h.store.ListRules(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to list alert rules", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list alert rules"})
		return
	}
	if rules == nil {
		rules = []AlertRule{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": rules,
		"count": len(rules),
	})
}

// CreateRule handles POST /api/v1/alerts/rules.
func (h *Handler) CreateRule(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "alerts store not configured"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var req createRuleRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body too large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	cooldown := DefaultCooldownSec
	if req.CooldownSec != nil {
		cooldown = *req.CooldownSec
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	created, err := h.store.CreateRule(r.Context(), AlertRule{
		Name:                req.Name,
		ServerID:            req.ServerID,
		TagFilter:           req.TagFilter,
		Metric:              req.Metric,
		Operator:            req.Operator,
		Threshold:           req.Threshold,
		DurationSec:         req.DurationSec,
		CooldownSec:         cooldown,
		Severity:            req.Severity,
		Channel:             req.Channel,
		Enabled:             enabled,
		AutoRemediateAction: req.AutoRemediateAction,
	})
	if err != nil {
		if errors.Is(err, ErrInvalidInput) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		slog.ErrorContext(r.Context(), "failed to create alert rule", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create alert rule"})
		return
	}

	h.recordAudit(r.Context(), "alert_rule.create", created.ID.String(), map[string]any{
		"name":      created.Name,
		"metric":    created.Metric,
		"operator":  created.Operator,
		"threshold": created.Threshold,
		"severity":  created.Severity,
	})

	writeJSON(w, http.StatusCreated, created)
}

// UpdateRule handles PATCH /api/v1/alerts/rules/{id}.
func (h *Handler) UpdateRule(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "alerts store not configured"})
		return
	}

	id, err := parseRuleID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid rule id"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var req UpdateRuleInput
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body too large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	updated, err := h.store.UpdateRule(r.Context(), id, req)
	if err != nil {
		switch {
		case errors.Is(err, ErrInvalidInput):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		case errors.Is(err, ErrRuleNotFound):
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "alert rule not found"})
		default:
			slog.ErrorContext(r.Context(), "failed to update alert rule", "rule_id", id, "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to update alert rule"})
		}
		return
	}

	h.recordAudit(r.Context(), "alert_rule.update", updated.ID.String(), map[string]any{
		"name":      updated.Name,
		"threshold": updated.Threshold,
		"enabled":   updated.Enabled,
	})

	writeJSON(w, http.StatusOK, updated)
}

// DeleteRule handles DELETE /api/v1/alerts/rules/{id}.
func (h *Handler) DeleteRule(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "alerts store not configured"})
		return
	}

	id, err := parseRuleID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid rule id"})
		return
	}

	if err := h.store.DeleteRule(r.Context(), id); err != nil {
		if errors.Is(err, ErrRuleNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "alert rule not found"})
			return
		}
		slog.ErrorContext(r.Context(), "failed to delete alert rule", "rule_id", id, "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to delete alert rule"})
		return
	}

	h.recordAudit(r.Context(), "alert_rule.delete", id.String(), map[string]any{})
	w.WriteHeader(http.StatusNoContent)
}

// ListAlerts handles GET /api/v1/alerts.
func (h *Handler) ListAlerts(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "alerts store not configured"})
		return
	}

	q := r.URL.Query()
	filter := ListAlertsFilter{
		Status:   strings.TrimSpace(q.Get("status")),
		Severity: strings.TrimSpace(q.Get("severity")),
		Kind:     strings.TrimSpace(q.Get("kind")),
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

	items, err := h.store.ListAlerts(r.Context(), filter)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to list alerts", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list alerts"})
		return
	}
	if items == nil {
		items = []AlertEvent{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"items": items,
		"count": len(items),
	})
}

func (h *Handler) recordAudit(ctx context.Context, action, targetID string, detail map[string]any) {
	if h.audit == nil {
		return
	}
	entry := audit.Entry{
		ActorType:  audit.ActorSystem,
		Action:     action,
		TargetType: "alert_rule",
		TargetID:   targetID,
		Detail:     detail,
	}
	if claims, ok := auth.ClaimsFromContext(ctx); ok {
		entry.ActorType = audit.ActorUser
		if uid, err := uuid.Parse(claims.Subject); err == nil {
			entry.UserID = &uid
		}
	}
	if err := h.audit.Record(ctx, entry); err != nil {
		slog.ErrorContext(ctx, "failed to record alert rule audit entry", "action", action, "target_id", targetID, "error", err)
	}
}

func parseRuleID(r *http.Request) (uuid.UUID, error) {
	raw := strings.TrimSpace(r.PathValue("id"))
	if raw == "" {
		return uuid.Nil, errors.New("missing rule id")
	}
	return uuid.Parse(raw)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
