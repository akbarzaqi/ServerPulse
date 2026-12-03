# ServerPulse — System Design Document

**Date:** 2026-12-03
**Status:** Ready for user approval (builder-checked)
**Source PRD:** [PRD.md](../../PRD.md)

---

## 1. Intent & Why

**ServerPulse** is a multi-server monitoring and safe operational management dashboard built as both a full-stack/DevOps learning project and a recruiter-ready portfolio piece.

Admins managing multiple Linux servers currently SSH into hosts one by one to check health, deal with noisy static-threshold alerts, and run ad-hoc restarts without audit trails. ServerPulse solves this by combining:
1. Lightweight outbound-only Go agents pushing host metrics.
2. Smart alerting (deduplication, cooldown, moving-average anomaly detection, and linear-regression disk capacity prediction).
3. Guardrailed operational actions (strict allowlist, RBAC, dual-admin approval for `production` servers, bounded auto-remediation, and an immutable audit log).
4. A zero-setup **Demo Mode** powered by a realistic agent simulator from Phase 1 so recruiters/reviewers can immediately experience live metrics, anomalies, disk predictions, and approval flows.

---

## 2. Goals, Non-Goals & Anti-Goals

### Goals
- Real-time monitoring of CPU, RAM, disk, network I/O, load average, and uptime across many Linux servers.
- Onboarding a new server in < 2 minutes via a single-use, time-limited enrollment token.
- Low-noise alerting with Telegram notification (and pluggable channel interface for email later).
- Safe, audited execution of allowlisted service (`systemd`) and Docker actions.
- Built-in simulator serving both Demo Mode and 500-agent load testing.

### Non-Goals (Initial Scope: Phases 1–3)
- Full replacement for Prometheus/Grafana/Zabbix.
- Arbitrary shell execution from the dashboard.
- Multi-tenant SaaS or billing.
- Native mobile apps.
- Windows agent support (Linux-only for v1; user-confirmed).
- Phase 4 features (web terminal, security posture scoring, SSL/domain expiry checker) — deferred to a later iteration once Phases 1–3 are solid (user-confirmed).

### Anti-Goals (What Would Make This a Failure)
- **Command injection surface:** Any path that passes user input into `sh -c` or unvalidated CLI flags.
- **Unverifiable portfolio:** Requiring a reviewer to provision VPS instances just to see the dashboard work.
- **Noisy or brittle real-time layer:** Dropping metrics or crashing under 500 concurrent simulated agents.

---

## 3. Constraints & Non-Functional Requirements

- **Performance:** Handle 500 simulated agents reporting every 10 seconds (~50 req/s steady ingest); metric-to-UI latency < 3 seconds.
- **Agent Footprint:** < 2% CPU and < 50 MB RAM on target Linux host; runs as a non-root user.
- **Reliability:** Agent auto-reconnects with exponential backoff and buffers metrics locally in a bounded ring buffer when backend is unreachable.
- **Security:** TLS for all external traffic (terminated at reverse proxy in production), hashed agent secrets and enrollment tokens at rest, rate limiting on auth & ingest endpoints, strict input validation, immutable audit logs.
- **Data Retention:** Raw metrics retained for 7 days; 1-minute continuous aggregates retained for 30 days (configurable via TimescaleDB policies).
- **Observability:** Backend exposes `/healthz` (DB + Redis readiness) and `/metrics` (Prometheus-format internal metrics).
- **Test Quality:** Backend test coverage >= 70%.

---

## 4. Approaches Considered

### Option A — Modular Monolith Go + Agent Outbound HTTPS + TimescaleDB & Redis *(Selected)*
- Single Go backend (`chi` router) organized into domain modules (`auth`, `servers`, `metrics`, `alerts`, `actions`, `audit`), backed by PostgreSQL + TimescaleDB and Redis, with a Next.js frontend.
- Agents communicate purely over outbound HTTPS: `POST /api/v1/agent/metrics` ingests metrics and returns any pending allowlisted tasks for that server in the response payload (or via a dedicated poll endpoint). Frontend receives live updates over `WS /api/v1/ws`.
- Built-in Go simulator (`cmd/simulator`) hits the exact same HTTP APIs, enabling Demo Mode and 500-agent load testing from Phase 1.
- **Trade-off:** Simple stateless backend, trivial single-VPS `docker compose` deployment, resilient at 500 agents. Action dispatch has a small delay (up to the 5–10s heartbeat interval) rather than sub-second push.

