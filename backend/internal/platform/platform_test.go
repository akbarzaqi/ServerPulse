package platform

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
)

type stubPinger struct {
	err error
}

func (s stubPinger) Ping(_ context.Context) error {
	return s.err
}

func TestLoadConfigDefaults(t *testing.T) {
	for _, key := range []string{
		"PORT",
		"DATABASE_URL",
		"REDIS_ADDR",
		"REDIS_PASSWORD",
		"JWT_SECRET",
		"DEMO_MODE",
		"OFFLINE_TIMEOUT",
		"RAW_RETENTION_DAYS",
		"AGG_RETENTION_DAYS",
		"TRUSTED_PROXIES",
	} {
		t.Setenv(key, "")
	}
	t.Setenv("DEMO_MODE", "true")

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig() returned unexpected error: %v", err)
	}

	if cfg.Port != "8080" {
		t.Errorf("Port = %q, want %q", cfg.Port, "8080")
	}
	if cfg.RedisAddr != "localhost:6379" {
		t.Errorf("RedisAddr = %q, want %q", cfg.RedisAddr, "localhost:6379")
	}
	if cfg.JWTSecret != DefaultDemoJWTSecret {
		t.Errorf("JWTSecret = %q, want default demo secret", cfg.JWTSecret)
	}
	if cfg.OfflineTimeout != 30*time.Second {
		t.Errorf("OfflineTimeout = %v, want %v", cfg.OfflineTimeout, 30*time.Second)
	}
	if cfg.RawRetentionDays != 7 {
		t.Errorf("RawRetentionDays = %d, want %d", cfg.RawRetentionDays, 7)
	}
	if cfg.AggRetentionDays != 30 {
		t.Errorf("AggRetentionDays = %d, want %d", cfg.AggRetentionDays, 30)
	}
	if !cfg.DemoMode {
		t.Errorf("DemoMode = false, want true")
	}
}

func TestLoadConfigJWTSecretValidation(t *testing.T) {
	baseEnv := func(t *testing.T) {
		t.Helper()
		for _, key := range []string{"DEMO_MODE", "JWT_SECRET", "OFFLINE_TIMEOUT", "RAW_RETENTION_DAYS", "AGG_RETENTION_DAYS", "TRUSTED_PROXIES"} {
			t.Setenv(key, "")
		}
	}

	t.Run("rejects empty JWT_SECRET when DEMO_MODE=false", func(t *testing.T) {
		baseEnv(t)
		t.Setenv("DEMO_MODE", "false")
		if _, err := LoadConfig(); err == nil {
			t.Fatal("expected error for empty JWT_SECRET when DEMO_MODE=false")
		}
	})

	t.Run("rejects default insecure JWT_SECRET when DEMO_MODE=false", func(t *testing.T) {
		baseEnv(t)
		t.Setenv("DEMO_MODE", "false")
		t.Setenv("JWT_SECRET", DefaultDemoJWTSecret)
		if _, err := LoadConfig(); err == nil {
			t.Fatal("expected error for insecure default JWT_SECRET when DEMO_MODE=false")
		}
	})

	t.Run("rejects short JWT_SECRET (< 32 bytes) when DEMO_MODE=false", func(t *testing.T) {
		baseEnv(t)
		t.Setenv("DEMO_MODE", "false")
		t.Setenv("JWT_SECRET", "too-short-secret-31-bytes-12345")
		if _, err := LoadConfig(); err == nil {
			t.Fatal("expected error for <32 byte JWT_SECRET when DEMO_MODE=false")
		}
	})

	t.Run("accepts >= 32 byte JWT_SECRET and parses TRUSTED_PROXIES", func(t *testing.T) {
		baseEnv(t)
		t.Setenv("DEMO_MODE", "false")
		t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
		t.Setenv("TRUSTED_PROXIES", "127.0.0.1, 10.0.0.0/8")
		t.Setenv("OFFLINE_TIMEOUT", "45s")
		t.Setenv("RAW_RETENTION_DAYS", "14")
		t.Setenv("AGG_RETENTION_DAYS", "60")

		cfg, err := LoadConfig()
		if err != nil {
			t.Fatalf("LoadConfig() error = %v", err)
		}
		if len(cfg.TrustedProxies) != 2 {
			t.Fatalf("TrustedProxies len = %d, want 2", len(cfg.TrustedProxies))
		}
		if cfg.OfflineTimeout != 45*time.Second || cfg.RawRetentionDays != 14 || cfg.AggRetentionDays != 60 {
			t.Fatalf("unexpected parsed config: %+v", cfg)
		}
	})
}

