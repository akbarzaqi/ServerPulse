"use client";

import Link from "next/link";
import { useCallback, useEffect, useMemo, useState } from "react";
import { EnrollServerModal } from "@/components/EnrollServerModal";
import { MetricSparkline } from "@/components/MetricSparkline";
import { EmptyState, ErrorAlert, LoadingSkeleton } from "@/components/StateBlocks";
import { StatusBadge } from "@/components/StatusBadge";
import { ApiError, api } from "@/lib/api";
import { useAuth } from "@/lib/auth-context";
import { formatBytesPerSec, formatPercent, formatRelativeTime } from "@/lib/format";
import type { AlertEvent, MetricSample, Server, WsEvent } from "@/lib/types";
import { useWsSubscription } from "@/lib/ws-context";

interface TelemetrySnapshot {
  latest: MetricSample;
  cpuHistory: number[];
}

export default function OverviewPage() {
  const { user } = useAuth();
  const [servers, setServers] = useState<Server[]>([]);
  const [firingAlerts, setFiringAlerts] = useState<AlertEvent[]>([]);
  const [telemetry, setTelemetry] = useState<Record<string, TelemetrySnapshot>>({});
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const [selectedTag, setSelectedTag] = useState<string>("all");
  const [statusFilter, setStatusFilter] = useState<string>("all");
  const [search, setSearch] = useState<string>("");
  const [enrollOpen, setEnrollOpen] = useState(false);

  const loadData = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const [srvRes, alertRes] = await Promise.all([
        api.listServers(),
        api.listAlerts({ status: "firing" }),
      ]);
      setServers(srvRes.items);
      setFiringAlerts(alertRes.items);

      // Hydrate initial sparklines for manageable fleet sizes; larger fleets stream over WS.
      if (srvRes.items.length > 0 && srvRes.items.length <= 24) {
        const metricResults = await Promise.allSettled(
          srvRes.items.map(async (srv) => {
            const res = await api.metrics(srv.id, "1h");
            return { id: srv.id, points: res.points };
          }),
        );
        const nextTelemetry: Record<string, TelemetrySnapshot> = {};
        for (const r of metricResults) {
          if (r.status === "fulfilled" && r.value.points.length > 0) {
            const pts = r.value.points;
            const last = pts[pts.length - 1];
            nextTelemetry[r.value.id] = {
              latest: {
                time: last.time,
                cpu: last.cpu,
                ram: last.ram,
                disk: last.disk,
                net_in: last.net_in,
                net_out: last.net_out,
                load_1m: last.load_1m,
                uptime_sec: last.uptime_sec,
              },
              cpuHistory: pts.slice(-24).map((p) => p.cpu),
            };
          }
        }
        setTelemetry(nextTelemetry);
      }
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Failed to load infrastructure overview.");
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadData();
  }, [loadData]);

  useWsSubscription((event: WsEvent) => {
    if (event.type === "metric.update") {
      const sample = event.payload;
      setTelemetry((prev) => {
        const cur = prev[event.server_id];
        const history = [...(cur?.cpuHistory ?? []), sample.cpu].slice(-24);
        return {
          ...prev,
          [event.server_id]: { latest: sample, cpuHistory: history },
        };
      });
      setServers((prev) =>
        prev.map((srv) =>
          srv.id === event.server_id
            ? { ...srv, status: "online", last_seen: sample.time || event.timestamp }
            : srv,
        ),
      );
      return;
    }

    if (event.type === "server.status") {
      setServers((prev) => {
        const exists = prev.some((s) => s.id === event.server_id);
        if (!exists && event.payload.server) {
          return [event.payload.server, ...prev];
        }
        return prev.map((srv) =>
          srv.id === event.server_id
            ? {
                ...(event.payload.server ?? srv),
                status: event.payload.status,
              }
            : srv,
        );
      });
      return;
    }

    if (event.type === "alert.event") {
      const incoming = event.payload;
      setFiringAlerts((prev) => {
        if (incoming.status === "resolved") {
          return prev.filter((a) => a.id !== incoming.id);
        }
        const exists = prev.some((a) => a.id === incoming.id);
        return exists
          ? prev.map((a) => (a.id === incoming.id ? incoming : a))
          : [incoming, ...prev];
      });
    }
  });

  const kpis = useMemo(() => {
    const total = servers.length;
    const online = servers.filter((s) => s.status === "online").length;
    const offline = servers.filter((s) => s.status === "offline").length;
    const alerts = firingAlerts.length;
    return { total, online, offline, alerts };
  }, [servers, firingAlerts]);

  const availableTags = useMemo(() => {
    const set = new Set<string>(["production", "staging"]);
    for (const s of servers) {
      for (const t of s.tags ?? []) set.add(t);
    }
    return Array.from(set).sort();
  }, [servers]);

  const filteredServers = useMemo(() => {
    const q = search.trim().toLowerCase();
    return servers.filter((srv) => {
      if (selectedTag !== "all" && !(srv.tags ?? []).includes(selectedTag)) return false;
      if (statusFilter !== "all" && srv.status !== statusFilter) return false;
      if (q) {
        const hay = `${srv.name} ${srv.hostname} ${srv.ip} ${(srv.tags ?? []).join(" ")}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });
  }, [servers, selectedTag, statusFilter, search]);

  const alertCountByServer = useMemo(() => {
    const map: Record<string, number> = {};
    for (const al of firingAlerts) {
      map[al.server_id] = (map[al.server_id] ?? 0) + 1;
    }
    return map;
  }, [firingAlerts]);

  const isAdmin = user?.role === "admin";

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-4">
        <div>
          <h1 className="text-xl font-semibold text-slate-100">Infrastructure Overview</h1>
          <p className="mt-0.5 text-sm text-slate-400">
            Live Linux host telemetry, capacity signals, and incident status.
          </p>
        </div>

        <button
          type="button"
          onClick={() => setEnrollOpen(true)}
          disabled={!isAdmin}
          title={isAdmin ? "Enroll a new host agent" : "Admin role required to enroll servers"}
          className="rounded bg-sky-700 px-4 py-2 text-xs font-semibold text-white hover:bg-sky-800 disabled:cursor-not-allowed disabled:opacity-50"
        >
          + Add Server
        </button>
      </div>

      {error && <ErrorAlert message={error} onRetry={() => void loadData()} />}

      <section aria-label="Fleet summary metrics" className="grid grid-cols-2 gap-3 lg:grid-cols-4">
        <div
          data-testid="kpi-total"
          className="rounded-lg border border-slate-800 bg-[#111827] p-4"
        >
          <p className="text-xs font-medium uppercase tracking-wider text-slate-400">
            Total Servers
          </p>
          <p className="mt-2 text-2xl font-bold text-slate-100 tabular-nums">{kpis.total}</p>
        </div>

        <div
          data-testid="kpi-online"
          className="rounded-lg border border-slate-800 bg-[#111827] p-4"
        >
          <p className="text-xs font-medium uppercase tracking-wider text-slate-400">Online</p>
          <p className="mt-2 text-2xl font-bold text-emerald-300 tabular-nums">{kpis.online}</p>
        </div>

        <div
          data-testid="kpi-offline"
          className="rounded-lg border border-slate-800 bg-[#111827] p-4"
        >
          <p className="text-xs font-medium uppercase tracking-wider text-slate-400">Offline</p>
          <p className="mt-2 text-2xl font-bold text-rose-300 tabular-nums">{kpis.offline}</p>
        </div>

        <Link
          href="/alerts"
          data-testid="kpi-alerts"
          className="rounded-lg border border-slate-800 bg-[#111827] p-4 transition hover:border-slate-600"
        >
          <p className="text-xs font-medium uppercase tracking-wider text-slate-400">
            Active Alerts
          </p>
          <p
            className={`mt-2 text-2xl font-bold tabular-nums ${
              kpis.alerts > 0 ? "text-amber-300" : "text-slate-100"
            }`}
          >
            {kpis.alerts}
          </p>
        </Link>
      </section>

      <section aria-label="Filter servers" className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-1.5" role="group" aria-label="Tag filters">
          <button
            type="button"
            onClick={() => setSelectedTag("all")}
            aria-pressed={selectedTag === "all"}
            className={`rounded border px-2.5 py-1 text-xs font-medium ${
              selectedTag === "all"
                ? "border-sky-600 bg-sky-950 text-sky-200"
                : "border-slate-500 bg-slate-900 text-slate-200 hover:border-slate-400"
            }`}
          >
            All
          </button>
          {availableTags.map((tag) => (
            <button
              key={tag}
              type="button"
              onClick={() => setSelectedTag(tag)}
              aria-pressed={selectedTag === tag}
              className={`rounded border px-2.5 py-1 text-xs font-medium ${
                selectedTag === tag
                  ? "border-sky-600 bg-sky-950 text-sky-200"
                  : "border-slate-500 bg-slate-900 text-slate-200 hover:border-slate-400"
              }`}
            >
              {tag}
            </button>
          ))}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <select
            aria-label="Status filter"
            value={statusFilter}
            onChange={(e) => setStatusFilter(e.target.value)}
            className="rounded border border-slate-500 bg-slate-950 px-2.5 py-1.5 text-xs text-slate-200"
          >
            <option value="all">All statuses</option>
            <option value="online">Online only</option>
            <option value="offline">Offline only</option>
          </select>

          <input
            type="search"
            aria-label="Search servers"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            placeholder="Search host, IP, or tag…"
            className="w-56 rounded border border-slate-500 bg-slate-950 px-3 py-1.5 text-xs text-slate-100 placeholder:text-slate-400"
          />
        </div>
      </section>

      {loading ? (
        <LoadingSkeleton rows={6} label="Loading servers" />
      ) : filteredServers.length === 0 ? (
        <EmptyState
          title={servers.length === 0 ? "No servers enrolled yet" : "No matching servers"}
          description={
            servers.length === 0
              ? "Use Add Server to generate an enrollment token for your first Linux host."
              : "Adjust your tag, status, or search filters to view servers."
          }
          action={
            servers.length === 0 && isAdmin ? (
              <button
                type="button"
                onClick={() => setEnrollOpen(true)}
                className="rounded bg-sky-700 px-3 py-2 text-xs font-semibold text-white hover:bg-sky-800"
              >
                + Add Server
              </button>
            ) : undefined
          }
        />
      ) : (
        <div className="overflow-x-auto rounded-lg border border-slate-800 bg-[#111827]">
          <table className="min-w-full divide-y divide-slate-800 text-left text-sm">
            <caption className="sr-only">Enrolled servers and live telemetry</caption>
            <thead className="bg-slate-900/90 text-xs uppercase tracking-wider text-slate-400">
              <tr>
                <th scope="col" className="px-4 py-3 font-medium">Server</th>
                <th scope="col" className="px-4 py-3 font-medium">Status</th>
                <th scope="col" className="px-4 py-3 font-medium">Tags</th>
                <th scope="col" className="px-4 py-3 font-medium">CPU</th>
                <th scope="col" className="px-4 py-3 font-medium">RAM</th>
                <th scope="col" className="px-4 py-3 font-medium">Disk</th>
                <th scope="col" className="px-4 py-3 font-medium">Net I/O</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-slate-800/80">
              {filteredServers.map((srv) => {
                const snap = telemetry[srv.id];
                const srvAlerts = alertCountByServer[srv.id] ?? 0;

                return (
                  <tr key={srv.id} className="hover:bg-slate-800/40">
                    <td className="px-4 py-3">
                      <div className="flex items-center gap-2">
                        <Link
                          href={`/servers/${srv.id}`}
                          className="font-semibold text-sky-300 hover:text-sky-200 hover:underline"
                        >
                          {srv.name}
                        </Link>
                        {srvAlerts > 0 && (
                          <span className="rounded border border-amber-700/70 bg-amber-950/70 px-1.5 py-0.5 text-[11px] font-medium text-amber-200 tabular-nums">
                            {srvAlerts} alert{srvAlerts > 1 ? "s" : ""}
                          </span>
                        )}
                      </div>
                      <p className="mt-0.5 font-mono text-xs text-slate-400">
                        {srv.ip} · {srv.os}
                      </p>
                    </td>
                    <td className="px-4 py-3">
                      <StatusBadge value={srv.status} />
                      <p className="mt-1 text-xs text-slate-400 tabular-nums">
                        {formatRelativeTime(srv.last_seen)}
                      </p>
                    </td>
                    <td className="px-4 py-3">
                      <div className="flex flex-wrap gap-1">
                        {(srv.tags ?? []).map((tag) => (
                          <span
                            key={tag}
                            className={`rounded border px-1.5 py-0.5 text-[11px] ${
                              tag === "production"
                                ? "border-amber-700/60 bg-amber-950/50 text-amber-200"
                                : "border-slate-700 bg-slate-800 text-slate-300"
                            }`}
                          >
                            {tag}
                          </span>
                        ))}
                      </div>
                    </td>
                    <td className="px-4 py-3 tabular-nums">
                      <div className="flex items-center gap-2">
                        <span className="w-12 font-mono text-xs text-slate-200">
                          {formatPercent(snap?.latest.cpu)}
                        </span>
                        <MetricSparkline
                          values={snap?.cpuHistory ?? []}
                          label={`${srv.name} CPU trend`}
                        />
                      </div>
                    </td>
                    <td className="px-4 py-3 font-mono text-xs text-slate-200 tabular-nums">
                      {formatPercent(snap?.latest.ram)}
                    </td>
                    <td className="px-4 py-3 font-mono text-xs text-slate-200 tabular-nums">
                      {formatPercent(snap?.latest.disk)}
                    </td>
                    <td className="px-4 py-3 font-mono text-xs text-slate-300 tabular-nums">
                      {snap
                        ? `↓ ${formatBytesPerSec(snap.latest.net_in)} / ↑ ${formatBytesPerSec(snap.latest.net_out)}`
                        : "—"}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}

      <EnrollServerModal open={enrollOpen} onClose={() => setEnrollOpen(false)} />
    </div>
  );
}
