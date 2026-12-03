package demo

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/serverpulse/backend/internal/actions"
	"github.com/serverpulse/backend/internal/alerts"
	"github.com/serverpulse/backend/internal/auth"
	"github.com/serverpulse/backend/internal/platform"
	"github.com/serverpulse/backend/internal/servers"
)

func TestDemoSeederIdempotencyAndHistory(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	store := NewMemorySeederStore()

	// Run Seed twice to prove strict idempotency.
	if err := Seed(ctx, store, now); err != nil {
		t.Fatalf("first Seed failed: %v", err)
	}
	if err := Seed(ctx, store, now); err != nil {
		t.Fatalf("second Seed failed: %v", err)
	}

	// 1. Assert exactly 3 demo users: admin, operator, viewer.
	if len(store.Users) != 3 {
		t.Fatalf("expected 3 demo users, got %d", len(store.Users))
	}
	expectedRoles := map[string]string{
		"admin@demo.local":    auth.RoleAdmin,
		"operator@demo.local": auth.RoleOperator,
		"viewer@demo.local":   auth.RoleViewer,
	}
	var operatorID uuid.UUID
	for email, wantRole := range expectedRoles {
		u, ok := store.Users[email]
		if !ok {
			t.Fatalf("missing demo user %s", email)
		}
		if u.Role != wantRole {
			t.Errorf("user %s role = %q, want %q", email, u.Role, wantRole)
		}
		if u.PasswordHash == "" {
			t.Errorf("user %s has empty password hash", email)
		}
		if email == "operator@demo.local" {
			operatorID = u.ID
		}
	}

	// 2. Assert 6 virtual servers + 6 agents with deterministic secrets.
	if len(store.Servers) != 6 {
		t.Fatalf("expected 6 virtual servers, got %d", len(store.Servers))
	}
	if len(store.Agents) != 6 {
		t.Fatalf("expected 6 agents, got %d", len(store.Agents))
	}
	expectedServers := []string{
		"prod-api-01",
		"prod-db-01",
		"prod-worker-01",
		"staging-web-01",
		"staging-api-01",
		"dev-cache-01",
	}
	serverByName := make(map[string]servers.Server, 6)
	for _, srv := range store.Servers {
		serverByName[srv.Name] = srv
	}
	for _, name := range expectedServers {
		srv, ok := serverByName[name]
		if !ok {
			t.Fatalf("missing virtual server %q", name)
		}
		if srv.Status != servers.StatusOnline {
			t.Errorf("server %q status = %q, want online", name, srv.Status)
		}
		ag, ok := store.Agents[srv.ID]
		if !ok {
			t.Fatalf("missing agent for server %q", name)
		}
		wantHash := servers.HashSecret("demo-secret-" + name)
		if ag.SecretHash != wantHash {
			t.Errorf("agent secret hash mismatch for %q", name)
		}
	}

	// 3. Assert 7 days of historical metrics per server (no duplication on second run).
	for _, name := range expectedServers {
		srv := serverByName[name]
		samples := store.Metrics[srv.ID]
		if len(samples) < 200 {
			t.Fatalf("server %q expected >= 200 historical samples, got %d", name, len(samples))
		}
		first := samples[0].Time
		last := samples[len(samples)-1].Time
		span := last.Sub(first)
		if span < 6*24*time.Hour+23*time.Hour {
			t.Errorf("server %q history span = %v, want ~7 days", name, span)
		}
	}

	// 4. Verify prod-api-01 recent CPU spike triggers 3-sigma anomaly detection.
	prodAPI := serverByName["prod-api-01"]
	apiSamples := store.Metrics[prodAPI.ID]
	var lastHourCPU []float64
	cutoff := now.Add(-1 * time.Hour)
	for _, sm := range apiSamples {
		if !sm.Time.Before(cutoff) {
			lastHourCPU = append(lastHourCPU, sm.CPU)
		}
	}
	if len(lastHourCPU) < alerts.AnomalyMinBaselinePoints+1 {
		t.Fatalf("prod-api-01 expected >= %d 1h samples, got %d", alerts.AnomalyMinBaselinePoints+1, len(lastHourCPU))
	}
	isAnomaly, zScore := alerts.DetectAnomaly(lastHourCPU[:len(lastHourCPU)-1], lastHourCPU[len(lastHourCPU)-1], alerts.AnomalyMinFloorCPURAM)
	if !isAnomaly {
		t.Errorf("expected prod-api-01 recent CPU spike to trigger anomaly (z=%.2f)", zScore)
	}

	// 5. Verify prod-db-01 steady upward disk slope triggers disk ETA < 7 days.
	prodDB := serverByName["prod-db-01"]
	dbSamples := store.Metrics[prodDB.ID]
	var dbDiskPts []alerts.DiskPoint
	cutoff24h := now.Add(-24 * time.Hour)
	for _, sm := range dbSamples {
		if !sm.Time.Before(cutoff24h) {
			dbDiskPts = append(dbDiskPts, alerts.DiskPoint{Time: sm.Time, DiskPercent: sm.Disk})
		}
	}
	etaDays, slope := alerts.PredictDiskExhaustion(dbDiskPts)
	if etaDays == nil {
		t.Fatalf("expected non-nil disk ETA for prod-db-01 (slope=%.4f)", slope)
	}
	if *etaDays >= 7.0 || *etaDays <= 0 {
		t.Errorf("expected prod-db-01 disk ETA in (0, 7) days, got %.2f (slope=%.2f%%/day)", *etaDays, slope)
	}

	// 6. Verify continuous aggregate refresh was called.
	if store.RefreshCount < 1 {
		t.Errorf("expected metrics_1m continuous aggregate refresh to be invoked")
	}

	// 7. Verify alert rules and active firing alerts were seeded without duplication.
	if len(store.AlertRules) < 3 {
		t.Errorf("expected >= 3 alert rules, got %d", len(store.AlertRules))
	}
	if len(store.Alerts) < 1 || len(store.Alerts) > 2 {
		t.Errorf("expected 1-2 active firing alerts, got %d", len(store.Alerts))
	}
	for _, a := range store.Alerts {
		if a.Status != alerts.StatusFiring {
			t.Errorf("seeded alert %s status = %q, want firing", a.ID, a.Status)
		}
	}

	// 8. Verify 1 pending_approval risky task on prod-api-01 requested by operator@demo.local.
	if len(store.Tasks) != 1 {
		t.Fatalf("expected 1 pending_approval task, got %d", len(store.Tasks))
	}
	for _, tk := range store.Tasks {
		if tk.ServerID != prodAPI.ID {
			t.Errorf("task server_id = %s, want prod-api-01 (%s)", tk.ServerID, prodAPI.ID)
		}
		if tk.Status != actions.StatusPendingApproval {
			t.Errorf("task status = %q, want %q", tk.Status, actions.StatusPendingApproval)
		}
		if !tk.RequiresApproval {
			t.Errorf("task requires_approval = false, want true")
		}
		if !actions.IsRiskyAction(tk.Action) {
			t.Errorf("task action %q is not a risky action", tk.Action)
		}
		if tk.RequestedBy == nil || *tk.RequestedBy != operatorID {
			t.Errorf("task requested_by = %v, want operator@demo.local (%s)", tk.RequestedBy, operatorID)
		}
	}
}

