package servers

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/serverpulse/backend/internal/auth"
)

const (
	maxRequestBodyBytes = 1 << 20
	maxEnrollmentTTL    = 24 * time.Hour
)

// Handler exposes HTTP endpoints for server registry and agent enrollment.
type Handler struct {
	svc *Service
}

// NewHandler creates a new servers HTTP Handler.
func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

type createEnrollmentTokenRequest struct {
	ServerName string   `json:"server_name"`
	Tags       []string `json:"tags"`
	TTLSeconds int      `json:"ttl_seconds,omitempty"`
}

// CreateEnrollmentToken handles POST /api/v1/servers/enrollment-tokens.
func (h *Handler) CreateEnrollmentToken(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var req createEnrollmentTokenRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	var ttl time.Duration
	if req.TTLSeconds < 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "ttl_seconds must be non-negative"})
		return
	}
	if req.TTLSeconds > 0 {
		ttl = time.Duration(req.TTLSeconds) * time.Second
		if ttl > maxEnrollmentTTL {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "ttl_seconds exceeds maximum allowed"})
			return
		}
	}

	var createdBy *uuid.UUID
	if claims, ok := auth.ClaimsFromContext(r.Context()); ok {
		if uid, err := uuid.Parse(claims.Subject); err == nil {
			createdBy = &uid
		}
	}

	res, err := h.svc.CreateEnrollmentToken(r.Context(), CreateEnrollmentTokenInput{
		ServerName: req.ServerName,
		Tags:       req.Tags,
		TTL:        ttl,
		CreatedBy:  createdBy,
	})
	if err != nil {
		if errors.Is(err, ErrInvalidInput) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create enrollment token"})
		return
	}

	writeJSON(w, http.StatusCreated, res)
}

// RegisterAgent handles POST /api/v1/agents/register.
func (h *Handler) RegisterAgent(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var req RegisterAgentInput
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	res, err := h.svc.RegisterAgent(r.Context(), req)
	if err != nil {
		if errors.Is(err, ErrTokenInvalidOrUsed) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to register agent"})
		return
	}

	writeJSON(w, http.StatusCreated, res)
}

// ListServers handles GET /api/v1/servers.
func (h *Handler) ListServers(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	items, err := h.svc.ListServers(r.Context(), ListServersFilter{
		Status: strings.TrimSpace(q.Get("status")),
		Tag:    strings.TrimSpace(q.Get("tag")),
		Search: strings.TrimSpace(q.Get("search")),
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list servers"})
		return
	}
	if items == nil {
		items = []Server{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"items": items,
		"count": len(items),
	})
}

// GetServer handles GET /api/v1/servers/{id}.
func (h *Handler) GetServer(w http.ResponseWriter, r *http.Request) {
	id, err := parseServerID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid server id"})
		return
	}

	srv, err := h.svc.GetServer(r.Context(), id)
	if err != nil {
		if errors.Is(err, ErrServerNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "server not found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to get server"})
		return
	}

	writeJSON(w, http.StatusOK, srv)
}

// UpdateServer handles PATCH /api/v1/servers/{id}.
func (h *Handler) UpdateServer(w http.ResponseWriter, r *http.Request) {
	id, err := parseServerID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid server id"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var req UpdateServerInput
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	var actor *auth.Claims
	if claims, ok := auth.ClaimsFromContext(r.Context()); ok {
		actor = &claims
	}

	srv, err := h.svc.UpdateServer(r.Context(), id, req, actor)
	if err != nil {
		switch {
		case errors.Is(err, ErrInvalidInput):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		case errors.Is(err, ErrServerNotFound):
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "server not found"})
		default:
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to update server"})
		}
		return
	}

	writeJSON(w, http.StatusOK, srv)
}

// DeleteServer handles DELETE /api/v1/servers/{id}.
func (h *Handler) DeleteServer(w http.ResponseWriter, r *http.Request) {
	id, err := parseServerID(r)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid server id"})
		return
	}

	var actor *auth.Claims
	if claims, ok := auth.ClaimsFromContext(r.Context()); ok {
		actor = &claims
	}

	if err := h.svc.DeleteServer(r.Context(), id, actor); err != nil {
		if errors.Is(err, ErrServerNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "server not found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to delete server"})
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func parseServerID(r *http.Request) (uuid.UUID, error) {
	raw := strings.TrimSpace(r.PathValue("id"))
	if raw == "" {
		return uuid.Nil, errors.New("missing server id")
	}
	return uuid.Parse(raw)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
