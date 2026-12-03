package auth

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
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"

	"github.com/serverpulse/backend/internal/audit"
	"github.com/serverpulse/backend/internal/platform"
)

func NewTestRedis(t *testing.T, addr string) *redis.Client {
	t.Helper()
	return redis.NewClient(&redis.Options{Addr: addr})
}

type memUserStore struct {
	mu      sync.RWMutex
	byEmail map[string]User
	byID    map[uuid.UUID]User
}

func newMemUserStore(users ...User) *memUserStore {
	s := &memUserStore{
		byEmail: make(map[string]User),
		byID:    make(map[uuid.UUID]User),
	}
	for _, u := range users {
		s.byEmail[u.Email] = u
		s.byID[u.ID] = u
	}
	return s
}

func (s *memUserStore) GetByEmail(_ context.Context, email string) (User, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	u, ok := s.byEmail[email]
	if !ok {
		return User{}, ErrUserNotFound
	}
	return u, nil
}

func (s *memUserStore) GetByID(_ context.Context, id uuid.UUID) (User, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	u, ok := s.byID[id]
	if !ok {
		return User{}, ErrUserNotFound
	}
	return u, nil
}

type spyAuditLogger struct {
	mu      sync.Mutex
	entries []audit.Entry
}

func (s *spyAuditLogger) Record(_ context.Context, entry audit.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = append(s.entries, entry)
	return nil
}

func mustHash(t *testing.T, pw string) string {
	t.Helper()
	h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("bcrypt hash: %v", err)
	}
	return string(h)
}

