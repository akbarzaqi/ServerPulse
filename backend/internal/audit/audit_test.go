package audit

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/serverpulse/backend/internal/platform"
)

// memRepo is an in-memory append-only Repository for offline unit tests.
type memRepo struct {
	mu      sync.Mutex
	entries []Entry
}

func (m *memRepo) Record(_ context.Context, entry Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry.ID = int64(len(m.entries) + 1)
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = time.Now().UTC()
	}
	m.entries = append(m.entries, entry)
	return nil
}

func (m *memRepo) List(_ context.Context, filter ListFilter) ([]Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Entry, 0)
	for i := len(m.entries) - 1; i >= 0; i-- {
		e := m.entries[i]
		if filter.Action != "" && e.Action != filter.Action {
			continue
		}
		if filter.Actor != "" {
			matchActor := e.ActorType == filter.Actor
			if e.UserID != nil && e.UserID.String() == filter.Actor {
				matchActor = true
			}
			if !matchActor {
				continue
			}
		}
		if filter.From != nil && e.CreatedAt.Before(*filter.From) {
			continue
		}
		if filter.To != nil && e.CreatedAt.After(*filter.To) {
			continue
		}
		out = append(out, e)
	}
	return out, nil
}

func TestAuditLogImmutabilityTrigger(t *testing.T) {
	t.Run("migration defines immutability trigger", func(t *testing.T) {
		migrationPath := filepath.Join("..", "..", "migrations", "001_init.sql")
		raw, err := os.ReadFile(migrationPath)
		if err != nil {
			t.Fatalf("read 001_init.sql: %v", err)
		}
		sql := string(raw)
		for _, want := range []string{
			"CREATE OR REPLACE FUNCTION prevent_audit_log_modification()",
			"CREATE OR REPLACE FUNCTION prevent_audit_log_mutation()",
			"RAISE EXCEPTION 'audit_logs is immutable: % operations are not allowed', TG_OP;",
			"CREATE TRIGGER trg_audit_logs_immutable",
			"BEFORE UPDATE OR DELETE ON audit_logs",
			"CREATE TRIGGER trg_audit_logs_no_truncate",
			"BEFORE TRUNCATE ON audit_logs",
		} {
			if !strings.Contains(sql, want) {
				t.Fatalf("001_init.sql missing immutability DDL fragment: %q", want)
			}
		}
	})

	t.Run("postgres rejects UPDATE and DELETE on audit_logs", func(t *testing.T) {
		dsn := os.Getenv("TEST_DATABASE_URL")
		if dsn == "" {
			t.Skip("TEST_DATABASE_URL not set; skipping live Postgres trigger test")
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

		store := NewStore(pool)
		targetID := uuid.New().String()
		if err := store.Record(ctx, Entry{
			ActorType:  "system",
			Action:     "test.immutability",
			TargetType: "test",
			TargetID:   targetID,
			Detail:     map[string]any{"check": true},
		}); err != nil {
			t.Fatalf("store.Record: %v", err)
		}

		var id int64
		if err := pool.QueryRow(ctx, `SELECT id FROM audit_logs WHERE target_id = $1 ORDER BY id DESC LIMIT 1`, targetID).Scan(&id); err != nil {
			t.Fatalf("select inserted audit row: %v", err)
		}

		if _, err := pool.Exec(ctx, `UPDATE audit_logs SET action = 'tampered' WHERE id = $1`, id); err == nil {
			t.Fatal("expected PostgreSQL immutability trigger error on UPDATE, got nil")
		} else if !strings.Contains(err.Error(), "immutable") {
			t.Fatalf("expected immutability error message on UPDATE, got: %v", err)
		}

		if _, err := pool.Exec(ctx, `DELETE FROM audit_logs WHERE id = $1`, id); err == nil {
			t.Fatal("expected PostgreSQL immutability trigger error on DELETE, got nil")
		} else if !strings.Contains(err.Error(), "immutable") {
			t.Fatalf("expected immutability error message on DELETE, got: %v", err)
		}

		if _, err := pool.Exec(ctx, `TRUNCATE audit_logs`); err == nil {
			t.Fatal("expected PostgreSQL immutability trigger error on TRUNCATE, got nil")
		} else if !strings.Contains(err.Error(), "immutable") {
			t.Fatalf("expected immutability error message on TRUNCATE, got: %v", err)
		}

		from := time.Now().UTC().Add(-time.Minute)
		to := time.Now().UTC().Add(time.Minute)
		items, err := store.List(ctx, ListFilter{
			Action: "test.immutability",
			Actor:  "system",
			From:   &from,
			To:     &to,
			Limit:  10,
			Offset: 0,
		})
		if err != nil {
			t.Fatalf("store.List: %v", err)
		}
		found := false
		for _, item := range items {
			if item.ID == id && item.TargetID == targetID {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("store.List did not return inserted audit row id=%d", id)
		}
	})
}

func TestAuditHandlerListAndReadOnly(t *testing.T) {
	repo := &memRepo{}
	var _ Logger = repo // compile-time check that Logger interface matches

	uid := uuid.New()
	t1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

	_ = repo.Record(context.Background(), Entry{
		UserID:     &uid,
		ActorType:  "user",
		Action:     "auth.login",
		TargetType: "user",
		TargetID:   uid.String(),
		Detail:     map[string]any{"ip": "127.0.0.1"},
		CreatedAt:  t1,
	})
	_ = repo.Record(context.Background(), Entry{
		ActorType:  "system",
		Action:     "user.bootstrap_admin",
		TargetType: "user",
		TargetID:   uid.String(),
		CreatedAt:  t2,
	})

	h := NewHandler(repo)

	// Filter by action and actor.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/audit-logs?action=auth.login&actor="+uid.String()+"&from=2026-12-01T00:00:00Z&to=2026-12-01T23:59:59Z", nil)
	rec := httptest.NewRecorder()
	h.List(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /audit-logs status = %d, want %d; body = %s", rec.Code, http.StatusOK, rec.Body.String())
	}

	var resp struct {
		Items []Entry `json:"items"`
		Count int     `json:"count"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Count != 1 || len(resp.Items) != 1 || resp.Items[0].Action != "auth.login" {
		t.Fatalf("unexpected filtered audit items: %+v", resp)
	}

	// Non-GET methods must be rejected (read-only surface).
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		mReq := httptest.NewRequest(method, "/api/v1/audit-logs", nil)
		mRec := httptest.NewRecorder()
		h.List(mRec, mReq)
		if mRec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s /audit-logs status = %d, want %d", method, mRec.Code, http.StatusMethodNotAllowed)
		}
	}

	// Query parameter validation errors & repo error -> 500.
	for _, query := range []string{
		"?from=not-a-time",
		"?to=not-a-time",
		"?limit=0",
		"?offset=-1",
	} {
		rec := httptest.NewRecorder()
		h.List(rec, httptest.NewRequest(http.MethodGet, "/api/v1/audit-logs"+query, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("GET /audit-logs%s status = %d, want 400", query, rec.Code)
		}
	}
	errRepo := failingAuditRepo{}
	errH := NewHandler(errRepo)
	errRec := httptest.NewRecorder()
	errH.List(errRec, httptest.NewRequest(http.MethodGet, "/api/v1/audit-logs?limit=10&offset=0", nil))
	if errRec.Code != http.StatusInternalServerError {
		t.Fatalf("repo error status = %d, want 500", errRec.Code)
	}

	// Store nil pool & validation error paths.
	pg := NewStore(nil)
	if err := pg.Record(context.Background(), Entry{}); err == nil {
		t.Fatal("Store(nil).Record expected error")
	}
	if _, err := pg.List(context.Background(), ListFilter{}); err == nil {
		t.Fatal("Store(nil).List expected error")
	}
}

type failingAuditRepo struct{}

func (failingAuditRepo) Record(context.Context, Entry) error        { return errors.New("boom") }
func (failingAuditRepo) List(context.Context, ListFilter) ([]Entry, error) { return nil, errors.New("boom") }
