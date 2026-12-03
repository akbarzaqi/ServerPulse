package demo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	"github.com/serverpulse/backend/internal/actions"
	"github.com/serverpulse/backend/internal/alerts"
	"github.com/serverpulse/backend/internal/auth"
	"github.com/serverpulse/backend/internal/metrics"
	"github.com/serverpulse/backend/internal/servers"
	"github.com/serverpulse/backend/internal/users"
)

const (
	// DemoPassword is the login password for all seeded demo accounts.
	DemoPassword = "demo123456"
)

var (
	// Deterministic UUIDs for idempotent demo seeding.
	DemoAdminID    = uuid.MustParse("00000000-0000-4000-8000-000000000101")
	DemoOperatorID = uuid.MustParse("00000000-0000-4000-8000-000000000102")
	DemoViewerID   = uuid.MustParse("00000000-0000-4000-8000-000000000103")

	DemoRuleHighCPUID  = uuid.MustParse("30000000-0000-4000-8000-000000000001")
	DemoRuleHighRAMID  = uuid.MustParse("30000000-0000-4000-8000-000000000002")
	DemoRuleCritDiskID = uuid.MustParse("30000000-0000-4000-8000-000000000003")

	DemoAlertAnomalyID = uuid.MustParse("40000000-0000-4000-8000-000000000001")
	DemoAlertDiskID    = uuid.MustParse("40000000-0000-4000-8000-000000000002")

	DemoPendingTaskID = uuid.MustParse("50000000-0000-4000-8000-000000000001")
)

// DemoServerSpec describes a deterministic virtual server seeded in Demo Mode.
type DemoServerSpec struct {
	ServerID     uuid.UUID
	AgentID      uuid.UUID
	Name         string
	Hostname     string
	IP           string
	OS           string
	Tags         []string
	Secret       string
	Capabilities servers.Capabilities
	BaseCPU      float64
	BaseRAM      float64
	BaseDisk     float64
	DiskSlopeDay float64 // %/day growth (positive for prod-db-01)
	RecentSpike  bool
}

