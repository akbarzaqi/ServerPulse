# ServerPulse Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build ServerPulse Phases 1–3 with a Go modular monolith backend, Go Linux agent + fleet simulator (Demo Mode & 500-agent load test), TimescaleDB + Redis persistence, and a real-time Next.js dashboard.

**Architecture:** Option A — Stateless Go (`chi` + `pgx/v5`) modular monolith backed by PostgreSQL/TimescaleDB (raw `metrics` hypertable + `metrics_1m` continuous aggregate) and Redis (rate limiting, alert duration/cooldown, remediation counters, WebSocket pub/sub). Agents communicate purely over outbound HTTPS (`POST /api/v1/agent/metrics` returns queued tasks), while the Next.js frontend receives live updates over `WS /api/v1/ws`.

**Tech Stack:** Go 1.24 (`chi/v5`, `pgx/v5`, `go-redis/v9`, `coder/websocket`, `gopsutil/v4`, `prometheus/client_golang`), PostgreSQL 16 + TimescaleDB, Redis 7, Next.js 15 (App Router, TypeScript, Tailwind CSS, Recharts), Docker Compose.

**Spec:** [2026-12-03-serverpulse-design.md](../specs/2026-12-03-serverpulse-design.md)

## Global Constraints

- All HTTP API routes are prefixed with `/api/v1`; `/healthz` and `/metrics` live at root.
- Backend test coverage must be `>= 70%`.
- Agent targets Linux (`CGO_ENABLED=0`), runs non-root, `< 2%` CPU, `< 50 MB` RAM, zero shell invocation (`exec.Command` with fixed allowlisted args only).
- Server offline timeout is `30s`; default metric interval is `10s`; raw metrics retention `7 days`, `metrics_1m` retention `30 days`.
- `audit_logs` is append-only (enforced by PostgreSQL `BEFORE UPDATE OR DELETE` trigger).
- All secrets (enrollment tokens, agent secrets) are stored hashed at rest (`SHA-256` for high-entropy 32-byte random secrets/tokens; `bcrypt` for user passwords).
- Auto-remediation on `production` runs automatically (Option A: admin pre-authorized rule), capped at `3` attempts, escalating on the 4th breach/failure.
- Manual risky actions (`service.restart`, `docker.start`, `docker.stop`) on `production`-tagged servers require dual-admin approval (`approved_by != requested_by`).

## Review Focus

1. **Concurrent enrollment token race** — Two simultaneous `POST /api/v1/agent/register` calls with the same token: exactly one succeeds (`201`), the second fails (`401`) (pinned in Task 3).
2. **Self-approval bypass on `production`** — The requesting admin calling `POST /api/v1/tasks/:id/approve` on their own `production` task must receive `403 Forbidden` (pinned in Task 6).
3. **Command injection via target name** — Passing `nginx; id` or `../etc/passwd` to `service.restart` or `docker.logs` must be rejected by both backend validation and agent local allowlist (pinned in Tasks 6 & 8).
4. **Audit log tampering** — Executing `UPDATE` or `DELETE` against `audit_logs` must fail with a PostgreSQL trigger exception (pinned in Task 2).
5. **Anomaly false positive on flat idle servers** — A server steady at `2.0%` CPU ($\sigma \approx 0$) spiking to `4.5%` CPU must NOT fire an anomaly because delta `< 10%` floor (pinned in Task 5).

---

### Task 1: Project Scaffolding, Docker Compose & TimescaleDB/Redis Platform

**Files:**
- Create: `deploy/docker-compose.yml`
- Create: `backend/go.mod`
- Create: `backend/migrations/001_init.sql`
- Create: `backend/internal/platform/config.go`
- Create: `backend/internal/platform/db.go`
- Create: `backend/internal/platform/redis.go`
- Create: `backend/internal/platform/ratelimit.go`
- Create: `backend/internal/platform/telemetry.go`
- Test: `backend/internal/platform/platform_test.go`

