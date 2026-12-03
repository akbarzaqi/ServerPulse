"use client";

import { useId, useMemo, useState } from "react";
import { formatBytesPerSec, formatPercent } from "@/lib/format";
import type { MetricSample, Server } from "@/lib/types";

export interface TelemetrySnapshot {
  latest: MetricSample;
  history: MetricSample[];
}

interface FleetTelemetryPanelProps {
  servers: Server[];
  telemetry: Record<string, TelemetrySnapshot>;
}

interface Point2D {
  x: number;
  y: number;
  value: number;
}

const CHART_W = 220;
const CHART_H = 112;
const PAD_X = 12;
const TOP_Y = 30;
const BASE_Y = 98;

function buildCoords(values: number[], fixedMax?: number): Point2D[] {
  if (values.length === 0) return [];
  const minVal = fixedMax !== undefined ? 0 : Math.min(...values, 0);
  const rawMax = fixedMax !== undefined ? fixedMax : Math.max(...values, 1);
  const span = rawMax - minVal || 1;
  const plotW = CHART_W - PAD_X * 2;
  const plotH = BASE_Y - TOP_Y;

  if (values.length === 1) {
    const clamped = Math.max(minVal, Math.min(rawMax, values[0]));
    const y = BASE_Y - ((clamped - minVal) / span) * plotH;
    return [{ x: CHART_W / 2, y, value: values[0] }];
  }

  return values.map((v, i) => {
    const clamped = Math.max(minVal, Math.min(rawMax, v));
    const x = PAD_X + (i / (values.length - 1)) * plotW;
    const y = BASE_Y - ((clamped - minVal) / span) * plotH;
    return { x, y, value: v };
  });
}

function buildSmoothPath(coords: Point2D[]): string {
  if (coords.length === 0) return "";
  if (coords.length === 1) {
    return `M ${PAD_X} ${coords[0].y.toFixed(1)} L ${(CHART_W - PAD_X).toFixed(1)} ${coords[0].y.toFixed(1)}`;
  }
  let d = `M ${coords[0].x.toFixed(1)} ${coords[0].y.toFixed(1)}`;
  for (let i = 0; i < coords.length - 1; i++) {
    const p0 = coords[i];
    const p1 = coords[i + 1];
    const cx = ((p0.x + p1.x) / 2).toFixed(1);
    d += ` C ${cx} ${p0.y.toFixed(1)}, ${cx} ${p1.y.toFixed(1)}, ${p1.x.toFixed(1)} ${p1.y.toFixed(1)}`;
  }
  return d;
}

function buildAreaPath(coords: Point2D[]): string {
  if (coords.length === 0) return "";
  const line = buildSmoothPath(coords);
  const lastX = coords.length === 1 ? CHART_W - PAD_X : coords[coords.length - 1].x;
  const firstX = coords.length === 1 ? PAD_X : coords[0].x;
  return `${line} L ${lastX.toFixed(1)} ${BASE_Y} L ${firstX.toFixed(1)} ${BASE_Y} Z`;
}

function findPeak(coords: Point2D[]): Point2D | null {
  if (coords.length === 0) return null;
  let best = coords[0];
  for (const pt of coords) {
    if (pt.value > best.value) best = pt;
  }
  return best;
}

function PeakPill({
  x,
  y,
  label,
  bg,
  fg,
}: {
  x: number;
  y: number;
  label: string;
  bg: string;
  fg: string;
}) {
  const pillW = Math.max(38, label.length * 6.4 + 14);
  const pillH = 20;
  const pillX = Math.max(4, Math.min(CHART_W - pillW - 4, x - pillW / 2));
  const pillY = Math.max(2, y - 26);

  return (
    <g>
      <line
        x1={x}
        y1={pillY + pillH}
        x2={x}
        y2={BASE_Y}
        stroke={bg}
        strokeWidth="1.25"
        strokeDasharray="3 4"
        strokeOpacity="0.7"
      />
      <circle cx={x} cy={y} r="3.5" fill={bg} stroke="#222226" strokeWidth="1.5" />
      <rect x={pillX} y={pillY} width={pillW} height={pillH} rx="10" fill={bg} />
      <text
        x={pillX + pillW / 2}
        y={pillY + 13.5}
        textAnchor="middle"
        fill={fg}
        fontSize="10"
        fontWeight="700"
        fontFamily="var(--font-mono), monospace"
      >
        {label}
      </text>
    </g>
  );
}

