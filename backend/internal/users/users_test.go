package users

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"

	"github.com/serverpulse/backend/internal/audit"
	"github.com/serverpulse/backend/internal/auth"
	"github.com/serverpulse/backend/internal/platform"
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

type usersAuthAdapter struct {
	s *memStore
}

func (a usersAuthAdapter) GetByEmail(ctx context.Context, email string) (auth.User, error) {
	u, err := a.s.GetByEmail(ctx, email)
	if err != nil {
		return auth.User{}, auth.ErrUserNotFound
	}
	return auth.User{ID: u.ID, Email: u.Email, PasswordHash: u.PasswordHash, Role: u.Role, IsActive: u.IsActive, CreatedAt: u.CreatedAt}, nil
}

func (a usersAuthAdapter) GetByID(ctx context.Context, id uuid.UUID) (auth.User, error) {
	u, err := a.s.GetByID(ctx, id)
	if err != nil {
		return auth.User{}, auth.ErrUserNotFound
	}
	return auth.User{ID: u.ID, Email: u.Email, PasswordHash: u.PasswordHash, Role: u.Role, IsActive: u.IsActive, CreatedAt: u.CreatedAt}, nil
}

func TestUsersUpdateInvalidatesPriorAccessJWTsAndValidationErrors(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer func() { _ = rdb.Close() }()

	store := newMemStore()
	hash, err := bcrypt.GenerateFromPassword([]byte("OperatorPass123!"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	u, err := store.Create(context.Background(), "op@example.com", string(hash), auth.RoleOperator)
	if err != nil {
		t.Fatalf("store.Create: %v", err)
	}

	authSvc := auth.NewService(platform.Config{JWTSecret: "0123456789abcdef0123456789abcdef"}, usersAuthAdapter{store}, rdb, nil)
	authMW := auth.NewMiddleware(authSvc)
	svc := NewService(store, nil, WithTokenInvalidator(authSvc))
	h := NewHandler(svc)

	pair, _, err := authSvc.Login(context.Background(), "op@example.com", "OperatorPass123!")
	if err != nil {
		t.Fatalf("authSvc.Login: %v", err)
	}

	protected := authMW.Authenticate(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Token valid before role demotion.
	req1 := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	req1.Header.Set("Authorization", "Bearer "+pair.AccessToken)
	rec1 := httptest.NewRecorder()
	protected.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("before Update status = %d, want 200", rec1.Code)
	}

	// Demote role from operator -> viewer via Service.Update.
	demotedRole := auth.RoleViewer
	if _, err := svc.Update(context.Background(), nil, u.ID, UpdateInput{Role: &demotedRole}); err != nil {
		t.Fatalf("svc.Update: %v", err)
	}

	// Prior access JWT must now be rejected with 401.
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	req2.Header.Set("Authorization", "Bearer "+pair.AccessToken)
	rec2 := httptest.NewRecorder()
	protected.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusUnauthorized {
		t.Fatalf("after Update status = %d, want 401", rec2.Code)
	}

	// RegisterRoutes & handler error paths.
	mux := http.NewServeMux()
	h.RegisterRoutes(mux, authMW)

	adminPair, _, err := authSvc.Login(context.Background(), "op@example.com", "OperatorPass123!")
	if err != nil {
		t.Fatalf("re-login: %v", err)
	}
	if adminPair.AccessToken == "" {
		t.Fatal("expected non-empty token on re-login after role change")
	}

	// Direct handler error paths.
	for _, tc := range []struct {
		name string
		fn   http.HandlerFunc
		req  *http.Request
		want int
	}{
		{"Create bad JSON", h.Create, httptest.NewRequest(http.MethodPost, "/api/v1/users", bytes.NewBufferString("{")), http.StatusBadRequest},
		{"Create invalid email", h.Create, httptest.NewRequest(http.MethodPost, "/api/v1/users", bytes.NewBufferString(`{"email":"bad","password":"Password123!","role":"viewer"}`)), http.StatusBadRequest},
		{"Create short password", h.Create, httptest.NewRequest(http.MethodPost, "/api/v1/users", bytes.NewBufferString(`{"email":"a@b.c","password":"123","role":"viewer"}`)), http.StatusBadRequest},
		{"Create invalid role", h.Create, httptest.NewRequest(http.MethodPost, "/api/v1/users", bytes.NewBufferString(`{"email":"a@b.c","password":"Password123!","role":"super"}`)), http.StatusBadRequest},
		{"Create duplicate email", h.Create, httptest.NewRequest(http.MethodPost, "/api/v1/users", bytes.NewBufferString(`{"email":"op@example.com","password":"Password123!","role":"viewer"}`)), http.StatusConflict},
		{"Update bad UUID", h.Update, httptest.NewRequest(http.MethodPatch, "/api/v1/users/not-a-uuid", bytes.NewBufferString(`{"role":"admin"}`)), http.StatusBadRequest},
		{"Update bad JSON", h.Update, httptest.NewRequest(http.MethodPatch, "/api/v1/users/"+u.ID.String(), bytes.NewBufferString("{")), http.StatusBadRequest},
		{"Update empty fields", h.Update, httptest.NewRequest(http.MethodPatch, "/api/v1/users/"+u.ID.String(), bytes.NewBufferString(`{}`)), http.StatusBadRequest},
		{"Update invalid role", h.Update, httptest.NewRequest(http.MethodPatch, "/api/v1/users/"+u.ID.String(), bytes.NewBufferString(`{"role":"root"}`)), http.StatusBadRequest},
		{"Update not found", h.Update, httptest.NewRequest(http.MethodPatch, "/api/v1/users/"+uuid.NewString(), bytes.NewBufferString(`{"role":"admin"}`)), http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			tc.fn(rec, tc.req)
			if rec.Code != tc.want {
				t.Fatalf("%s status = %d, want %d; body=%s", tc.name, rec.Code, tc.want, rec.Body.String())
			}
		})
	}

	// BootstrapAdmin invalid input on empty store.
	if err := NewService(newMemStore(), nil).BootstrapAdmin(context.Background(), "bad-email", "short"); err == nil {
		t.Fatal("BootstrapAdmin expected invalid input error")
	}

	// PGStore nil pool guards.
	pg := NewPGStore(nil)
	if _, err := pg.Count(context.Background()); err == nil {
		t.Fatal("PGStore(nil).Count expected error")
	}
	if _, err := pg.List(context.Background()); err == nil {
		t.Fatal("PGStore(nil).List expected error")
	}
	if _, err := pg.GetByID(context.Background(), uuid.New()); err == nil {
		t.Fatal("PGStore(nil).GetByID expected error")
	}
	if _, err := pg.GetByEmail(context.Background(), "a@b.c"); err == nil {
		t.Fatal("PGStore(nil).GetByEmail expected error")
	}
	if _, err := pg.Create(context.Background(), "a@b.c", "h", "viewer"); err == nil {
		t.Fatal("PGStore(nil).Create expected error")
	}
	if _, err := pg.Update(context.Background(), uuid.New(), nil, nil); err == nil {
		t.Fatal("PGStore(nil).Update expected error")
	}

	// RegisterRoutes & List error path.
	errH := NewHandler(NewService(failingUsersStore{}, nil))
	errRec := httptest.NewRecorder()
	errH.List(errRec, httptest.NewRequest(http.MethodGet, "/api/v1/users", nil))
	if errRec.Code != http.StatusInternalServerError {
		t.Fatalf("failingUsersStore List = %d, want 500", errRec.Code)
	}

	// RegisterRoutes GET /api/v1/users with valid admin JWT.
	adminRole := auth.RoleAdmin
	_, _ = svc.Update(context.Background(), nil, u.ID, UpdateInput{Role: &adminRole})
	adminLoginPair, _, err := authSvc.Login(context.Background(), "op@example.com", "OperatorPass123!")
	if err != nil {
		t.Fatalf("admin login: %v", err)
	}
	muxReq := httptest.NewRequest(http.MethodGet, "/api/v1/users", nil)
	muxReq.Header.Set("Authorization", "Bearer "+adminLoginPair.AccessToken)
	muxRec := httptest.NewRecorder()
	mux.ServeHTTP(muxRec, muxReq)
	if muxRec.Code != http.StatusOK {
		t.Fatalf("RegisterRoutes GET /api/v1/users = %d, want 200", muxRec.Code)
	}
}

type failingUsersStore struct{}

func (failingUsersStore) Count(context.Context) (int64, error) { return 0, errors.New("db err") }
func (failingUsersStore) List(context.Context) ([]User, error) { return nil, errors.New("db err") }
func (failingUsersStore) GetByID(context.Context, uuid.UUID) (User, error) {
	return User{}, errors.New("db err")
}
func (failingUsersStore) GetByEmail(context.Context, string) (User, error) {
	return User{}, errors.New("db err")
}
func (failingUsersStore) Create(context.Context, string, string, string) (User, error) {
	return User{}, errors.New("db err")
}
func (failingUsersStore) Update(context.Context, uuid.UUID, *string, *bool) (User, error) {
	return User{}, errors.New("db err")
}

func TestUsersPGStoreIntegration(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping Postgres integration test")
	}

	ctx := context.Background()
	pool, err := platform.NewDB(ctx, dsn)
	if err != nil {
		t.Fatalf("NewDB: %v", err)
	}
	defer pool.Close()

	if err := platform.RunMigrations(ctx, pool); err != nil {
		t.Fatalf("RunMigrations: %v", err)
	}

	pg := NewPGStore(pool)
	email := "pgtest-" + uuid.NewString() + "@example.com"
	created, err := pg.Create(ctx, email, "hash123", auth.RoleViewer)
	if err != nil {
		t.Fatalf("pg.Create: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, created.ID)
	})

	if _, err := pg.Create(ctx, email, "hash123", auth.RoleViewer); !errors.Is(err, ErrEmailExists) {
		t.Fatalf("duplicate Create err = %v, want ErrEmailExists", err)
	}

	cnt, err := pg.Count(ctx)
	if err != nil || cnt < 1 {
		t.Fatalf("pg.Count = %d, err=%v", cnt, err)
	}
	all, err := pg.List(ctx)
	if err != nil || len(all) < 1 {
		t.Fatalf("pg.List = %d, err=%v", len(all), err)
	}
	byID, err := pg.GetByID(ctx, created.ID)
	if err != nil || byID.Email != email {
		t.Fatalf("pg.GetByID = %+v, err=%v", byID, err)
	}
	byEmail, err := pg.GetByEmail(ctx, email)
	if err != nil || byEmail.ID != created.ID {
		t.Fatalf("pg.GetByEmail = %+v, err=%v", byEmail, err)
	}
	if _, err := pg.GetByID(ctx, uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetByID missing err = %v, want ErrNotFound", err)
	}
	if _, err := pg.GetByEmail(ctx, "nonexistent-"+uuid.NewString()+"@example.com"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetByEmail missing err = %v, want ErrNotFound", err)
	}

	newRole := auth.RoleOperator
	inactive := false
	updated, err := pg.Update(ctx, created.ID, &newRole, &inactive)
	if err != nil || updated.Role != auth.RoleOperator || updated.IsActive {
		t.Fatalf("pg.Update = %+v, err=%v", updated, err)
	}
	if _, err := pg.Update(ctx, uuid.New(), &newRole, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("pg.Update missing err = %v, want ErrNotFound", err)
	}
}
