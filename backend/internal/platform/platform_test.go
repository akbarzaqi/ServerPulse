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
	} {
		t.Setenv(key, "")
	}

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
	if cfg.OfflineTimeout != 30*time.Second {
		t.Errorf("OfflineTimeout = %v, want %v", cfg.OfflineTimeout, 30*time.Second)
	}
	if cfg.RawRetentionDays != 7 {
		t.Errorf("RawRetentionDays = %d, want %d", cfg.RawRetentionDays, 7)
	}
	if cfg.AggRetentionDays != 30 {
		t.Errorf("AggRetentionDays = %d, want %d", cfg.AggRetentionDays, 30)
	}
	if cfg.DemoMode {
		t.Errorf("DemoMode = true, want false by default")
	}
}

func TestLoadConfigInvalidEnv(t *testing.T) {
	t.Setenv("OFFLINE_TIMEOUT", "not-a-duration")
	if _, err := LoadConfig(); err == nil {
		t.Fatal("LoadConfig() expected error for invalid OFFLINE_TIMEOUT, got nil")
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
