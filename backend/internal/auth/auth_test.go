package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"github.com/serverpulse/backend/internal/audit"
	"github.com/serverpulse/backend/internal/platform"
)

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
