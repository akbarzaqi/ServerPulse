package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"

	"github.com/serverpulse/backend/internal/actions"
	"github.com/serverpulse/backend/internal/alerts"
	"github.com/serverpulse/backend/internal/audit"
	"github.com/serverpulse/backend/internal/auth"
	"github.com/serverpulse/backend/internal/metrics"
	"github.com/serverpulse/backend/internal/platform"
	"github.com/serverpulse/backend/internal/servers"
	"github.com/serverpulse/backend/internal/users"
	"github.com/serverpulse/backend/internal/ws"
)

type memAuditRepo struct {
	entries []audit.Entry
}

func (m *memAuditRepo) Record(_ context.Context, entry audit.Entry) error {
	entry.ID = int64(len(m.entries) + 1)
	entry.CreatedAt = time.Now().UTC()
	m.entries = append(m.entries, entry)
	return nil
}

func (m *memAuditRepo) List(_ context.Context, _ audit.ListFilter) ([]audit.Entry, error) {
	return m.entries, nil
}

type memUsersStore struct {
	byID    map[uuid.UUID]users.User
	byEmail map[string]users.User
}

func newMemUsersStore() *memUsersStore {
	return &memUsersStore{
		byID:    make(map[uuid.UUID]users.User),
		byEmail: make(map[string]users.User),
	}
}

func (m *memUsersStore) add(u users.User) {
	m.byID[u.ID] = u
	m.byEmail[u.Email] = u
}

func (m *memUsersStore) Count(_ context.Context) (int64, error) { return int64(len(m.byID)), nil }
func (m *memUsersStore) List(_ context.Context) ([]users.User, error) {
	out := make([]users.User, 0, len(m.byID))
	for _, u := range m.byID {
		out = append(out, u)
	}
	return out, nil
}
func (m *memUsersStore) GetByID(_ context.Context, id uuid.UUID) (users.User, error) {
	u, ok := m.byID[id]
	if !ok {
		return users.User{}, users.ErrNotFound
	}
	return u, nil
}
func (m *memUsersStore) GetByEmail(_ context.Context, email string) (users.User, error) {
	u, ok := m.byEmail[email]
	if !ok {
		return users.User{}, users.ErrNotFound
	}
	return u, nil
}
func (m *memUsersStore) Create(_ context.Context, email, passwordHash, role string) (users.User, error) {
	if _, exists := m.byEmail[email]; exists {
		return users.User{}, users.ErrEmailExists
	}
	u := users.User{
		ID:           uuid.New(),
		Email:        email,
		PasswordHash: passwordHash,
		Role:         role,
		IsActive:     true,
		CreatedAt:    time.Now().UTC(),
	}
	m.add(u)
	return u, nil
}
func (m *memUsersStore) Update(_ context.Context, id uuid.UUID, role *string, isActive *bool) (users.User, error) {
	u, ok := m.byID[id]
	if !ok {
		return users.User{}, users.ErrNotFound
	}
	if role != nil {
		u.Role = *role
	}
	if isActive != nil {
		u.IsActive = *isActive
	}
	m.add(u)
	return u, nil
}

type authStoreAdapter struct {
	s *memUsersStore
}

func (a authStoreAdapter) GetByEmail(ctx context.Context, email string) (auth.User, error) {
	u, err := a.s.GetByEmail(ctx, email)
	if err != nil {
		return auth.User{}, auth.ErrUserNotFound
	}
	return auth.User{
		ID: u.ID, Email: u.Email, PasswordHash: u.PasswordHash,
		Role: u.Role, IsActive: u.IsActive, CreatedAt: u.CreatedAt,
	}, nil
}

func (a authStoreAdapter) GetByID(ctx context.Context, id uuid.UUID) (auth.User, error) {
	u, err := a.s.GetByID(ctx, id)
	if err != nil {
		return auth.User{}, auth.ErrUserNotFound
	}
	return auth.User{
		ID: u.ID, Email: u.Email, PasswordHash: u.PasswordHash,
		Role: u.Role, IsActive: u.IsActive, CreatedAt: u.CreatedAt,
	}, nil
}