// DemoServers returns the 6 deterministic virtual servers used in Demo Mode.
// Deterministic agent IDs and secrets allow `simulator --mode demo` to attach directly.
func DemoServers() []DemoServerSpec {
	return []DemoServerSpec{
		{
			ServerID: uuid.MustParse("10000000-0000-4000-8000-000000000001"),
			AgentID:  uuid.MustParse("20000000-0000-4000-8000-000000000001"),
			Name:     "prod-api-01",
			Hostname: "prod-api-01.demo.internal",
			IP:       "10.10.1.11",
			OS:       "Ubuntu 24.04 LTS",
			Tags:     []string{"production", "api", "us-east"},
			Secret:   "demo-secret-prod-api-01",
			Capabilities: servers.Capabilities{
				AllowedServices:   []string{"nginx", "serverpulse-api", "postgresql"},
				AllowedContainers: []string{"api-gateway", "auth-service"},
			},
			BaseCPU:     42.0,
			BaseRAM:     58.0,
			BaseDisk:    48.0,
			RecentSpike: true,
		},
		{
			ServerID: uuid.MustParse("10000000-0000-4000-8000-000000000002"),
			AgentID:  uuid.MustParse("20000000-0000-4000-8000-000000000002"),
			Name:     "prod-db-01",
			Hostname: "prod-db-01.demo.internal",
			IP:       "10.10.1.12",
			OS:       "Ubuntu 24.04 LTS",
			Tags:     []string{"production", "database", "us-east"},
			Secret:   "demo-secret-prod-db-01",
			Capabilities: servers.Capabilities{
				AllowedServices:   []string{"postgresql", "pgbouncer"},
				AllowedContainers: []string{"timescaledb", "pg-exporter"},
			},
			BaseCPU:      35.0,
			BaseRAM:      72.0,
			BaseDisk:     58.0,
			DiskSlopeDay: 4.0, // 58% -> 86% over 7d => ~3.5d ETA to 100%
		},
		{
			ServerID: uuid.MustParse("10000000-0000-4000-8000-000000000003"),
			AgentID:  uuid.MustParse("20000000-0000-4000-8000-000000000003"),
			Name:     "prod-worker-01",
			Hostname: "prod-worker-01.demo.internal",
			IP:       "10.10.1.13",
			OS:       "Ubuntu 24.04 LTS",
			Tags:     []string{"production", "worker", "us-east"},
			Secret:   "demo-secret-prod-worker-01",
			Capabilities: servers.Capabilities{
				AllowedServices:   []string{"worker-daemon", "redis"},
				AllowedContainers: []string{"job-worker", "scheduler"},
			},
			BaseCPU:  54.0,
			BaseRAM:  61.0,
			BaseDisk: 41.0,
		},
		{
			ServerID: uuid.MustParse("10000000-0000-4000-8000-000000000004"),
			AgentID:  uuid.MustParse("20000000-0000-4000-8000-000000000004"),
			Name:     "staging-web-01",
			Hostname: "staging-web-01.demo.internal",
			IP:       "10.20.1.21",
			OS:       "Debian 12",
			Tags:     []string{"staging", "web"},
			Secret:   "demo-secret-staging-web-01",
			Capabilities: servers.Capabilities{
				AllowedServices:   []string{"nginx", "node-web"},
				AllowedContainers: []string{"web-frontend"},
			},
			BaseCPU:  22.0,
			BaseRAM:  40.0,
			BaseDisk: 36.0,
		},
		{
			ServerID: uuid.MustParse("10000000-0000-4000-8000-000000000005"),
			AgentID:  uuid.MustParse("20000000-0000-4000-8000-000000000005"),
			Name:     "staging-api-01",
			Hostname: "staging-api-01.demo.internal",
			IP:       "10.20.1.22",
			OS:       "Debian 12",
			Tags:     []string{"staging", "api"},
			Secret:   "demo-secret-staging-api-01",
			Capabilities: servers.Capabilities{
				AllowedServices:   []string{"nginx", "serverpulse-api"},
				AllowedContainers: []string{"api-staging"},
			},
			BaseCPU:  28.0,
			BaseRAM:  45.0,
			BaseDisk: 39.0,
		},
		{
			ServerID: uuid.MustParse("10000000-0000-4000-8000-000000000006"),
			AgentID:  uuid.MustParse("20000000-0000-4000-8000-000000000006"),
			Name:     "dev-cache-01",
			Hostname: "dev-cache-01.demo.internal",
			IP:       "10.30.1.31",
			OS:       "Alpine 3.20",
			Tags:     []string{"development", "cache"},
			Secret:   "demo-secret-dev-cache-01",
			Capabilities: servers.Capabilities{
				AllowedServices:   []string{"redis"},
				AllowedContainers: []string{"redis-cache"},
			},
			BaseCPU:  14.0,
			BaseRAM:  32.0,
			BaseDisk: 25.0,
		},
	}
}

// DemoServerIDs returns the deterministic UUIDs of all 6 demo servers.
func DemoServerIDs() []uuid.UUID {
	specs := DemoServers()
	ids := make([]uuid.UUID, len(specs))
	for i, s := range specs {
		ids[i] = s.ServerID
	}
	return ids
}

// SeederStore abstracts persistence operations for idempotent demo seeding.
type SeederStore interface {
	UpsertUser(ctx context.Context, u users.User) error
	UpsertServerAndAgent(ctx context.Context, srv servers.Server, ag servers.Agent) error
	HasMetrics(ctx context.Context, serverID uuid.UUID) (bool, error)
	InsertMetrics(ctx context.Context, serverID uuid.UUID, samples []metrics.MetricSample) error
	RefreshContinuousAggregate(ctx context.Context) error
	UpsertAlertRule(ctx context.Context, rule alerts.AlertRule) error
	UpsertAlert(ctx context.Context, evt alerts.AlertEvent) error
	UpsertTask(ctx context.Context, task actions.Task) error
}

