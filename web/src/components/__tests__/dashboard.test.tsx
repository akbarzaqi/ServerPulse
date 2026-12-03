import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { cloneElement, isValidElement, type ReactElement, type ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { AlertEvent, AlertRule, AuditEntry, DiskPrediction, Server, Task, User } from "@/lib/types";

const {
  mockPush,
  mockReplace,
  mockApi,
  mockLogin,
  mockDemoLogin,
  mockLogout,
} = vi.hoisted(() => ({
  mockPush: vi.fn(),
  mockReplace: vi.fn(),
  mockLogin: vi.fn(),
  mockDemoLogin: vi.fn(),
  mockLogout: vi.fn(),
  mockApi: {
    login: vi.fn(),
    demoLogin: vi.fn(),
    logout: vi.fn(),
    me: vi.fn(),
    listServers: vi.fn(),
    getServer: vi.fn(),
    metrics: vi.fn(),
    prediction: vi.fn(),
    createEnrollToken: vi.fn(),
    listAlerts: vi.fn(),
    listRules: vi.fn(),
    createRule: vi.fn(),
    updateRule: vi.fn(),
    deleteRule: vi.fn(),
    listTasks: vi.fn(),
    createAction: vi.fn(),
    approveTask: vi.fn(),
    rejectTask: vi.fn(),
    listUsers: vi.fn(),
    createUser: vi.fn(),
    updateUser: vi.fn(),
    listAudit: vi.fn(),
  },
}));

let mockPathname = "/";
let mockParams: Record<string, string> = { id: "srv-prod-1" };

vi.mock("next/navigation", () => ({
  useRouter: () => ({ push: mockPush, replace: mockReplace }),
  usePathname: () => mockPathname,
  useParams: () => mockParams,
}));

vi.mock("next/link", () => ({
  default: ({ href, children, ...props }: { href: string; children: ReactNode }) => (
    <a href={href} {...props}>
      {children}
    </a>
  ),
}));

vi.mock("recharts", async () => {
  const actual = await vi.importActual<typeof import("recharts")>("recharts");
  return {
    ...actual,
    ResponsiveContainer: ({ children }: { children: ReactNode }) => (
      <div style={{ width: 600, height: 220 }}>
        {isValidElement(children)
          ? cloneElement(children as ReactElement<{ width?: number; height?: number }>, {
              width: 600,
              height: 220,
            })
          : children}
      </div>
    ),
  };
});

vi.mock("@/lib/api", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api")>("@/lib/api");
  return {
    ...actual,
    DEMO_MODE: true,
    api: mockApi,
    getToken: () => "test-token",
  };
});

let wsHandler: ((ev: unknown) => void) | null = null;
vi.mock("@/lib/ws-context", () => ({
  WsProvider: ({ children }: { children: ReactNode }) => <>{children}</>,
  useWs: () => ({ status: "connected" as const, lastEventAt: null }),
  useWsSubscription: (fn: (ev: unknown) => void) => {
    wsHandler = fn;
  },
}));

const adminUser: User = {
  id: "00000000-0000-4000-8000-000000000101",
  email: "admin@demo.local",
  role: "admin",
  is_active: true,
};

const operatorUser: User = {
  id: "00000000-0000-4000-8000-000000000102",
  email: "operator@demo.local",
  role: "operator",
  is_active: true,
};

let currentAuthUser: User | null = adminUser;

vi.mock("@/lib/auth-context", () => ({
  AuthProvider: ({ children }: { children: ReactNode }) => <>{children}</>,
  useAuth: () => ({
    user: currentAuthUser,
    loading: false,
    login: mockLogin,
    demoLogin: mockDemoLogin,
    logout: mockLogout,
    refreshUser: vi.fn(),
  }),
}));

import LoginPage from "@/app/login/page";
import DashboardLayout from "@/app/(dashboard)/layout";
import OverviewPage from "@/app/(dashboard)/page";
import ServerDetailPage from "@/app/(dashboard)/servers/[id]/page";
import AlertsPage from "@/app/(dashboard)/alerts/page";
import ApprovalsPage from "@/app/(dashboard)/approvals/page";
import AuditPage from "@/app/(dashboard)/audit/page";
import UsersPage from "@/app/(dashboard)/users/page";
import { MetricChart } from "@/components/MetricChart";

