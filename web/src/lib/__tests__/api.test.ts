import { renderHook, act } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  ApiError,
  DEMO_ACCOUNTS,
  api,
  getToken,
  onUnauthorized,
  setToken,
} from "../api";
import { formatChartTime } from "../format";
import { buildWsUrl, useWebSocket } from "../ws";

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

describe("ServerPulse API client", () => {
  const fetchMock = vi.fn<typeof fetch>();

  beforeEach(() => {
    vi.stubGlobal("fetch", fetchMock);
    fetchMock.mockReset();
    setToken(null);
    onUnauthorized(null);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    setToken(null);
    onUnauthorized(null);
  });

  it("stores access token strictly in memory without using sessionStorage", () => {
    window.sessionStorage.clear();
    setToken("mem-only-jwt");
    expect(getToken()).toBe("mem-only-jwt");
    expect(window.sessionStorage.length).toBe(0);
    setToken(null);
    expect(getToken()).toBeNull();
  });

  it("handles 401 on authenticated calls by attempting refresh once, clearing token, and invoking onUnauthorized when refresh fails", async () => {
    setToken("expired-jwt");
    const unauthorizedCb = vi.fn();
    onUnauthorized(unauthorizedCb);

    fetchMock
      .mockResolvedValueOnce(jsonResponse({ error: "token expired" }, 401))
      .mockResolvedValueOnce(jsonResponse({ error: "refresh expired" }, 401));

    await expect(api.listServers()).rejects.toMatchObject({
      name: "ApiError",
      status: 401,
      message: "token expired",
    });

    expect(getToken()).toBeNull();
    expect(unauthorizedCb).toHaveBeenCalledTimes(1);
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(String(fetchMock.mock.calls[1][0])).toBe("http://localhost:8080/api/v1/auth/refresh");
    expect(fetchMock.mock.calls[1][1]?.method).toBe("POST");
    expect(fetchMock.mock.calls[1][1]?.credentials).toBe("include");
  });

  it("deduplicates concurrent /auth/refresh calls on 401 and retries original requests", async () => {
    setToken("stale-jwt");
    const unauthorizedCb = vi.fn();
    onUnauthorized(unauthorizedCb);

    fetchMock.mockImplementation(async (input) => {
      const url = String(input);
      if (url.endsWith("/auth/refresh")) {
        return jsonResponse({
          access_token: "fresh-jwt",
          token_type: "Bearer",
          expires_in: 900,
          user: { id: "u-1", email: "admin@demo.local", role: "admin" },
        });
      }
      if (url.includes("/servers")) {
        return getToken() === "fresh-jwt"
          ? jsonResponse({ items: [], count: 0 })
          : jsonResponse({ error: "expired" }, 401);
      }
      if (url.includes("/alerts")) {
        return getToken() === "fresh-jwt"
          ? jsonResponse({ items: [], count: 0 })
          : jsonResponse({ error: "expired" }, 401);
      }
      return jsonResponse({}, 404);
    });

    const [servers, alerts] = await Promise.all([api.listServers(), api.listAlerts()]);
    expect(servers.count).toBe(0);
    expect(alerts.count).toBe(0);
    expect(getToken()).toBe("fresh-jwt");
    expect(unauthorizedCb).not.toHaveBeenCalled();

    const refreshCalls = fetchMock.mock.calls.filter(([u]) => String(u).endsWith("/auth/refresh"));
    expect(refreshCalls).toHaveLength(1);
  });

  it("attempts /auth/refresh on me() when accessToken is null", async () => {
    setToken(null);
    fetchMock
      .mockResolvedValueOnce(
        jsonResponse({
          access_token: "restored-jwt",
          token_type: "Bearer",
          expires_in: 900,
          user: { id: "u-1", email: "admin@demo.local", role: "admin" },
        }),
      )
      .mockResolvedValueOnce(jsonResponse({ id: "u-1", email: "admin@demo.local", role: "admin" }));

    const profile = await api.me();
    expect(profile.email).toBe("admin@demo.local");
    expect(getToken()).toBe("restored-jwt");
    expect(String(fetchMock.mock.calls[0][0])).toBe("http://localhost:8080/api/v1/auth/refresh");
    expect(String(fetchMock.mock.calls[1][0])).toBe("http://localhost:8080/api/v1/auth/me");
    expect((fetchMock.mock.calls[1][1]?.headers as Record<string, string>)?.Authorization).toBe(
      "Bearer restored-jwt",
    );
  });

  it("does not trigger onUnauthorized on failed login (auth: false)", async () => {
    const unauthorizedCb = vi.fn();
    onUnauthorized(unauthorizedCb);

    fetchMock.mockResolvedValueOnce(jsonResponse({ error: "invalid email or password" }, 401));

    await expect(api.login("bad@demo.local", "wrong")).rejects.toBeInstanceOf(ApiError);
    expect(unauthorizedCb).not.toHaveBeenCalled();
  });

  it("wraps network errors into ApiError with status 0", async () => {
    fetchMock.mockRejectedValueOnce(new TypeError("Failed to fetch"));

    await expect(api.me()).rejects.toMatchObject({
      status: 0,
      message: "Cannot reach the ServerPulse API",
    });
  });

  it("demoLogin('viewer') posts to /auth/demo-login and stores access token", async () => {
    fetchMock.mockResolvedValueOnce(
      jsonResponse({
        access_token: "viewer-jwt",
        token_type: "Bearer",
        expires_in: 900,
        user: { id: "u-viewer", email: "viewer@demo.local", role: "viewer" },
      }),
    );

    const res = await api.demoLogin("viewer");
    expect(res.user.role).toBe("viewer");
    expect(getToken()).toBe("viewer-jwt");

    const [url, init] = fetchMock.mock.calls[0];
    expect(String(url)).toBe("http://localhost:8080/api/v1/auth/demo-login");
    expect(init?.method).toBe("POST");
    expect((init?.headers as Record<string, string>)?.Authorization).toBeUndefined();
  });

  it("demoLogin('admin') logs in with seeded admin demo credentials", async () => {
    fetchMock.mockResolvedValueOnce(
      jsonResponse({
        access_token: "admin-jwt",
        token_type: "Bearer",
        expires_in: 900,
        user: { id: "u-admin", email: DEMO_ACCOUNTS.admin.email, role: "admin" },
      }),
    );

    const res = await api.demoLogin("admin");
    expect(res.user.email).toBe("admin@demo.local");
    expect(getToken()).toBe("admin-jwt");

    const [url, init] = fetchMock.mock.calls[0];
    expect(String(url)).toBe("http://localhost:8080/api/v1/auth/login");
    expect(JSON.parse(String(init?.body))).toEqual(DEMO_ACCOUNTS.admin);
  });

  it("parses typed servers, alerts, tasks, metrics, prediction, and audit queries", async () => {
    setToken("valid-jwt");

    fetchMock
      .mockResolvedValueOnce(
        jsonResponse({
          items: [
            {
              id: "srv-1",
              name: "prod-api-01",
              hostname: "prod-api-01.internal",
              ip: "10.10.1.11",
              os: "Ubuntu 24.04",
              tags: ["production", "api"],
              status: "online",
              created_at: "2026-12-03T10:00:00Z",
              capabilities: {
                allowed_services: ["nginx"],
                allowed_containers: ["api-gateway"],
              },
            },
          ],
          count: 1,
        }),
      )
      .mockResolvedValueOnce(
        jsonResponse({
          items: [
            {
              id: "al-1",
              server_id: "srv-1",
              kind: "anomaly",
              severity: "warning",
              status: "firing",
              fingerprint: "anomaly:cpu:srv-1",
              message: "CPU spike",
              details: { z_score: 4.5 },
              started_at: "2026-12-03T10:00:00Z",
            },
          ],
          count: 1,
        }),
      )
      .mockResolvedValueOnce(
        jsonResponse({
          id: "task-1",
          server_id: "srv-1",
          action: "service.restart",
          params: { service: "nginx" },
          status: "pending_approval",
          requires_approval: true,
          requested_by: "u-op",
          source: "manual",
          attempt: 1,
          created_at: "2026-12-03T10:01:00Z",
          updated_at: "2026-12-03T10:01:00Z",
        }),
      )
      .mockResolvedValueOnce(
        jsonResponse({
          items: [
            {
              id: 42,
              actor_type: "user",
              action: "task.approve",
              target_type: "task",
              target_id: "task-1",
              detail: { action: "service.restart" },
              created_at: "2026-12-03T10:02:00Z",
            },
          ],
          count: 1,
        }),
      );

    const servers = await api.listServers({ tag: "production", status: "online" });
    expect(servers.count).toBe(1);
    expect(servers.items[0].capabilities?.allowed_services).toEqual(["nginx"]);
    expect(String(fetchMock.mock.calls[0][0])).toContain("tag=production&status=online");

    const alerts = await api.listAlerts({ status: "firing" });
    expect(alerts.items[0].kind).toBe("anomaly");

    const task = await api.createAction("srv-1", "service.restart", { service: "nginx" });
    expect(task.status).toBe("pending_approval");
    expect(task.requires_approval).toBe(true);

    const audit = await api.listAudit({
      action: "task.approve",
      actor: "u-admin",
      from: "2026-12-03T00:00:00Z",
    });
    expect(audit.items[0].id).toBe(42);
    expect(String(fetchMock.mock.calls[3][0])).toContain("action=task.approve");
    expect(String(fetchMock.mock.calls[3][0])).toContain("actor=u-admin");
  });
});