func TestAuthLoginLogoutAndRBAC(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := platform.NewRedis(mr.Addr(), "")
	defer rdb.Close()

	adminUser := User{
		ID:           uuid.New(),
		Email:        "admin@example.com",
		PasswordHash: mustHash(t, "AdminPass123!"),
		Role:         RoleAdmin,
		IsActive:     true,
	}
	operatorUser := User{
		ID:           uuid.New(),
		Email:        "operator@example.com",
		PasswordHash: mustHash(t, "OperPass123!"),
		Role:         RoleOperator,
		IsActive:     true,
	}
	viewerUser := User{
		ID:           uuid.New(),
		Email:        "viewer@example.com",
		PasswordHash: mustHash(t, "ViewPass123!"),
		Role:         RoleViewer,
		IsActive:     true,
	}

	store := newMemUserStore(adminUser, operatorUser, viewerUser)
	auditSpy := &spyAuditLogger{}

	cfg := platform.Config{
		JWTSecret: "super-secret-test-key-32-bytes-long",
		DemoMode:  false,
	}
	svc := NewService(cfg, store, rdb, auditSpy)
	mw := NewMiddleware(svc)
	h := NewHandler(svc)

	// 1. Invalid password returns 401.
	badBody, _ := json.Marshal(map[string]string{"email": "admin@example.com", "password": "wrong"})
	badReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(badBody))
	badRec := httptest.NewRecorder()
	h.Login(badRec, badReq)
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("bad password status = %d, want %d", badRec.Code, http.StatusUnauthorized)
	}

	// 2. Valid login returns access JWT + HttpOnly refresh cookie.
	login := func(email, password string) (string, *http.Cookie) {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"email": email, "password": password})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		h.Login(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("login(%s) status = %d, want %d; body = %s", email, rec.Code, http.StatusOK, rec.Body.String())
		}
		var resp struct {
			AccessToken string `json:"access_token"`
			User        User   `json:"user"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode login response: %v", err)
		}
		if resp.AccessToken == "" {
			t.Fatal("expected non-empty access_token")
		}
		var refreshCookie *http.Cookie
		for _, c := range rec.Result().Cookies() {
			if c.Name == RefreshCookieName {
				refreshCookie = c
				break
			}
		}
		if refreshCookie == nil {
			t.Fatalf("expected %s cookie to be set", RefreshCookieName)
		}
		if !refreshCookie.HttpOnly {
			t.Fatal("expected refresh cookie to be HttpOnly")
		}
		return resp.AccessToken, refreshCookie
	}

	adminToken, adminRefreshCookie := login("admin@example.com", "AdminPass123!")
	operatorToken, _ := login("operator@example.com", "OperPass123!")
	viewerToken, _ := login("viewer@example.com", "ViewPass123!")

	// 3. /auth/me returns authenticated user claims.
	meHandler := mw.Authenticate(http.HandlerFunc(h.Me))
	meReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	meReq.Header.Set("Authorization", "Bearer "+adminToken)
	meRec := httptest.NewRecorder()
	meHandler.ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusOK {
		t.Fatalf("GET /auth/me status = %d, want %d", meRec.Code, http.StatusOK)
	}

	// 4. RequireRole("admin") allows admin (200) and rejects operator/viewer (403).
	adminOnly := mw.Authenticate(RequireRole(RoleAdmin)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, ok := ClaimsFromContext(r.Context())
		if !ok || claims.Role != RoleAdmin {
			t.Errorf("expected admin claims in context, got %+v (ok=%v)", claims, ok)
		}
		w.WriteHeader(http.StatusOK)
	})))

	for _, tc := range []struct {
		name       string
		token      string
		wantStatus int
	}{
		{"admin allowed", adminToken, http.StatusOK},
		{"operator forbidden", operatorToken, http.StatusForbidden},
		{"viewer forbidden", viewerToken, http.StatusForbidden},
		{"missing token unauthorized", "", http.StatusUnauthorized},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/users", nil)
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		rec := httptest.NewRecorder()
		adminOnly.ServeHTTP(rec, req)
		if rec.Code != tc.wantStatus {
			t.Errorf("%s: status = %d, want %d", tc.name, rec.Code, tc.wantStatus)
		}
	}

	// 5. Logout revokes refresh JTI in Redis.
	logoutReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	logoutReq.AddCookie(adminRefreshCookie)
	logoutRec := httptest.NewRecorder()
	h.Logout(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("POST /auth/logout status = %d, want %d", logoutRec.Code, http.StatusOK)
	}

	// Verify refresh token is now rejected as revoked.
	if _, err := svc.ParseRefreshToken(context.Background(), adminRefreshCookie.Value); err == nil {
		t.Fatal("expected revoked refresh token to be rejected after logout")
	}

	// 6. DemoLogin returns 404 when DEMO_MODE=false.
	demoOffReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/demo-login", nil)
	demoOffRec := httptest.NewRecorder()
	h.DemoLogin(demoOffRec, demoOffReq)
	if demoOffRec.Code != http.StatusNotFound {
		t.Fatalf("POST /auth/demo-login (DEMO_MODE=false) status = %d, want %d", demoOffRec.Code, http.StatusNotFound)
	}

	// 7. DemoLogin returns 200 with viewer JWT + HttpOnly refresh cookie when DEMO_MODE=true.
	demoCfg := cfg
	demoCfg.DemoMode = true
	demoSvc := NewService(demoCfg, store, rdb, auditSpy)
	demoH := NewHandler(demoSvc)

	demoOnReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/demo-login", nil)
	demoOnRec := httptest.NewRecorder()
	demoH.DemoLogin(demoOnRec, demoOnReq)
	if demoOnRec.Code != http.StatusOK {
		t.Fatalf("POST /auth/demo-login (DEMO_MODE=true) status = %d, want %d; body = %s", demoOnRec.Code, http.StatusOK, demoOnRec.Body.String())
	}
	var demoResp struct {
		AccessToken string `json:"access_token"`
		User        User   `json:"user"`
	}
	if err := json.Unmarshal(demoOnRec.Body.Bytes(), &demoResp); err != nil {
		t.Fatalf("decode demo-login response: %v", err)
	}
	if demoResp.AccessToken == "" || demoResp.User.Role != RoleViewer {
		t.Fatalf("unexpected demo-login response: %+v", demoResp)
	}
	demoClaims, err := demoSvc.ParseAccessToken(demoResp.AccessToken)
	if err != nil || demoClaims.Role != RoleViewer {
		t.Fatalf("demo access token invalid or wrong role: claims=%+v err=%v", demoClaims, err)
	}
}

func TestParseTokenRejectsEmptySecretAndForwardedHTTPSCookie(t *testing.T) {
	emptySvc := NewService(platform.Config{JWTSecret: ""}, nil, nil, nil)
	if _, err := emptySvc.ParseAccessToken("eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjMifQ.abc"); err == nil {
		t.Fatal("expected ParseAccessToken to reject token when JWTSecret is empty")
	}

	// Verify X-Forwarded-Proto: https marks the refresh cookie Secure.
	store := newMemUserStore(User{
		ID:           uuid.New(),
		Email:        "https@example.com",
		PasswordHash: mustHash(t, "SecurePass123!"),
		Role:         RoleAdmin,
		IsActive:     true,
	})
	svc := NewService(platform.Config{JWTSecret: "test-secret"}, store, nil, nil)
	h := NewHandler(svc)

	body, _ := json.Marshal(map[string]string{"email": "https@example.com", "password": "SecurePass123!"})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(body))
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	h.Login(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("login status = %d, want %d", rec.Code, http.StatusOK)
	}
	var refreshCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == RefreshCookieName {
			refreshCookie = c
			break
		}
	}
	if refreshCookie == nil || !refreshCookie.Secure {
		t.Fatalf("expected Secure=true refresh cookie behind X-Forwarded-Proto: https, got %+v", refreshCookie)
	}
}

func TestRefreshEndpointAndUserRevocation(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := NewTestRedis(t, mr.Addr())
	defer func() { _ = rdb.Close() }()

	userID := uuid.New()
	u := User{
		ID:           userID,
		Email:        "op@example.com",
		PasswordHash: mustHash(t, "PassWord123!"),
		Role:         RoleOperator,
		IsActive:     true,
		CreatedAt:    time.Now().UTC(),
	}
	store := newMemUserStore(u)
	auditSpy := &spyAuditLogger{}
	cfg := platform.Config{JWTSecret: "0123456789abcdef0123456789abcdef", DemoMode: false}
	svc := NewService(cfg, store, rdb, auditSpy)
	h := NewHandler(svc)
	mw := NewMiddleware(svc)

	// Login to get initial access + refresh tokens.
	pair, _, err := svc.Login(context.Background(), "op@example.com", "PassWord123!")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}

	// Missing cookie -> 401.
	noCookieRec := httptest.NewRecorder()
	h.Refresh(noCookieRec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", nil))
	if noCookieRec.Code != http.StatusUnauthorized {
		t.Fatalf("missing refresh cookie status = %d, want 401", noCookieRec.Code)
	}

	// Promote user role in store; refresh must issue access token with updated role and rotate refresh cookie.
	store.mu.Lock()
	updatedUser := store.byID[userID]
	updatedUser.Role = RoleAdmin
	store.byID[userID] = updatedUser
	store.byEmail[updatedUser.Email] = updatedUser
	store.mu.Unlock()

	refreshReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", nil)
	refreshReq.AddCookie(&http.Cookie{Name: RefreshCookieName, Value: pair.RefreshToken})
	refreshRec := httptest.NewRecorder()
	h.Refresh(refreshRec, refreshReq)
	if refreshRec.Code != http.StatusOK {
		t.Fatalf("active refresh status = %d, want 200; body=%s", refreshRec.Code, refreshRec.Body.String())
	}
	var resp tokenResponse
	if err := json.Unmarshal(refreshRec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode refresh response: %v", err)
	}
	if resp.User.Role != RoleAdmin {
		t.Fatalf("refreshed user role = %q, want %q", resp.User.Role, RoleAdmin)
	}
	refreshedClaims, err := svc.ParseAccessToken(resp.AccessToken)
	if err != nil || refreshedClaims.Role != RoleAdmin {
		t.Fatalf("refreshed access token role = %q, err = %v", refreshedClaims.Role, err)
	}

	var rotatedCookie *http.Cookie
	for _, c := range refreshRec.Result().Cookies() {
		if c.Name == RefreshCookieName {
			rotatedCookie = c
			break
		}
	}
	if rotatedCookie == nil || rotatedCookie.Value == pair.RefreshToken {
		t.Fatalf("expected rotated refresh cookie, got %+v", rotatedCookie)
	}

	// Old refresh token was revoked during rotation -> 401.
	reusedReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", nil)
	reusedReq.AddCookie(&http.Cookie{Name: RefreshCookieName, Value: pair.RefreshToken})
	reusedRec := httptest.NewRecorder()
	h.Refresh(reusedRec, reusedReq)
	if reusedRec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked refresh token status = %d, want 401", reusedRec.Code)
	}

	// Deactivate user -> rotated refresh token returns 401.
	store.mu.Lock()
	deactivated := store.byID[userID]
	deactivated.IsActive = false
	store.byID[userID] = deactivated
	store.byEmail[deactivated.Email] = deactivated
	store.mu.Unlock()

	deactReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", nil)
	deactReq.AddCookie(rotatedCookie)
	deactRec := httptest.NewRecorder()
	h.Refresh(deactRec, deactReq)
	if deactRec.Code != http.StatusUnauthorized {
		t.Fatalf("deactivated user refresh status = %d, want 401", deactRec.Code)
	}

	// Logout with Bearer access token invalidates prior access JWT via auth:user_invalid_before.
	meHandler := mw.Authenticate(http.HandlerFunc(h.Me))
	beforeLogoutReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	beforeLogoutReq.Header.Set("Authorization", "Bearer "+resp.AccessToken)
	beforeLogoutRec := httptest.NewRecorder()
	meHandler.ServeHTTP(beforeLogoutRec, beforeLogoutReq)
	if beforeLogoutRec.Code != http.StatusOK {
		t.Fatalf("/me before logout status = %d, want 200", beforeLogoutRec.Code)
	}

	logoutReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	logoutReq.Header.Set("Authorization", "Bearer "+resp.AccessToken)
	logoutRec := httptest.NewRecorder()
	h.Logout(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("/logout status = %d, want 200", logoutRec.Code)
	}

	afterLogoutReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	afterLogoutReq.Header.Set("Authorization", "Bearer "+resp.AccessToken)
	afterLogoutRec := httptest.NewRecorder()
	meHandler.ServeHTTP(afterLogoutRec, afterLogoutReq)
	if afterLogoutRec.Code != http.StatusUnauthorized {
		t.Fatalf("/me after logout status = %d, want 401", afterLogoutRec.Code)
	}
}

func TestAuthHandlerAndStoreErrorPaths(t *testing.T) {
	store := newMemUserStore(User{
		ID:           uuid.New(),
		Email:        "inactive@example.com",
		PasswordHash: mustHash(t, "SecretPass123!"),
		Role:         RoleViewer,
		IsActive:     false,
	})
	svc := NewService(platform.Config{JWTSecret: "0123456789abcdef0123456789abcdef"}, store, nil, nil)
	h := NewHandler(svc)
	mw := NewMiddleware(svc)

	// Bad JSON login -> 400.
	badRec := httptest.NewRecorder()
	h.Login(badRec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewBufferString("{")))
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("bad JSON login = %d, want 400", badRec.Code)
	}

	// Inactive user login -> 403.
	inactBody, _ := json.Marshal(loginRequest{Email: "inactive@example.com", Password: "SecretPass123!"})
	inactRec := httptest.NewRecorder()
	h.Login(inactRec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(inactBody)))
	if inactRec.Code != http.StatusForbidden {
		t.Fatalf("inactive user login = %d, want 403", inactRec.Code)
	}

	// Me without claims -> 401.
	meRec := httptest.NewRecorder()
	h.Me(meRec, httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil))
	if meRec.Code != http.StatusUnauthorized {
		t.Fatalf("Me without claims = %d, want 401", meRec.Code)
	}

	// Middleware RequireRole method wrapper without claims -> 401.
	roleRec := httptest.NewRecorder()
	mw.RequireRole(RoleAdmin)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(roleRec, httptest.NewRequest(http.MethodGet, "/", nil))
	if roleRec.Code != http.StatusUnauthorized {
		t.Fatalf("RequireRole without claims = %d, want 401", roleRec.Code)
	}

	// PGUserStore nil pool error paths.
	pg := NewPGUserStore(nil)
	if _, err := pg.GetByEmail(context.Background(), "a@b.c"); err == nil {
		t.Fatal("PGUserStore(nil).GetByEmail expected error")
	}
	if _, err := pg.GetByID(context.Background(), uuid.New()); err == nil {
		t.Fatal("PGUserStore(nil).GetByID expected error")
	}

	// Token type confusion, nil store, and demo user refresh paths.
	demoSvc := NewService(platform.Config{JWTSecret: "0123456789abcdef0123456789abcdef", DemoMode: true}, nil, nil, nil)
	demoPair, _, err := demoSvc.DemoLogin(context.Background())
	if err != nil {
		t.Fatalf("DemoLogin(nil user store): %v", err)
	}
	if _, err := demoSvc.ParseAccessToken(demoPair.RefreshToken); err == nil {
		t.Fatal("expected ParseAccessToken to reject refresh token")
	}
	if _, _, err := demoSvc.Refresh(context.Background(), demoPair.RefreshToken); err != nil {
		t.Fatalf("demo user Refresh failed: %v", err)
	}
	if _, _, err := svc.Login(context.Background(), "", ""); err == nil {
		t.Fatal("empty credentials Login expected error")
	}
	if _, _, err := NewService(platform.Config{JWTSecret: "0123456789abcdef0123456789abcdef"}, nil, nil, nil).Login(context.Background(), "a@b.c", "pw"); err == nil {
		t.Fatal("nil user store Login expected error")
	}

	// Wrong signing alg rejected.
	noneTok := jwt.NewWithClaims(jwt.SigningMethodNone, Claims{Email: "a@b.c", Role: RoleAdmin, TokenType: TokenTypeAccess})
	noneStr, _ := noneTok.SignedString(jwt.UnsafeAllowNoneSignatureType)
	if _, err := svc.ParseAccessToken(noneStr); err == nil {
		t.Fatal("expected alg=none token to be rejected")
	}
}

func TestPGUserStoreIntegration(t *testing.T) {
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

	email := "auth-pg-" + uuid.NewString() + "@example.com"
	var id uuid.UUID
	if err := pool.QueryRow(ctx, `
		INSERT INTO users (email, password_hash, role)
		VALUES ($1, $2, 'operator')
		RETURNING id
	`, email, mustHash(t, "Secret123!")).Scan(&id); err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id)
	})

	store := NewPGUserStore(pool)
	byEmail, err := store.GetByEmail(ctx, email)
	if err != nil || byEmail.ID != id || byEmail.Role != RoleOperator {
		t.Fatalf("GetByEmail = %+v, err=%v", byEmail, err)
	}
	byID, err := store.GetByID(ctx, id)
	if err != nil || byID.Email != email {
		t.Fatalf("GetByID = %+v, err=%v", byID, err)
	}
	if _, err := store.GetByEmail(ctx, "missing-"+uuid.NewString()+"@example.com"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("GetByEmail missing err = %v, want ErrUserNotFound", err)
	}
	if _, err := store.GetByID(ctx, uuid.New()); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("GetByID missing err = %v, want ErrUserNotFound", err)
	}
}