### Option B — Bidirectional WebSocket (`WS /agent/ws`) for Agents + TimescaleDB & Redis
- Every agent maintains a persistent WebSocket to the backend for metrics and instant command push / live log streaming.
- **Trade-off:** Sub-second action execution, but makes the backend stateful (handling 500 persistent agent sockets, reconnect storms, and cross-instance command routing). Unnecessary complexity for v1.

### Option C — Lightweight Go + Plain PostgreSQL (No TimescaleDB, No Redis)
- In-memory cooldowns and plain Postgres tables for metrics.
- **Trade-off:** Cheapest to host, but loses TimescaleDB hypertables/continuous aggregates/retention policies and Redis alert deduplication/rate-limiting that are core DevOps learning & portfolio goals in the PRD.

**Decision:** User selected **Option A** for its balance of stateless simplicity, single-VPS deployability, and authentic DevOps stack (Go, TimescaleDB, Redis, Docker Compose).

---

## 5. System Architecture & Repository Layout

```
[Linux Servers + Go Agent] ──HTTPS (outbound)──▶ [Go Backend API] ──▶ [PostgreSQL + TimescaleDB]
[Go Simulator (Demo/Load)] ──HTTPS (outbound)──▶        │         ──▶ [Redis (cooldown, cache, pubsub)]
                                                        ├──WS /api/v1/ws──▶ [Next.js Frontend]
                                                        └──Alert Engine───▶ [Telegram Bot API]
```

### Monorepo Layout *(Our call)*
```
ServerPulse/
├── backend/                # Go modular monolith (API, WS hub, alert engine, migrations)
│   ├── cmd/server/         # Main API server binary
│   ├── internal/
│   │   ├── auth/           # Login, JWT/session, RBAC middleware
│   │   ├── servers/        # Server registry, tags, enrollment tokens, heartbeat monitor
│   │   ├── metrics/        # Ingest, TimescaleDB queries, downsampling
│   │   ├── alerts/         # Rule CRUD, threshold eval, anomaly, disk prediction, Telegram
│   │   ├── actions/        # Allowlist, task queue, production approval, auto-remediation
│   │   ├── audit/          # Append-only audit log writer & reader
│   │   ├── ws/             # Frontend WebSocket hub (Redis pub/sub backed)
│   │   └── platform/       # DB, Redis, config, logging, rate-limit, Prometheus metrics
│   └── migrations/         # SQL migrations (PostgreSQL + TimescaleDB hypertables)
├── agent/                  # Go Linux agent + simulator
│   ├── cmd/agent/          # Production agent binary (gopsutil, systemd, docker)
│   ├── cmd/simulator/      # Fleet simulator (Demo Mode & 500-agent load test)
│   └── internal/           # Collector, ring buffer, HTTP client, allowlisted executor
├── web/                    # Next.js (App Router, TypeScript, Tailwind, Recharts)
├── deploy/                 # Dockerfiles, docker-compose.yml, Caddy/Nginx TLS config
└── docs/                   # PRD, specs, architecture diagrams
```

---

## 6. Data Model (PostgreSQL + TimescaleDB & Redis)