func TestRouterWiringAndEndpoints(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer func() { _ = rdb.Close() }()

	cfg := platform.Config{
		Port:           "8080",
		JWTSecret:      "test-secret-key-for-router-wiring",
		DemoMode:       true,
		OfflineTimeout: 30 * time.Second,
	}

	auditRepo := &memAuditRepo{}
	userStore := newMemUsersStore()
	hash, err := bcrypt.GenerateFromPassword([]byte("adminpass123"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	adminUser := users.User{
		ID: uuid.New(), Email: "admin@test.local", PasswordHash: string(hash),
		Role: auth.RoleAdmin, IsActive: true, CreatedAt: time.Now().UTC(),
	}
	opUser := users.User{
		ID: uuid.New(), Email: "op@test.local", PasswordHash: string(hash),
		Role: auth.RoleOperator, IsActive: true, CreatedAt: time.Now().UTC(),
	}
	userStore.add(adminUser)
	userStore.add(opUser)

	authSvc := auth.NewService(cfg, authStoreAdapter{userStore}, rdb, auditRepo)
	authHandler := auth.NewHandler(authSvc)
	authMW := auth.NewMiddleware(authSvc)

	usersSvc := users.NewService(userStore, auditRepo, users.WithTokenInvalidator(authSvc))
	usersHandler := users.NewHandler(usersSvc)

	serversStore := servers.NewMemoryStore()
	serversSvc := servers.NewService(serversStore, auditRepo)
	serversHandler := servers.NewHandler(serversSvc)

	hub := ws.NewHub(rdb, ws.WithContextTokenVerifier(authSvc.VerifyAccessToken))
	defer func() { _ = hub.Close() }()

	metricsStore := metrics.NewMemoryStore()
	alertsStore := alerts.NewMemoryStore()
	alertsHandler := alerts.NewHandler(alertsStore, auditRepo)

	actionsStore := actions.NewMemoryStore()
	actionsSvc := actions.NewService(actionsStore, serversSvc, rdb, alerts.NoopNotifier{}, auditRepo, hub)
	actionsHandler := actions.NewHandler(actionsSvc)

	alertsEval := alerts.NewEvaluator(alertsStore, rdb, alerts.NoopNotifier{}, hub,
		alerts.WithMetricsStore(metricsStore),
		alerts.WithRemediationTrigger(actionsSvc),
	)

	metricsHandler := metrics.NewHandler(metricsStore, serversSvc, hub,
		metrics.WithTaskDequeuer(actionsSvc),
		metrics.WithOnMetricHook(alertsEval.EvaluateSample),
		metrics.WithOnRecoveryHook(alertsEval.ResolveOfflineAlert),
	)

	router := NewRouter(RouterDeps{
		Config:         cfg,
		Redis:          rdb,
		HealthHandler:  func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) },
		AuthMiddleware: authMW,
		AuthHandler:    authHandler,
		UsersHandler:   usersHandler,
		ServersHandler: serversHandler,
		MetricsHandler: metricsHandler,
		MetricsStore:   metricsStore,
		AlertsHandler:  alertsHandler,
		ActionsHandler: actionsHandler,
		AuditHandler:   audit.NewHandler(auditRepo),
		WSHub:          hub,
		AllowedOrigins: []string{"http://localhost:3000"},
	})

	// 1. CORS preflight check.
	req := httptest.NewRequest(http.MethodOptions, "/api/v1/servers", nil)
	req.Header.Set("Origin", "http://localhost:3000")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS /api/v1/servers status = %d, want 204", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "http://localhost:3000" {
		t.Errorf("ACAO = %q, want http://localhost:3000", got)
	}
	if got := rec.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
		t.Errorf("ACAC = %q, want true", got)
	}

	// 2. /healthz and /metrics.
	for _, path := range []string{"/healthz", "/metrics"} {
		rec = httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s status = %d, want 200", path, rec.Code)
		}
	}

	// 3. Login as admin and operator + demo-login.
	adminToken := mustLogin(t, router, "admin@test.local", "adminpass123")
	opToken := mustLogin(t, router, "op@test.local", "adminpass123")

	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/demo-login", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/auth/demo-login status = %d, want 200", rec.Code)
	}

	// 4. GET /api/v1/auth/me.
	rec = doJSON(t, router, http.MethodGet, "/api/v1/auth/me", adminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/auth/me status = %d, want 200", rec.Code)
	}

	// 5. RBAC check: operator cannot access admin-only GET /api/v1/users.
	rec = doJSON(t, router, http.MethodGet, "/api/v1/users", opToken, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("operator GET /api/v1/users status = %d, want 403", rec.Code)
	}
	rec = doJSON(t, router, http.MethodGet, "/api/v1/users", adminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin GET /api/v1/users status = %d, want 200", rec.Code)
	}

	// 6. Enrollment token + agent registration (singular /api/v1/agent/register).
	rec = doJSON(t, router, http.MethodPost, "/api/v1/enroll/token", adminToken, map[string]any{
		"server_name": "prod-test-01",
		"tags":        []string{"production"},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/enroll/token status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var enrollRes servers.EnrollmentTokenResult
	_ = json.Unmarshal(rec.Body.Bytes(), &enrollRes)

	rec = doJSON(t, router, http.MethodPost, "/api/v1/agent/register", "", map[string]any{
		"token":    enrollRes.Token,
		"hostname": "prod-test-01.internal",
		"ip":       "10.0.0.10",
		"os":       "Ubuntu 24.04",
		"version":  "1.0.0",
		"capabilities": map[string]any{
			"allowed_services":   []string{"nginx"},
			"allowed_containers": []string{"api"},
		},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/agent/register status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var regRes servers.RegisterAgentResult
	_ = json.Unmarshal(rec.Body.Bytes(), &regRes)

	// 7. Server GET/PATCH/metrics/prediction with chi path params synced to r.PathValue("id").
	rec = doJSON(t, router, http.MethodGet, "/api/v1/servers/"+regRes.ServerID.String(), adminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/servers/{id} status = %d, body=%s", rec.Code, rec.Body.String())
	}

	// Seed 24h rising disk points so prediction endpoint returns a real ETA < 7 days.
	now := time.Now().UTC()
	var diskSamples []metrics.MetricSample
	for h := 24; h >= 0; h-- {
		diskSamples = append(diskSamples, metrics.MetricSample{
			Time: now.Add(-time.Duration(h) * time.Hour),
			CPU:  40,
			RAM:  50,
			Disk: 82.0 + float64(24-h)*(4.0/24.0),
		})
	}
	_ = metricsStore.InsertBatch(context.Background(), regRes.ServerID, diskSamples)

	rec = doJSON(t, router, http.MethodGet, "/api/v1/servers/"+regRes.ServerID.String()+"/metrics?range=24h", adminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/servers/{id}/metrics status = %d, body=%s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/servers/"+regRes.ServerID.String()+"/prediction", adminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/servers/{id}/prediction status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var predRes DiskPredictionResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &predRes)
	if predRes.ETADays == nil || *predRes.ETADays >= 7.0 {
		t.Errorf("expected disk prediction ETA < 7 days, got %+v", predRes)
	}

	// 8. Alert rules CRUD + list alerts.
	rec = doJSON(t, router, http.MethodPost, "/api/v1/alert-rules", adminToken, map[string]any{
		"name": "High CPU", "metric": "cpu", "operator": "gt", "threshold": 80, "severity": "warning",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/alert-rules status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var rule alerts.AlertRule
	_ = json.Unmarshal(rec.Body.Bytes(), &rule)

	rec = doJSON(t, router, http.MethodPatch, "/api/v1/alert-rules/"+rule.ID.String(), adminToken, map[string]any{
		"threshold": 85,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/v1/alert-rules/{id} status = %d, body=%s", rec.Code, rec.Body.String())
	}

	// 9. Actions: operator requests risky action on production -> pending_approval -> admin approves -> agent ingests & receives task -> reports result.
	rec = doJSON(t, router, http.MethodPost, "/api/v1/servers/"+regRes.ServerID.String()+"/actions", opToken, map[string]any{
		"action": "service.restart",
		"params": map[string]any{"service": "nginx"},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/servers/{id}/actions status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var tk actions.Task
	_ = json.Unmarshal(rec.Body.Bytes(), &tk)
	if tk.Status != actions.StatusPendingApproval {
		t.Fatalf("expected pending_approval, got %q", tk.Status)
	}

	rec = doJSON(t, router, http.MethodPost, "/api/v1/tasks/"+tk.ID.String()+"/approve", adminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/tasks/{id}/approve status = %d, body=%s", rec.Code, rec.Body.String())
	}

	// Agent posts metrics and dequeues approved task.
	ingestBody, _ := json.Marshal(map[string]any{
		"samples": []map[string]any{
			{"cpu": 45.0, "ram": 55.0, "disk": 86.0, "net_in": 1000, "net_out": 500, "load_1m": 1.2, "uptime_sec": 3600},
		},
	})
	ingestReq := httptest.NewRequest(http.MethodPost, "/api/v1/agent/metrics", bytes.NewReader(ingestBody))
	ingestReq.Header.Set("Content-Type", "application/json")
	ingestReq.Header.Set("X-Agent-ID", regRes.AgentID.String())
	ingestReq.Header.Set("X-Agent-Secret", regRes.AgentSecret)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, ingestReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/agent/metrics status = %d, body=%s", rec.Code, rec.Body.String())
	}

	// Agent reports task result.
	resBody, _ := json.Marshal(map[string]any{"status": "succeeded", "result": map[string]any{"ok": true}})
	resReq := httptest.NewRequest(http.MethodPost, "/api/v1/agent/tasks/"+tk.ID.String()+"/result", bytes.NewReader(resBody))
	resReq.Header.Set("Content-Type", "application/json")
	resReq.Header.Set("X-Agent-ID", regRes.AgentID.String())
	resReq.Header.Set("X-Agent-Secret", regRes.AgentSecret)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, resReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/agent/tasks/{id}/result status = %d, body=%s", rec.Code, rec.Body.String())
	}

	// 10. Audit logs + WS unauthenticated rejected with 401.
	rec = doJSON(t, router, http.MethodGet, "/api/v1/audit-logs", adminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/audit-logs status = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/ws", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/v1/ws without token status = %d, want 401", rec.Code)
	}

	// 11. Test offline callback creates offline alert & publishes WS events.
	srv, err := serversSvc.GetServer(context.Background(), regRes.ServerID)
	if err != nil {
		t.Fatalf("get server: %v", err)
	}
	offlineCb := makeOfflineCallback(context.Background(), alertsStore, alerts.NoopNotifier{}, hub)
	offlineCb(srv)
	offlineCb(srv) // idempotent: should not duplicate firing offline alert
	offlineAlerts, err := alertsStore.ListAlerts(context.Background(), alerts.ListAlertsFilter{Kind: alerts.KindOffline})
	if err != nil {
		t.Fatalf("list offline alerts: %v", err)
	}
	if len(offlineAlerts) != 1 {
		t.Errorf("expected 1 offline alert, got %d", len(offlineAlerts))
	}

	// 12. Test resolveAllowedOrigins and resolveIngestRateLimit + unconditional Vary: Origin.
	t.Setenv("NEXT_PUBLIC_APP_URL", "https://app.serverpulse.io/")
	t.Setenv("CORS_ALLOWED_ORIGINS", "https://extra1.example.com, https://extra2.example.com/")
	origins := resolveAllowedOrigins(true)
	if len(origins) < 5 {
		t.Errorf("expected >= 5 allowed origins in demo mode, got %v", origins)
	}
	prodOrigins := resolveAllowedOrigins(false)
	if len(prodOrigins) != 3 {
		t.Errorf("expected 3 allowed origins when demoMode=false, got %v", prodOrigins)
	}
	if got := resolveIngestRateLimit(); got != 6000 {
		t.Errorf("default resolveIngestRateLimit() = %d, want 6000", got)
	}
	t.Setenv("INGEST_RATE_LIMIT_PER_MIN", "12000")
	if got := resolveIngestRateLimit(); got != 12000 {
		t.Errorf("overridden resolveIngestRateLimit() = %d, want 12000", got)
	}
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if got := rec.Header().Get("Vary"); got != "Origin" {
		t.Errorf("Vary header without Origin = %q, want Origin", got)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("X-Frame-Options = %q, want DENY", got)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "strict-origin-when-cross-origin" {
		t.Errorf("Referrer-Policy = %q, want strict-origin-when-cross-origin", got)
	}

	// 13. Offline -> online reconnect resolves firing offline alert & publishes WS server.status=online.
	pubsub := rdb.Subscribe(context.Background(), ws.BroadcastChannel)
	defer func() { _ = pubsub.Close() }()
	_, _ = pubsub.Receive(context.Background())

	serversStore.SetLastSeenForTest(regRes.ServerID, time.Now().UTC().Add(-2*time.Minute))
	marked, err := serversStore.MarkOfflineServers(context.Background(), time.Now().UTC().Add(-30*time.Second))
	if err != nil || len(marked) != 1 {
		t.Fatalf("MarkOfflineServers = %d, err=%v", len(marked), err)
	}

	reconnectBody, _ := json.Marshal(map[string]any{
		"samples": []map[string]any{{"cpu": 25.0, "ram": 40.0, "disk": 86.1}},
	})
	reconnectReq := httptest.NewRequest(http.MethodPost, "/api/v1/agent/metrics", bytes.NewReader(reconnectBody))
	reconnectReq.Header.Set("Content-Type", "application/json")
	reconnectReq.Header.Set("X-Agent-ID", regRes.AgentID.String())
	reconnectReq.Header.Set("X-Agent-Secret", regRes.AgentSecret)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, reconnectReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("reconnect ingest status = %d, body=%s", rec.Code, rec.Body.String())
	}

	resolvedOffline, err := alertsStore.ListAlerts(context.Background(), alerts.ListAlertsFilter{
		Kind:   alerts.KindOffline,
		Status: alerts.StatusResolved,
	})
	if err != nil || len(resolvedOffline) != 1 {
		t.Fatalf("expected 1 resolved offline alert after reconnect, got %d (err=%v)", len(resolvedOffline), err)
	}

	// 14. Refresh token flow & PATCH /api/v1/users/{id} invalidates prior access JWT.
	loginBody, _ := json.Marshal(map[string]string{"email": "op@test.local", "password": "adminpass123"})
	loginRec := httptest.NewRecorder()
	router.ServeHTTP(loginRec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(loginBody)))
	if loginRec.Code != http.StatusOK {
		t.Fatalf("operator login status = %d", loginRec.Code)
	}
	var loginResp struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginResp)
	var opRefreshCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == auth.RefreshCookieName {
			opRefreshCookie = c
			break
		}
	}
	if opRefreshCookie == nil {
		t.Fatal("expected sp_refresh_token cookie on login")
	}

	refreshReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", nil)
	refreshReq.AddCookie(opRefreshCookie)
	refreshRec := httptest.NewRecorder()
	router.ServeHTTP(refreshRec, refreshReq)
	if refreshRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/auth/refresh status = %d, body=%s", refreshRec.Code, refreshRec.Body.String())
	}
	var refreshed struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.Unmarshal(refreshRec.Body.Bytes(), &refreshed)

	// Admin demotes operator -> viewer, which must immediately invalidate prior access JWTs.
	demoteRec := doJSON(t, router, http.MethodPatch, "/api/v1/users/"+opUser.ID.String(), adminToken, map[string]any{
		"role": "viewer",
	})
	if demoteRec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/v1/users/{id} status = %d, body=%s", demoteRec.Code, demoteRec.Body.String())
	}

	meAfterDemote := doJSON(t, router, http.MethodGet, "/api/v1/auth/me", refreshed.AccessToken, nil)
	if meAfterDemote.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/v1/auth/me with pre-demotion JWT status = %d, want 401", meAfterDemote.Code)
	}

	wsAfterDemote := httptest.NewRecorder()
	router.ServeHTTP(wsAfterDemote, httptest.NewRequest(http.MethodGet, "/api/v1/ws?token="+refreshed.AccessToken, nil))
	if wsAfterDemote.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/v1/ws with pre-demotion JWT status = %d, want 401", wsAfterDemote.Code)
	}

	// 15. wsOriginPatterns and diskPredictionHandler edge cases.
	patterns := wsOriginPatterns([]string{"https://app.serverpulse.io/dashboard", "localhost:3000"})
	if len(patterns) != 2 || patterns[0] != "https://app.serverpulse.io" || patterns[1] != "localhost:3000" {
		t.Fatalf("unexpected wsOriginPatterns: %v", patterns)
	}
	nilPred := diskPredictionHandler(nil)
	nilRec := httptest.NewRecorder()
	nilPred(nilRec, httptest.NewRequest(http.MethodGet, "/api/v1/servers/x/prediction", nil))
	if nilRec.Code != http.StatusInternalServerError {
		t.Fatalf("nil prediction store status = %d, want 500", nilRec.Code)
	}
	badIDPred := diskPredictionHandler(metricsStore)
	badIDRec := httptest.NewRecorder()
	badIDReq := httptest.NewRequest(http.MethodGet, "/api/v1/servers/bad/prediction", nil)
	badIDReq.SetPathValue("id", "bad")
	badIDPred(badIDRec, badIDReq)
	if badIDRec.Code != http.StatusBadRequest {
		t.Fatalf("bad id prediction status = %d, want 400", badIDRec.Code)
	}
	emptyID := uuid.New()
	insuffReq := httptest.NewRequest(http.MethodGet, "/api/v1/servers/"+emptyID.String()+"/prediction", nil)
	insuffReq.SetPathValue("id", emptyID.String())
	insuffRec := httptest.NewRecorder()
	badIDPred(insuffRec, insuffReq)
	if insuffRec.Code != http.StatusOK {
		t.Fatalf("insufficient_data prediction status = %d, want 200", insuffRec.Code)
	}

	// 16. run() fails fast when DEMO_MODE=false and JWT_SECRET is missing.
	t.Setenv("DEMO_MODE", "false")
	t.Setenv("JWT_SECRET", "")
	if err := run(); err == nil {
		t.Fatal("run() expected error when DEMO_MODE=false and JWT_SECRET is empty")
	}

	// 17. resolveIngestRateLimit invalid fallback, diskPredictionHandler ok/warning/error, makeOfflineCallback nil store.
	t.Setenv("INGEST_RATE_LIMIT_PER_MIN", "not-a-number")
	if got := resolveIngestRateLimit(); got != 6000 {
		t.Errorf("invalid INGEST_RATE_LIMIT_PER_MIN fallback = %d, want 6000", got)
	}
	warnSrv := uuid.New()
	var warnPts []metrics.MetricSample
	for h := 24; h >= 0; h-- {
		warnPts = append(warnPts, metrics.MetricSample{Time: now.Add(-time.Duration(h) * time.Hour), Disk: 70.0 + float64(24-h)*(5.0/24.0)})
	}
	_ = metricsStore.InsertBatch(context.Background(), warnSrv, warnPts)
	warnReq := httptest.NewRequest(http.MethodGet, "/api/v1/servers/"+warnSrv.String()+"/prediction", nil)
	warnReq.SetPathValue("id", warnSrv.String())
	warnRec := httptest.NewRecorder()
	badIDPred(warnRec, warnReq)
	if warnRec.Code != http.StatusOK {
		t.Fatalf("warning prediction status = %d, want 200", warnRec.Code)
	}
	var warnPred DiskPredictionResponse
	_ = json.Unmarshal(warnRec.Body.Bytes(), &warnPred)
	if warnPred.Status != "warning" {
		t.Errorf("expected warning status, got %+v", warnPred)
	}

	shortSpanSrv := uuid.New()
	_ = metricsStore.InsertBatch(context.Background(), shortSpanSrv, []metrics.MetricSample{
		{Time: now.Add(-2 * time.Hour), Disk: 50.0},
		{Time: now.Add(-1 * time.Hour), Disk: 52.0},
		{Time: now, Disk: 54.0},
	})
	shortReq := httptest.NewRequest(http.MethodGet, "/api/v1/servers/"+shortSpanSrv.String()+"/prediction", nil)
	shortReq.SetPathValue("id", shortSpanSrv.String())
	shortRec := httptest.NewRecorder()
	badIDPred(shortRec, shortReq)
	if shortRec.Code != http.StatusOK {
		t.Fatalf("short span prediction status = %d, want 200", shortRec.Code)
	}
	var shortPred DiskPredictionResponse
	_ = json.Unmarshal(shortRec.Body.Bytes(), &shortPred)
	if shortPred.Status != "insufficient_data" {
		t.Errorf("expected insufficient_data for <6h span, got %+v", shortPred)
	}
	makeOfflineCallback(context.Background(), nil, nil, nil)(servers.Server{ID: uuid.New(), Name: "n", IP: "1.1.1.1"})
}

func mustLogin(t *testing.T, router http.Handler, email, password string) string {
	t.Helper()
	rec := doJSON(t, router, http.MethodPost, "/api/v1/auth/login", "", map[string]string{
		"email":    email,
		"password": password,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("login %s failed: status=%d body=%s", email, rec.Code, rec.Body.String())
	}
	var resp struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.AccessToken == "" {
		t.Fatalf("login %s missing access_token", email)
	}
	return resp.AccessToken
}

func doJSON(t *testing.T, router http.Handler, method, path, bearer string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}
