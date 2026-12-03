import type {
  AlertEvent,
  AlertRule,
  AuditEntry,
  CreateRuleInput,
  DiskPrediction,
  EnrollmentToken,
  ListResponse,
  MetricRange,
  MetricsResponse,
  Role,
  Server,
  Task,
  TokenResponse,
  User,
} from "./types";

export const API_URL = (process.env.NEXT_PUBLIC_API_URL ?? "http://localhost:8080").replace(/\/$/, "");
export const WS_URL = process.env.NEXT_PUBLIC_WS_URL ?? "ws://localhost:8080/api/v1/ws";
export const DEMO_MODE = process.env.NEXT_PUBLIC_DEMO_MODE === "true";

/** Seeded by the backend demo seeder (backend/internal/demo/seeder.go). */
export const DEMO_ACCOUNTS: Record<Exclude<Role, "viewer">, { email: string; password: string }> = {
  admin: { email: "admin@demo.local", password: "demo123456" },
  operator: { email: "operator@demo.local", password: "demo123456" },
};

export class ApiError extends Error {
  constructor(
    public status: number,
    message: string,
  ) {
    super(message);
    this.name = "ApiError";
  }
}

// Access tokens live strictly in JS module memory; silent renewal uses the HttpOnly
// refresh cookie via POST /api/v1/auth/refresh.
const NO_REFRESH_PATHS = new Set(["/auth/login", "/auth/demo-login", "/auth/refresh"]);
let accessToken: string | null = null;
let unauthorizedHandler: (() => void) | null = null;
let refreshPromise: Promise<TokenResponse> | null = null;

export function getToken(): string | null {
  return accessToken;
}

export function setToken(token: string | null): void {
  accessToken = token;
}

export function onUnauthorized(fn: (() => void) | null): void {
  unauthorizedHandler = fn;
}

interface RequestOptions {
  method?: string;
  body?: unknown;
  query?: Record<string, string | number | undefined>;
  auth?: boolean;
  _retried?: boolean;
}

async function refreshSession(): Promise<TokenResponse> {
  if (refreshPromise) return refreshPromise;
  refreshPromise = request<TokenResponse>("/auth/refresh", {
    method: "POST",
    auth: false,
  })
    .then(storeSession)
    .finally(() => {
      refreshPromise = null;
    });
  return refreshPromise;
}

async function request<T>(path: string, opts: RequestOptions = {}): Promise<T> {
  const url = new URL(`${API_URL}/api/v1${path}`);
  for (const [k, v] of Object.entries(opts.query ?? {})) {
    if (v !== undefined && v !== "") url.searchParams.set(k, String(v));
  }
  const headers: Record<string, string> = {};
  if (opts.body !== undefined) headers["Content-Type"] = "application/json";
  const token = getToken();
  if (token && opts.auth !== false) headers.Authorization = `Bearer ${token}`;

  let res: Response;
  try {
    res = await fetch(url.toString(), {
      method: opts.method ?? "GET",
      headers,
      credentials: "include",
      body: opts.body !== undefined ? JSON.stringify(opts.body) : undefined,
    });
  } catch {
    throw new ApiError(0, "Cannot reach the ServerPulse API");
  }

  let data: unknown = null;
  const text = await res.text();
  if (text) {
    try {
      data = JSON.parse(text);
    } catch {
      data = null;
    }
  }

  if (!res.ok) {
    const message =
      data && typeof data === "object" && "error" in data && typeof data.error === "string"
        ? data.error
        : `Request failed (${res.status})`;

    // Attempt one silent refresh on 401 for authenticated endpoints before ending the session.
    if (res.status === 401 && opts.auth !== false && !NO_REFRESH_PATHS.has(path)) {
      if (!opts._retried) {
        try {
          await refreshSession();
          return await request<T>(path, { ...opts, _retried: true });
        } catch {
          setToken(null);
          unauthorizedHandler?.();
          throw new ApiError(res.status, message);
        }
      }
      setToken(null);
      unauthorizedHandler?.();
    }
    throw new ApiError(res.status, message);
  }
  return data as T;
}

function storeSession(res: TokenResponse): TokenResponse {
  setToken(res.access_token);
  return res;
}

export const api = {
  login: (email: string, password: string) =>
    request<TokenResponse>("/auth/login", { method: "POST", body: { email, password }, auth: false }).then(
      storeSession,
    ),

  /** Viewer uses the server-side demo endpoint; admin/operator sign in as the seeded demo users. */
  demoLogin: (role: Role) =>
    role === "viewer"
      ? request<TokenResponse>("/auth/demo-login", { method: "POST", auth: false }).then(storeSession)
      : api.login(DEMO_ACCOUNTS[role].email, DEMO_ACCOUNTS[role].password),

  refresh: refreshSession,

  logout: async () => {
    try {
      await request<unknown>("/auth/logout", { method: "POST" });
    } finally {
      setToken(null);
    }
  },
  me: async () => {
    if (!getToken()) {
      await refreshSession();
    }
    return request<User>("/auth/me");
  },

  listServers: (q: { tag?: string; status?: string; search?: string } = {}) =>
    request<ListResponse<Server>>("/servers", { query: q }),
  getServer: (id: string) => request<Server>(`/servers/${id}`),
  metrics: (id: string, range: MetricRange) =>
    request<MetricsResponse>(`/servers/${id}/metrics`, { query: { range } }),
  prediction: (id: string) => request<DiskPrediction>(`/servers/${id}/prediction`),
  createEnrollToken: (server_name: string, tags: string[]) =>
    request<EnrollmentToken>("/enroll/token", { method: "POST", body: { server_name, tags } }),

  listAlerts: (q: { status?: string; severity?: string; server_id?: string; limit?: number } = {}) =>
    request<ListResponse<AlertEvent>>("/alerts", { query: q }),
  listRules: () => request<ListResponse<AlertRule>>("/alert-rules"),
  createRule: (rule: Partial<CreateRuleInput>) => request<AlertRule>("/alert-rules", { method: "POST", body: rule }),
  updateRule: (id: string, patch: Partial<CreateRuleInput>) =>
    request<AlertRule>(`/alert-rules/${id}`, { method: "PATCH", body: patch }),
  deleteRule: (id: string) => request<unknown>(`/alert-rules/${id}`, { method: "DELETE" }),

  listTasks: (q: { status?: string; server_id?: string; limit?: number } = {}) =>
    request<ListResponse<Task>>("/tasks", { query: q }),
  createAction: (serverId: string, action: string, params?: Record<string, unknown>) =>
    request<Task>(`/servers/${serverId}/actions`, { method: "POST", body: { action, params } }),
  approveTask: (id: string) => request<Task>(`/tasks/${id}/approve`, { method: "POST" }),
  rejectTask: (id: string) => request<Task>(`/tasks/${id}/reject`, { method: "POST" }),

  listUsers: () => request<ListResponse<User>>("/users"),
  createUser: (u: { email: string; password: string; role: Role }) =>
    request<User>("/users", { method: "POST", body: u }),
  updateUser: (id: string, patch: { role?: Role; is_active?: boolean }) =>
    request<User>(`/users/${id}`, { method: "PATCH", body: patch }),

  listAudit: (q: { action?: string; actor?: string; from?: string; to?: string; limit?: number } = {}) =>
    request<ListResponse<AuditEntry>>("/audit-logs", { query: q }),
};
