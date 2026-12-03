"use client";

import Link from "next/link";
import { useParams } from "next/navigation";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { MetricChart } from "@/components/MetricChart";
import { SafeActionsDrawer } from "@/components/SafeActionsDrawer";
import { ErrorAlert, LoadingSkeleton } from "@/components/StateBlocks";
import { StatusBadge } from "@/components/StatusBadge";
import { ApiError, api } from "@/lib/api";
import { useAuth } from "@/lib/auth-context";
import {
  formatDateTime,
  formatPercent,
  formatRelativeTime,
  formatUptime,
} from "@/lib/format";
import type {
  AlertEvent,
  DiskPrediction,
  MetricPoint,
  MetricRange,
  Server,
  Task,
  WsEvent,
} from "@/lib/types";
import { useWsSubscription } from "@/lib/ws-context";

const RANGES: MetricRange[] = ["1h", "24h", "7d"];

export default function ServerDetailPage() {
  const params = useParams<{ id: string }>();
  const serverId = params?.id ?? "";
  const { user } = useAuth();

  const [server, setServer] = useState<Server | null>(null);
  const [range, setRange] = useState<MetricRange>("1h");
  const [source, setSource] = useState<string>("metrics");
  const [points, setPoints] = useState<MetricPoint[]>([]);
  const [latestSample, setLatestSample] = useState<MetricPoint | null>(null);
  const [prediction, setPrediction] = useState<DiskPrediction | null>(null);
  const [alerts, setAlerts] = useState<AlertEvent[]>([]);
  const [tasks, setTasks] = useState<Task[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [actionsOpen, setActionsOpen] = useState(false);
  const rangeSeqRef = useRef(0);

  const loadAll = useCallback(async () => {
    if (!serverId) return;
    const reqSeq = ++rangeSeqRef.current;
    setLoading(true);
    setError(null);
    try {
      const [srv, metricsRes, predRes, alertRes, taskRes] = await Promise.all([
        api.getServer(serverId),
        api.metrics(serverId, "1h"),
        api.prediction(serverId),
        api.listAlerts({ server_id: serverId, limit: 25 }),
        api.listTasks({ server_id: serverId, limit: 25 }),
      ]);
      if (reqSeq !== rangeSeqRef.current) return;
      setServer(srv);
      setRange("1h");
      setPoints(metricsRes.points);
      setLatestSample(
        metricsRes.points.length > 0 ? metricsRes.points[metricsRes.points.length - 1] : null,
      );
      setSource(metricsRes.source);
      setPrediction(predRes);
      setAlerts(alertRes.items);
      setTasks(taskRes.items);
    } catch (err) {
      if (reqSeq !== rangeSeqRef.current) return;
      setError(err instanceof ApiError ? err.message : "Failed to load server telemetry.");
    } finally {
      setLoading(false);
    }
  }, [serverId]);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  const handleRangeChange = async (nextRange: MetricRange) => {
    if (!serverId) return;
    const reqSeq = ++rangeSeqRef.current;
    setError(null);
    try {
      const res = await api.metrics(serverId, nextRange);
      if (reqSeq !== rangeSeqRef.current) return;
      setRange(nextRange);
      setPoints(res.points);
      setSource(res.source);
      if (nextRange === "1h" && res.points.length > 0) {
        setLatestSample(res.points[res.points.length - 1]);
      }
    } catch (err) {
      if (reqSeq !== rangeSeqRef.current) return;
      setError(err instanceof ApiError ? err.message : "Failed to switch metrics range.");
    }
  };

  useWsSubscription((event: WsEvent) => {
    if (event.server_id !== serverId) return;

    if (event.type === "metric.update") {
      const s = event.payload;
      const nextPt: MetricPoint = {
        time: s.time || event.timestamp,
        cpu: s.cpu,
        ram: s.ram,
        disk: s.disk,
        net_in: s.net_in,
        net_out: s.net_out,
        load_1m: s.load_1m,
        uptime_sec: s.uptime_sec,
      };
      setServer((prev) =>
        prev ? { ...prev, status: "online", last_seen: s.time || event.timestamp } : prev,
      );
      setLatestSample(nextPt);
      if (range === "1h") {
        setPoints((prev) => {
          if (prev.length > 0 && prev[prev.length - 1].time === nextPt.time) {
            return [...prev.slice(0, -1), nextPt];
          }
          return [...prev, nextPt].slice(-360);
        });
      }
      return;
    }

    if (event.type === "server.status") {
      setServer((prev) =>
        prev
          ? {
              ...(event.payload.server ?? prev),
              status: event.payload.status,
            }
          : prev,
      );
      return;
    }

    if (event.type === "alert.event") {
      const incoming = event.payload;
      setAlerts((prev) => {
        const exists = prev.some((a) => a.id === incoming.id);
        return exists
          ? prev.map((a) => (a.id === incoming.id ? incoming : a))
          : [incoming, ...prev];
      });
      return;
    }

    if (event.type === "task.update") {
      const incoming = event.payload;
      setTasks((prev) => {
        const exists = prev.some((t) => t.id === incoming.id);
        return exists
          ? prev.map((t) => (t.id === incoming.id ? incoming : t))
          : [incoming, ...prev];
      });
    }
  });

  const latestPoint = latestSample ?? (points.length > 0 ? points[points.length - 1] : null);
  const firingAnomalies = useMemo(
    () => alerts.filter((a) => a.kind === "anomaly"),
    [alerts],
  );

  if (loading && !server) {
    return <LoadingSkeleton rows={6} label="Loading server detail" />;
  }

  if (error && !server) {
    return <ErrorAlert message={error} onRetry={() => void loadAll()} />;
  }

  if (!server) {
    return <ErrorAlert message="Server not found." />;
  }

  const predTone =
    prediction?.status === "critical"
      ? "border-[#FB7185]/45 bg-[#2A191E] text-[#FDA4AF]"
      : prediction?.status === "warning"
        ? "border-[#F59B42]/45 bg-[#2A2016] text-[#FCD4A4]"
        : prediction?.status === "ok"
          ? "border-[#CDF744]/40 bg-[#252A1B] text-[#E7FA9E]"
          : "border-white/[0.08] bg-[#222226] text-[#E4E4EA]";

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div>
          <Link
            href="/"
            className="inline-flex min-h-[30px] items-center gap-1.5 rounded-full border border-white/[0.08] bg-[#222226] px-3 py-1 text-xs font-semibold text-[#8EA2FF] transition hover:border-[#CDF744]/60 hover:text-[#CDF744] motion-reduce:transition-none"
          >
            ← Back to Overview
          </Link>
          <div className="mt-2.5 flex flex-wrap items-center gap-2.5">
            <h1 className="text-2xl font-bold tracking-tight text-[#F4F4F6]">{server.name}</h1>
            <StatusBadge value={server.status} />
            {(server.tags ?? []).map((tag) => (
              <span
                key={tag}
                className={`rounded-full border px-2.5 py-0.5 text-[11px] font-medium ${
                  tag === "production"
                    ? "border-[#F59B42]/45 bg-[#2A2016] text-[#FBB874]"
                    : "border-white/[0.08] bg-[#2D2D32] text-[#E4E4EA]"
                }`}
              >
                {tag}
              </span>
            ))}
          </div>
          <p className="mt-1 font-mono text-xs text-[#A8A8B3]">
            {server.hostname} · {server.ip} · {server.os} · Last seen{" "}
            <span className="tabular-nums">{formatRelativeTime(server.last_seen)}</span>
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2.5">
          <div
            role="group"
            aria-label="Telemetry time range"
            className="inline-flex rounded-full border border-[#6B6B7A] bg-[#1B1B1F] p-1"
          >
            {RANGES.map((r) => (
              <button
                key={r}
                type="button"
                aria-pressed={range === r}
                onClick={() => void handleRangeChange(r)}
                className={`min-h-[30px] rounded-full px-3.5 py-1 text-xs font-semibold transition motion-reduce:transition-none ${
                  range === r
                    ? "bg-[#CDF744] text-[#141416]"
                    : "text-[#A8A8B3] hover:text-white"
                }`}
              >
                {r}
              </button>
            ))}
          </div>

          <button
            type="button"
            onClick={() => setActionsOpen(true)}
            className="min-h-[38px] rounded-full bg-[#465AE8] px-4 py-2 text-xs font-semibold text-white transition hover:bg-[#394BD4] motion-reduce:transition-none"
          >
            Safe Actions
          </button>
        </div>
      </div>

      {error && <ErrorAlert message={error} onRetry={() => void loadAll()} />}

      {prediction && (
        <div
          role="status"
          aria-label="Disk capacity prediction"
          className={`flex flex-wrap items-center justify-between gap-2 rounded-2xl border px-4 py-3 text-sm ${predTone}`}
        >
          <div>
            <strong>Disk Capacity Prediction:</strong>{" "}
            {prediction.status === "insufficient_data" ? (
              <span>Insufficient historical data (minimum 6 hours required).</span>
            ) : prediction.eta_days !== null ? (
              <span className="tabular-nums">
                Estimated 100% full in <strong>{prediction.eta_days.toFixed(1)} days</strong>{" "}
                ({prediction.slope_per_day >= 0 ? "+" : ""}
                {prediction.slope_per_day.toFixed(2)}%/day)
              </span>
            ) : (
              <span>Disk usage is stable (no positive growth trend).</span>
            )}
          </div>
          <span className="rounded-full bg-[#161619]/60 px-2.5 py-0.5 font-mono text-[11px] font-semibold uppercase">
            {prediction.status}
          </span>
        </div>
      )}

      <section aria-label="Latest host snapshot" className="grid grid-cols-2 gap-3.5 lg:grid-cols-5">
        <div className="rounded-[20px] border border-white/[0.06] bg-[#222226] p-4">
          <p className="text-xs font-medium text-[#A8A8B3]">CPU</p>
          <p className="mt-1.5 font-mono text-xl font-bold text-[#CDF744] tabular-nums">
            {formatPercent(latestPoint?.cpu)}
          </p>
        </div>
        <div className="rounded-[20px] border border-white/[0.06] bg-[#222226] p-4">
          <p className="text-xs font-medium text-[#A8A8B3]">Memory</p>
          <p className="mt-1.5 font-mono text-xl font-bold text-[#8EA2FF] tabular-nums">
            {formatPercent(latestPoint?.ram)}
          </p>
        </div>
        <div className="rounded-[20px] border border-white/[0.06] bg-[#222226] p-4">
          <p className="text-xs font-medium text-[#A8A8B3]">Disk</p>
          <p className="mt-1.5 font-mono text-xl font-bold text-[#F59B42] tabular-nums">
            {formatPercent(latestPoint?.disk)}
          </p>
        </div>
        <div className="rounded-[20px] border border-white/[0.06] bg-[#222226] p-4">
          <p className="text-xs font-medium text-[#A8A8B3]">Uptime</p>
          <p className="mt-1.5 font-mono text-xl font-bold text-[#F4F4F6] tabular-nums">
            {formatUptime(latestPoint?.uptime_sec)}
          </p>
        </div>
        <div className="rounded-[20px] border border-white/[0.06] bg-[#222226] p-4">
          <p className="text-xs font-medium text-[#A8A8B3]">Data Source</p>
          <p className="mt-2 font-mono text-sm font-semibold text-[#F4F4F6]">
            {source === "metrics_1m" ? "1m aggregates" : "raw samples"}
          </p>
        </div>
      </section>

      <section aria-labelledby="telemetry-charts-heading">
        <h2 id="telemetry-charts-heading" className="sr-only">
          Telemetry Charts
        </h2>
        <div className="grid grid-cols-1 gap-5 xl:grid-cols-2">
          <MetricChart
            title="CPU Utilization (%)"
            unit="percent"
            range={range}
            points={points}
            metricKey="cpu"
            anomalies={firingAnomalies}
            series={[{ key: "cpu", label: "CPU", color: "#CDF744" }]}
          />
          <MetricChart
            title="Memory Utilization (%)"
            unit="percent"
            range={range}
            points={points}
            metricKey="ram"
            anomalies={firingAnomalies}
            series={[{ key: "ram", label: "RAM", color: "#5B73F8" }]}
          />
          <MetricChart
            title="Disk Usage (%)"
            unit="percent"
            range={range}
            points={points}
            metricKey="disk"
            series={[{ key: "disk", label: "Disk", color: "#F59B42" }]}
          />
          <MetricChart
            title="Network I/O"
            unit="bytes"
            range={range}
            points={points}
            metricKey="net_in"
            series={[
              { key: "net_in", label: "Net In", color: "#F59B42" },
              { key: "net_out", label: "Net Out", color: "#A799FF" },
            ]}
          />
        </div>
      </section>

      <section className="grid grid-cols-1 gap-5 lg:grid-cols-2">
        <div className="rounded-[24px] border border-white/[0.06] bg-[#222226] p-5">
          <h2 className="text-base font-semibold tracking-tight text-[#F4F4F6]">
            Agent Capabilities Allowlist
          </h2>
          <p className="mt-1 text-xs text-[#A8A8B3]">
            Read-only capabilities reported by the host agent. Only listed targets can run via Safe Actions.
          </p>
          <div className="mt-4 grid grid-cols-1 gap-4 sm:grid-cols-2">
            <div className="rounded-2xl border border-white/[0.05] bg-[#1B1B1F]/70 p-3.5">
              <p className="text-xs font-semibold text-[#E4E4EA]">Allowed Services</p>
              <div className="mt-2 flex flex-wrap gap-1.5">
                {(server.capabilities?.allowed_services ?? []).length === 0 ? (
                  <span className="text-xs text-[#A8A8B3]">None reported</span>
                ) : (
                  server.capabilities?.allowed_services.map((s) => (
                    <code
                      key={s}
                      className="rounded-full border border-white/[0.08] bg-[#2D2D32] px-2.5 py-0.5 font-mono text-xs text-[#F4F4F6]"
                    >
                      {s}
                    </code>
                  ))
                )}
              </div>
            </div>
            <div className="rounded-2xl border border-white/[0.05] bg-[#1B1B1F]/70 p-3.5">
              <p className="text-xs font-semibold text-[#E4E4EA]">Allowed Containers</p>
              <div className="mt-2 flex flex-wrap gap-1.5">
                {(server.capabilities?.allowed_containers ?? []).length === 0 ? (
                  <span className="text-xs text-[#A8A8B3]">None reported</span>
                ) : (
                  server.capabilities?.allowed_containers.map((c) => (
                    <code
                      key={c}
                      className="rounded-full border border-white/[0.08] bg-[#2D2D32] px-2.5 py-0.5 font-mono text-xs text-[#F4F4F6]"
                    >
                      {c}
                    </code>
                  ))
                )}
              </div>
            </div>
          </div>
        </div>

        <div className="rounded-[24px] border border-white/[0.06] bg-[#222226] p-5">
          <h2 className="text-base font-semibold tracking-tight text-[#F4F4F6]">
            Recent Host Alerts ({alerts.length})
          </h2>
          {alerts.length === 0 ? (
            <p className="mt-3 rounded-2xl border border-dashed border-[#6B6B7A]/60 bg-[#1B1B1F]/50 px-4 py-6 text-center text-xs text-[#A8A8B3]">
              No recent alerts for this server.
            </p>
          ) : (
            <ul className="mt-3.5 space-y-2.5">
              {alerts.slice(0, 6).map((al) => (
                <li
                  key={al.id}
                  className="flex items-start justify-between gap-3 rounded-2xl border border-white/[0.06] bg-[#2D2D32] p-3 text-xs"
                >
                  <div>
                    <div className="flex flex-wrap items-center gap-1.5">
                      <StatusBadge value={al.severity} />
                      <StatusBadge value={al.status} />
                      <span className="rounded-full border border-white/[0.08] bg-[#1B1B1F] px-2 py-0.5 font-mono text-[11px] text-[#A8A8B3]">
                        {al.kind}
                      </span>
                    </div>
                    <p className="mt-1.5 text-[#F4F4F6]">{al.message}</p>
                  </div>
                  <span className="shrink-0 text-[#A8A8B3] tabular-nums">
                    {formatDateTime(al.started_at)}
                  </span>
                </li>
              ))}
            </ul>
          )}
        </div>
      </section>

      <SafeActionsDrawer
        open={actionsOpen}
        onClose={() => setActionsOpen(false)}
        server={server}
        userRole={user?.role ?? "viewer"}
        tasks={tasks}
        onTaskCreated={(tk) =>
          setTasks((prev) => {
            const exists = prev.some((t) => t.id === tk.id);
            return exists ? prev.map((t) => (t.id === tk.id ? tk : t)) : [tk, ...prev];
          })
        }
      />
    </div>
  );
}