// SeedIfEnabled seeds demo users, 6 virtual servers, 7 days of historical metrics,
// alert rules, active firing alerts, and a pending approval task when DEMO_MODE=true.
func SeedIfEnabled(ctx context.Context, pool *pgxpool.Pool) error {
	raw := os.Getenv("DEMO_MODE")
	if raw == "" {
		return nil
	}
	enabled, err := strconv.ParseBool(raw)
	if err != nil {
		return fmt.Errorf("demo seeder: invalid DEMO_MODE %q: %w", raw, err)
	}
	if !enabled {
		return nil
	}
	if pool == nil {
		return errors.New("demo seeder: nil database pool")
	}

	return Seed(ctx, NewPGSeederStore(pool), time.Now().UTC())
}

// Seed performs completely idempotent demo data seeding against store using now as the reference timestamp.
func Seed(ctx context.Context, store SeederStore, now time.Time) error {
	if store == nil {
		return errors.New("demo seeder: nil store")
	}
	now = now.UTC().Truncate(time.Minute)

	passwordHash, err := bcrypt.GenerateFromPassword([]byte(DemoPassword), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("demo seeder: hash demo password: %w", err)
	}

	// 1. Seed 3 demo users (admin, operator, viewer).
	demoUsers := []users.User{
		{
			ID:           DemoAdminID,
			Email:        "admin@demo.local",
			PasswordHash: string(passwordHash),
			Role:         auth.RoleAdmin,
			IsActive:     true,
			CreatedAt:    now.Add(-7 * 24 * time.Hour),
		},
		{
			ID:           DemoOperatorID,
			Email:        "operator@demo.local",
			PasswordHash: string(passwordHash),
			Role:         auth.RoleOperator,
			IsActive:     true,
			CreatedAt:    now.Add(-7 * 24 * time.Hour),
		},
		{
			ID:           DemoViewerID,
			Email:        "viewer@demo.local",
			PasswordHash: string(passwordHash),
			Role:         auth.RoleViewer,
			IsActive:     true,
			CreatedAt:    now.Add(-7 * 24 * time.Hour),
		},
	}
	for _, u := range demoUsers {
		if err := store.UpsertUser(ctx, u); err != nil {
			return fmt.Errorf("demo seeder: upsert user %s: %w", u.Email, err)
		}
	}

	// 2. Seed 6 virtual servers, agents, and 7 days of synthetic historical metrics.
	specs := DemoServers()
	var prodAPIID, prodDBID uuid.UUID
	for _, spec := range specs {
		lastSeen := now
		caps := spec.Capabilities
		srv := servers.Server{
			ID:           spec.ServerID,
			Name:         spec.Name,
			Hostname:     spec.Hostname,
			IP:           spec.IP,
			OS:           spec.OS,
			Tags:         spec.Tags,
			Status:       servers.StatusOnline,
			LastSeen:     &lastSeen,
			CreatedAt:    now.Add(-7 * 24 * time.Hour),
			Capabilities: &caps,
		}
		ag := servers.Agent{
			ID:           spec.AgentID,
			ServerID:     spec.ServerID,
			SecretHash:   servers.HashSecret(spec.Secret),
			Version:      "1.0.0-demo",
			Capabilities: spec.Capabilities,
			EnrolledAt:   now.Add(-7 * 24 * time.Hour),
		}
		if err := store.UpsertServerAndAgent(ctx, srv, ag); err != nil {
			return fmt.Errorf("demo seeder: upsert server %s: %w", spec.Name, err)
		}

		hasMetrics, err := store.HasMetrics(ctx, spec.ServerID)
		if err != nil {
			return fmt.Errorf("demo seeder: check metrics for %s: %w", spec.Name, err)
		}
		if !hasMetrics {
			samples := GenerateHistory(spec, now)
			if err := store.InsertMetrics(ctx, spec.ServerID, samples); err != nil {
				return fmt.Errorf("demo seeder: insert metrics for %s: %w", spec.Name, err)
			}
		}

		if spec.Name == "prod-api-01" {
			prodAPIID = spec.ServerID
		}
		if spec.Name == "prod-db-01" {
			prodDBID = spec.ServerID
		}
	}

	// 3. Refresh TimescaleDB continuous aggregate metrics_1m.
	if err := store.RefreshContinuousAggregate(ctx); err != nil {
		return fmt.Errorf("demo seeder: refresh continuous aggregate: %w", err)
	}

	// 4. Seed alert rules.
	prodTag := "production"
	rules := []alerts.AlertRule{
		{
			ID:                  DemoRuleHighCPUID,
			Name:                "High CPU on Production",
			TagFilter:           &prodTag,
			Metric:              alerts.MetricCPU,
			Operator:            alerts.OpGT,
			Threshold:           85.0,
			DurationSec:         60,
			CooldownSec:         300,
			Severity:            alerts.SeverityCritical,
			Channel:             alerts.DefaultChannel,
			Enabled:             true,
			AutoRemediateAction: json.RawMessage(`{"action":"service.restart","params":{"service":"nginx"}}`),
			CreatedAt:           now.Add(-7 * 24 * time.Hour),
		},
		{
			ID:          DemoRuleHighRAMID,
			Name:        "High Memory Usage",
			Metric:      alerts.MetricRAM,
			Operator:    alerts.OpGT,
			Threshold:   90.0,
			DurationSec: 120,
			CooldownSec: 300,
			Severity:    alerts.SeverityWarning,
			Channel:     alerts.DefaultChannel,
			Enabled:     true,
			CreatedAt:   now.Add(-7 * 24 * time.Hour),
		},
		{
			ID:          DemoRuleCritDiskID,
			Name:        "Critical Disk Usage",
			Metric:      alerts.MetricDisk,
			Operator:    alerts.OpGTE,
			Threshold:   90.0,
			DurationSec: 0,
			CooldownSec: 600,
			Severity:    alerts.SeverityCritical,
			Channel:     alerts.DefaultChannel,
			Enabled:     true,
			CreatedAt:   now.Add(-7 * 24 * time.Hour),
		},
	}
	for _, r := range rules {
		if err := store.UpsertAlertRule(ctx, r); err != nil {
			return fmt.Errorf("demo seeder: upsert alert rule %s: %w", r.Name, err)
		}
	}

	// 5. Seed 2 active firing alerts (CPU anomaly on prod-api-01 + Disk ETA on prod-db-01).
	activeAlerts := []alerts.AlertEvent{
		{
			ID:          DemoAlertAnomalyID,
			ServerID:    prodAPIID,
			Kind:        alerts.KindAnomaly,
			Severity:    alerts.SeverityWarning,
			Status:      alerts.StatusFiring,
			Fingerprint: fmt.Sprintf("anomaly:%s:%s", alerts.MetricCPU, prodAPIID),
			Message:     "Anomaly detected on cpu: current=94.50 (z-score=18.20)",
			Details: map[string]any{
				"metric":  alerts.MetricCPU,
				"current": 94.5,
				"z_score": 18.2,
			},
			StartedAt: now.Add(-5 * time.Minute),
		},
		{
			ID:          DemoAlertDiskID,
			ServerID:    prodDBID,
			Kind:        alerts.KindDiskPrediction,
			Severity:    alerts.SeverityWarning,
			Status:      alerts.StatusFiring,
			Fingerprint: fmt.Sprintf("disk_prediction:%s", prodDBID),
			Message:     "Disk predicted to reach 100% in 3.50 days (slope=4.00%/day)",
			Details: map[string]any{
				"eta_days":      3.5,
				"slope_per_day": 4.0,
			},
			StartedAt: now.Add(-15 * time.Minute),
		},
	}
	for _, a := range activeAlerts {
		if err := store.UpsertAlert(ctx, a); err != nil {
			return fmt.Errorf("demo seeder: upsert alert %s: %w", a.Fingerprint, err)
		}
	}

	// 6. Seed 1 pending_approval risky task on prod-api-01 requested by operator@demo.local
	// so a reviewer logged in as Demo Admin (admin@demo.local) can immediately Approve or Reject it.
	opID := DemoOperatorID
	pendingTask := actions.Task{
		ID:               DemoPendingTaskID,
		ServerID:         prodAPIID,
		Action:           actions.ActionServiceRestart,
		Params:           map[string]any{"service": "nginx"},
		Status:           actions.StatusPendingApproval,
		RequiresApproval: true,
		RequestedBy:      &opID,
		Source:           actions.SourceManual,
		Attempt:          1,
		CreatedAt:        now.Add(-3 * time.Minute),
		UpdatedAt:        now.Add(-3 * time.Minute),
	}
	if err := store.UpsertTask(ctx, pendingTask); err != nil {
		return fmt.Errorf("demo seeder: upsert pending task: %w", err)
	}

	return nil
}