func TestLoadConfigInvalidEnv(t *testing.T) {
	cases := []struct {
		key string
		val string
	}{
		{"DEMO_MODE", "notabool"},
		{"OFFLINE_TIMEOUT", "not-a-duration"},
		{"OFFLINE_TIMEOUT", "0s"},
		{"RAW_RETENTION_DAYS", "0"},
		{"AGG_RETENTION_DAYS", "-5"},
		{"TRUSTED_PROXIES", "not-an-ip"},
	}
	for _, tc := range cases {
		t.Run(tc.key+"="+tc.val, func(t *testing.T) {
			t.Setenv("DEMO_MODE", "true")
			t.Setenv("OFFLINE_TIMEOUT", "")
			t.Setenv("RAW_RETENTION_DAYS", "")
			t.Setenv("AGG_RETENTION_DAYS", "")
			t.Setenv("TRUSTED_PROXIES", "")
			t.Setenv(tc.key, tc.val)
			if _, err := LoadConfig(); err == nil {
				t.Fatalf("LoadConfig() expected error for %s=%q, got nil", tc.key, tc.val)
			}
		})
	}
}

func TestRateLimitMiddlewareTrustedProxies(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := NewRedis(mr.Addr(), "")
	defer rdb.Close()

	proxies, err := ParseTrustedProxies("10.0.0.0/8, 127.0.0.1")
	if err != nil {
		t.Fatalf("ParseTrustedProxies: %v", err)
	}

	mw := RateLimitMiddleware(rdb, 1, time.Minute, proxies...)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Trusted proxy forwards real client IP in X-Forwarded-For (with an attacker-prepended IP + chained proxy).
	req1 := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	req1.RemoteAddr = "10.0.0.5:4321"
	req1.Header.Set("X-Forwarded-For", "198.51.100.77, 203.0.113.10, 10.0.0.2")
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("first trusted proxy request = %d, want 200", rec1.Code)
	}

	// Same real client IP (203.0.113.10) even with different prepended spoof must hit the same bucket -> 429.
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	req2.RemoteAddr = "127.0.0.1:9999"
	req2.Header.Set("X-Forwarded-For", "198.51.100.88, 203.0.113.10")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusTooManyRequests {
		t.Fatalf("second request from same forwarded client = %d, want 429", rec2.Code)
	}

	// Different real client via X-Real-IP from trusted proxy gets its own bucket -> 200.
	req3 := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	req3.RemoteAddr = "10.0.0.5:4321"
	req3.Header.Set("X-Real-IP", "203.0.113.20")
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("different X-Real-IP from trusted proxy = %d, want 200", rec3.Code)
	}

	// Untrusted peer attempting X-Real-IP spoofing is keyed by RemoteAddr.
	req4 := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	req4.RemoteAddr = "192.0.2.99:5555"
	req4.Header.Set("X-Real-IP", "203.0.113.30")
	rec4 := httptest.NewRecorder()
	handler.ServeHTTP(rec4, req4)
	if rec4.Code != http.StatusOK {
		t.Fatalf("first untrusted peer request = %d, want 200", rec4.Code)
	}
	req5 := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	req5.RemoteAddr = "192.0.2.99:5556"
	req5.Header.Set("X-Real-IP", "203.0.113.31")
	rec5 := httptest.NewRecorder()
	handler.ServeHTTP(rec5, req5)
	// Nil redis or non-positive limit/window bypasses without error; closed redis fails open.
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	for _, mwBypass := range []func(http.Handler) http.Handler{
		RateLimitMiddleware(nil, 5, time.Minute),
		RateLimitMiddleware(rdb, 0, time.Minute),
	} {
		rec := httptest.NewRecorder()
		mwBypass(ok).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("bypass middleware = %d, want 200", rec.Code)
		}
	}
	mr.Close()
	recErr := httptest.NewRecorder()
	handler.ServeHTTP(recErr, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil))
	if recErr.Code != http.StatusOK {
		t.Fatalf("closed redis fail-open = %d, want 200", recErr.Code)
	}
}