### Relational Tables
- `users`: `id (UUID PK)`, `email (UNIQUE)`, `password_hash`, `role ('admin'|'operator'|'viewer')`, `is_active`, `created_at`
- `servers`: `id (UUID PK)`, `name`, `hostname`, `ip`, `os`, `tags (TEXT[])`, `status ('online'|'offline')`, `last_seen (TIMESTAMPTZ)`, `created_at`
- `agents`: `id (UUID PK)`, `server_id (FK -> servers UNIQUE)`, `secret_hash`, `version`, `capabilities (JSONB)` *(stores read-only `allowed_services` and `allowed_containers` reported by agent)*, `enrolled_at`
- `enrollment_tokens`: `id (UUID PK)`, `token_hash (UNIQUE)`, `server_name`, `tags (TEXT[])`, `expires_at`, `used_at`, `created_by (FK -> users)`
- `alert_rules`: `id (UUID PK)`, `name`, `server_id (NULLABLE FK -> servers)`, `tag_filter (NULLABLE)`, `metric ('cpu'|'ram'|'disk'|'load'|'net_in'|'net_out')`, `operator ('gt'|'gte'|'lt'|'lte')`, `threshold (DOUBLE PRECISION)`, `duration_sec (INT)`, `cooldown_sec (INT)`, `severity ('info'|'warning'|'critical')`, `channel ('telegram')`, `enabled (BOOL)`, `auto_remediate_action (JSONB NULLABLE)`, `created_at`
- `alerts`: `id (UUID PK)`, `rule_id (FK -> alert_rules NULLABLE)`, `server_id (FK -> servers)`, `kind ('threshold'|'anomaly'|'disk_prediction'|'offline')`, `severity`, `status ('firing'|'resolved')`, `fingerprint (TEXT)`, `message`, `details (JSONB)`, `started_at`, `resolved_at`
- `tasks`: `id (UUID PK)`, `server_id (FK -> servers)`, `action (TEXT)`, `params (JSONB)`, `status ('pending_approval'|'queued'|'dispatched'|'succeeded'|'failed'|'rejected'|'expired')`, `requires_approval (BOOL)`, `requested_by (FK -> users NULLABLE)`, `approved_by (FK -> users NULLABLE)`, `source ('manual'|'auto_remediation')`, `attempt (INT)`, `result (JSONB)`, `created_at`, `updated_at`
- `audit_logs`: `id (BIGSERIAL PK)`, `user_id (FK -> users NULLABLE)`, `actor_type ('user'|'system'|'agent')`, `action (TEXT)`, `target_type (TEXT)`, `target_id (TEXT)`, `detail (JSONB)`, `created_at (TIMESTAMPTZ)`
  - **Immutability enforcement:** PostgreSQL `BEFORE UPDATE OR DELETE` trigger on `audit_logs` raises an exception, guaranteeing FR-20 even at the database layer.

### Time-Series Table (TimescaleDB)
- `metrics`: `time (TIMESTAMPTZ NOT NULL)`, `server_id (UUID NOT NULL)`, `cpu (REAL)`, `ram (REAL)`, `disk (REAL)`, `net_in (BIGINT)`, `net_out (BIGINT)`, `load_1m (REAL)`, `uptime_sec (BIGINT)`
  - Converted to a TimescaleDB hypertable partitioned by `time` (1-day chunks), indexed on `(server_id, time DESC)`.
  - Continuous aggregate `metrics_1m` (1-minute `avg`, `max`, `min` per `server_id`) for 24h and 7d/30d queries.
  - Retention policies: drop raw `metrics` chunks older than 7 days; drop `metrics_1m` chunks older than 30 days.

### Redis Usage
- `rl:<ip|key>`: Sliding-window rate limiting on login and agent ingest.
- `alert:cooldown:<fingerprint>`: TTL key (`cooldown_sec`) preventing duplicate notifications (FR-10).
- `alert:breach:<rule_id>:<server_id>`: First-breach timestamp for evaluating `duration_sec` before firing.
- `remediation:attempts:<server_id>:<action_key>`: Counter with TTL tracking the max-3 auto-remediation limit (FR-18).
- `ws:broadcast`: Pub/sub channel fanning out live metric snapshots, server status transitions, alert events, and task updates to connected frontend WebSocket clients.

---

## 7. API & Realtime Contracts

All HTTP endpoints are prefixed with `/api/v1`.

### Authentication & RBAC *(Our call: HttpOnly cookies or Bearer JWT)*
- `POST /auth/login` — Email/password -> returns JWT access token + HttpOnly refresh cookie (or Bearer JWT).
- `POST /auth/logout` — Invalidates refresh token / session.
- `GET /auth/me` — Current user profile & role.
- `POST /auth/demo-login` — Enabled only when `DEMO_MODE=true`; logs into a pre-seeded demo account (`admin`, `operator`, or `viewer`) without credentials.
- `GET /users`, `POST /users`, `PATCH /users/:id` *(Admin only, Phase 3)* — Create users, change role (`admin`|`operator`|`viewer`), or deactivate accounts. First admin outside Demo Mode is bootstrapped on startup from `INITIAL_ADMIN_EMAIL` and `INITIAL_ADMIN_PASSWORD` env vars if `users` is empty.
- **RBAC Matrix (FR-19):**
  - `viewer`: Read-only (`GET` servers, metrics, alerts, tasks, audit logs, `WS /ws`).
  - `operator`: Viewer + create non-production actions + request production actions.
  - `admin`: Operator + manage users, manage servers/enrollment tokens, manage alert rules, approve/reject production tasks.