// GenerateHistory builds 7 days of deterministic synthetic telemetry for a demo server:
// hourly samples from [now-7d, now-2h) and 1-minute samples from [now-2h, now].
func GenerateHistory(spec DemoServerSpec, now time.Time) []metrics.MetricSample {
	now = now.UTC().Truncate(time.Minute)
	start := now.Add(-7 * 24 * time.Hour)
	fineStart := now.Add(-2 * time.Hour)

	samples := make([]metrics.MetricSample, 0, 290)
	// Seed phase offset deterministically from server UUID byte.
	phase := float64(spec.ServerID[15]) * 0.7

	for t := start; t.Before(fineStart); t = t.Add(1 * time.Hour) {
		samples = append(samples, synthSample(spec, start, t, phase, false))
	}
	for t := fineStart; !t.After(now); t = t.Add(1 * time.Minute) {
		isLatest := t.Equal(now)
		samples = append(samples, synthSample(spec, start, t, phase, isLatest))
	}

	return samples
}

func synthSample(spec DemoServerSpec, start, ts time.Time, phase float64, isLatest bool) metrics.MetricSample {
	elapsedDays := ts.Sub(start).Hours() / 24.0
	hourOfDay := float64(ts.Hour()) + float64(ts.Minute())/60.0

	// Diurnal wave: peaks mid-afternoon, troughs overnight.
	diurnal := math.Sin(2.0*math.Pi*(hourOfDay-8.0)/24.0 + phase*0.2)
	ripple := math.Sin(ts.Sub(start).Minutes()*0.17+phase) * 1.8

	cpu := clampPercent(spec.BaseCPU + diurnal*9.5 + ripple)
	ram := clampPercent(spec.BaseRAM + diurnal*4.5 + ripple*0.6)

	var disk float64
	if spec.DiskSlopeDay > 0 {
		disk = clampPercent(spec.BaseDisk + spec.DiskSlopeDay*elapsedDays)
	} else {
		disk = clampPercent(spec.BaseDisk + math.Sin(elapsedDays*0.9+phase)*0.4)
	}

	if spec.RecentSpike && isLatest {
		cpu = 94.5
		ram = clampPercent(spec.BaseRAM + 18.0)
	}

	load1m := math.Max(0.1, (cpu/25.0)+0.25)
	netIn := int64(150_000 + cpu*8_500)
	netOut := int64(120_000 + cpu*6_200)
	uptimeSec := int64(14*86400) + int64(ts.Sub(start).Seconds())

	return metrics.MetricSample{
		Time:      ts,
		ServerID:  spec.ServerID,
		CPU:       math.Round(cpu*100) / 100,
		RAM:       math.Round(ram*100) / 100,
		Disk:      math.Round(disk*100) / 100,
		NetIn:     netIn,
		NetOut:    netOut,
		Load1m:    math.Round(load1m*100) / 100,
		UptimeSec: uptimeSec,
	}
}

