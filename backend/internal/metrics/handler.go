package metrics

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/serverpulse/backend/internal/servers"
	"github.com/serverpulse/backend/internal/ws"
)

const (
	maxIngestBodyBytes = 1 << 20 // 1 MiB
	maxBatchSize       = 500
)

// AgentService defines the subset of servers.Service needed by the metrics handler.
type AgentService interface {
	VerifyAgent(ctx context.Context, agentID, secret string) (uuid.UUID, error)
	TouchHeartbeat(ctx context.Context, serverID uuid.UUID, caps *servers.Capabilities) (bool, error)
}

// QueuedTask is a pending command dispatched to an agent in the ingest response.
type QueuedTask struct {
	ID     uuid.UUID       `json:"id"`
	Action string          `json:"action"`
	Params json.RawMessage `json:"params,omitempty"`
}

// TaskDequeuer fetches and marks queued tasks for a server on agent check-in.
type TaskDequeuer interface {
	DequeueForServer(ctx context.Context, serverID uuid.UUID) ([]QueuedTask, error)
}

// OnMetricHook is invoked for each ingested metric sample (e.g. by the alert evaluator).
type OnMetricHook func(ctx context.Context, serverID uuid.UUID, sample MetricSample)

// OnBatchHook is invoked once per ingested batch (e.g. for async alert evaluation).
type OnBatchHook func(serverID uuid.UUID, samples []MetricSample)

// OnRecoveryHook is invoked when an offline server reconnects and transitions back to online.
type OnRecoveryHook func(ctx context.Context, serverID uuid.UUID, ts time.Time)

// IngestRequest is the payload posted by host agents to POST /api/v1/agent/metrics.
type IngestRequest struct {
	Samples      []MetricSample        `json:"samples"`
	Capabilities *servers.Capabilities `json:"capabilities,omitempty"`
}

// IngestResponse is returned to host agents after metrics ingestion.
type IngestResponse struct {
	Ack   bool         `json:"ack"`
	Tasks []QueuedTask `json:"tasks"`
}

// QueryResponse is returned by GET /api/v1/servers/{id}/metrics.
type QueryResponse struct {
	ServerID uuid.UUID     `json:"server_id"`
	Range    string        `json:"range"`
	Source   string        `json:"source"`
	Points   []MetricPoint `json:"points"`
}

// HandlerOption configures a metrics Handler.
type HandlerOption func(*Handler)

// WithTaskDequeuer attaches a TaskDequeuer to dispatch pending tasks on metric ingest.
func WithTaskDequeuer(d TaskDequeuer) HandlerOption {
	return func(h *Handler) {
		h.dequeuer = d
	}
}

// WithOnMetricHook registers a hook called for every ingested metric sample.
func WithOnMetricHook(hook OnMetricHook) HandlerOption {
	return func(h *Handler) {
		if hook != nil {
			h.hooks = append(h.hooks, hook)
		}
	}
}

// WithOnBatchHook registers an async batch hook called once per ingested metric batch.
func WithOnBatchHook(hook OnBatchHook) HandlerOption {
	return func(h *Handler) {
		if hook != nil {
			h.batchHooks = append(h.batchHooks, hook)
		}
	}
}

// WithOnRecoveryHook registers a hook called when an offline server transitions back to online.
func WithOnRecoveryHook(hook OnRecoveryHook) HandlerOption {
	return func(h *Handler) {
		if hook != nil {
			h.recoveryHooks = append(h.recoveryHooks, hook)
		}
	}
}

// WithClock overrides the clock used for range query windows and default timestamps.
func WithClock(now func() time.Time) HandlerOption {
	return func(h *Handler) {
		if now != nil {
			h.now = now
		}
	}
}

// Handler exposes HTTP endpoints for agent metrics ingestion and time-series queries.
type Handler struct {
	store         Store
	agents        AgentService
	hub           ws.Publisher
	dequeuer      TaskDequeuer
	hooks         []OnMetricHook
	batchHooks    []OnBatchHook
	recoveryHooks []OnRecoveryHook
	now           func() time.Time
}

// NewHandler creates a new metrics HTTP Handler.
func NewHandler(store Store, agents AgentService, hub ws.Publisher, opts ...HandlerOption) *Handler {
	h := &Handler{
		store:  store,
		agents: agents,
		hub:    hub,
		now:    func() time.Time { return time.Now().UTC() },
	}
	for _, opt := range opts {
		if opt != nil {
			opt(h)
		}
	}
	return h
}