**Interfaces:**
- Produces:
  - `platform.LoadConfig() (Config, error)`
  - `platform.NewDB(ctx context.Context, dsn string) (*pgxpool.Pool, error)` + `platform.RunMigrations(ctx context.Context, pool *pgxpool.Pool) error`
  - `platform.NewRedis(addr, password string) *redis.Client`
  - `platform.RateLimitMiddleware(rdb *redis.Client, limit int, window time.Duration) func(http.Handler) http.Handler`
  - `platform.HealthHandler(pool *pgxpool.Pool, rdb *redis.Client) http.HandlerFunc`
  - `platform.MetricsHandler() http.Handler`

- [ ] **Step 1: Create `deploy/docker-compose.yml` and initialize `backend/go.mod`**
  - `deploy/docker-compose.yml` defines `timescaledb` (`timescale/timescaledb:latest-pg16`), `redis` (`redis:7-alpine`), `backend`, `simulator`, and `web` services with healthchecks and env vars (`DEMO_MODE=true` default for demo profile).
  - Initialize `backend/go.mod` (`module github.com/serverpulse/backend`, Go 1.24).
- [ ] **Step 2: Write `backend/migrations/001_init.sql`**
  - Creates all tables from Spec Section 6: `users`, `servers`, `agents` (with `capabilities JSONB`), `enrollment_tokens`, `alert_rules`, `alerts`, `tasks`, `audit_logs` (with `BEFORE UPDATE OR DELETE` immutability trigger), `metrics` TimescaleDB hypertable (1-day chunks, index `(server_id, time DESC)`), `metrics_1m` continuous aggregate, and 7d/30d retention policies.
- [ ] **Step 3: Write failing tests in `backend/internal/platform/platform_test.go`**
  - `TestLoadConfigDefaults`: verifies default ports, `30s` offline timeout, `7d`/`30d` retention values.
  - `TestRateLimitMiddleware`: verifies requests up to limit return `200`, `(limit+1)`th returns `429`.
  - `TestHealthHandler`: verifies `200 {"status":"ok"}` when DB & Redis respond, `503` when unavailable.
- [ ] **Step 4: Run tests to verify failure**
  - Run: `cd backend && go test ./internal/platform/... -v`
  - Expected: FAIL (missing package files).
- [ ] **Step 5: Implement `config.go`, `db.go`, `redis.go`, `ratelimit.go`, `telemetry.go`**
  - Use `pgxpool` for PostgreSQL, `go-redis/v9` sliding window in `ratelimit.go`, `prometheus/client_golang` for `/metrics`.
- [ ] **Step 6: Run tests to verify pass**
  - Run: `cd backend && go test ./internal/platform/... -v`
  - Expected: PASS.
- [ ] **Step 7: Commit**
  - `git add deploy/docker-compose.yml backend/go.mod backend/go.sum backend/migrations/001_init.sql backend/internal/platform/`
  - `git commit -m "feat(platform): scaffold monorepo, TimescaleDB schema, and Redis/platform primitives"`

---

### Task 2: Immutable Audit Log, Auth, RBAC & User Management

**Files:**
- Create: `backend/internal/audit/store.go`
- Create: `backend/internal/audit/handler.go`
- Create: `backend/internal/auth/service.go`
- Create: `backend/internal/auth/middleware.go`
- Create: `backend/internal/auth/handler.go`
- Create: `backend/internal/users/service.go`
- Create: `backend/internal/users/handler.go`
- Test: `backend/internal/audit/audit_test.go`
- Test: `backend/internal/auth/auth_test.go`
- Test: `backend/internal/users/users_test.go`

**Interfaces:**
- Consumes: `platform.Config`, `*pgxpool.Pool`, `*redis.Client`
- Produces:
  - `audit.Logger` interface: `Record(ctx context.Context, entry audit.Entry) error`
  - `audit.Handler`: `List(w, r)` (`GET /api/v1/audit-logs`)
  - `auth.Middleware`: `Authenticate(next http.Handler) http.Handler`, `RequireRole(roles ...string) func(http.Handler) http.Handler`, `ClaimsFromContext(ctx context.Context) (auth.Claims, bool)`
  - `auth.Handler`: `Login`, `Logout`, `Me`, `DemoLogin`
  - `users.Service`: `BootstrapAdmin(ctx context.Context, email, password string) error`
  - `users.Handler`: `List`, `Create`, `Update` (`GET/POST /api/v1/users`, `PATCH /api/v1/users/:id`)