### Server & Agent Enrollment
- `POST /enroll/token` *(Admin)* — Generates a 32-byte random single-use token (15m TTL default), stores `SHA-256(token)`, returns plaintext token + copyable one-liner install/run command.
- `POST /agent/register` *(Public, token-authenticated)* — Validates unused, unexpired token atomically (`UPDATE ... WHERE used_at IS NULL`), creates `servers` + `agents` record, returns `agent_id` + 32-byte permanent `agent_secret` (stored hashed via `SHA-256` on backend; high-entropy random secret makes fast constant-time hash lookup safe at 50 req/s).
- `GET /servers`, `GET /servers/:id`, `PATCH /servers/:id` (name/tags), `DELETE /servers/:id`.

### Metrics & Agent Task Loop (Option A)
- `POST /agent/metrics` *(Agent Auth: `X-Agent-ID` + `X-Agent-Secret`)*
  - Accepts a batch of metric samples (1 normally, up to N when flushing local buffer after reconnect).
  - Updates `servers.last_seen = NOW()`, sets `status = 'online'`, inserts into `metrics`, publishes latest point to `ws:broadcast`, and triggers async alert evaluation.
  - Queries `tasks` where `server_id = $1 AND status = 'queued'` (marking them `dispatched`) and returns `{ "ack": true, "tasks": [...] }`.
- `POST /agent/tasks/:id/result` *(Agent Auth)* — Agent reports `succeeded` or `failed` + structured output (e.g., service list, container list, truncated logs). Appends to `audit_logs` and broadcasts task update via WS.
- `GET /servers/:id/metrics?range=1h|24h|7d` — Queries raw `metrics` for `1h` and `metrics_1m` for `24h`/`7d`.
- **Heartbeat Monitor:** Background Go ticker runs every 10s; marks any `online` server with `last_seen < NOW() - 30s` as `offline` (FR-4), fires an `offline` alert, and broadcasts status change.

### Alerts, Actions & Audit
- `GET /alert-rules`, `POST /alert-rules`, `PATCH /alert-rules/:id`, `DELETE /alert-rules/:id` *(Admin for writes)*.
- `GET /alerts?status=firing|resolved&server_id=` — Grouped by server/incident.
- `POST /servers/:id/actions` *(Operator/Admin)* — Validates action against strict allowlist. If server has tag `production` and action is risky (`service.restart`, `docker.stop`, `docker.start`), sets `status = 'pending_approval'` and `requires_approval = true`; otherwise `status = 'queued'`.
- `GET /tasks?status=&server_id=`
- `POST /tasks/:id/approve` & `POST /tasks/:id/reject` *(Admin)* — Enforces `approved_by != requested_by` (FR-16: another admin must approve). Moves approved task to `queued`.
- `GET /audit-logs?action=&actor=&from=&to=` *(All authenticated roles, read-only)*.
- `WS /ws` — Authenticated WebSocket pushing typed events (`metric.update`, `server.status`, `alert.event`, `task.update`).

---

## 8. Smart Alerting & Capacity Insight Engine

1. **Threshold Rules with Duration & Anti-Noise (FR-9, FR-10, FR-11):**
   - Each metric ingest evaluates matching enabled rules.
   - A rule only fires after remaining breached continuously for `duration_sec` (tracked in Redis).
   - Fingerprint `rule:<rule_id>:server:<server_id>` groups alerts per server/incident and enforces `cooldown_sec` in Redis before re-notifying.
   - Auto-resolves when metric returns below threshold and sends a recovery notice.
2. **Anomaly Detection (FR-13):**
   - Background worker runs every 60s per active server over a rolling baseline window (default: last 60 minutes from `metrics_1m`, minimum 30 data points).
   - Computes mean ($\mu$) and standard deviation ($\sigma$) for `cpu`, `ram`, and `load_1m`.
   - Flags an anomaly if current value exceeds $\mu + 3\sigma$ (with a minimum floor delta, e.g. +10% CPU, to avoid false alarms on flat idle servers).
3. **Disk Capacity Prediction (FR-14):**
   - Background worker runs every 15 minutes per server using `metrics_1m` (hourly buckets over the last 24h–7d, minimum 6 hours of data).
   - Fits ordinary least squares linear regression $y = mx + b$ on disk usage percentage.
   - If slope $m > 0$, computes estimated time until disk reaches 95% and 100%, exposed on `GET /servers/:id` (and triggers a warning alert if ETA < 7 days).
4. **Notification Dispatcher (FR-12):**
   - Clean `Notifier` interface (`Send(ctx, AlertEvent) error`).
   - Initial implementation: **Telegram Bot API** (`TELEGRAM_BOT_TOKEN` + `TELEGRAM_CHAT_ID`), with a mock/in-memory notifier for tests and Demo Mode.