describe("WebSocket client helper", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("appends JWT token query param cleanly to WS URL", () => {
    expect(buildWsUrl("ws://localhost:8080/api/v1/ws", "abc.def.ghi")).toBe(
      "ws://localhost:8080/api/v1/ws?token=abc.def.ghi",
    );
  });

  it("connects with token, emits typed events, and reconnects on unexpected close", () => {
    vi.useFakeTimers();

    class MockWebSocket {
      static instances: MockWebSocket[] = [];
      onopen: (() => void) | null = null;
      onmessage: ((e: MessageEvent) => void) | null = null;
      onclose: ((e: CloseEvent) => void) | null = null;
      onerror: (() => void) | null = null;
      closed = false;

      constructor(public url: string) {
        MockWebSocket.instances.push(this);
      }

      close() {
        this.closed = true;
      }
    }

    vi.stubGlobal("WebSocket", MockWebSocket);
    const onEvent = vi.fn();

    const { result, unmount } = renderHook(() =>
      useWebSocket({ enabled: true, token: "jwt-1", onEvent }),
    );

    expect(MockWebSocket.instances).toHaveLength(1);
    expect(MockWebSocket.instances[0].url).toBe("ws://localhost:8080/api/v1/ws?token=jwt-1");

    act(() => {
      MockWebSocket.instances[0].onopen?.();
    });
    expect(result.current.status).toBe("connected");

    act(() => {
      MockWebSocket.instances[0].onmessage?.({
        data: JSON.stringify({
          type: "metric.update",
          server_id: "srv-1",
          timestamp: "2026-12-03T10:05:00Z",
          payload: {
            time: "2026-12-03T10:05:00Z",
            cpu: 44.2,
            ram: 61.1,
            disk: 48.0,
            net_in: 1200,
            net_out: 800,
          },
        }),
      } as MessageEvent);
    });

    expect(onEvent).toHaveBeenCalledWith(
      expect.objectContaining({ type: "metric.update", server_id: "srv-1" }),
    );

    act(() => {
      MockWebSocket.instances[0].onclose?.({ code: 1006 } as CloseEvent);
    });
    expect(result.current.status).toBe("reconnecting");

    act(() => {
      vi.advanceTimersByTime(5000);
    });
    expect(MockWebSocket.instances.length).toBeGreaterThanOrEqual(2);

    unmount();
  });

  it("reads latest token from getToken() on reconnect and triggers refreshToken on 1008 / early close", async () => {
    vi.useFakeTimers();

    class MockWebSocket {
      static instances: MockWebSocket[] = [];
      onopen: (() => void) | null = null;
      onmessage: ((e: MessageEvent) => void) | null = null;
      onclose: ((e: CloseEvent) => void) | null = null;
      onerror: (() => void) | null = null;

      constructor(public url: string) {
        MockWebSocket.instances.push(this);
      }

      close() {}
    }

    vi.stubGlobal("WebSocket", MockWebSocket);
    setToken("jwt-initial");
    const refreshToken = vi.fn(async () => {
      setToken("jwt-after-1008");
    });

    const { result, unmount } = renderHook(() =>
      useWebSocket({ enabled: true, getToken, refreshToken }),
    );

    expect(MockWebSocket.instances).toHaveLength(1);
    expect(MockWebSocket.instances[0].url).toBe("ws://localhost:8080/api/v1/ws?token=jwt-initial");

    // 1. Open, then simulate silent API token refresh before an unexpected network drop (1006).
    act(() => {
      MockWebSocket.instances[0].onopen?.();
    });
    expect(result.current.status).toBe("connected");
    setToken("jwt-silently-refreshed");

    act(() => {
      MockWebSocket.instances[0].onclose?.({ code: 1006 } as CloseEvent);
    });
    expect(result.current.status).toBe("reconnecting");

    await act(async () => {
      vi.advanceTimersByTime(1000);
    });
    expect(MockWebSocket.instances).toHaveLength(2);
    expect(MockWebSocket.instances[1].url).toBe(
      "ws://localhost:8080/api/v1/ws?token=jwt-silently-refreshed",
    );
    expect(refreshToken).not.toHaveBeenCalled();

    // 2. Simulate server rejecting expired token with 1008 -> triggers refreshToken before reconnect.
    act(() => {
      MockWebSocket.instances[1].onopen?.();
      MockWebSocket.instances[1].onclose?.({ code: 1008 } as CloseEvent);
    });

    await act(async () => {
      vi.advanceTimersByTime(1000);
      await Promise.resolve();
    });
    expect(refreshToken).toHaveBeenCalledTimes(1);
    expect(MockWebSocket.instances).toHaveLength(3);
    expect(MockWebSocket.instances[2].url).toBe(
      "ws://localhost:8080/api/v1/ws?token=jwt-after-1008",
    );

    unmount();
  });
});

describe("formatChartTime", () => {
  it("distinguishes sub-minute timestamps on 1h range and accepts numeric epoch ms", () => {
    const t1 = "2026-12-03T10:25:05Z";
    const t2 = "2026-12-03T10:25:45Z";
    const l1 = formatChartTime(t1, "1h");
    const l2 = formatChartTime(t2, "1h");

    expect(l1).not.toBe(l2);
    expect(l1).toMatch(/:\d{2}:\d{2}$/);
    expect(l2).toMatch(/:\d{2}:\d{2}$/);
    expect(formatChartTime(new Date(t2).getTime(), "1h")).toBe(l2);
    expect(formatChartTime(String(new Date(t2).getTime()), "1h")).toBe(l2);

    // 24h omits seconds
    expect(formatChartTime(t1, "24h")).toBe(formatChartTime(t2, "24h"));
  });
});