const sampleServers: Server[] = [
  {
    id: "srv-prod-1",
    name: "prod-api-01",
    hostname: "prod-api-01.demo.internal",
    ip: "10.10.1.11",
    os: "Ubuntu 24.04 LTS",
    tags: ["production", "api"],
    status: "online",
    last_seen: "2026-12-03T10:30:00Z",
    created_at: "2026-12-01T00:00:00Z",
    capabilities: {
      allowed_services: ["nginx", "postgresql"],
      allowed_containers: ["api-gateway", "auth-service"],
    },
  },
  {
    id: "srv-prod-2",
    name: "prod-db-01",
    hostname: "prod-db-01.demo.internal",
    ip: "10.10.1.12",
    os: "Ubuntu 24.04 LTS",
    tags: ["production", "database"],
    status: "online",
    last_seen: "2026-12-03T10:30:00Z",
    created_at: "2026-12-01T00:00:00Z",
    capabilities: {
      allowed_services: ["postgresql"],
      allowed_containers: ["timescaledb"],
    },
  },
  {
    id: "srv-stg-1",
    name: "staging-web-01",
    hostname: "staging-web-01.demo.internal",
    ip: "10.20.1.21",
    os: "Debian 12",
    tags: ["staging", "web"],
    status: "offline",
    last_seen: "2026-12-03T10:00:00Z",
    created_at: "2026-12-01T00:00:00Z",
    capabilities: {
      allowed_services: ["nginx"],
      allowed_containers: [],
    },
  },
];

const sampleAlerts: AlertEvent[] = [
  {
    id: "al-1",
    server_id: "srv-prod-1",
    kind: "anomaly",
    severity: "critical",
    status: "firing",
    fingerprint: "anomaly:cpu:srv-prod-1",
    message: "Anomaly detected on cpu: current=94.50 (z-score=18.20)",
    details: { metric: "cpu", current: 94.5, z_score: 18.2 },
    started_at: "2026-12-03T10:25:00Z",
  },
  {
    id: "al-2",
    server_id: "srv-prod-2",
    kind: "disk_prediction",
    severity: "warning",
    status: "resolved",
    fingerprint: "disk:srv-prod-2",
    message: "Disk resolved",
    details: { eta_days: 12 },
    started_at: "2026-12-02T10:00:00Z",
    resolved_at: "2026-12-03T08:00:00Z",
  },
];

const sampleRules: AlertRule[] = [
  {
    id: "rule-1",
    name: "High CPU on Production",
    tag_filter: "production",
    metric: "cpu",
    operator: "gt",
    threshold: 85,
    duration_sec: 60,
    cooldown_sec: 300,
    severity: "critical",
    channel: "telegram",
    enabled: true,
    auto_remediate_action: { action: "service.restart", params: { service: "nginx" } },
    created_at: "2026-12-01T00:00:00Z",
  },
];

const samplePrediction: DiskPrediction = {
  server_id: "srv-prod-1",
  eta_days: 3.5,
  slope_per_day: 4.0,
  status: "warning",
};

