"use client";

import { useMemo } from "react";
import {
  Area,
  AreaChart,
  CartesianGrid,
  ReferenceDot,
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
    <section className="rounded-lg border border-slate-800 bg-[#111827] p-4">
      <div className="mb-3 flex flex-wrap items-baseline justify-between gap-2">
        <div>
          <h3 className="text-sm font-semibold text-slate-100">{title}</h3>
          {anomalyMarkers.length > 0 && (
            <p className="mt-0.5 text-xs text-rose-300">
              Anomaly marker: {anomalyMarkers[0].message}
            </p>
          )}
        </div>
        <div className="flex flex-wrap items-center gap-3 text-xs tabular-nums">
          {series.map((s) => (
            <span key={s.key} className="inline-flex items-center gap-1.5 text-slate-200">
              <span
                aria-hidden="true"
                className="h-2 w-2 rounded-full"
                style={{ backgroundColor: s.color }}
              />
              <span className="text-slate-400">{s.label}:</span>
              <span className="font-semibold">
                {latest ? formatValue(Number(latest[s.key] ?? 0)) : "—"}
              </span>
            </span>
          ))}
        </div>
      </div>

      {chartData.length === 0 ? (
        <div className="flex h-[220px] items-center justify-center rounded border border-dashed border-slate-800 text-xs text-slate-400">
          No telemetry samples available for this range.
        </div>
      ) : (
        <div className="h-[220px] w-full">
          <ResponsiveContainer width="100%" height={220}>
            <AreaChart data={chartData} margin={{ top: 8, right: 12, left: 0, bottom: 0 }}>
              <CartesianGrid stroke="#1e293b" strokeDasharray="3 3" vertical={false} />
              <XAxis
                dataKey="tsMs"
                type="number"
                domain={["dataMin", "dataMax"]}
                stroke="#94a3b8"
                tick={{ fill: "#94a3b8" }}
                fontSize={11}
                tickLine={false}
                axisLine={false}
                minTickGap={28}
                tickFormatter={(value: number) => formatChartTime(value, range)}
              />
              <YAxis
                stroke="#94a3b8"
                tick={{ fill: "#94a3b8" }}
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
                  backgroundColor: "#0f172a",
                  border: "1px solid #334155",
                  borderRadius: "0.375rem",
                  fontSize: "12px",
                  color: "#f1f5f9",
                }}
                labelFormatter={(label) =>
                  formatChartTime(
                    typeof label === "number" || typeof label === "string" ? label : String(label),
                    range,
                  )
                }
                formatter={(val: number, name: string) => [formatValue(val), name]}
              />
              {series.map((s) => (
                <Area
                  key={s.key}
                  type="monotone"
                  dataKey={s.key}
                  name={s.label}
                  stroke={s.color}
                  fill={s.color}
                  fillOpacity={0.14}
                  strokeWidth={2}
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