---

## 9. Safe Operational Actions & Auto-Remediation

### Strict Allowlist (FR-15)
Enforced in depth across **backend** and **agent**:
- **Authoritative boundary (Agent):** Each agent loads `allowed_services` and `allowed_containers` from its local root-owned config file (`/etc/serverpulse/agent.yaml`). The agent never executes any service or container outside this local allowlist, even if the backend were compromised.
- **Discovery & Pre-validation (Backend + UI):** During `POST /agent/register` and periodically on heartbeat, the agent reports its read-only allowlist into `agents.capabilities`. Backend validates action type, strict parameter regex, and checks against reported capabilities; UI renders safe dropdowns from those capabilities.
- Supported actions:
  - `service.list` *(read-only, no approval needed)* — Lists allowlisted/active `systemd` units.
  - `service.restart` *(risky)* — Restarts a specific service name matching `^[a-zA-Z0-9@._-]+$` AND present in agent's local `allowed_services` config. Executed via `exec.Command("systemctl", "restart", name)` (never via a shell).
  - `docker.list` *(read-only)* — Lists containers via Docker Engine API / SDK.
  - `docker.start` / `docker.stop` *(risky)* — Operates only on container ID/name matching allowlist/prefix.
  - `docker.logs` *(read-only)* — Fetches last N lines (capped at 200 lines) of a container.

### Approval & Auto-Remediation (FR-16, FR-17, FR-18)
- **Production Manual Approval:** Any manual risky action requested by a user on a server tagged `production` enters `pending_approval` and requires approval by a different `admin` (`approved_by != requested_by`).
- **Auto-Remediation on Production (Option A):** An alert rule (created/enabled only by an `admin`) can optionally attach an allowlisted `auto_remediate_action` (e.g., `service.restart` for `nginx`). Because an admin explicitly authorized the rule, auto-remediation **executes automatically without manual approval** (even on `production` servers), capped at **3 attempts** (tracked in Redis). Every attempt writes to `audit_logs` (`actor_type = 'system'`). On the 4th breach/failure, auto-remediation halts and escalates with a `critical` Telegram notification.
- **Audit Log:** Every login, user change, enrollment, rule change, action request, approval/rejection, task result, and auto-remediation attempt writes an immutable row to `audit_logs`.

---

## 10. Agent & Simulator (Demo Mode)

### Linux Agent (`agent/cmd/agent`)
- Single static Go binary (`CGO_ENABLED=0`) targeting Linux (`amd64`/`arm64`).
- Uses `gopsutil` for CPU, RAM, disk, network, load, and uptime.
- Config via YAML or env vars (`SERVERPULSE_URL`, `AGENT_ID`, `AGENT_SECRET`, `INTERVAL`, `ALLOWED_SERVICES`).
- Enrollment subcommand: `serverpulse-agent enroll --url ... --token ...` writes credentials to `/etc/serverpulse/agent.yaml` (mode `0600`).
- Runs as non-root user `serverpulse` (with scoped `docker` group or minimal `sudoers` rule only for `systemctl restart <allowlisted>`).
- Local bounded ring buffer (default: 360 samples = 1 hour at 10s interval) flushed in batches on reconnect with exponential backoff (1s -> 60s max + jitter).

### Simulator & Demo Bootstrap (`agent/cmd/simulator` + Backend Demo Seeder)
- Runs in two modes:
  1. **Demo Mode** (`DEMO_MODE=true` in `docker-compose.yml`):
     - On startup, the backend demo seeder backfills **7 days of synthetic historical metrics** into TimescaleDB, refreshes `metrics_1m` continuous aggregates, and pre-seeds demo accounts (`admin`, `operator`, `viewer`), alert rules, 1–2 active alerts, and 1 pending `production` approval task — so anomaly detection (30m window) and disk prediction (6h+ window) work **immediately on first boot** using the exact same math as production.
     - The simulator then continuously streams live metrics for 6–8 virtual servers (`prod-api-01`, `prod-db-01`, `staging-web-01`, etc.) with diurnal load, periodic CPU spikes, steady disk growth, and simulated service/Docker task responses.
  2. **Load Test Mode:** `--count 500 --interval 10s` to verify the 500-agent NFR and measure ingest latency & DB/RAM usage.

---

## 11. Frontend Dashboard (`web/`)

