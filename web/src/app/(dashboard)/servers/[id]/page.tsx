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
      ? "border-rose-700/70 bg-rose-950/60 text-rose-200"
      : prediction?.status === "warning"
        ? "border-amber-700/70 bg-amber-950/60 text-amber-200"
        : prediction?.status === "ok"
          ? "border-emerald-700/60 bg-emerald-950/40 text-emerald-200"
          : "border-slate-700 bg-slate-900/70 text-slate-300";

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div>
          <Link href="/" className="inline-flex min-h-6 items-center px-2 py-1 text-xs font-medium text-sky-400 hover:underline">
            ← Back to Overview
          </Link>
          <div className="mt-2 flex flex-wrap items-center gap-3">
            <h1 className="text-xl font-semibold text-slate-100">{server.name}</h1>
            <StatusBadge value={server.status} />
            {(server.tags ?? []).map((tag) => (
              <span
                key={tag}
                className={`rounded border px-2 py-0.5 text-xs ${
                  tag === "production"
                    ? "border-amber-700/60 bg-amber-950/50 text-amber-200"
                    : "border-slate-700 bg-slate-800 text-slate-300"
                }`}
              >
                {tag}
              </span>
            ))}
          </div>
          <p className="mt-1 font-mono text-xs text-slate-400">
            {server.hostname} · {server.ip} · {server.os} · Last seen{" "}
            <span className="tabular-nums">{formatRelativeTime(server.last_seen)}</span>
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <div
            role="group"
            aria-label="Telemetry time range"
            className="inline-flex rounded border border-slate-500 bg-slate-900 p-0.5"
          >
            {RANGES.map((r) => (
              <button
                key={r}
                type="button"
                aria-pressed={range === r}
                onClick={() => void handleRangeChange(r)}
                className={`rounded px-3 py-1 text-xs font-semibold ${
                  range === r
                    ? "bg-sky-700 text-white"
                    : "text-slate-300 hover:text-white"
                }`}
              >
                {r}
              </button>
            ))}
          </div>

          <button
            type="button"
            onClick={() => setActionsOpen(true)}
            className="rounded bg-sky-700 px-3.5 py-1.5 text-xs font-semibold text-white hover:bg-sky-800"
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
          className={`flex flex-wrap items-center justify-between gap-2 rounded-lg border px-4 py-3 text-sm ${predTone}`}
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
          <span className="font-mono text-xs uppercase">{prediction.status}</span>
        </div>
      )}

      <section aria-label="Latest host snapshot" className="grid grid-cols-2 gap-3 lg:grid-cols-5">
        <div className="rounded-lg border border-slate-800 bg-[#111827] p-3">
          <p className="text-xs text-slate-400">CPU</p>
          <p className="mt-1 font-mono text-lg font-semibold text-sky-300 tabular-nums">
            {formatPercent(latestPoint?.cpu)}
          </p>
        </div>
        <div className="rounded-lg border border-slate-800 bg-[#111827] p-3">
          <p className="text-xs text-slate-400">Memory</p>
          <p className="mt-1 font-mono text-lg font-semibold text-emerald-300 tabular-nums">
            {formatPercent(latestPoint?.ram)}
          </p>
        </div>
        <div className="rounded-lg border border-slate-800 bg-[#111827] p-3">
          <p className="text-xs text-slate-400">Disk</p>
          <p className="mt-1 font-mono text-lg font-semibold text-amber-300 tabular-nums">
            {formatPercent(latestPoint?.disk)}
          </p>
        </div>
        <div className="rounded-lg border border-slate-800 bg-[#111827] p-3">
          <p className="text-xs text-slate-400">Uptime</p>
          <p className="mt-1 font-mono text-lg font-semibold text-slate-100 tabular-nums">
            {formatUptime(latestPoint?.uptime_sec)}
          </p>
        </div>
        <div className="rounded-lg border border-slate-800 bg-[#111827] p-3">
          <p className="text-xs text-slate-400">Data Source</p>
          <p className="mt-1 font-mono text-sm font-medium text-slate-200">
            {source === "metrics_1m" ? "1m aggregates" : "raw samples"}
          </p>
        </div>
      </section>

      <section aria-labelledby="telemetry-charts-heading">
        <h2 id="telemetry-charts-heading" className="sr-only">
          Telemetry Charts
        </h2>
        <div className="grid grid-cols-1 gap-4 xl:grid-cols-2">
          <MetricChart
            title="CPU Utilization (%)"
            unit="percent"
            range={range}
            points={points}
            metricKey="cpu"
            anomalies={firingAnomalies}
            series={[{ key: "cpu", label: "CPU", color: "#38bdf8" }]}
          />
          <MetricChart
            title="Memory Utilization (%)"
            unit="percent"
            range={range}
            points={points}
            metricKey="ram"
            anomalies={firingAnomalies}
            series={[{ key: "ram", label: "RAM", color: "#34d399" }]}
          />
          <MetricChart
            title="Disk Usage (%)"
            unit="percent"
            range={range}
            points={points}
            metricKey="disk"
            series={[{ key: "disk", label: "Disk", color: "#fbbf24" }]}
          />
          <MetricChart
            title="Network I/O"
            unit="bytes"
            range={range}
            points={points}
            metricKey="net_in"
            series={[
              { key: "net_in", label: "Net In", color: "#38bdf8" },
              { key: "net_out", label: "Net Out", color: "#a78bfa" },
            ]}
          />
        </div>
      </section>

      <section className="grid grid-cols-1 gap-4 lg:grid-cols-2">
        <div className="rounded-lg border border-slate-800 bg-[#111827] p-4">
          <h2 className="text-sm font-semibold text-slate-100">
            Agent Capabilities Allowlist
          </h2>
          <p className="mt-1 text-xs text-slate-400">
            Read-only capabilities reported by the host agent. Only listed targets can run via Safe Actions.
          </p>
          <div className="mt-3 grid grid-cols-1 gap-3 sm:grid-cols-2">
            <div>
              <p className="text-xs font-medium text-slate-300">Allowed Services</p>
              <div className="mt-1.5 flex flex-wrap gap-1.5">
                {(server.capabilities?.allowed_services ?? []).length === 0 ? (
                  <span className="text-xs text-slate-400">None reported</span>
                ) : (
                  server.capabilities?.allowed_services.map((s) => (
                    <code
                      key={s}
                      className="rounded border border-slate-700 bg-slate-950 px-2 py-0.5 font-mono text-xs text-slate-200"
                    >
                      {s}
                    </code>
                  ))
                )}
              </div>
            </div>
            <div>
              <p className="text-xs font-medium text-slate-300">Allowed Containers</p>
              <div className="mt-1.5 flex flex-wrap gap-1.5">
                {(server.capabilities?.allowed_containers ?? []).length === 0 ? (
                  <span className="text-xs text-slate-400">None reported</span>
                ) : (
                  server.capabilities?.allowed_containers.map((c) => (
                    <code
                      key={c}
                      className="rounded border border-slate-700 bg-slate-950 px-2 py-0.5 font-mono text-xs text-slate-200"
                    >
                      {c}
                    </code>
                  ))
                )}
              </div>
            </div>
          </div>
        </div>

        <div className="rounded-lg border border-slate-800 bg-[#111827] p-4">
          <h2 className="text-sm font-semibold text-slate-100">
            Recent Host Alerts ({alerts.length})
          </h2>
          {alerts.length === 0 ? (
            <p className="mt-3 text-xs text-slate-400">No recent alerts for this server.</p>
          ) : (
            <ul className="mt-3 space-y-2">
              {alerts.slice(0, 6).map((al) => (
                <li
                  key={al.id}
                  className="flex items-start justify-between gap-3 rounded border border-slate-800 bg-slate-900/70 p-2.5 text-xs"
                >
                  <div>
                    <div className="flex flex-wrap items-center gap-1.5">
                      <StatusBadge value={al.severity} />
                      <StatusBadge value={al.status} />
                      <span className="font-mono text-slate-400">{al.kind}</span>
                    </div>
                    <p className="mt-1 text-slate-200">{al.message}</p>
                  </div>
                  <span className="shrink-0 text-slate-400 tabular-nums">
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