func TestDBHelpersOffline(t *testing.T) {
	if err := RunMigrations(context.Background(), nil); err == nil {
		t.Fatal("RunMigrations(nil) expected error")
	}
	if _, err := NewDB(context.Background(), "postgres://invalid:5432/nope?sslmode=disable&connect_timeout=1"); err == nil {
		t.Fatal("NewDB unreachable expected error")
	}
	stmts := splitSQLStatements("SELECT 'a''b'; SELECT 1;")
	if len(stmts) != 2 {
		t.Fatalf("expected 2 statements, got %v", stmts)
	}
}

func TestPlatformPostgresIntegration(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping Postgres integration test")
	}

	ctx := context.Background()
	pool, err := NewDB(ctx, dsn)
	if err != nil {
		t.Fatalf("NewDB: %v", err)
	}
	defer pool.Close()

	if err := RunMigrations(ctx, pool); err != nil {
		t.Fatalf("RunMigrations(1st): %v", err)
	}
	if err := RunMigrations(ctx, pool); err != nil {
		t.Fatalf("RunMigrations(2nd): %v", err)
	}

	mr := miniredis.RunT(t)
	rdb := NewRedis(mr.Addr(), "")
	defer func() { _ = rdb.Close() }()

	h := HealthHandler(pool, rdb)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("HealthHandler with live DB = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
}

func TestRateLimitMiddleware(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := NewRedis(mr.Addr(), "")
	defer rdb.Close()

	const limit = 3
	mw := RateLimitMiddleware(rdb, limit, time.Minute)
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	for i := 1; i <= limit; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
		req.RemoteAddr = "192.0.2.10:12345"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("request %d/%d: status = %d, want %d", i, limit, rec.Code, http.StatusOK)
		}
	}

	// (limit + 1)th request must be rejected with 429 Too Many Requests.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	req.RemoteAddr = "192.0.2.10:12345"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("request %d: status = %d, want %d", limit+1, rec.Code, http.StatusTooManyRequests)
	}

	// Spoofing X-Forwarded-For must NOT bypass the rate limit.
	spoofReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	spoofReq.RemoteAddr = "192.0.2.10:12345"
	spoofReq.Header.Set("X-Forwarded-For", "203.0.113.99")
	spoofRec := httptest.NewRecorder()
	handler.ServeHTTP(spoofRec, spoofReq)

	if spoofRec.Code != http.StatusTooManyRequests {
		t.Fatalf("spoofed X-Forwarded-For request: status = %d, want %d", spoofRec.Code, http.StatusTooManyRequests)
	}

	// Different IP should still be allowed.
	otherReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	otherReq.RemoteAddr = "198.51.100.20:54321"
	otherRec := httptest.NewRecorder()
	handler.ServeHTTP(otherRec, otherReq)

	if otherRec.Code != http.StatusOK {
		t.Fatalf("different IP request: status = %d, want %d", otherRec.Code, http.StatusOK)
	}
}