func clampPercent(v float64) float64 {
	if v < 1.0 {
		return 1.0
	}
	if v > 99.5 {
		return 99.5
	}
	return v
}

// PGSeederStore implements SeederStore against PostgreSQL/TimescaleDB.
type PGSeederStore struct {
	pool *pgxpool.Pool
}

// NewPGSeederStore creates a PostgreSQL/TimescaleDB-backed SeederStore.
func NewPGSeederStore(pool *pgxpool.Pool) *PGSeederStore {
	return &PGSeederStore{pool: pool}
}

func (s *PGSeederStore) UpsertUser(ctx context.Context, u users.User) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO users (id, email, password_hash, role, is_active, created_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (email) DO NOTHING
	`, u.ID, u.Email, u.PasswordHash, u.Role, u.IsActive, u.CreatedAt.UTC())
	return err
}

func (s *PGSeederStore) UpsertServerAndAgent(ctx context.Context, srv servers.Server, ag servers.Agent) error {
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO servers (id, name, hostname, ip, os, tags, status, last_seen, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (id) DO NOTHING
	`, srv.ID, srv.Name, srv.Hostname, srv.IP, srv.OS, srv.Tags, srv.Status, srv.LastSeen, srv.CreatedAt.UTC()); err != nil {
		return err
	}

	capsJSON, err := json.Marshal(ag.Capabilities)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO agents (id, server_id, secret_hash, version, capabilities, enrolled_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (server_id) DO NOTHING
	`, ag.ID, ag.ServerID, ag.SecretHash, ag.Version, capsJSON, ag.EnrolledAt.UTC())
	return err
}

func (s *PGSeederStore) HasMetrics(ctx context.Context, serverID uuid.UUID) (bool, error) {
	var exists bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM metrics WHERE server_id = $1 LIMIT 1)`, serverID).Scan(&exists)
	return exists, err
}