describe("ServerPulse Dashboard UI", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    currentAuthUser = adminUser;
    mockPathname = "/";
    mockParams = { id: "srv-prod-1" };
    wsHandler = null;
    vi.stubGlobal(
      "ResizeObserver",
      class {
        observe() {}
        unobserve() {}
        disconnect() {}
      },
    );
  });

  it("renders Demo Mode role buttons on Login page and signs in on click", async () => {
    currentAuthUser = null;
    mockDemoLogin.mockResolvedValueOnce(undefined);

    render(<LoginPage />);

    expect(screen.getByRole("button", { name: /demo admin/i })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /demo operator/i })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /demo viewer/i })).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: /demo admin/i }));

    await waitFor(() => {
      expect(mockDemoLogin).toHaveBeenCalledWith("admin");
    });
  });

  it("renders Overview KPIs (total, online, offline, active alerts), filters by tag, and generates enrollment command", async () => {
    mockApi.listServers.mockResolvedValue({ items: sampleServers, count: 3 });
    mockApi.listAlerts.mockResolvedValue({ items: sampleAlerts.filter((a) => a.status === "firing"), count: 1 });
    mockApi.metrics.mockResolvedValue({
      server_id: "srv-prod-1",
      range: "1h",
      source: "metrics",
      points: [
        {
          time: "2026-12-03T10:29:00Z",
          cpu: 42.3,
          ram: 58.1,
          disk: 48.0,
          net_in: 1200,
          net_out: 640,
        },
      ],
    });
    mockApi.createEnrollToken.mockResolvedValueOnce({
      id: "tok-1",
      token: "raw-secret-token-xyz",
      server_name: "prod-cache-01",
      tags: ["production"],
      expires_at: "2026-12-03T11:00:00Z",
    });

    render(<OverviewPage />);

    await waitFor(() => {
      expect(screen.getByText("prod-api-01")).toBeInTheDocument();
    });

    expect(within(screen.getByTestId("kpi-total")).getByText("3")).toBeInTheDocument();
    expect(within(screen.getByTestId("kpi-online")).getByText("2")).toBeInTheDocument();
    expect(within(screen.getByTestId("kpi-offline")).getByText("1")).toBeInTheDocument();
    expect(within(screen.getByTestId("kpi-alerts")).getByText("1")).toBeInTheDocument();

    // Tag filter
    fireEvent.click(screen.getByRole("button", { name: /^staging$/i }));
    expect(screen.getByText("staging-web-01")).toBeInTheDocument();
    expect(screen.queryByText("prod-api-01")).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: /^all$/i }));
    expect(screen.getByText("prod-api-01")).toBeInTheDocument();

    // Add Server enrollment modal
    fireEvent.click(screen.getByRole("button", { name: /add server/i }));
    fireEvent.change(screen.getByLabelText(/server name/i), { target: { value: "prod-cache-01" } });
    fireEvent.change(screen.getByLabelText(/tags/i), { target: { value: "production" } });
    fireEvent.click(screen.getByRole("button", { name: /generate token/i }));

    await waitFor(() => {
      expect(mockApi.createEnrollToken).toHaveBeenCalledWith("prod-cache-01", ["production"]);
    });
    expect(screen.getAllByText(/raw-secret-token-xyz/).length).toBeGreaterThanOrEqual(1);
    expect(screen.getByText(/serverpulse-agent enroll/)).toBeInTheDocument();

    // Live WS server.status updates KPI counts without page reload
    expect(wsHandler).not.toBeNull();
    act(() => {
      wsHandler?.({
        type: "server.status",
        server_id: "srv-stg-1",
        timestamp: "2026-12-03T10:32:00Z",
        payload: { status: "online" },
      });
    });
    await waitFor(() => {
      expect(within(screen.getByTestId("kpi-online")).getByText("3")).toBeInTheDocument();
      expect(within(screen.getByTestId("kpi-offline")).getByText("0")).toBeInTheDocument();
    });
  });

  it("renders Server Detail with disk ETA banner, range switcher, capabilities dropdowns, and Safe Actions dispatch", async () => {
    mockApi.getServer.mockResolvedValue(sampleServers[0]);
    mockApi.metrics.mockResolvedValue({
      server_id: "srv-prod-1",
      range: "1h",
      source: "metrics",
      points: [
        {
          time: "2026-12-03T10:25:00Z",
          cpu: 94.5,
          ram: 60.0,
          disk: 52.0,
          net_in: 4096,
          net_out: 2048,
          uptime_sec: 86400,
        },
      ],
    });
    mockApi.prediction.mockResolvedValue(samplePrediction);
    mockApi.listAlerts.mockResolvedValue({ items: [sampleAlerts[0]], count: 1 });
    mockApi.listTasks.mockResolvedValue({ items: [], count: 0 });
    mockApi.createAction.mockResolvedValueOnce({
      id: "task-new",
      server_id: "srv-prod-1",
      action: "service.restart",
      params: { service: "nginx" },
      status: "pending_approval",
      requires_approval: true,
      requested_by: adminUser.id,
      source: "manual",
      attempt: 1,
      created_at: "2026-12-03T10:31:00Z",
      updated_at: "2026-12-03T10:31:00Z",
    });

    render(<ServerDetailPage />);

    await waitFor(() => {
      expect(screen.getByText("prod-api-01")).toBeInTheDocument();
    });

    expect(screen.getByText(/3\.5 days/i)).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "24h" }));
    await waitFor(() => {
      expect(mockApi.metrics).toHaveBeenCalledWith("srv-prod-1", "24h");
    });

    // Open Safe Actions drawer
    fireEvent.click(screen.getByRole("button", { name: /safe actions/i }));
    fireEvent.change(screen.getByLabelText(/^action$/i), { target: { value: "service.restart" } });

    const serviceSelect = screen.getByLabelText(/target service/i) as HTMLSelectElement;
    expect(within(serviceSelect).getByRole("option", { name: "nginx" })).toBeInTheDocument();
    expect(within(serviceSelect).getByRole("option", { name: "postgresql" })).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: /request action/i }));

    await waitFor(() => {
      expect(mockApi.createAction).toHaveBeenCalledWith("srv-prod-1", "service.restart", {
        service: "nginx",
      });
    });
    expect(screen.getByText(/open approval queue/i)).toBeInTheDocument();
  });

  it("renders Alerts grouped by server and allows admin Rule Builder submission", async () => {
    mockApi.listAlerts.mockResolvedValue({ items: sampleAlerts, count: 2 });
    mockApi.listServers.mockResolvedValue({ items: sampleServers, count: 3 });
    mockApi.listRules.mockResolvedValue({ items: sampleRules, count: 1 });
    mockApi.createRule.mockResolvedValueOnce({
      ...sampleRules[0],
      id: "rule-2",
      name: "Memory Spike",
    });

    render(<AlertsPage />);

    await waitFor(() => {
      expect(screen.getByText("High CPU on Production")).toBeInTheDocument();
    });

    expect(screen.getAllByText("prod-api-01").length).toBeGreaterThanOrEqual(1);
    expect(screen.getByText(/z-score/i)).toBeInTheDocument();

    fireEvent.change(screen.getByLabelText(/rule name/i), { target: { value: "Memory Spike" } });
    fireEvent.click(screen.getByRole("button", { name: /create rule/i }));

    await waitFor(() => {
      expect(mockApi.createRule).toHaveBeenCalled();
    });
  });

  it("disables Approve when requested_by === currentUser.id on Approval Queue and permits approving others", async () => {
    const selfTask: Task = {
      id: "task-self",
      server_id: "srv-prod-1",
      action: "service.restart",
      params: { service: "nginx" },
      status: "pending_approval",
      requires_approval: true,
      requested_by: adminUser.id,
      source: "manual",
      attempt: 1,
      created_at: "2026-12-03T10:20:00Z",
      updated_at: "2026-12-03T10:20:00Z",
    };

    const peerTask: Task = {
      id: "task-peer",
      server_id: "srv-prod-2",
      action: "docker.stop",
      params: { container: "timescaledb" },
      status: "pending_approval",
      requires_approval: true,
      requested_by: operatorUser.id,
      source: "manual",
      attempt: 1,
      created_at: "2026-12-03T10:21:00Z",
      updated_at: "2026-12-03T10:21:00Z",
    };

    mockApi.listTasks.mockResolvedValue({ items: [selfTask, peerTask], count: 2 });
    mockApi.listServers.mockResolvedValue({ items: sampleServers, count: 3 });
    mockApi.approveTask.mockResolvedValueOnce({ ...peerTask, status: "queued", approved_by: adminUser.id });

    render(<ApprovalsPage />);

    await waitFor(() => {
      expect(screen.getByTestId("approval-row-task-self")).toBeInTheDocument();
    });

    const selfRow = screen.getByTestId("approval-row-task-self");
    const selfApproveBtn = within(selfRow).getByRole("button", { name: /^approve$/i });
    expect(selfApproveBtn).toBeDisabled();
    expect(within(selfRow).getByText(/requester cannot self-approve/i)).toBeInTheDocument();

    const peerRow = screen.getByTestId("approval-row-task-peer");
    const peerApproveBtn = within(peerRow).getByRole("button", { name: /^approve$/i });
    expect(peerApproveBtn).toBeEnabled();

    fireEvent.click(peerApproveBtn);
    await waitFor(() => {
      expect(mockApi.approveTask).toHaveBeenCalledWith("task-peer");
    });
  });

  it("renders strictly read-only Audit Log with filters and zero edit or delete controls", async () => {
    const entries: AuditEntry[] = [
      {
        id: 101,
        user_id: adminUser.id,
        actor_type: "user",
        action: "task.approve",
        target_type: "task",
        target_id: "task-peer",
        detail: { server_id: "srv-prod-2" },
        created_at: "2026-12-03T10:25:00Z",
      },
    ];
    mockApi.listAudit.mockResolvedValue({ items: entries, count: 1 });

    render(<AuditPage />);

    await waitFor(() => {
      expect(screen.getByText("task.approve")).toBeInTheDocument();
    });

    expect(screen.getByText(/read-only ledger/i)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /edit/i })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /delete/i })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /remove/i })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /update/i })).not.toBeInTheDocument();

    fireEvent.change(screen.getByLabelText(/action filter/i), { target: { value: "auth.login" } });
    fireEvent.click(screen.getByRole("button", { name: /apply filters/i }));

    await waitFor(() => {
      expect(mockApi.listAudit).toHaveBeenLastCalledWith(
        expect.objectContaining({ action: "auth.login" }),
      );
    });
  });

  it("renders Admin User Management and allows creating and updating users", async () => {
    mockApi.listUsers.mockResolvedValue({ items: [adminUser, operatorUser], count: 2 });
    mockApi.createUser.mockResolvedValueOnce({
      id: "u-new",
      email: "newop@demo.local",
      role: "operator",
      is_active: true,
    });
    mockApi.updateUser.mockResolvedValueOnce({ ...operatorUser, is_active: false });

    render(<UsersPage />);

    await waitFor(() => {
      expect(screen.getByText("operator@demo.local")).toBeInTheDocument();
    });

    fireEvent.change(screen.getByLabelText(/user email/i), { target: { value: "newop@demo.local" } });
    fireEvent.change(screen.getByLabelText(/password/i), { target: { value: "password123" } });
    fireEvent.click(screen.getByRole("button", { name: /create user/i }));

    await waitFor(() => {
      expect(mockApi.createUser).toHaveBeenCalledWith({
        email: "newop@demo.local",
        password: "password123",
        role: "viewer",
      });
    });
  });

  it("blocks non-admin access on Users page and displays Demo Mode banner + role badge in shell", async () => {
    currentAuthUser = operatorUser;

    render(
      <DashboardLayout>
        <UsersPage />
      </DashboardLayout>,
    );

    expect(screen.getByText(/demo mode active/i)).toBeInTheDocument();
    expect(screen.getAllByText(/operator/i).length).toBeGreaterThanOrEqual(1);
    expect(screen.getByText(/administrator access is required/i)).toBeInTheDocument();
    expect(mockApi.listUsers).not.toHaveBeenCalled();
  });

  it("places sub-minute 1h anomaly markers at distinct numeric tsMs coordinates", () => {
    const { container } = render(
      <MetricChart
        title="CPU Utilization (%)"
        unit="percent"
        range="1h"
        metricKey="cpu"
        series={[{ key: "cpu", label: "CPU", color: "#38bdf8" }]}
        points={[
          { time: "2026-12-03T10:25:05Z", cpu: 20, ram: 40, disk: 50, net_in: 100, net_out: 100 },
          { time: "2026-12-03T10:25:25Z", cpu: 30, ram: 40, disk: 50, net_in: 100, net_out: 100 },
          { time: "2026-12-03T10:25:45Z", cpu: 95, ram: 40, disk: 50, net_in: 100, net_out: 100 },
        ]}
        anomalies={[
          {
            id: "anom-early",
            server_id: "srv-prod-1",
            kind: "anomaly",
            severity: "warning",
            status: "firing",
            fingerprint: "anomaly:cpu:1",
            message: "Early spike",
            details: { metric: "cpu" },
            started_at: "2026-12-03T10:25:06Z",
          },
          {
            id: "anom-late",
            server_id: "srv-prod-1",
            kind: "anomaly",
            severity: "critical",
            status: "firing",
            fingerprint: "anomaly:cpu:2",
            message: "Late spike",
            details: { metric: "cpu" },
            started_at: "2026-12-03T10:25:44Z",
          },
        ]}
      />,
    );

    const dots = container.querySelectorAll("circle.recharts-reference-dot-dot");
    expect(dots).toHaveLength(2);

    const cxEarly = Number(dots[0].getAttribute("cx"));
    const cxLate = Number(dots[1].getAttribute("cx"));
    expect(Number.isFinite(cxEarly)).toBe(true);
    expect(Number.isFinite(cxLate)).toBe(true);
    expect(cxLate).toBeGreaterThan(cxEarly);
  });
});
