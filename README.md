# ServerPulse

Lightweight server monitoring, smart alerting, and safe operational control plane built with a Go modular monolith backend, a static Linux Go agent, TimescaleDB + Redis persistence, and a real-time Next.js dashboard.

## Architecture

```
+-----------------------+       HTTPS (outbound only)       +---------------------------+
|  Linux Server Agent   | --------------------------------> |   Go Modular Monolith     |
|  - gopsutil/v4        |  POST /api/v1/agent/register      |   - chi/v5 + pgx/v5       |
|  - 360-sample ringbuf |  POST /api/v1/agent/metrics       |   - Auth / JWT + RBAC     |
|  - Allowlisted exec   |  POST /api/v1/agent/tasks/:id/... |   - Alert & Anomaly Engine|
+-----------------------+                                   |   - Dual-Admin Approvals  |
                                                            +-------------+-------------+
+-----------------------+                                                 |
|  Fleet Simulator      |  500-agent load & demo streaming                |
+-----------------------+ ------------------------------------------------+
                                                                          |
                                        +---------------------------------+---------------------------------+
                                        v                                                                   v
                          +---------------------------+                                       +---------------------------+
                          | PostgreSQL 16/TimescaleDB |                                       |         Redis 7           |
                          | - metrics hypertable (7d) |                                       | - Rate limits & cooldowns |
                          | - metrics_1m agg (30d)    |                                       | - Remediation attempts    |
                          | - append-only audit_logs  |                                       | - WS broadcast pub/sub    |
                          +---------------------------+                                       +-------------+-------------+
                                                                                                            |
                                                                                                WS /api/v1/ws
                                                                                                            v
                                                                                              +---------------------------+
                                                                                              |   Next.js 15 Dashboard    |
                                                                                              |   - Live charts & alerts  |
                                                                                              |   - Approvals & Audit log |
                                                                                              +---------------------------+
```

## Quickstart (Demo Mode)

Start the full stack (TimescaleDB, Redis, Go backend, 6-server demo fleet simulator, and Next.js dashboard):

```bash
docker compose -f deploy/docker-compose.yml up -d --build
```

Once all services report `healthy`:

- **Dashboard:** http://localhost:3000
- **Backend API & Health:** http://localhost:8080/healthz
- **Prometheus Metrics:** http://localhost:8080/metrics

### Demo Mode Guide

With `DEMO_MODE=true` (the default in `deploy/docker-compose.yml`), the backend idempotently seeds:

- **3 Demo Accounts** (selectable directly on `/login`, or via email/password `demo123456`):
  - `admin@demo.local` (`admin`) — full access, alert rule builder, user management, enrollment tokens, production approvals
  - `operator@demo.local` (`operator`) — trigger safe actions, request production restarts
  - `viewer@demo.local` (`viewer`) — read-only fleet, charts, alerts, and audit views (seeded demo user; clicking Demo Viewer / `POST /api/v1/auth/demo-login` issues a read-only `viewer` session for `demo@serverpulse.local`)
- **6 Virtual Servers** with 7 days of historical `metrics` + refreshed `metrics_1m` aggregates (`prod-api-01`, `prod-db-01`, `prod-worker-01`, `staging-web-01`, `staging-api-01`, `dev-cache-01`) streamed live by `simulator --mode demo`.
- **Active Signals Out of the Box:**
  - CPU anomaly alert firing on `prod-api-01` (z-score > 3 with >= 10% floor delta)
  - Disk exhaustion warning on `prod-db-01` (~3.5 days ETA via OLS linear regression)
  - One `pending_approval` production task (`service.restart nginx` on `prod-api-01` requested by `operator@demo.local`) ready for admin approval

## 2-Minute Linux Agent Onboarding

1. Sign in as an **admin**, click **Add Server** on the Overview page (or call `POST /api/v1/enroll/token`), enter a server name and tags (e.g. `production`, `api`), and copy the generated one-time token (`15m` TTL).
2. Build or copy the static Linux agent binary:

```bash
cd agent && CGO_ENABLED=0 GOOS=linux go build -o serverpulse-agent ./cmd/agent
```

3. Enroll once (redeems the single-use `SHA-256`-hashed token atomically and stores the generated 32-byte `agent_id` + `agent_secret`) and run:

```bash
./serverpulse-agent enroll \
  --url http://localhost:8080 \
  --token "<ONE_TIME_TOKEN>" \
  --config /etc/serverpulse/agent.yaml

./serverpulse-agent run --config /etc/serverpulse/agent.yaml
```

The agent uses outbound HTTPS only, buffers up to 360 samples (1 hour at 10s intervals) in memory during backend outages, and executes allowlisted commands (`service.list`, `service.restart`, `docker.list`, `docker.start`, `docker.stop`, `docker.logs`) via direct `exec.CommandContext` without shell invocation (`sh -c`).

## Security & Production Configuration

When deploying with `DEMO_MODE=false`:

- `JWT_SECRET` **must** be set to a cryptographically random secret of at least 32 bytes (startup fails closed if empty, shorter than 32 bytes, or set to the dev default).
- Set strong `POSTGRES_PASSWORD`, `REDIS_PASSWORD`, and `INITIAL_ADMIN_PASSWORD` values.
- Set `CORS_ALLOWED_ORIGINS` (and/or `NEXT_PUBLIC_APP_URL`) to your dashboard origin; `localhost:3000` is only added automatically in Demo Mode.
- If running behind a reverse proxy, set `TRUSTED_PROXIES` (comma-separated CIDRs) so rate limiting uses `X-Forwarded-For` / `X-Real-IP` only from trusted proxy peers.
- Production-tagged servers enforce dual-admin approval (`approved_by != requested_by`) on manual risky actions (`service.restart`, `docker.start`, `docker.stop`) and cap automatic remediation at 3 attempts before escalating.
- `audit_logs` is protected against `UPDATE`, `DELETE`, and `TRUNCATE` by PostgreSQL triggers.

## Verification & Load Test Results

- **Backend unit + race suite (`cd backend && go test ./... -race -coverprofile=coverage.out`):**
  - Offline (no Postgres): `70.2%` total statement coverage, `0` data races.
  - With live `timescale/timescaledb:latest-pg16` (`TEST_DATABASE_URL`): `84.5%` total statement coverage, `0` data races.
- **Agent unit + race suite (`cd agent && go test -count=1 ./... -race`):** All tests pass (`buffer`, `client`, `executor`), static Linux `serverpulse-agent` and `serverpulse-simulator` build cleanly (`CGO_ENABLED=0`).
- **Frontend (`cd web && pnpm test && pnpm typecheck && pnpm build`):** `25/25` Vitest unit/component tests pass, `tsc --noEmit` exits `0`, and `next build` generates all 9 routes.
- **500-Agent Load Test (`serverpulse-simulator --mode load --url http://localhost:8080 --count 500 --interval 10s --duration 60s`):**
  - Agents enrolled: `500` (`enroll failures: 0`)
  - Ingest requests over 60s: `2998` (`errors: 0`, `0.00%` error rate)
  - Latency (`p50` / `p95` / `p99`): `6ms` / `8ms` / `9ms`

## Repository Structure

- `agent/` — Go Linux agent (`cmd/agent`), fleet & load simulator (`cmd/simulator`), collector, ring buffer, allowlisted executor
- `backend/` — Go modular monolith (`cmd/server`), SQL migrations (`migrations/`), auth, RBAC, servers, metrics, smart alerts, actions, immutable audit log, WS hub, demo seeder
- `web/` — Next.js 15 App Router TypeScript dashboard with Tailwind CSS and Recharts
- `deploy/` — Multi-service `docker-compose.yml` (TimescaleDB, Redis, backend, simulator, web)
- `docs/` — Product requirements, architecture spec, and implementation plan