func (s *PGSeederStore) InsertMetrics(ctx context.Context, serverID uuid.UUID, samples []metrics.MetricSample) error {
	if len(samples) == 0 {
		return nil
	}
	cols := []string{"time", "server_id", "cpu", "ram", "disk", "net_in", "net_out", "load_1m", "uptime_sec"}
	_, err := s.pool.CopyFrom(
		ctx,
		pgx.Identifier{"metrics"},
		cols,
		pgx.CopyFromSlice(len(samples), func(i int) ([]any, error) {
			sm := samples[i]
			return []any{
				sm.Time.UTC(),
				serverID,
				float32(sm.CPU),
				float32(sm.RAM),
				float32(sm.Disk),
				sm.NetIn,
				sm.NetOut,
				float32(sm.Load1m),
				sm.UptimeSec,
			}, nil
		}),
	)
	return err
}

func (s *PGSeederStore) RefreshContinuousAggregate(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `CALL refresh_continuous_aggregate('metrics_1m', NULL, NULL)`)
	return err
}

func (s *PGSeederStore) UpsertAlertRule(ctx context.Context, rule alerts.AlertRule) error {
	var actionArg any
	if len(rule.AutoRemediateAction) > 0 {
		actionArg = []byte(rule.AutoRemediateAction)
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO alert_rules (
			id, name, server_id, tag_filter, metric, operator, threshold,
			duration_sec, cooldown_sec, severity, channel, enabled, auto_remediate_action, created_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		ON CONFLICT (id) DO NOTHING
	`, rule.ID, rule.Name, rule.ServerID, rule.TagFilter, rule.Metric, rule.Operator, rule.Threshold,
		rule.DurationSec, rule.CooldownSec, rule.Severity, rule.Channel, rule.Enabled, actionArg, rule.CreatedAt.UTC())
	return err
}

func (s *PGSeederStore) UpsertAlert(ctx context.Context, evt alerts.AlertEvent) error {
	detailsJSON, err := json.Marshal(evt.Details)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO alerts (
			id, rule_id, server_id, kind, severity, status, fingerprint,
			message, details, started_at, resolved_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		ON CONFLICT (id) DO NOTHING
	`, evt.ID, evt.RuleID, evt.ServerID, evt.Kind, evt.Severity, evt.Status, evt.Fingerprint,
		evt.Message, detailsJSON, evt.StartedAt.UTC(), evt.ResolvedAt)
	return err
}

func (s *PGSeederStore) UpsertTask(ctx context.Context, task actions.Task) error {
	paramsJSON, err := json.Marshal(task.Params)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO tasks (
			id, server_id, action, params, status, requires_approval,
			requested_by, approved_by, source, attempt, created_at, updated_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		ON CONFLICT (id) DO NOTHING
	`, task.ID, task.ServerID, task.Action, paramsJSON, task.Status, task.RequiresApproval,
		task.RequestedBy, task.ApprovedBy, task.Source, task.Attempt, task.CreatedAt.UTC(), task.UpdatedAt.UTC())
	return err
}

// MemorySeederStore is a concurrency-safe in-memory SeederStore for offline unit testing.
type MemorySeederStore struct {
	mu           sync.Mutex
	Users        map[string]users.User
	Servers      map[uuid.UUID]servers.Server
	Agents       map[uuid.UUID]servers.Agent
	Metrics      map[uuid.UUID][]metrics.MetricSample
	AlertRules   map[uuid.UUID]alerts.AlertRule
	Alerts       map[uuid.UUID]alerts.AlertEvent
	Tasks        map[uuid.UUID]actions.Task
	RefreshCount int
}

// NewMemorySeederStore creates an empty in-memory SeederStore.
func NewMemorySeederStore() *MemorySeederStore {
	return &MemorySeederStore{
		Users:      make(map[string]users.User),
		Servers:    make(map[uuid.UUID]servers.Server),
		Agents:     make(map[uuid.UUID]servers.Agent),
		Metrics:    make(map[uuid.UUID][]metrics.MetricSample),
		AlertRules: make(map[uuid.UUID]alerts.AlertRule),
		Alerts:     make(map[uuid.UUID]alerts.AlertEvent),
		Tasks:      make(map[uuid.UUID]actions.Task),
	}
}

func (m *MemorySeederStore) UpsertUser(_ context.Context, u users.User) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.Users[u.Email]; !exists {
		m.Users[u.Email] = u
	}
	return nil
}

func (m *MemorySeederStore) UpsertServerAndAgent(_ context.Context, srv servers.Server, ag servers.Agent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.Servers[srv.ID]; !exists {
		m.Servers[srv.ID] = srv
	}
	if _, exists := m.Agents[srv.ID]; !exists {
		m.Agents[srv.ID] = ag
	}
	return nil
}

func (m *MemorySeederStore) HasMetrics(_ context.Context, serverID uuid.UUID) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.Metrics[serverID]) > 0, nil
}

func (m *MemorySeederStore) InsertMetrics(_ context.Context, serverID uuid.UUID, samples []metrics.MetricSample) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]metrics.MetricSample, len(samples))
	copy(cp, samples)
	m.Metrics[serverID] = append(m.Metrics[serverID], cp...)
	return nil
}

func (m *MemorySeederStore) RefreshContinuousAggregate(_ context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.RefreshCount++
	return nil
}

func (m *MemorySeederStore) UpsertAlertRule(_ context.Context, rule alerts.AlertRule) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.AlertRules[rule.ID]; !exists {
		m.AlertRules[rule.ID] = rule
	}
	return nil
}

func (m *MemorySeederStore) UpsertAlert(_ context.Context, evt alerts.AlertEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.Alerts[evt.ID]; !exists {
		m.Alerts[evt.ID] = evt
	}
	return nil
}

func (m *MemorySeederStore) UpsertTask(_ context.Context, task actions.Task) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.Tasks[task.ID]; !exists {
		m.Tasks[task.ID] = task
	}
	return nil
}