func TestSeedIfEnabledSkipsWhenDisabled(t *testing.T) {
	t.Setenv("DEMO_MODE", "false")
	if err := SeedIfEnabled(context.Background(), nil); err != nil {
		t.Fatalf("expected nil error when DEMO_MODE=false, got %v", err)
	}

	t.Setenv("DEMO_MODE", "")
	if err := SeedIfEnabled(context.Background(), nil); err != nil {
		t.Fatalf("expected nil error when DEMO_MODE is empty, got %v", err)
	}

	t.Setenv("DEMO_MODE", "not-a-bool")
	if err := SeedIfEnabled(context.Background(), nil); err == nil {
		t.Fatalf("expected error for invalid DEMO_MODE")
	}

	t.Setenv("DEMO_MODE", "true")
	if err := SeedIfEnabled(context.Background(), nil); err == nil {
		t.Fatalf("expected error for nil pool when DEMO_MODE=true")
	}

	if ids := DemoServerIDs(); len(ids) != 6 {
		t.Errorf("DemoServerIDs() len = %d, want 6", len(ids))
	}
}

func TestSeedIfEnabledPostgresIntegration(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping TimescaleDB integration test")
	}

	t.Setenv("DEMO_MODE", "true")
	ctx := context.Background()
	pool, err := platform.NewDB(ctx, dsn)
	if err != nil {
		t.Fatalf("connect db: %v", err)
	}
	defer pool.Close()

	if err := platform.RunMigrations(ctx, pool); err != nil {
		t.Fatalf("run migrations: %v", err)
	}

	if err := SeedIfEnabled(ctx, pool); err != nil {
		t.Fatalf("first SeedIfEnabled failed: %v", err)
	}
	if err := SeedIfEnabled(ctx, pool); err != nil {
		t.Fatalf("second SeedIfEnabled failed: %v", err)
	}

	var userCount, serverCount, aggCount, taskCount int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM users WHERE email LIKE '%@demo.local'`).Scan(&userCount); err != nil {
		t.Fatalf("count demo users: %v", err)
	}
	if userCount != 3 {
		t.Errorf("demo users count = %d, want 3", userCount)
	}
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM servers WHERE id = ANY($1)`, DemoServerIDs()).Scan(&serverCount); err != nil {
		t.Fatalf("count demo servers: %v", err)
	}
	if serverCount != 6 {
		t.Errorf("demo servers count = %d, want 6", serverCount)
	}
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM metrics_1m WHERE server_id = ANY($1)`, DemoServerIDs()).Scan(&aggCount); err != nil {
		t.Fatalf("count metrics_1m: %v", err)
	}
	if aggCount == 0 {
		t.Errorf("expected refreshed metrics_1m rows > 0")
	}
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM tasks WHERE id = $1 AND status = 'pending_approval'`, DemoPendingTaskID).Scan(&taskCount); err != nil {
		t.Fatalf("count pending task: %v", err)
	}
	if taskCount != 1 {
		t.Errorf("pending task count = %d, want 1", taskCount)
	}
}