- [ ] **Step 1: Write failing tests for Audit, Auth/RBAC, and Users**
  - `TestAuditLogImmutabilityTrigger` *(Review Focus #4)*: inserts an audit row, asserts `UPDATE` and `DELETE` both return a PostgreSQL error from the immutability trigger.
  - `TestAuthLoginLogoutAndRBAC`: verifies `bcrypt` password verification, JWT access + HttpOnly refresh cookie, `RequireRole("admin")` returning `403` for `operator`/`viewer`, `POST /auth/demo-login` disabled (`404`) when `DEMO_MODE=false` and enabled (`200`) when `DEMO_MODE=true`.
  - `TestUsersCRUDAndBootstrap`: verifies `BootstrapAdmin` creates first admin only when `users` is empty, `POST /users` creates operator/viewer, `PATCH /users/:id` updates role/active status and writes audit log.
- [ ] **Step 2: Run tests to verify failure**
  - Run: `cd backend && go test ./internal/audit/... ./internal/auth/... ./internal/users/... -v`
  - Expected: FAIL.
- [ ] **Step 3: Implement `audit`, `auth`, and `users` packages**
  - `audit.Store` inserts into `audit_logs` and supports filtering by `action`, `actor`, `from`, `to`.
  - `auth.Service` signs HS256 JWTs with `sub`, `email`, `role`, `exp`, tracks revoked refresh JTIs in Redis.
  - `users.Handler` enforces `admin` role via `auth.RequireRole("admin")`.
- [ ] **Step 4: Run tests to verify pass**
  - Run: `cd backend && go test ./internal/audit/... ./internal/auth/... ./internal/users/... -v`
  - Expected: PASS.
- [ ] **Step 5: Commit**
  - `git add backend/internal/audit backend/internal/auth backend/internal/users`
  - `git commit -m "feat(auth): add immutable audit log, JWT/RBAC auth, demo login, and user management"`

---

### Task 3: Server Registry, Single-Use Enrollment & Heartbeat Monitor

**Files:**
- Create: `backend/internal/servers/store.go`
- Create: `backend/internal/servers/service.go`
- Create: `backend/internal/servers/handler.go`
- Create: `backend/internal/servers/heartbeat.go`
- Test: `backend/internal/servers/servers_test.go`

**Interfaces:**
- Consumes: `audit.Logger`, `auth.ClaimsFromContext`
- Produces:
  - `servers.Store` / `servers.Service`:
    - `VerifyAgent(ctx context.Context, agentID, secret string) (uuid.UUID, error)` *(returns `server_id`)*
    - `TouchHeartbeat(ctx context.Context, serverID uuid.UUID, caps *Capabilities) error`
    - `GetServer(ctx context.Context, id uuid.UUID) (Server, error)`
  - `servers.Handler`: `CreateEnrollmentToken`, `RegisterAgent`, `ListServers`, `GetServer`, `UpdateServer`, `DeleteServer`
  - `servers.StartHeartbeatMonitor(ctx context.Context, store Store, interval, offlineAfter time.Duration, onOffline func(Server))`

- [ ] **Step 1: Write failing tests in `backend/internal/servers/servers_test.go`**
  - `TestEnrollmentTokenLifecycle`: admin generates 15m single-use token -> agent registers -> receives `agent_id` + 32-byte `agent_secret` -> `VerifyAgent` succeeds with secret and fails with wrong secret.
  - `TestConcurrentEnrollmentRace` *(Review Focus #1)*: two goroutines call `RegisterAgent` simultaneously with the same token; assert exactly 1 succeeds and 1 fails (`ErrTokenInvalidOrUsed`).
  - `TestExpiredTokenRejected`: token with `expires_at < NOW()` fails registration.
  - `TestHeartbeatMarksOfflineAfter30s`: server with `last_seen = NOW() - 35s` transitions from `online` to `offline` and invokes `onOffline`.
- [ ] **Step 2: Run tests to verify failure**
  - Run: `cd backend && go test ./internal/servers/... -v`
  - Expected: FAIL.
- [ ] **Step 3: Implement `servers` package**
  - Atomic token redemption: `UPDATE enrollment_tokens SET used_at = NOW() WHERE token_hash = $1 AND used_at IS NULL AND expires_at > NOW() RETURNING ...`.
  - Constant-time `SHA-256` comparison for `agent_secret` in `VerifyAgent`.
  - Store `capabilities` (`allowed_services`, `allowed_containers`) in `agents.capabilities`.
- [ ] **Step 4: Run tests to verify pass**
  - Run: `cd backend && go test ./internal/servers/... -v`
  - Expected: PASS.
- [ ] **Step 5: Commit**
  - `git add backend/internal/servers`
  - `git commit -m "feat(servers): add server registry, atomic single-use enrollment, and 30s heartbeat monitor"`

---

### Task 4: Metrics Ingest, TimescaleDB Queries & Frontend WebSocket Hub

**Files:**
- Create: `backend/internal/ws/hub.go`
- Create: `backend/internal/metrics/store.go`
- Create: `backend/internal/metrics/handler.go`
- Test: `backend/internal/ws/hub_test.go`
- Test: `backend/internal/metrics/metrics_test.go`

**Interfaces:**
- Consumes: `servers.Service` (`VerifyAgent`, `TouchHeartbeat`), `*pgxpool.Pool`, `*redis.Client`
- Produces:
  - `ws.Hub`: `Publish(ctx context.Context, event ws.Event) error`, `ServeWS(w, r)` (`WS /api/v1/ws`)
  - `metrics.TaskDequeuer` interface: `DequeueForServer(ctx context.Context, serverID uuid.UUID) ([]QueuedTask, error)`
  - `metrics.OnMetricHook` func: `func(ctx context.Context, serverID uuid.UUID, sample MetricSample)`
  - `metrics.Handler`: `Ingest` (`POST /api/v1/agent/metrics`), `Query` (`GET /api/v1/servers/:id/metrics?range=1h|24h|7d`)

- [ ] **Step 1: Write failing tests in `hub_test.go` and `metrics_test.go`**
  - `TestWSHubBroadcastsToAuthenticatedClients`: publishes `metric.update` event via Redis pub/sub and asserts connected WS client receives typed JSON payload.
  - `TestMetricsBatchIngestAndTaskDequeue`: agent posts 3 buffered samples -> returns `200 {"ack":true,"tasks":[...]}` -> samples persisted in `metrics`, server `last_seen` updated, `ws.Hub.Publish` called with latest sample.
  - `TestMetricsRangeQuery`: `range=1h` queries raw `metrics`; `range=24h` and `range=7d` query `metrics_1m`; invalid range returns `400`.
- [ ] **Step 2: Run tests to verify failure**
  - Run: `cd backend && go test ./internal/ws/... ./internal/metrics/... -v`
  - Expected: FAIL.
- [ ] **Step 3: Implement `ws.Hub` and `metrics` package**
  - `ws.Hub` uses `coder/websocket` + Redis `ws:broadcast` pub/sub subscription with per-client bounded send channel (drops slow clients cleanly).
  - `metrics.Store.InsertBatch` uses `pgx.CopyFrom` or batched `INSERT` for high throughput at 500 agents.
- [ ] **Step 4: Run tests to verify pass**
  - Run: `cd backend && go test ./internal/ws/... ./internal/metrics/... -v`
  - Expected: PASS.
- [ ] **Step 5: Commit**
  - `git add backend/internal/ws backend/internal/metrics`
  - `git commit -m "feat(metrics): add batch ingest, TimescaleDB range queries, and Redis-backed WS hub"`

---

### Task 5: Smart Alerting Engine (Thresholds, Cooldown, Anomaly, Disk Prediction, Telegram)

**Files:**
- Create: `backend/internal/alerts/store.go`
- Create: `backend/internal/alerts/notifier.go`
- Create: `backend/internal/alerts/evaluator.go`
- Create: `backend/internal/alerts/anomaly.go`
- Create: `backend/internal/alerts/prediction.go`
- Create: `backend/internal/alerts/handler.go`
- Test: `backend/internal/alerts/alerts_test.go`

**Interfaces:**
- Consumes: `*pgxpool.Pool`, `*redis.Client`, `ws.Hub`, `audit.Logger`
- Produces:
  - `alerts.Notifier` interface: `Send(ctx context.Context, evt AlertEvent) error` (+ `TelegramNotifier`, `NoopNotifier`)
  - `alerts.RemediationTrigger` interface: `Trigger(ctx context.Context, serverID uuid.UUID, rule AlertRule) error`
  - `alerts.Evaluator`: `EvaluateSample(ctx context.Context, serverID uuid.UUID, sample metrics.MetricSample)`
  - `alerts.DetectAnomaly(baseline []float64, current float64, minFloorDelta float64) (isAnomaly bool, zScore float64)`
  - `alerts.PredictDiskExhaustion(points []DiskPoint) (etaDays *float64, slopePerDay float64)`
  - `alerts.StartWorkers(ctx context.Context)` *(60s anomaly loop + 15m disk prediction loop)*
  - `alerts.Handler`: `ListRules`, `CreateRule`, `UpdateRule`, `DeleteRule`, `ListAlerts`

- [ ] **Step 1: Write failing tests in `backend/internal/alerts/alerts_test.go`**
  - `TestThresholdDurationAndCooldown`: breach shorter than `duration_sec` does NOT fire; sustained breach fires once, sends 1 Telegram notification, suppresses repeats during `cooldown_sec`, and resolves when metric recovers.
  - `TestAnomalyDetectionTruePositive`: 40 baseline points around `30% ± 2%` + current `55%` -> `isAnomaly == true`, `zScore > 3`.
  - `TestAnomalyFlatIdleNoFalsePositive` *(Review Focus #5)*: 40 baseline points at `2.0%` ($\sigma = 0$) + current `4.5%` -> `isAnomaly == false` (below `+10%` floor delta).
  - `TestDiskLinearRegressionPrediction`: 12 hourly points growing `0.5%/hour` from `80%` -> predicts ~`40` hours (`~1.67` days) to 100% full; negative/flat slope returns `nil` ETA.
  - `TestTelegramNotifierPayload`: hits `httptest.Server` verifying bot URL, `chat_id`, and formatted alert message.
- [ ] **Step 2: Run tests to verify failure**
  - Run: `cd backend && go test ./internal/alerts/... -v`
  - Expected: FAIL.
- [ ] **Step 3: Implement `alerts` package**
  - Use Redis `alert:breach:<rule_id>:<server_id>` for `duration_sec` and `alert:cooldown:<fingerprint>` for dedup/cooldown.
  - Anomaly math: compute $\mu$, $\sigma$; trigger when `current > mean + 3*stdDev && (current - mean) >= minFloorDelta` (`10.0` for CPU/RAM, `0.5` for load).
  - Disk prediction: OLS slope $m = \frac{n\sum xy - \sum x \sum y}{n\sum x^2 - (\sum x)^2}$; if $m > 0$, `eta = (100 - current) / m`.
- [ ] **Step 4: Run tests to verify pass**
  - Run: `cd backend && go test ./internal/alerts/... -v`
  - Expected: PASS.
- [ ] **Step 5: Commit**
  - `git add backend/internal/alerts`
  - `git commit -m "feat(alerts): add threshold duration/cooldown, anomaly detection, disk ETA, and Telegram notifier"`

---

### Task 6: Safe Operational Actions, Dual-Admin Production Approval & Auto-Remediation

**Files:**
- Create: `backend/internal/actions/allowlist.go`
- Create: `backend/internal/actions/store.go`
- Create: `backend/internal/actions/service.go`
- Create: `backend/internal/actions/handler.go`
- Test: `backend/internal/actions/actions_test.go`

**Interfaces:**
- Consumes: `servers.Service`, `alerts.Notifier`, `audit.Logger`, `ws.Hub`, `*redis.Client`
- Produces:
  - `actions.ValidateAction(action string, params map[string]any, caps *servers.Capabilities) error`
  - `actions.Service` (implements `metrics.TaskDequeuer` and `alerts.RemediationTrigger`)
  - `actions.Handler`: `CreateAction` (`POST /api/v1/servers/:id/actions`), `ListTasks` (`GET /api/v1/tasks`), `ApproveTask` (`POST /api/v1/tasks/:id/approve`), `RejectTask` (`POST /api/v1/tasks/:id/reject`), `ReportTaskResult` (`POST /api/v1/agent/tasks/:id/result`)

- [ ] **Step 1: Write failing tests in `backend/internal/actions/actions_test.go`**
  - `TestAllowlistRejectsInjectionAndUnknownActions` *(Review Focus #3)*: rejects `shell.exec`, rejects `service.restart` with `nginx; rm -rf /` or `../etc/passwd`, rejects service not in `agents.capabilities.allowed_services`, accepts allowlisted `nginx`.
  - `TestProductionManualActionRequiresDualAdminApproval` *(Review Focus #2)*: manual `service.restart` on `production`-tagged server creates `pending_approval`; requesting admin calling `ApproveTask` returns `403 ErrSelfApprovalForbidden`; a second admin calling `ApproveTask` transitions task to `queued` and writes audit log.
  - `TestReadOnlyAndStagingActionsQueueImmediately`: `service.list` on `production` and `service.restart` on `staging` go directly to `queued`.
  - `TestAutoRemediationMax3RetriesAndEscalation`: triggering auto-remediation on `production` queues directly (no approval) for attempts 1, 2, 3 (each audited with `actor_type='system'`); 4th trigger does NOT queue a task and sends a `critical` escalation via `Notifier`.
- [ ] **Step 2: Run tests to verify failure**
  - Run: `cd backend && go test ./internal/actions/... -v`
  - Expected: FAIL.
- [ ] **Step 3: Implement `actions` package**
  - Strict regex `^[a-zA-Z0-9@._-]+$` for service/container names; cap `docker.logs` `tail` to `1..200`.
  - Redis key `remediation:attempts:<server_id>:<action_key>` with 1h TTL enforces max 3 attempts.
- [ ] **Step 4: Run tests to verify pass**
  - Run: `cd backend && go test ./internal/actions/... -v`
  - Expected: PASS.
- [ ] **Step 5: Commit**
  - `git add backend/internal/actions`
  - `git commit -m "feat(actions): add allowlisted actions, dual-admin prod approval, and bounded auto-remediation"`

---

### Task 7: Demo Mode Startup Seeder & Main Server Wiring

**Files:**
- Create: `backend/internal/demo/seeder.go`
- Create: `backend/cmd/server/main.go`
- Create: `backend/Dockerfile`
- Test: `backend/internal/demo/seeder_test.go`

**Interfaces:**
- Consumes: All internal packages (`platform`, `audit`, `auth`, `users`, `servers`, `metrics`, `alerts`, `actions`, `ws`)
- Produces:
  - `demo.SeedIfEnabled(ctx context.Context, pool *pgxpool.Pool) error`
  - Complete HTTP server binary (`cmd/server/main.go`) serving all `/api/v1/*`, `/healthz`, `/metrics`, and `WS /api/v1/ws`.

- [ ] **Step 1: Write failing test in `backend/internal/demo/seeder_test.go`**
  - `TestDemoSeederIdempotencyAndHistory`: runs `SeedIfEnabled` twice -> asserts 3 demo users (`admin@demo.local`, `operator@demo.local`, `viewer@demo.local`), 6 virtual servers, 7 days of historical metrics per server, refreshed `metrics_1m`, active alerts, and 1 `pending_approval` task on `prod-api-01` without duplicating rows on second run.
- [ ] **Step 2: Run test to verify failure**
  - Run: `cd backend && go test ./internal/demo/... -v`
  - Expected: FAIL.
- [ ] **Step 3: Implement `seeder.go`, `cmd/server/main.go`, and `backend/Dockerfile`**
  - `seeder.go` generates deterministic diurnal CPU/RAM curves, a recent CPU spike on `prod-api-01` (triggering anomaly), and a steady upward disk slope on `prod-db-01` (triggering disk ETA < 7 days), then runs `CALL refresh_continuous_aggregate('metrics_1m', NULL, NULL)`.
  - `cmd/server/main.go` wires CORS, rate limiting, all routes, heartbeat monitor, alert workers, and graceful shutdown.
- [ ] **Step 4: Run full backend test suite + coverage check**
  - Run: `cd backend && go test ./... -coverprofile=coverage.out && go tool cover -func=coverage.out | tail -n 1`
  - Expected: PASS and total coverage `>= 70%`.
- [ ] **Step 5: Commit**
  - `git add backend/internal/demo backend/cmd/server backend/Dockerfile`
  - `git commit -m "feat(server): wire Go backend routes, workers, and Demo Mode 7d historical seeder"`

---

### Task 8: Go Linux Agent & Fleet Simulator (Demo + 500-Agent Load Test)

**Files:**
- Create: `agent/go.mod`
- Create: `agent/internal/config/config.go`
- Create: `agent/internal/collector/collector.go`
- Create: `agent/internal/buffer/ring.go`
- Create: `agent/internal/executor/executor.go`
- Create: `agent/internal/client/client.go`
- Create: `agent/cmd/agent/main.go`
- Create: `agent/cmd/simulator/main.go`
- Create: `agent/Dockerfile`
- Test: `agent/internal/buffer/ring_test.go`
- Test: `agent/internal/executor/executor_test.go`
- Test: `agent/internal/client/client_test.go`

**Interfaces:**
- Consumes: Backend HTTP API (`POST /api/v1/agent/register`, `POST /api/v1/agent/metrics`, `POST /api/v1/agent/tasks/:id/result`)
- Produces:
  - Static Linux binary `serverpulse-agent` (`enroll` and `run` subcommands)
  - Fleet simulator binary `serverpulse-simulator` (`--mode demo` and `--mode load --count 500 --interval 10s`)

- [ ] **Step 1: Write failing tests for Ring Buffer, Allowlisted Executor, and HTTP Client**
  - `TestRingBufferBoundedCapacity`: pushing 400 samples into capacity 360 drops oldest 40 and drains in FIFO order.
  - `TestExecutorStrictAllowlistAndNoShell` *(Review Focus #3)*: rejects service names not in `allowed_services` and rejects injection strings (`nginx; id`), invokes injected command runner with exact arg slice `["restart", "nginx"]` (no shell).
  - `TestClientBackoffAndBufferFlush`: simulates backend `503` for 2 ticks -> buffers locally -> backend returns `200` -> flushes all buffered samples in one batch and receives queued tasks.
- [ ] **Step 2: Run tests to verify failure**
  - Run: `cd agent && go test ./... -v`
  - Expected: FAIL.
- [ ] **Step 3: Implement `agent/internal/*`, `cmd/agent/main.go`, `cmd/simulator/main.go`, and `agent/Dockerfile`**
  - `collector.go` uses `gopsutil/v4` (`cpu`, `mem`, `disk`, `net`, `load`, `host`).
  - `executor.go` handles `service.list`, `service.restart`, `docker.list`, `docker.start`, `docker.stop`, `docker.logs` via direct `exec.Command` (no `sh -c`).
  - `cmd/simulator/main.go` in `demo` mode attaches to seeded demo agents and streams live metrics + simulated task results; in `load` mode enrolls/streams `--count 500` concurrent goroutines and prints p50/p95 ingest latency and error rate.
- [ ] **Step 4: Run tests and verify static Linux build**
  - Run: `cd agent && go test ./... -v && CGO_ENABLED=0 GOOS=linux go build ./cmd/agent && CGO_ENABLED=0 go build ./cmd/simulator`
  - Expected: PASS, binaries build cleanly.
- [ ] **Step 5: Commit**
  - `git add agent/`
  - `git commit -m "feat(agent): add Linux Go agent with local ring buffer, allowlisted executor, and 500-agent simulator"`

---

### Task 9: Next.js Frontend Dashboard (Overview, Live Detail, Alerts, Actions/Approvals, Users, Audit)

**Files:**
- Create: `web/package.json`, `web/next.config.ts`, `web/tsconfig.json`, `web/Dockerfile`
- Create: `web/src/lib/api.ts` *(typed API client + JWT/cookie handling)*
- Create: `web/src/lib/ws.ts` *(auto-reconnecting WebSocket hook)*
- Create: `web/src/app/login/page.tsx` *(Login + Demo Mode role buttons)*
- Create: `web/src/app/(dashboard)/layout.tsx` *(Navigation shell, Demo banner, role badge)*
- Create: `web/src/app/(dashboard)/page.tsx` *(Overview KPIs, tag filters, live server list, Add Server enrollment modal)*
- Create: `web/src/app/(dashboard)/servers/[id]/page.tsx` *(Live Recharts CPU/RAM/Disk/Net, 1h/24h/7d switcher, anomaly markers, disk ETA banner, Safe Actions drawer)*
- Create: `web/src/app/(dashboard)/alerts/page.tsx` *(Active/resolved incidents grouped by server + Rule builder)*
- Create: `web/src/app/(dashboard)/approvals/page.tsx` *(Pending production action queue with Approve/Reject)*
- Create: `web/src/app/(dashboard)/audit/page.tsx` *(Filterable read-only audit log)*
- Create: `web/src/app/(dashboard)/users/page.tsx` *(Admin user management)*
- Test: `web/src/lib/__tests__/api.test.ts` and `web/src/components/__tests__/dashboard.test.tsx`

**Interfaces:**
- Consumes: All `/api/v1/*` endpoints and `WS /api/v1/ws` events (`metric.update`, `server.status`, `alert.event`, `task.update`).

- [ ] **Step 1: Initialize Next.js 15 + TypeScript + Tailwind + Recharts + Vitest**
  - Configure `NEXT_PUBLIC_API_URL`, `NEXT_PUBLIC_WS_URL`, `NEXT_PUBLIC_DEMO_MODE`.
- [ ] **Step 2: Write failing frontend unit/component tests**
  - `api.test.ts`: verifies auth error handling, demo login payload, and typed server/alert/task parsing.
  - `dashboard.test.tsx`: verifies Demo Mode role buttons render, Overview KPIs render online/offline/alert counts, Approval Queue disables Approve when `requested_by === currentUser.id`, and Audit Log has no edit/delete controls.
- [ ] **Step 3: Run tests to verify failure**
  - Run: `cd web && pnpm test`
  - Expected: FAIL.
- [ ] **Step 4: Implement API/WS client and all dashboard views**
  - Apply clean operational UI with accessible contrast, keyboard navigation, responsive layout, empty/loading/error states, and real-time WS updates without full-page reloads.
- [ ] **Step 5: Run tests and production build**
  - Run: `cd web && pnpm test && pnpm build`
  - Expected: PASS and Next.js production build succeeds with zero TypeScript errors.
- [ ] **Step 6: Commit**
  - `git add web/`
  - `git commit -m "feat(web): build ServerPulse Next.js dashboard with live WS charts, alerts, approvals, and audit log"`

---

### Task 10: Skill-Based Quality Gates (UI, Security, Backend) & End-to-End Verification

**Files:**
- Modify: any fixes discovered during UI, Security, and Backend reviews
- Create: `README.md` *(architecture diagram, quickstart `docker compose up`, Demo Mode guide, load test results)*

- [ ] **Step 1: Run UI & Accessibility Audit**
  - Invoke `superior-ui-audit` and `accessibility-engineering` checks against `web/` (contrast, keyboard nav, ARIA labels, responsive layouts, live status announcements). Fix any findings.
- [ ] **Step 2: Run Security Audit**
  - Invoke `superior-api-security` / `security-and-hardening` against `backend/` and `agent/` (auth/RBAC boundaries, rate limiting, SQL parameterization, command-injection prevention, secret hashing, CORS, audit immutability). Fix any findings.
- [ ] **Step 3: Run Backend Code Review & Coverage Gate**
  - Invoke `superior-code-review` against `backend/` and `agent/`.
  - Run: `cd backend && go test ./... -race -coverprofile=coverage.out && go tool cover -func=coverage.out | tail -n 1`
  - Expected: zero race conditions, total coverage `>= 70%`.
- [ ] **Step 4: Run Docker Compose E2E & 500-Agent Load Test**
  - Start stack with `docker compose -f deploy/docker-compose.yml up -d --build`.
  - Verify `/healthz` returns `200`, Demo Mode login works, historical anomaly + disk ETA appear immediately, and run `serverpulse-simulator --mode load --count 500 --interval 10s --duration 60s` confirming stable ingest and `< 3s` latency.
- [ ] **Step 5: Write `README.md` and final commit**
  - Document architecture, 2-minute onboarding flow, Demo Mode, and verified metrics.
  - `git add -A && git commit -m "docs: add README and complete UI, security, and backend quality gates"`
