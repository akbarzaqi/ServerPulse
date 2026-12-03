"use client";

import { useId, useMemo } from "react";
import {
  Area,
  AreaChart,
  CartesianGrid,
  ReferenceDot,
  ReferenceLine,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from "recharts";
import { formatBytesPerSec, formatChartTime, formatPercent } from "@/lib/format";
import type { AlertEvent, MetricPoint, MetricRange } from "@/lib/types";

interface ChartSeries {
  key: keyof Pick<MetricPoint, "cpu" | "ram" | "disk" | "net_in" | "net_out">;
  label: string;
  color: string;
}

interface MetricChartProps {
  title: string;
  unit: "percent" | "bytes";
  range: MetricRange;
  points: MetricPoint[];
  series: ChartSeries[];
  anomalies?: AlertEvent[];
  metricKey: string;
}

export function MetricChart({
  title,
  unit,
  range,
  points,
  series,
  anomalies = [],
  metricKey,
}: MetricChartProps) {
  const gradPrefix = useId().replace(/:/g, "");

  const chartData = useMemo(
    () =>
      points
        .map((pt) => ({
          ...pt,
          tsMs: new Date(pt.time).getTime(),
        }))
        .filter((pt) => Number.isFinite(pt.tsMs)),
    [points],
  );

  const latest = points.length > 0 ? points[points.length - 1] : null;

  const peakPoint = useMemo(() => {
    if (chartData.length === 0 || series.length === 0) return null;
    const primaryKey = series[0].key;
    let best = chartData[0];
    let bestVal = Number(best[primaryKey] ?? 0);
    for (const row of chartData) {
      const v = Number(row[primaryKey] ?? 0);
      if (v > bestVal) {
        bestVal = v;
        best = row;
      }
    }
    return { tsMs: best.tsMs, value: bestVal, color: series[0].color };
  }, [chartData, series]);

  const anomalyMarkers = useMemo(() => {
    if (anomalies.length === 0 || chartData.length === 0) return [];
    return anomalies
      .filter((al) => {
        const detailMetric = typeof al.details?.metric === "string" ? al.details.metric : "";
        return al.kind === "anomaly" && (detailMetric === metricKey || detailMetric === "");
      })
      .map((al) => {
        const targetTs = new Date(al.started_at).getTime();
        if (!Number.isFinite(targetTs)) return null;
        let nearest = chartData[0];
        let bestDiff = Math.abs(nearest.tsMs - targetTs);
        for (const row of chartData) {
          const diff = Math.abs(row.tsMs - targetTs);
          if (diff < bestDiff) {
            bestDiff = diff;
            nearest = row;
          }
        }
        const yVal = Number(nearest[series[0].key] ?? 0);
        return {
          id: al.id,
          tsMs: nearest.tsMs,
          yVal,
          message: al.message,
        };
      })
      .filter((marker): marker is NonNullable<typeof marker> => marker !== null);
  }, [anomalies, chartData, metricKey, series]);

  const formatValue = (v: number) => (unit === "percent" ? formatPercent(v) : formatBytesPerSec(v));

  return (
    <section className="rounded-[24px] border border-white/[0.06] bg-[#222226] p-5">
      <div className="mb-3.5 flex flex-wrap items-start justify-between gap-2">
        <div>
          <div className="flex flex-wrap items-center gap-2">
            <h3 className="text-sm font-semibold text-[#F4F4F6]">{title}</h3>
            {peakPoint && (
              <span
                className="rounded-full px-2.5 py-0.5 text-[11px] font-bold tabular-nums"
                style={{
                  backgroundColor: peakPoint.color,
                  color: "#141416",
                }}
              >
                Peak {formatValue(peakPoint.value)}
              </span>
            )}
          </div>
          {anomalyMarkers.length > 0 && (
            <p className="mt-1 text-xs text-[#FDA4AF]">
              Anomaly marker: {anomalyMarkers[0].message}
            </p>
          )}
        </div>
        <div className="flex flex-wrap items-center gap-3 text-xs tabular-nums">
          {series.map((s) => (
            <span key={s.key} className="inline-flex items-center gap-1.5 text-[#F4F4F6]">
              <span
                aria-hidden="true"
                className="h-2 w-2 rounded-full"
                style={{ backgroundColor: s.color }}
              />
              <span className="text-[#A8A8B3]">{s.label}:</span>
              <span className="font-semibold">
                {latest ? formatValue(Number(latest[s.key] ?? 0)) : "—"}
              </span>
            </span>
          ))}
        </div>
      </div>

      {chartData.length === 0 ? (
        <div className="flex h-[220px] items-center justify-center rounded-2xl border border-dashed border-[#6B6B7A]/60 bg-[#1B1B1F]/60 text-xs text-[#A8A8B3]">
          No telemetry samples available for this range.
        </div>
      ) : (
        <div className="h-[220px] w-full">
          <ResponsiveContainer width="100%" height={220}>
            <AreaChart data={chartData} margin={{ top: 10, right: 12, left: 0, bottom: 0 }}>
              <defs>
                {series.map((s) => (
                  <linearGradient
                    key={s.key}
                    id={`${gradPrefix}-${s.key}`}
                    x1="0"
                    y1="0"
                    x2="0"
                    y2="1"
                  >
                    <stop offset="0%" stopColor={s.color} stopOpacity={0.34} />
                    <stop offset="100%" stopColor={s.color} stopOpacity={0.02} />
                  </linearGradient>
                ))}
              </defs>
              <CartesianGrid stroke="rgba(255,255,255,0.06)" strokeDasharray="3 4" vertical={false} />
              <XAxis
                dataKey="tsMs"
                type="number"
                domain={["dataMin", "dataMax"]}
                stroke="#A8A8B3"
                tick={{ fill: "#A8A8B3" }}
                fontSize={11}
                tickLine={false}
                axisLine={false}
                minTickGap={28}
                tickFormatter={(value: number) => formatChartTime(value, range)}
              />
              <YAxis
                stroke="#A8A8B3"
                tick={{ fill: "#A8A8B3" }}
                fontSize={11}
                tickLine={false}
                axisLine={false}
                domain={unit === "percent" ? [0, 100] : ["auto", "auto"]}
                tickFormatter={(v: number) =>
                  unit === "percent" ? `${v}%` : formatBytesPerSec(v).replace("/s", "")
                }
                width={54}
              />
              <Tooltip
                contentStyle={{
                  backgroundColor: "#1B1B1F",
                  border: "1px solid #6B6B7A",
                  borderRadius: "14px",
                  fontSize: "12px",
                  color: "#F4F4F6",
                }}
                labelFormatter={(label) =>
                  formatChartTime(
                    typeof label === "number" || typeof label === "string" ? label : String(label),
                    range,
                  )
                }
                formatter={(val: number, name: string) => [formatValue(val), name]}
              />
              {peakPoint && (
                <ReferenceLine
                  x={peakPoint.tsMs}
                  stroke={peakPoint.color}
                  strokeDasharray="3 4"
                  strokeOpacity={0.55}
                />
              )}
              {series.map((s) => (
                <Area
                  key={s.key}
                  type="monotone"
                  dataKey={s.key}
                  name={s.label}
                  stroke={s.color}
                  fill={`url(#${gradPrefix}-${s.key})`}
                  fillOpacity={1}
                  strokeWidth={2.25}
                  isAnimationActive={false}
                />
              ))}
              {anomalyMarkers.map((marker) => (
                <ReferenceDot
                  key={marker.id}
                  x={marker.tsMs}
                  y={marker.yVal}
                  r={5}
                  fill="#fb7185"
                  stroke="#fff1f2"
                  strokeWidth={1.5}
                />
              ))}
            </AreaChart>
          </ResponsiveContainer>
        </div>
      )}
    </section>
  );
}