- **Stack:** Next.js (App Router), TypeScript, Tailwind CSS, Recharts.
- **Key Views:**
  - **Login / Demo Entry:** Standard login plus one-click Demo Mode role buttons (`Demo Admin`, `Demo Operator`, `Demo Viewer`) when `NEXT_PUBLIC_DEMO_MODE=true`.
  - **Overview:** Summary KPIs (Total, Online, Offline, Active Alerts), tag filter (`production`, `staging`), server table with live sparklines/status badges.
  - **Server Detail:** Live WebSocket charts (CPU, RAM, Disk, Network), range switcher (`1h`, `24h`, `7d`), anomaly highlight markers, disk exhaustion ETA card, and Safe Actions panel (Services + Docker).
  - **Alerts & Rules:** Active/resolved incidents grouped by server, rule builder form, anomaly & disk prediction feed.
  - **Approvals, Users & Audit Log:** Pending production action approval queue (Approve/Reject with requester vs approver check), lightweight Admin Users management page (Phase 3), and filterable read-only audit log table.

---

## 12. Phased Delivery, Multi-Worker & Skill Verification Strategy

1. **Phase 1 (MVP + Simulator/Demo Mode):** Repo scaffolding, Docker Compose (TimescaleDB + Redis), DB migrations, Auth/RBAC foundation, Enrollment + Agent + Simulator, Metrics ingest + Heartbeat monitor, Live WS Overview & Server Detail UI.
2. **Phase 2 (Smart Alerting & Insights):** Alert rule CRUD, duration/dedup/cooldown engine, Telegram notifier, rolling-window anomaly detection, linear-regression disk prediction, historical 24h/7d continuous aggregate charts.
3. **Phase 3 (Safe Actions, RBAC, Approval & Audit):** Allowlisted systemd/Docker actions on agent & simulator, production dual-admin approval workflow, auto-remediation (max 3 retries + escalation), immutable audit log UI, 500-agent load test & >=70% backend coverage verification.

### Multi-Worker & Skill Quality Gates *(User-requested)*
During implementation, work will be parallelized across specialized workers:
- **Backend Worker (Go):** API, TimescaleDB/Redis, alert engine, tests.
- **Agent & Simulator Worker (Go):** `gopsutil` collector, buffer/backoff, allowlisted executor, Demo & 500-agent simulator.
- **Frontend Worker (Next.js):** Dashboard UI, WebSocket state, charts, approval & audit views.
- **Verification Gates:** Dedicated reviews using installed skills for **UI/UX & accessibility** (`superior-ui` / `superior-ui-audit` / `accessibility-engineering`), **API & Agent Security** (`superior-api-security` / `security-and-hardening`), and **Backend Logic & Code Review** (`superior-logic` / `superior-code-review` / `verification-before-completion`).

---

## 13. Decisions Summary (User vs. Our Calls vs. Left to Builder)

| Area | Decision | Owner |
|---|---|---|
| Backend & Agent language | Go | User |
| Architecture | Option A: Modular Monolith + Outbound HTTPS Agent + TimescaleDB + Redis | User |
| Target Agent OS | Linux (systemd + Docker) | User (confirmed default) |
| Primary Notifier | Telegram Bot API (email later) | User (confirmed default) |
| Initial Scope | Phases 1–3 + Demo Mode in Phase 1 (Phase 4 deferred) | User (confirmed default) |
| Execution style | Parallel workers + installed UI, Security, Backend skills | User |
| Auto-remediation on `production` | Option A: Runs automatically (admin pre-authorized rule), max 3 attempts, audited, escalates on 4th | User |
| Demo Mode cold-start data | Backfill 7d synthetic history + refresh `metrics_1m` + seed pending approval on startup | Our call |
| Per-server allowlist boundary | Agent local config is authoritative; reported to `agents.capabilities` for backend pre-check & UI dropdowns | Our call |
| User management & bootstrap | Env-var first-admin bootstrap + lightweight `/users` CRUD & Admin UI in Phase 3 | Our call (adjustable) |
| Go HTTP router & DB driver | `chi` + `pgx/v5` + raw SQL migrations | Our call / Builder |
| Auth token transport | JWT access + HttpOnly refresh cookie | Our call (adjustable) |
| Agent secret hashing | High-entropy 32-byte random secret hashed with `SHA-256` | Our call |
| UI component primitives & visual theme | Tailwind CSS + clean dark/light operational dashboard theme | Builder |
| Specific chart library config & responsive breakpoints | Recharts + responsive grid | Builder |
