package users

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/serverpulse/backend/internal/audit"
	"github.com/serverpulse/backend/internal/auth"
)

type memStore struct {
	mu    sync.Mutex
	users map[uuid.UUID]User
}

func newMemStore() *memStore {
	return &memStore{users: make(map[uuid.UUID]User)}
}

func (m *memStore) Count(_ context.Context) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return int64(len(m.users)), nil
}

func (m *memStore) List(_ context.Context) ([]User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]User, 0, len(m.users))
	for _, u := range m.users {
		out = append(out, u)
	}
	return out, nil
}

func (m *memStore) GetByID(_ context.Context, id uuid.UUID) (User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[id]
	if !ok {
		return User{}, ErrNotFound
	}
	return u, nil
}

func (m *memStore) GetByEmail(_ context.Context, email string) (User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, u := range m.users {
		if u.Email == email {
			return u, nil
		}
	}
	return User{}, ErrNotFound
}

func (m *memStore) Create(_ context.Context, email, passwordHash, role string) (User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, u := range m.users {
		if u.Email == email {
			return User{}, ErrEmailExists
		}
	}
	u := User{
		ID:           uuid.New(),
		Email:        email,
		PasswordHash: passwordHash,
		Role:         role,
		IsActive:     true,
		CreatedAt:    time.Now().UTC(),
	}
	m.users[u.ID] = u
	return u, nil
}

func (m *memStore) Update(_ context.Context, id uuid.UUID, role *string, isActive *bool) (User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[id]
	if !ok {
		return User{}, ErrNotFound
	}
	if role != nil {
		u.Role = *role
	}
	if isActive != nil {
		u.IsActive = *isActive
	}
	m.users[id] = u
	return u, nil
}

type spyAudit struct {
	mu      sync.Mutex
	entries []audit.Entry
}

func (s *spyAudit) Record(_ context.Context, entry audit.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = append(s.entries, entry)
	return nil
}

