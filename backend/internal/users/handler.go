package users

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/serverpulse/backend/internal/auth"
)

const maxRequestBodyBytes = 1 << 20

// Handler exposes admin-only HTTP endpoints for managing users.
type Handler struct {
	svc *Service
}

// NewHandler creates a new users HTTP Handler.
func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// RegisterRoutes mounts GET/POST /api/v1/users and PATCH /api/v1/users/{id} behind admin RBAC.
func (h *Handler) RegisterRoutes(mux *http.ServeMux, authMW *auth.Middleware) {
	adminOnly := func(fn http.HandlerFunc) http.Handler {
		return authMW.Authenticate(auth.RequireRole(auth.RoleAdmin)(fn))
	}
	mux.Handle("GET /api/v1/users", adminOnly(h.List))
	mux.Handle("POST /api/v1/users", adminOnly(h.Create))
	mux.Handle("PATCH /api/v1/users/{id}", adminOnly(h.Update))
}

// List handles GET /api/v1/users.
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	items, err := h.svc.List(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to list users"})
		return
	}
	if items == nil {
		items = []User{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": items,
		"count": len(items),
	})
}

// Create handles POST /api/v1/users.
func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var input CreateInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	u, err := h.svc.Create(r.Context(), actorIDFromRequest(r), input)
	if err != nil {
		switch {
		case errors.Is(err, ErrInvalidInput):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		case errors.Is(err, ErrEmailExists):
			writeJSON(w, http.StatusConflict, map[string]string{"error": "email already exists"})
		default:
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to create user"})
		}
		return
	}

	writeJSON(w, http.StatusCreated, u)
}

// Update handles PATCH /api/v1/users/:id.
func (h *Handler) Update(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	if idStr == "" {
		// Fallback for callers that invoke Handler.Update directly without ServeMux path params.
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) > 0 {
			idStr = parts[len(parts)-1]
		}
	}

	targetID, err := uuid.Parse(idStr)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid user id"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var input UpdateInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	u, err := h.svc.Update(r.Context(), actorIDFromRequest(r), targetID, input)
	if err != nil {
		switch {
		case errors.Is(err, ErrInvalidInput):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		case errors.Is(err, ErrNotFound):
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "user not found"})
		default:
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to update user"})
		}
		return
	}

	writeJSON(w, http.StatusOK, u)
}

func actorIDFromRequest(r *http.Request) *uuid.UUID {
	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok {
		return nil
	}
	id, err := uuid.Parse(claims.Subject)
	if err != nil {
		return nil
	}
	return &id
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
