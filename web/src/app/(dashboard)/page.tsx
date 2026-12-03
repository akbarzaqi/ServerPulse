"use client";

import Link from "next/link";
import { useCallback, useEffect, useMemo, useState } from "react";
import { EnrollServerModal } from "@/components/EnrollServerModal";
import { FleetTelemetryPanel, type TelemetrySnapshot } from "@/components/FleetTelemetryPanel";
import { MetricSparkline } from "@/components/MetricSparkline";
import { EmptyState, ErrorAlert, LoadingSkeleton } from "@/components/StateBlocks";
import { StatusBadge } from "@/components/StatusBadge";
import { ApiError, api } from "@/lib/api";
import { useAuth } from "@/lib/auth-context";
import { formatBytesPerSec, formatPercent, formatRelativeTime } from "@/lib/format";
import type { AlertEvent, Server, WsEvent } from "@/lib/types";
import { useWsSubscription } from "@/lib/ws-context";

const PULSE_SLOTS = 28;
const SLOT_COLUMNS = ["N1", "N2", "N3", "N4", "N5", "N6", "N7"];

function formatRoleGreeting(role: string | undefined): string {
  if (!role) return "Operator";
  return role.charAt(0).toUpperCase() + role.slice(1);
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

      // Hydrate initial histories for manageable fleet sizes; larger fleets stream over WS.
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
            const pts = r.value.points.slice(-24);
            const last = pts[pts.length - 1];
            const history = pts.map((p) => ({
              time: p.time,
              cpu: p.cpu,
              ram: p.ram,
              disk: p.disk,
              net_in: p.net_in,
              net_out: p.net_out,
              load_1m: p.load_1m,
              uptime_sec: p.uptime_sec,
            }));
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
              history,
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
        const history = [...(cur?.history ?? []), sample].slice(-24);
        return {
          ...prev,
          [event.server_id]: { latest: sample, history },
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

  const availability = useMemo(() => {
    if (servers.length === 0) {
      return {
        pct: null as number | null,
        subtitle: "No servers enrolled",
      };
    }
    const pct = Math.round((kpis.online / kpis.total) * 100);
    const subtitle =
      kpis.offline > 0 || kpis.alerts > 0 ? "Action needed" : "All systems healthy";
    return { pct, subtitle };
  }, [servers.length, kpis]);

  const peakDisk = useMemo(() => {
    let maxVal: number | null = null;
    let maxName = "";
    for (const srv of servers) {
      const disk = telemetry[srv.id]?.latest.disk;
      if (typeof disk === "number" && Number.isFinite(disk)) {
        if (maxVal === null || disk > maxVal) {
          maxVal = disk;
          maxName = srv.name;
        }
      }
    }
    return { value: maxVal, serverName: maxName };
  }, [servers, telemetry]);

  const highlightedCards = useMemo(() => {
    const sorted = [...filteredServers].sort((a, b) => {
      const aScore = (alertCountByServer[a.id] ?? 0) * 10 + (a.status === "online" ? 1 : 0);
      const bScore = (alertCountByServer[b.id] ?? 0) * 10 + (b.status === "online" ? 1 : 0);
      return bScore - aScore;
    });
    return sorted.slice(0, 4);
  }, [filteredServers, alertCountByServer]);

  const isAdmin = user?.role === "admin";
  const displayRole = formatRoleGreeting(user?.role);

  const ringRadius = 32;
  const ringCircumference = 2 * Math.PI * ringRadius;
  const ringOffset =
    availability.pct !== null
      ? ringCircumference * (1 - availability.pct / 100)
      : ringCircumference;

  return (
    <div className="space-y-5">
      {/* Top Header Row */}
      <div className="flex flex-wrap items-center justify-between gap-4">
        <div>
          <h1 className="text-2xl font-bold tracking-tight text-[#F4F4F6]">
            Hello, {displayRole}!
          </h1>
          <p className="mt-0.5 text-sm text-[#A8A8B3]">
            Infrastructure Overview ·{" "}
            <span className="tabular-nums">
              {kpis.online} of {kpis.total} servers online
            </span>
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2.5">
          <input
            type="search"
            aria-label="Search servers"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            placeholder="Search host, IP, or tag…"
            className="min-h-[38px] w-56 rounded-full border border-[#6B6B7A] bg-[#222226] px-4 py-1.5 text-xs text-[#F4F4F6] placeholder:text-[#A8A8B3]"
          />

          <select
            aria-label="Status filter"
            value={statusFilter}
            onChange={(e) => setStatusFilter(e.target.value)}
            className="min-h-[38px] rounded-full border border-[#6B6B7A] bg-[#222226] px-3.5 py-1.5 text-xs font-medium text-[#F4F4F6]"
          >
            <option value="all">All statuses</option>
            <option value="online">Online only</option>
            <option value="offline">Offline only</option>
          </select>

          <button
            type="button"
            onClick={() => setEnrollOpen(true)}
            disabled={!isAdmin}
            title={isAdmin ? "Enroll a new host agent" : "Admin role required to enroll servers"}
            className="min-h-[38px] rounded-full bg-[#465AE8] px-4 py-2 text-xs font-semibold text-white transition hover:bg-[#394BD4] disabled:cursor-not-allowed disabled:opacity-50 motion-reduce:transition-none"
          >
            + Add Server
          </button>
        </div>
      </div>

      {error && <ErrorAlert message={error} onRetry={() => void loadData()} />}

      {/* Bento Grid Row 1: Fleet Telemetry Splines + Cobalt Fleet Pulse Hero */}
      <div className="grid grid-cols-1 gap-5 xl:grid-cols-12">
        <div className="xl:col-span-8">
          <FleetTelemetryPanel servers={servers} telemetry={telemetry} />
        </div>

        <section
          aria-label="Fleet summary metrics"
          className="flex flex-col justify-between rounded-[24px] bg-[#465AE8] p-5 text-white xl:col-span-4"
        >
          <div>
            <div className="flex items-center justify-between gap-2">
              <div>
                <h2 className="text-base font-semibold tracking-tight text-white">
                  Fleet Pulse
                </h2>
                <p className="text-xs text-white/80 tabular-nums">
                  {servers.length === 0
                    ? "No servers enrolled"
                    : `${kpis.online} active · ${servers.length}/${PULSE_SLOTS} fleet slots`}
                </p>
              </div>
              <span className="rounded-full bg-[#181D3A]/80 px-3 py-1 text-xs font-semibold text-white">
                7d / Live
              </span>
            </div>

            <div className="mt-4">
              <div className="mb-1.5 grid grid-cols-7 gap-1.5 text-center font-mono text-[10px] font-semibold uppercase tracking-wider text-white/75">
                {SLOT_COLUMNS.map((col) => (
                  <span key={col}>{col}</span>
                ))}
              </div>
              <div
                aria-label="Fleet node pulse matrix"
                className="grid grid-cols-7 gap-1.5"
              >
                {Array.from({ length: PULSE_SLOTS }).map((_, idx) => {
                  const srv = servers[idx];
                  if (!srv) {
                    return (
                      <div
                        key={`empty-${idx}`}
                        aria-hidden="true"
                        className="flex h-8 w-full items-center justify-center rounded-full bg-[#181D3A]/40 font-mono text-[11px] text-white/35"
                      >
                        {idx + 1}
                      </div>
                    );
                  }

                  const alerts = alertCountByServer[srv.id] ?? 0;
                  const isLeadHealthy = srv.status === "online" && alerts === 0 && idx === 0;
                  const cellClass = isLeadHealthy
                    ? "bg-[#CDF744] text-[#141416] font-bold"
                    : alerts > 0
                      ? "bg-[#181D3A] text-[#F59B42] ring-1 ring-[#F59B42]"
                      : srv.status === "online"
                        ? "bg-[#181D3A] text-[#CDF744] ring-1 ring-[#CDF744]/60"
                        : "bg-[#181D3A] text-[#FDA4AF] ring-1 ring-[#FB7185]/70";

                  return (
                    <Link
                      key={srv.id}
                      href={`/servers/${srv.id}`}
                      title={`${srv.name} (${srv.status}${alerts > 0 ? `, ${alerts} firing` : ""})`}
                      aria-label={`${srv.name}: ${srv.status}`}
                      className={`flex h-8 w-full items-center justify-center rounded-full font-mono text-[11px] font-semibold transition hover:scale-105 motion-reduce:transition-none ${cellClass}`}
                    >
                      {idx + 1}
                    </Link>
                  );
                })}
              </div>
            </div>
          </div>

          <div className="mt-4 grid grid-cols-2 gap-2.5">
            <div
              data-testid="kpi-total"
              className="rounded-2xl bg-[#181D3A] px-3.5 py-2.5"
            >
              <p className="text-[11px] font-medium uppercase tracking-wider text-white/75">
                Total Servers
              </p>
              <p className="mt-1 text-xl font-bold text-white tabular-nums">{kpis.total}</p>
            </div>

            <div
              data-testid="kpi-online"
              className="rounded-2xl bg-[#181D3A] px-3.5 py-2.5"
            >
              <p className="text-[11px] font-medium uppercase tracking-wider text-white/75">
                Online
              </p>
              <p className="mt-1 text-xl font-bold text-[#CDF744] tabular-nums">{kpis.online}</p>
            </div>

            <div
              data-testid="kpi-offline"
              className="rounded-2xl bg-[#181D3A] px-3.5 py-2.5"
            >
              <p className="text-[11px] font-medium uppercase tracking-wider text-white/75">
                Offline
              </p>
              <p className="mt-1 text-xl font-bold text-[#FDA4AF] tabular-nums">{kpis.offline}</p>
            </div>

            <Link
              href="/alerts"
              data-testid="kpi-alerts"
              className="rounded-2xl bg-[#181D3A] px-3.5 py-2.5 transition hover:bg-[#20264C] motion-reduce:transition-none"
            >
              <p className="text-[11px] font-medium uppercase tracking-wider text-white/75">
                Active Alerts
              </p>
              <p
                className={`mt-1 text-xl font-bold tabular-nums ${
                  kpis.alerts > 0 ? "text-[#F59B42]" : "text-white"
                }`}
              >
                {kpis.alerts}
              </p>
            </Link>
          </div>
        </section>
      </div>

      {/* Bento Grid Row 2: Availability Ring + Peak Disk Runway | Managed Servers */}
      <div className="grid grid-cols-1 gap-5 xl:grid-cols-12">
        <div className="flex flex-col gap-5 xl:col-span-4">
          {/* Fleet Availability Ring Card */}
          <section
            aria-label="Fleet availability"
            className="flex items-center justify-between gap-4 rounded-[24px] border border-white/[0.06] bg-[#222226] p-5"
          >
            <div>
              <h2 className="text-base font-semibold text-[#F4F4F6]">Fleet Availability</h2>
              <p className="mt-1 text-xs text-[#A8A8B3]">{availability.subtitle}</p>
              <p className="mt-3 font-mono text-xs font-semibold text-[#CDF744] tabular-nums">
                {kpis.online}/{kpis.total} online
              </p>
            </div>

            <div className="relative flex h-20 w-20 shrink-0 items-center justify-center">
              <svg className="h-20 w-20 -rotate-90" viewBox="0 0 80 80" aria-hidden="true">
                <circle
                  cx="40"
                  cy="40"
                  r={ringRadius}
                  fill="none"
                  stroke="#323237"
                  strokeWidth="8"
                />
                {availability.pct !== null && (
                  <circle
                    cx="40"
                    cy="40"
                    r={ringRadius}
                    fill="none"
                    stroke="#CDF744"
                    strokeWidth="8"
                    strokeLinecap="round"
                    strokeDasharray={ringCircumference}
                    strokeDashoffset={ringOffset}
                  />
                )}
              </svg>
              <span className="absolute font-mono text-sm font-bold text-[#F4F4F6] tabular-nums">
                {availability.pct !== null ? `${availability.pct}%` : "—"}
              </span>
            </div>
          </section>

          {/* Peak Disk Runway Card */}
          <section
            aria-label="Peak disk usage"
            className="flex flex-1 flex-col justify-between rounded-[24px] border border-white/[0.06] bg-[#222226] p-5"
          >
            <div className="flex items-baseline justify-between gap-2">
              <h2 className="text-base font-semibold text-[#F4F4F6]">Peak Disk Usage</h2>
              <span className="font-mono text-xs font-semibold text-[#CDF744] tabular-nums">
                {peakDisk.value !== null
                  ? `${peakDisk.value.toFixed(1)}% (${peakDisk.serverName})`
                  : "No telemetry yet"}
              </span>
            </div>

            <div className="mt-4">
              <div
                role="progressbar"
                aria-label="Peak disk usage percentage"
                aria-valuemin={0}
                aria-valuemax={100}
                aria-valuenow={peakDisk.value !== null ? Math.round(peakDisk.value) : 0}
                className="h-3.5 w-full overflow-hidden rounded-full bg-[#323237]"
              >
                <div
                  className={`h-full rounded-full transition-all motion-reduce:transition-none ${
                    peakDisk.value !== null && peakDisk.value >= 90
                      ? "bg-[#FB7185]"
                      : peakDisk.value !== null && peakDisk.value >= 80
                        ? "bg-[#F59B42]"
                        : "bg-[#CDF744]"
                  }`}
                  style={{
                    width: `${peakDisk.value !== null ? Math.min(100, Math.max(0, peakDisk.value)) : 0}%`,
                  }}
                />
              </div>
              <div className="mt-2 flex items-center justify-between font-mono text-[11px] text-[#A8A8B3] tabular-nums">
                <span>0%</span>
                <span>100%</span>
              </div>
            </div>
          </section>
        </div>

        {/* Managed Servers Activity-Style Bento Card */}
        <section
          aria-label="Filter servers"
          className="flex flex-col justify-between rounded-[24px] border border-white/[0.06] bg-[#222226] p-5 xl:col-span-8"
        >
          <div>
            <div className="flex flex-wrap items-center justify-between gap-3">
              <div>
                <h2 className="text-base font-semibold text-[#F4F4F6]">Managed Servers</h2>
                <p className="text-xs text-[#A8A8B3] tabular-nums">
                  {filteredServers.length} visible
                </p>
              </div>

              <div className="flex flex-wrap items-center gap-1.5" role="group" aria-label="Tag filters">
                <button
                  type="button"
                  onClick={() => setSelectedTag("all")}
                  aria-pressed={selectedTag === "all"}
                  className={`min-h-[30px] rounded-full border px-3.5 py-1 text-xs font-semibold transition motion-reduce:transition-none ${
                    selectedTag === "all"
                      ? "border-[#CDF744] bg-[#CDF744] text-[#141416]"
                      : "border-[#6B6B7A] bg-[#1B1B1F] text-[#D4D4DC] hover:border-white/70"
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
                    className={`min-h-[30px] rounded-full border px-3.5 py-1 text-xs font-semibold transition motion-reduce:transition-none ${
                      selectedTag === tag
                        ? "border-[#CDF744] bg-[#CDF744] text-[#141416]"
                        : "border-[#6B6B7A] bg-[#1B1B1F] text-[#D4D4DC] hover:border-white/70"
                    }`}
                  >
                    {tag}
                  </button>
                ))}
              </div>
            </div>

            {!loading && filteredServers.length > 0 && (
              <div className="mt-4 grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-4">
                {highlightedCards.slice(0, isAdmin && highlightedCards.length < 4 ? 3 : 4).map((srv, idx) => {
                  const snap = telemetry[srv.id];
                  const srvAlerts = alertCountByServer[srv.id] ?? 0;
                  const isHero = idx === 0 && (srv.status === "online" || srvAlerts > 0);
                  const primaryTag = srv.tags?.[0] ?? srv.status;

                  return (
                    <div
                      key={srv.id}
                      className={`flex flex-col justify-between rounded-2xl p-4 ${
                        isHero
                          ? "bg-[#465AE8] text-white"
                          : "border border-white/[0.05] bg-[#2D2D32] text-[#F4F4F6]"
                      }`}
                    >
                      <div className="flex items-center justify-between gap-2">
                        <span
                          className={`rounded-full px-2.5 py-0.5 text-[11px] font-semibold ${
                            srvAlerts > 0
                              ? "bg-[#F59B42] text-[#141416]"
                              : isHero
                                ? "bg-[#181D3A]/80 text-white"
                                : "bg-[#1B1B1F] text-[#D4D4DC]"
                          }`}
                        >
                          {srvAlerts > 0 ? `${srvAlerts} alert${srvAlerts > 1 ? "s" : ""}` : primaryTag}
                        </span>

                        <Link
                          href={`/servers/${srv.id}`}
                          aria-label={`Inspect ${srv.name}`}
                          className={`flex h-8 w-8 items-center justify-center rounded-full text-xs font-bold transition motion-reduce:transition-none ${
                            isHero
                              ? "bg-[#181D3A] text-white hover:bg-[#CDF744] hover:text-[#141416]"
                              : "bg-[#1B1B1F] text-[#F4F4F6] hover:bg-[#CDF744] hover:text-[#141416]"
                          }`}
                        >
                          <span aria-hidden="true">↗</span>
                        </Link>
                      </div>

                      <div className="mt-4">
                        <p className="truncate text-sm font-bold">{srv.name}</p>
                        <p
                          className={`mt-1 font-mono text-xs tabular-nums ${
                            isHero ? "text-white/85" : "text-[#A8A8B3]"
                          }`}
                        >
                          CPU {formatPercent(snap?.latest.cpu)} · RAM {formatPercent(snap?.latest.ram)}
                        </p>
                      </div>
                    </div>
                  );
                })}

                {isAdmin && highlightedCards.length < 4 && (
                  <button
                    type="button"
                    aria-label="Enroll new host"
                    onClick={() => setEnrollOpen(true)}
                    className="flex min-h-[120px] flex-col items-center justify-center gap-2 rounded-2xl border border-dashed border-[#CDF744]/55 bg-[#1B1B1F]/70 p-4 text-center transition hover:border-[#CDF744] hover:bg-[#252A1B]/60 motion-reduce:transition-none"
                  >
                    <span className="flex h-9 w-9 items-center justify-center rounded-full bg-[#CDF744] text-base font-bold text-[#141416]">
                      +
                    </span>
                    <span className="text-xs font-semibold text-[#F4F4F6]">Enroll Host</span>
                    <span className="text-[11px] text-[#A8A8B3]">Add Linux node</span>
                  </button>
                )}
              </div>
            )}
          </div>
        </section>
      </div>

      {/* Full Fleet Telemetry Table */}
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
                className="min-h-[38px] rounded-full bg-[#465AE8] px-4 py-2 text-xs font-semibold text-white hover:bg-[#394BD4]"
              >
                + Add Server
              </button>
            ) : undefined
          }
        />
      ) : (
        <div className="overflow-x-auto rounded-[24px] border border-white/[0.06] bg-[#222226] p-1">
          <table className="min-w-full divide-y divide-white/[0.06] text-left text-sm">
            <caption className="sr-only">Enrolled servers and live telemetry</caption>
            <thead className="text-xs uppercase tracking-wider text-[#A8A8B3]">
              <tr>
                <th scope="col" className="px-4 py-3.5 font-semibold">Server</th>
                <th scope="col" className="px-4 py-3.5 font-semibold">Status</th>
                <th scope="col" className="px-4 py-3.5 font-semibold">Tags</th>
                <th scope="col" className="px-4 py-3.5 font-semibold">CPU</th>
                <th scope="col" className="px-4 py-3.5 font-semibold">RAM</th>
                <th scope="col" className="px-4 py-3.5 font-semibold">Disk</th>
                <th scope="col" className="px-4 py-3.5 font-semibold">Net I/O</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-white/[0.05]">
              {filteredServers.map((srv) => {
                const snap = telemetry[srv.id];
                const srvAlerts = alertCountByServer[srv.id] ?? 0;

                return (
                  <tr key={srv.id} className="transition hover:bg-[#2D2D32]/60 motion-reduce:transition-none">
                    <td className="px-4 py-3.5">
                      <div className="flex items-center gap-2">
                        <Link
                          href={`/servers/${srv.id}`}
                          className="font-semibold text-[#8EA2FF] hover:text-[#CDF744] hover:underline"
                        >
                          {srv.name}
                        </Link>
                        {srvAlerts > 0 && (
                          <span className="rounded-full border border-[#F59B42]/45 bg-[#2A2016] px-2 py-0.5 text-[11px] font-semibold text-[#FBB874] tabular-nums">
                            {srvAlerts} alert{srvAlerts > 1 ? "s" : ""}
                          </span>
                        )}
                      </div>
                      <p className="mt-0.5 font-mono text-xs text-[#A8A8B3]">
                        {srv.ip} · {srv.os}
                      </p>
                    </td>
                    <td className="px-4 py-3.5">
                      <StatusBadge value={srv.status} />
                      <p className="mt-1 text-xs text-[#A8A8B3] tabular-nums">
                        {formatRelativeTime(srv.last_seen)}
                      </p>
                    </td>
                    <td className="px-4 py-3.5">
                      <div className="flex flex-wrap gap-1.5">
                        {(srv.tags ?? []).map((tag) => (
                          <span
                            key={tag}
                            className={`rounded-full border px-2 py-0.5 text-[11px] font-medium ${
                              tag === "production"
                                ? "border-[#F59B42]/45 bg-[#2A2016] text-[#FBB874]"
                                : "border-white/[0.08] bg-[#2D2D32] text-[#E4E4EA]"
                            }`}
                          >
                            {tag}
                          </span>
                        ))}
                      </div>
                    </td>
                    <td className="px-4 py-3.5 tabular-nums">
                      <div className="flex items-center gap-2.5">
                        <span className="w-12 font-mono text-xs font-semibold text-[#F4F4F6]">
                          {formatPercent(snap?.latest.cpu)}
                        </span>
                        <MetricSparkline
                          values={snap?.history.map((p) => p.cpu) ?? []}
                          label={`${srv.name} CPU trend`}
                        />
                      </div>
                    </td>
                    <td className="px-4 py-3.5 font-mono text-xs text-[#F4F4F6] tabular-nums">
                      {formatPercent(snap?.latest.ram)}
                    </td>
                    <td className="px-4 py-3.5 font-mono text-xs text-[#F4F4F6] tabular-nums">
                      {formatPercent(snap?.latest.disk)}
                    </td>
                    <td className="px-4 py-3.5 font-mono text-xs text-[#A8A8B3] tabular-nums">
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