func TestUsersCRUDAndBootstrap(t *testing.T) {
	store := newMemStore()
	auditSpy := &spyAudit{}
	svc := NewService(store, auditSpy)
	h := NewHandler(svc)

	ctx := context.Background()

	// 1. BootstrapAdmin creates first admin only when users table is empty.
	if err := svc.BootstrapAdmin(ctx, "root@example.com", "StrongAdmin123!"); err != nil {
		t.Fatalf("BootstrapAdmin(1st): %v", err)
	}
	count, _ := store.Count(ctx)
	if count != 1 {
		t.Fatalf("count after first bootstrap = %d, want 1", count)
	}

	// Second call must be a no-op because users is no longer empty.
	if err := svc.BootstrapAdmin(ctx, "second@example.com", "AnotherPass123!"); err != nil {
		t.Fatalf("BootstrapAdmin(2nd): %v", err)
	}
	count, _ = store.Count(ctx)
	if count != 1 {
		t.Fatalf("count after second bootstrap = %d, want 1", count)
	}

	adminUser, err := store.GetByEmail(ctx, "root@example.com")
	if err != nil {
		t.Fatalf("expected root@example.com to exist: %v", err)
	}

	adminClaims := auth.Claims{
		Email: adminUser.Email,
		Role:  auth.RoleAdmin,
	}
	adminClaims.Subject = adminUser.ID.String()

	operatorClaims := auth.Claims{
		Email: "op@example.com",
		Role:  auth.RoleOperator,
	}
	operatorClaims.Subject = uuid.New().String()

	// 2. Non-admin is blocked by RequireRole("admin") on handler endpoints.
	protectedCreate := auth.RequireRole(auth.RoleAdmin)(http.HandlerFunc(h.Create))
	nonAdminReq := httptest.NewRequest(http.MethodPost, "/api/v1/users", bytes.NewBufferString(`{"email":"x@example.com","password":"Password123!","role":"viewer"}`))
	nonAdminReq = nonAdminReq.WithContext(auth.WithClaims(nonAdminReq.Context(), operatorClaims))
	nonAdminRec := httptest.NewRecorder()
	protectedCreate.ServeHTTP(nonAdminRec, nonAdminReq)
	if nonAdminRec.Code != http.StatusForbidden {
		t.Fatalf("non-admin POST /users status = %d, want %d", nonAdminRec.Code, http.StatusForbidden)
	}

	// 3. POST /users creates operator and viewer.
	createUser := func(email, role string) User {
		t.Helper()
		payload, _ := json.Marshal(CreateInput{
			Email:    email,
			Password: "UserPass123!",
			Role:     role,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/users", bytes.NewReader(payload))
		req = req.WithContext(auth.WithClaims(req.Context(), adminClaims))
		rec := httptest.NewRecorder()
		protectedCreate.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("POST /users(%s) status = %d, want %d; body = %s", email, rec.Code, http.StatusCreated, rec.Body.String())
		}
		var u User
		if err := json.Unmarshal(rec.Body.Bytes(), &u); err != nil {
			t.Fatalf("decode created user: %v", err)
		}
		if u.Role != role || u.Email != email {
			t.Fatalf("created user mismatch: %+v", u)
		}
		return u
	}

	op := createUser("operator@example.com", auth.RoleOperator)
	_ = createUser("viewer@example.com", auth.RoleViewer)

	// 4. GET /users lists all 3 users.
	listReq := httptest.NewRequest(http.MethodGet, "/api/v1/users", nil)
	listReq = listReq.WithContext(auth.WithClaims(listReq.Context(), adminClaims))
	listRec := httptest.NewRecorder()
	auth.RequireRole(auth.RoleAdmin)(http.HandlerFunc(h.List)).ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /users status = %d, want %d", listRec.Code, http.StatusOK)
	}
	var listResp struct {
		Items []User `json:"items"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode list response: %v", err)
	}
	if len(listResp.Items) != 3 {
		t.Fatalf("GET /users count = %d, want 3", len(listResp.Items))
	}

	// 5. PATCH /users/:id updates role and active status and writes audit log.
	newRole := auth.RoleViewer
	inactive := false
	patchBody, _ := json.Marshal(UpdateInput{Role: &newRole, IsActive: &inactive})
	patchReq := httptest.NewRequest(http.MethodPatch, "/api/v1/users/"+op.ID.String(), bytes.NewReader(patchBody))
	patchReq.SetPathValue("id", op.ID.String())
	patchReq = patchReq.WithContext(auth.WithClaims(patchReq.Context(), adminClaims))
	patchRec := httptest.NewRecorder()
	auth.RequireRole(auth.RoleAdmin)(http.HandlerFunc(h.Update)).ServeHTTP(patchRec, patchReq)

	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH /users/:id status = %d, want %d; body = %s", patchRec.Code, http.StatusOK, patchRec.Body.String())
	}
	var updated User
	if err := json.Unmarshal(patchRec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode patched user: %v", err)
	}
	if updated.Role != auth.RoleViewer || updated.IsActive != false {
		t.Fatalf("patched user mismatch: got role=%s active=%v, want viewer/false", updated.Role, updated.IsActive)
	}

	// Verify audit log captured user.update for the target user.
	foundUpdateAudit := false
	for _, e := range auditSpy.entries {
		if e.Action == "user.update" && e.TargetID == op.ID.String() && e.UserID != nil && *e.UserID == adminUser.ID {
			foundUpdateAudit = true
			break
		}
	}
	if !foundUpdateAudit {
		t.Fatalf("expected user.update audit entry for %s by %s; got %+v", op.ID, adminUser.ID, auditSpy.entries)
	}
}

func TestUsersPasswordTooLongAndBootstrapRace(t *testing.T) {
	store := newMemStore()
	svc := NewService(store, nil)
	h := NewHandler(svc)

	adminClaims := auth.Claims{Email: "root@example.com", Role: auth.RoleAdmin}
	adminClaims.Subject = uuid.New().String()

	// Password > 72 bytes should return 400 Bad Request (ErrInvalidInput), not 500.
	longPW := string(bytes.Repeat([]byte("a"), 80))
	payload, _ := json.Marshal(CreateInput{
		Email:    "longpw@example.com",
		Password: longPW,
		Role:     auth.RoleViewer,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/users", bytes.NewReader(payload))
	req = req.WithContext(auth.WithClaims(req.Context(), adminClaims))
	rec := httptest.NewRecorder()
	h.Create(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /users (>72B password) status = %d, want %d; body = %s", rec.Code, http.StatusBadRequest, rec.Body.String())
	}

	// Simulate concurrent BootstrapAdmin race where Count returns 0 but Create returns ErrEmailExists.
	raceStore := &raceMemStore{memStore: newMemStore()}
	raceSvc := NewService(raceStore, nil)
	if err := raceSvc.BootstrapAdmin(context.Background(), "root@example.com", "StrongAdmin123!"); err != nil {
		t.Fatalf("BootstrapAdmin should treat ErrEmailExists as no-op, got: %v", err)
	}
}

type raceMemStore struct {
	*memStore
}

func (r *raceMemStore) Count(_ context.Context) (int64, error) {
	return 0, nil
}

func (r *raceMemStore) Create(_ context.Context, _, _, _ string) (User, error) {
	return User{}, ErrEmailExists
}