func TestRateLimitMiddlewareIsolatedInstances(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := NewRedis(mr.Addr(), "")
	defer rdb.Close()

	okHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	loginHandler := RateLimitMiddleware(rdb, 1, time.Minute)(okHandler)
	ingestHandler := RateLimitMiddleware(rdb, 1, time.Minute)(okHandler)

	// Exhaust loginHandler bucket for this IP.
	req1 := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	req1.RemoteAddr = "192.0.2.50:11111"
	rec1 := httptest.NewRecorder()
	loginHandler.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("loginHandler first request: status = %d, want %d", rec1.Code, http.StatusOK)
	}

	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	req2.RemoteAddr = "192.0.2.50:11111"
	rec2 := httptest.NewRecorder()
	loginHandler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusTooManyRequests {
		t.Fatalf("loginHandler second request: status = %d, want %d", rec2.Code, http.StatusTooManyRequests)
	}

	// Same IP hitting a separate RateLimitMiddleware instance must still succeed.
	req3 := httptest.NewRequest(http.MethodPost, "/api/v1/agent/metrics", nil)
	req3.RemoteAddr = "192.0.2.50:11111"
	rec3 := httptest.NewRecorder()
	ingestHandler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("ingestHandler first request: status = %d, want %d", rec3.Code, http.StatusOK)
	}
}

func TestHealthHandler(t *testing.T) {
	t.Run("ok when DB and Redis respond", func(t *testing.T) {
		mr := miniredis.RunT(t)
		rdb := NewRedis(mr.Addr(), "")
		defer rdb.Close()

		h := healthHandler(stubPinger{err: nil}, rdb)
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("failed to decode JSON body: %v", err)
		}
		if body["status"] != "ok" {
			t.Errorf("body[status] = %q, want %q", body["status"], "ok")
		}
	})

	t.Run("503 when DB is unavailable", func(t *testing.T) {
		mr := miniredis.RunT(t)
		rdb := NewRedis(mr.Addr(), "")
		defer rdb.Close()

		h := healthHandler(stubPinger{err: errors.New("db down")}, rdb)
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
		}
	})

	t.Run("503 when Redis is unavailable", func(t *testing.T) {
		mr := miniredis.RunT(t)
		addr := mr.Addr()
		mr.Close()

		rdb := NewRedis(addr, "")
		defer rdb.Close()

		h := healthHandler(stubPinger{err: nil}, rdb)
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
		}
	})

	t.Run("503 when pool is nil via exported HealthHandler", func(t *testing.T) {
		mr := miniredis.RunT(t)
		rdb := NewRedis(mr.Addr(), "")
		defer rdb.Close()

		h := HealthHandler(nil, rdb)
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
		}
	})
}

func TestMetricsHandler(t *testing.T) {
	h := MetricsHandler()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
}

func TestSplitSQLStatementsOnInitMigration(t *testing.T) {
	dir, err := findMigrationsDir()
	if err != nil {
		t.Fatalf("findMigrationsDir() error: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "001_init.sql"))
	if err != nil {
		t.Fatalf("read 001_init.sql: %v", err)
	}

	stmts := splitSQLStatements(string(raw))
	if len(stmts) < 15 {
		t.Fatalf("expected at least 15 SQL statements, got %d", len(stmts))
	}

	foundTriggerFn := false
	for _, s := range stmts {
		if strings.Contains(s, "prevent_audit_log_modification()") && strings.Contains(s, "RAISE EXCEPTION") && strings.Contains(s, "$$ LANGUAGE plpgsql") {
			foundTriggerFn = true
			break
		}
	}
	if !foundTriggerFn {
		t.Fatal("expected $$ dollar-quoted PL/pgSQL trigger function to stay intact as one statement")
	}

	commentSplit := splitSQLStatements("SELECT 1 -- trailing comment\nFROM dual;")
	if len(commentSplit) != 1 || strings.Contains(commentSplit[0], "1FROM") {
		t.Fatalf("comment stripping concatenated adjacent tokens: %q", commentSplit)
	}
}