// Ingest handles POST /api/v1/agent/metrics.
func (h *Handler) Ingest(w http.ResponseWriter, r *http.Request) {
	if h.agents == nil || h.store == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "metrics handler not configured"})
		return
	}

	agentID := strings.TrimSpace(r.Header.Get("X-Agent-ID"))
	agentSecret := r.Header.Get("X-Agent-Secret")

	serverID, err := h.agents.VerifyAgent(r.Context(), agentID, agentSecret)
	if err != nil {
		if errors.Is(err, servers.ErrInvalidAgentSecret) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid agent credentials"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to verify agent"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxIngestBodyBytes)
	var req IngestRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body too large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	if len(req.Samples) == 0 || len(req.Samples) > maxBatchSize {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "samples must contain between 1 and 500 items"})
		return
	}

	now := h.now().UTC()
	samples := make([]MetricSample, len(req.Samples))
	latestIdx := 0
	for i, sm := range req.Samples {
		sm.ServerID = serverID
		if sm.Time.IsZero() {
			sm.Time = now
		} else {
			sm.Time = sm.Time.UTC()
		}
		samples[i] = sm
		if i > 0 && !sm.Time.Before(samples[latestIdx].Time) {
			latestIdx = i
		}
	}

	if err := h.store.InsertBatch(r.Context(), serverID, samples); err != nil {
		slog.ErrorContext(r.Context(), "failed to insert metrics batch", "server_id", serverID, "count", len(samples), "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to store metrics"})
		return
	}

	recovered, err := h.agents.TouchHeartbeat(r.Context(), serverID, req.Capabilities)
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to update server heartbeat", "server_id", serverID, "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to update heartbeat"})
		return
	}

	if recovered {
		if h.hub != nil {
			if err := h.hub.Publish(r.Context(), ws.Event{
				Type:      "server.status",
				ServerID:  serverID.String(),
				Timestamp: now,
				Payload: map[string]any{
					"status": servers.StatusOnline,
				},
			}); err != nil {
				slog.ErrorContext(r.Context(), "failed to publish server.status online event", "server_id", serverID, "error", err)
			}
		}
		for _, hook := range h.recoveryHooks {
			hook(r.Context(), serverID, now)
		}
	}

	latest := samples[latestIdx]
	if h.hub != nil {
		if err := h.hub.Publish(r.Context(), ws.Event{
			Type:      "metric.update",
			ServerID:  serverID.String(),
			Timestamp: latest.Time,
			Payload:   latest,
		}); err != nil {
			slog.ErrorContext(r.Context(), "failed to publish metric.update event", "server_id", serverID, "error", err)
		}
	}

	for _, hook := range h.batchHooks {
		hook(serverID, samples)
	}
	for _, sm := range samples {
		for _, hook := range h.hooks {
			hook(r.Context(), serverID, sm)
		}
	}

	tasks := make([]QueuedTask, 0)
	if h.dequeuer != nil {
		dequeued, err := h.dequeuer.DequeueForServer(r.Context(), serverID)
		if err != nil {
			slog.ErrorContext(r.Context(), "failed to dequeue tasks", "server_id", serverID, "error", err)
		} else if len(dequeued) > 0 {
			tasks = dequeued
		}
	}

	writeJSON(w, http.StatusOK, IngestResponse{
		Ack:   true,
		Tasks: tasks,
	})
}

// Query handles GET /api/v1/servers/{id}/metrics?range=1h|24h|7d.
func (h *Handler) Query(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "metrics store not configured"})
		return
	}

	rawID := strings.TrimSpace(r.PathValue("id"))
	serverID, err := uuid.Parse(rawID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid server id"})
		return
	}

	rangeParam := strings.TrimSpace(r.URL.Query().Get("range"))
	if rangeParam == "" {
		rangeParam = Range1h
	}

	now := h.now().UTC()
	var (
		points []MetricPoint
		source string
	)
	switch rangeParam {
	case Range1h:
		source = SourceRaw
		points, err = h.store.QueryRaw(r.Context(), serverID, now.Add(-1*time.Hour))
	case Range24h:
		source = SourceAggregate
		points, err = h.store.QueryAggregated(r.Context(), serverID, now.Add(-24*time.Hour))
	case Range7d:
		source = SourceAggregate
		points, err = h.store.QueryAggregated(r.Context(), serverID, now.Add(-7*24*time.Hour))
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": ErrInvalidRange.Error()})
		return
	}

	if err != nil {
		slog.ErrorContext(r.Context(), "failed to query metrics", "server_id", serverID, "range", rangeParam, "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to query metrics"})
		return
	}
	if points == nil {
		points = []MetricPoint{}
	}

	writeJSON(w, http.StatusOK, QueryResponse{
		ServerID: serverID,
		Range:    rangeParam,
		Source:   source,
		Points:   points,
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