export function FleetTelemetryPanel({ servers, telemetry }: FleetTelemetryPanelProps) {
  const [scope, setScope] = useState<string>("all");
  const uid = useId().replace(/:/g, "");

  const effectiveScope =
    scope !== "all" && !servers.some((s) => s.id === scope) ? "all" : scope;

  const summary = useMemo(() => {
    const activeServers =
      effectiveScope === "all"
        ? servers
        : servers.filter((s) => s.id === effectiveScope);

    const histories = activeServers
      .map((s) => telemetry[s.id]?.history ?? [])
      .filter((h) => h.length > 0);

    if (histories.length === 0) {
      return {
        hasSamples: false,
        cpuSeries: [] as number[],
        ramSeries: [] as number[],
        netInSeries: [] as number[],
        netOutSeries: [] as number[],
        avgCpu: null as number | null,
        peakCpu: null as number | null,
        latestNetIn: null as number | null,
        peakNetIn: null as number | null,
        avgNetOut: null as number | null,
        latestRam: null as number | null,
        peakRam: null as number | null,
        diskMax: null as number | null,
        onlineCount: servers.filter((s) => s.status === "online").length,
        totalCount: servers.length,
        selectedServer:
          effectiveScope === "all" ? null : activeServers[0] ?? null,
      };
    }

    const maxLen = Math.max(...histories.map((h) => h.length));
    const cpuSeries: number[] = [];
    const ramSeries: number[] = [];
    const netInSeries: number[] = [];
    const netOutSeries: number[] = [];

    for (let i = 0; i < maxLen; i++) {
      let cpuSum = 0;
      let ramSum = 0;
      let netInSum = 0;
      let netOutSum = 0;
      let count = 0;

      for (const h of histories) {
        const idx = h.length - maxLen + i;
        if (idx >= 0) {
          cpuSum += h[idx].cpu;
          ramSum += h[idx].ram;
          netInSum += h[idx].net_in;
          netOutSum += h[idx].net_out;
          count++;
        }
      }

      if (count > 0) {
        cpuSeries.push(cpuSum / count);
        ramSeries.push(ramSum / count);
        netInSeries.push(netInSum / count);
        netOutSeries.push(netOutSum / count);
      }
    }

    const diskValues = activeServers
      .map((s) => telemetry[s.id]?.latest.disk)
      .filter((d): d is number => typeof d === "number" && Number.isFinite(d));

    const avgCpu = cpuSeries[cpuSeries.length - 1];
    const peakCpu = Math.max(...cpuSeries);
    const latestNetIn = netInSeries[netInSeries.length - 1];
    const peakNetIn = Math.max(...netInSeries);
    const avgNetOut = netOutSeries.reduce((a, b) => a + b, 0) / netOutSeries.length;
    const latestRam = ramSeries[ramSeries.length - 1];
    const peakRam = Math.max(...ramSeries);
    const diskMax = diskValues.length > 0 ? Math.max(...diskValues) : null;

    return {
      hasSamples: true,
      cpuSeries,
      ramSeries,
      netInSeries,
      netOutSeries,
      avgCpu,
      peakCpu,
      latestNetIn,
      peakNetIn,
      avgNetOut,
      latestRam,
      peakRam,
      diskMax,
      onlineCount: servers.filter((s) => s.status === "online").length,
      totalCount: servers.length,
      selectedServer:
        effectiveScope === "all" ? null : activeServers[0] ?? null,
    };
  }, [effectiveScope, servers, telemetry]);

  const cpuCoords = useMemo(() => buildCoords(summary.cpuSeries, 100), [summary.cpuSeries]);
  const cpuPeak = useMemo(() => findPeak(cpuCoords), [cpuCoords]);

  const netPeakMax = useMemo(() => {
    const all = [...summary.netInSeries, ...summary.netOutSeries];
    return all.length > 0 ? Math.max(...all, 1) * 1.1 : 1;
  }, [summary.netInSeries, summary.netOutSeries]);

  const netInCoords = useMemo(
    () => buildCoords(summary.netInSeries, netPeakMax),
    [summary.netInSeries, netPeakMax],
  );
  const netOutCoords = useMemo(
    () => buildCoords(summary.netOutSeries, netPeakMax),
    [summary.netOutSeries, netPeakMax],
  );
  const netInPeak = useMemo(() => findPeak(netInCoords), [netInCoords]);

  const ramCoords = useMemo(() => buildCoords(summary.ramSeries, 100), [summary.ramSeries]);
  const ramPeak = useMemo(() => findPeak(ramCoords), [ramCoords]);

  return (
    <section
      aria-label="Fleet telemetry spline charts"
      className="flex h-full flex-col justify-between rounded-[24px] border border-white/[0.06] bg-[#222226] p-5"
    >
      <div className="mb-4 flex flex-wrap items-center justify-between gap-3">
        <div>
          <h2 className="text-base font-semibold tracking-tight text-[#F4F4F6]">
            Fleet Telemetry
          </h2>
          <p className="text-xs text-[#A8A8B3]">
            {effectiveScope === "all"
              ? "Aggregated 1h host telemetry across enrolled servers"
              : `1h telemetry stream for ${summary.selectedServer?.name ?? "selected host"}`}
          </p>
        </div>

        <label className="inline-flex items-center gap-2 text-xs text-[#A8A8B3]">
          <span className="sr-only">Telemetry scope</span>
          <select
            aria-label="Telemetry scope"
            value={effectiveScope}
            onChange={(e) => setScope(e.target.value)}
            className="min-h-[34px] rounded-full border border-[#6B6B7A] bg-[#1B1B1F] px-3.5 py-1.5 text-xs font-medium text-[#F4F4F6]"
          >
            <option value="all">All Fleet Avg</option>
            {servers.map((srv) => (
              <option key={srv.id} value={srv.id}>
                {srv.name}
              </option>
            ))}
          </select>
        </label>
      </div>

      <div className="grid grid-cols-1 gap-4 md:grid-cols-3">
        {/* 1. CPU Load Avg */}
        <div className="flex flex-col justify-between rounded-2xl border border-white/[0.05] bg-[#1B1B1F]/70 p-4">
          <div className="relative">
            {summary.hasSamples ? (
              <svg
                viewBox={`0 0 ${CHART_W} ${CHART_H}`}
                role="img"
                aria-label={`Avg CPU spline chart, peak ${formatPercent(summary.peakCpu, 0)}`}
                className="h-28 w-full overflow-visible"
              >
                <defs>
                  <linearGradient id={`${uid}-cpu-fill`} x1="0" y1="0" x2="0" y2="1">
                    <stop offset="0%" stopColor="#CDF744" stopOpacity="0.22" />
                    <stop offset="100%" stopColor="#CDF744" stopOpacity="0" />
                  </linearGradient>
                </defs>
                <line
                  x1={PAD_X}
                  y1={BASE_Y}
                  x2={CHART_W - PAD_X}
                  y2={BASE_Y}
                  stroke="rgba(255,255,255,0.08)"
                  strokeWidth="1"
                />
                <path d={buildAreaPath(cpuCoords)} fill={`url(#${uid}-cpu-fill)`} />
                <path
                  d={buildSmoothPath(cpuCoords)}
                  fill="none"
                  stroke="#CDF744"
                  strokeWidth="2.4"
                  strokeLinecap="round"
                />
                {cpuPeak && (
                  <PeakPill
                    x={cpuPeak.x}
                    y={cpuPeak.y}
                    label={`${Math.round(cpuPeak.value)}%`}
                    bg="#CDF744"
                    fg="#141416"
                  />
                )}
              </svg>
            ) : (
              <div className="flex h-28 items-center justify-center rounded-xl border border-dashed border-[#6B6B7A]/50 text-xs text-[#A8A8B3]">
                No telemetry samples yet
              </div>
            )}
          </div>

          <div className="mt-3 space-y-1.5">
            <p className="text-xs font-medium text-[#A8A8B3]">Avg CPU</p>
            <p className="text-2xl font-bold tracking-tight text-[#F4F4F6] tabular-nums">
              {formatPercent(summary.avgCpu)}
            </p>
            <div className="flex items-center justify-between border-t border-white/[0.06] pt-2 text-xs text-[#A8A8B3] tabular-nums">
              <span>Peak</span>
              <span className="font-mono font-semibold text-[#F4F4F6]">
                {formatPercent(summary.peakCpu)}
              </span>
            </div>
            <div className="flex items-center justify-between text-xs text-[#A8A8B3] tabular-nums">
              <span>{summary.selectedServer ? "Host Status" : "Online Nodes"}</span>
              <span className="font-mono font-semibold text-[#CDF744]">
                {summary.selectedServer
                  ? summary.selectedServer.status
                  : `${summary.onlineCount}/${summary.totalCount}`}
              </span>
            </div>
          </div>
        </div>

        {/* 2. Network I/O */}
        <div className="flex flex-col justify-between rounded-2xl border border-white/[0.05] bg-[#1B1B1F]/70 p-4">
          <div className="relative">
            {summary.hasSamples ? (
              <div>
                <div className="mb-1 flex items-center gap-3 text-[11px] font-medium text-[#A8A8B3]">
                  <span className="inline-flex items-center gap-1.5">
                    <span aria-hidden="true" className="h-0.5 w-3 rounded-full bg-[#F59B42]" />
                    Net In
                  </span>
                  <span className="inline-flex items-center gap-1.5">
                    <span aria-hidden="true" className="h-0.5 w-3 rounded-full bg-[#A799FF]" />
                    Net Out
                  </span>
                </div>
                <svg
                  viewBox={`0 0 ${CHART_W} ${CHART_H}`}
                  role="img"
                  aria-label={`Network I/O dual spline chart, inbound peak ${formatBytesPerSec(summary.peakNetIn)}`}
                  className="h-24 w-full overflow-visible"
                >
                  <defs>
                    <linearGradient id={`${uid}-net-in-fill`} x1="0" y1="0" x2="0" y2="1">
                      <stop offset="0%" stopColor="#F59B42" stopOpacity="0.24" />
                      <stop offset="100%" stopColor="#F59B42" stopOpacity="0" />
                    </linearGradient>
                  </defs>
                  <line
                    x1={PAD_X}
                    y1={BASE_Y}
                    x2={CHART_W - PAD_X}
                    y2={BASE_Y}
                    stroke="rgba(255,255,255,0.08)"
                    strokeWidth="1"
                  />
                  <path d={buildAreaPath(netInCoords)} fill={`url(#${uid}-net-in-fill)`} />
                  <path
                    d={buildSmoothPath(netOutCoords)}
                    fill="none"
                    stroke="#A799FF"
                    strokeWidth="2"
                    strokeLinecap="round"
                  />
                  <path
                    d={buildSmoothPath(netInCoords)}
                    fill="none"
                    stroke="#F59B42"
                    strokeWidth="2.4"
                    strokeLinecap="round"
                  />
                  {netInPeak && (
                    <PeakPill
                      x={netInPeak.x}
                      y={netInPeak.y}
                      label={formatBytesPerSec(netInPeak.value)}
                      bg="#F59B42"
                      fg="#141416"
                    />
                  )}
                </svg>
              </div>
            ) : (
              <div className="flex h-28 items-center justify-center rounded-xl border border-dashed border-[#6B6B7A]/50 text-xs text-[#A8A8B3]">
                No telemetry samples yet
              </div>
            )}
          </div>

          <div className="mt-3 space-y-1.5">
            <p className="text-xs font-medium text-[#A8A8B3]">Network I/O</p>
            <p className="text-2xl font-bold tracking-tight text-[#F4F4F6] tabular-nums">
              {formatBytesPerSec(summary.latestNetIn)}
            </p>
            <div className="flex items-center justify-between border-t border-white/[0.06] pt-2 text-xs text-[#A8A8B3] tabular-nums">
              <span>Inbound Peak</span>
              <span className="font-mono font-semibold text-[#F59B42]">
                {formatBytesPerSec(summary.peakNetIn)}
              </span>
            </div>
            <div className="flex items-center justify-between text-xs text-[#A8A8B3] tabular-nums">
              <span>Outbound Avg</span>
              <span className="font-mono font-semibold text-[#A799FF]">
                {formatBytesPerSec(summary.avgNetOut)}
              </span>
            </div>
          </div>
        </div>

        {/* 3. Memory Pressure */}
        <div className="flex flex-col justify-between rounded-2xl border border-white/[0.05] bg-[#1B1B1F]/70 p-4">
          <div className="relative">
            {summary.hasSamples ? (
              <svg
                viewBox={`0 0 ${CHART_W} ${CHART_H}`}
                role="img"
                aria-label={`Memory Used spline chart, peak ${formatPercent(summary.peakRam, 0)}`}
                className="h-28 w-full overflow-visible"
              >
                <defs>
                  <linearGradient id={`${uid}-ram-fill`} x1="0" y1="0" x2="0" y2="1">
                    <stop offset="0%" stopColor="#5B73F8" stopOpacity="0.42" />
                    <stop offset="100%" stopColor="#465AE8" stopOpacity="0.02" />
                  </linearGradient>
                  <linearGradient id={`${uid}-ram-col`} x1="0" y1="0" x2="0" y2="1">
                    <stop offset="0%" stopColor="#5B73F8" stopOpacity="0.28" />
                    <stop offset="100%" stopColor="#5B73F8" stopOpacity="0.0" />
                  </linearGradient>
                </defs>
                <line
                  x1={PAD_X}
                  y1={BASE_Y}
                  x2={CHART_W - PAD_X}
                  y2={BASE_Y}
                  stroke="rgba(255,255,255,0.08)"
                  strokeWidth="1"
                />
                {ramPeak && (
                  <rect
                    x={Math.max(PAD_X, ramPeak.x - 12)}
                    y={TOP_Y - 4}
                    width={24}
                    height={BASE_Y - TOP_Y + 4}
                    rx="8"
                    fill={`url(#${uid}-ram-col)`}
                  />
                )}
                <path d={buildAreaPath(ramCoords)} fill={`url(#${uid}-ram-fill)`} />
                <path
                  d={buildSmoothPath(ramCoords)}
                  fill="none"
                  stroke="#5B73F8"
                  strokeWidth="2.4"
                  strokeLinecap="round"
                />
                {ramPeak && (
                  <PeakPill
                    x={ramPeak.x}
                    y={ramPeak.y}
                    label={`${Math.round(ramPeak.value)}%`}
                    bg="#465AE8"
                    fg="#FFFFFF"
                  />
                )}
              </svg>
            ) : (
              <div className="flex h-28 items-center justify-center rounded-xl border border-dashed border-[#6B6B7A]/50 text-xs text-[#A8A8B3]">
                No telemetry samples yet
              </div>
            )}
          </div>

          <div className="mt-3 space-y-1.5">
            <p className="text-xs font-medium text-[#A8A8B3]">Memory Used</p>
            <p className="text-2xl font-bold tracking-tight text-[#F4F4F6] tabular-nums">
              {formatPercent(summary.latestRam)}
            </p>
            <div className="flex items-center justify-between border-t border-white/[0.06] pt-2 text-xs text-[#A8A8B3] tabular-nums">
              <span>Peak RAM</span>
              <span className="font-mono font-semibold text-[#8EA2FF]">
                {formatPercent(summary.peakRam)}
              </span>
            </div>
            <div className="flex items-center justify-between text-xs text-[#A8A8B3] tabular-nums">
              <span>Disk Max</span>
              <span className="font-mono font-semibold text-[#F4F4F6]">
                {formatPercent(summary.diskMax)}
              </span>
            </div>
          </div>
        </div>
      </div>
    </section>
  );
}
