// Shapes mirror the Go backend JSON (backend/internal/*).

export type Role = "admin" | "operator" | "viewer";
export type ServerStatus = "online" | "offline" | "unknown" | string;

export interface User {
  id: string;
  email: string;
  role: Role;
  is_active?: boolean;
  created_at?: string;
}

export interface TokenResponse {
  access_token: string;
  token_type: string;
  expires_in: number;
  user: User;
}

export interface Capabilities {
  allowed_services: string[];
  allowed_containers: string[];
}

export interface Server {
  id: string;
  name: string;
  hostname: string;
  ip: string;
  os: string;
  tags: string[];
  status: ServerStatus;
  last_seen?: string;
  created_at: string;
  capabilities?: Capabilities;
}

export interface MetricSample {
  time: string;
  server_id?: string;
  cpu: number;
  ram: number;
  disk: number;
  net_in: number;
  net_out: number;
  load_1m?: number;
  uptime_sec?: number;
}

export interface MetricPoint {
  time: string;
  cpu: number;
  cpu_max?: number;
  cpu_min?: number;
  ram: number;
  ram_max?: number;
  ram_min?: number;
  disk: number;
  disk_max?: number;
  disk_min?: number;
  net_in: number;
  net_in_max?: number;
  net_out: number;
  net_out_max?: number;
  load_1m?: number;
  uptime_sec?: number;
}

export type MetricRange = "1h" | "24h" | "7d";

export interface MetricsResponse {
  server_id: string;
  range: MetricRange;
  source: string;
  points: MetricPoint[];
}

export type PredictionStatus = "ok" | "warning" | "critical" | "insufficient_data";

export interface DiskPrediction {
  server_id: string;
  eta_days: number | null;
  slope_per_day: number;
  status: PredictionStatus;
}

export type AlertKind = "threshold" | "anomaly" | "disk_prediction" | "offline";
export type Severity = "info" | "warning" | "critical";

export interface AlertEvent {
  id: string;
  rule_id?: string;
  server_id: string;
  kind: AlertKind;
  severity: Severity;
  status: "firing" | "resolved";
  fingerprint: string;
  message: string;
  details: Record<string, unknown>;
  started_at: string;
  resolved_at?: string;
}

export type RuleMetric = "cpu" | "ram" | "disk" | "load" | "net_in" | "net_out";
export type RuleOperator = "gt" | "gte" | "lt" | "lte";

export interface AlertRule {
  id: string;
  name: string;
  server_id?: string;
  tag_filter?: string;
  metric: RuleMetric;
  operator: RuleOperator;
  threshold: number;
  duration_sec: number;
  cooldown_sec: number;
  severity: Severity;
  channel: string;
  enabled: boolean;
  auto_remediate_action?: { action: string; params?: Record<string, unknown> };
  created_at: string;
}

export type CreateRuleInput = Omit<AlertRule, "id" | "created_at">;

export type TaskStatus =
  | "pending_approval"
  | "queued"
  | "dispatched"
  | "succeeded"
  | "failed"
  | "rejected"
  | "expired";

export interface Task {
  id: string;
  server_id: string;
  action: string;
  params: Record<string, unknown>;
  status: TaskStatus;
  requires_approval: boolean;
  requested_by?: string;
  approved_by?: string;
  source: string;
  attempt: number;
  result?: unknown;
  created_at: string;
  updated_at: string;
}

export interface AuditEntry {
  id: number;
  user_id?: string;
  actor_type: string;
  action: string;
  target_type: string;
  target_id: string;
  detail: Record<string, unknown>;
  created_at: string;
}

export interface EnrollmentToken {
  id: string;
  token: string;
  server_name: string;
  tags: string[];
  expires_at: string;
}

export interface ListResponse<T> {
  items: T[];
  count: number;
}

export type WsEvent =
  | { type: "metric.update"; server_id: string; timestamp: string; payload: MetricSample }
  | {
      type: "server.status";
      server_id: string;
      timestamp: string;
      payload: { status: ServerStatus; server?: Server };
    }
  | { type: "alert.event"; server_id: string; timestamp: string; payload: AlertEvent }
  | { type: "task.update"; server_id: string; timestamp: string; payload: Task };

export const SAFE_ACTIONS = {
  "service.list": { label: "List services", risky: false, target: null },
  "service.restart": { label: "Restart service", risky: true, target: "service" },
  "docker.list": { label: "List containers", risky: false, target: null },
  "docker.start": { label: "Start container", risky: true, target: "container" },
  "docker.stop": { label: "Stop container", risky: true, target: "container" },
  "docker.logs": { label: "Container logs", risky: false, target: "container" },
} as const;

export type ActionName = keyof typeof SAFE_ACTIONS;
