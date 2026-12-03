import { useId } from "react";

export function MetricSparkline({
  values,
  color,
  label,
}: {
  values: number[];
  color?: string;
  label: string;
}) {
  const gradId = useId();

  if (values.length < 2) {
    return (
      <span className="inline-flex h-6 w-20 items-center justify-center text-xs text-[#A8A8B3]">
        —
      </span>
    );
  }

  const latest = values[values.length - 1];
  const resolvedColor =
    color ?? (latest >= 85 ? "#FB7185" : latest >= 70 ? "#F59B42" : "#CDF744");

  const width = 84;
  const height = 24;
  const min = Math.min(...values, 0);
  const max = Math.max(...values, 100);
  const span = max - min || 1;

  const coords = values.map((v, i) => ({
    x: (i / (values.length - 1)) * width,
    y: height - ((v - min) / span) * (height - 5) - 2.5,
  }));

  let linePath = `M ${coords[0].x.toFixed(1)} ${coords[0].y.toFixed(1)}`;
  for (let i = 0; i < coords.length - 1; i++) {
    const p0 = coords[i];
    const p1 = coords[i + 1];
    const cx = ((p0.x + p1.x) / 2).toFixed(1);
    linePath += ` C ${cx} ${p0.y.toFixed(1)}, ${cx} ${p1.y.toFixed(1)}, ${p1.x.toFixed(1)} ${p1.y.toFixed(1)}`;
  }

  const areaPath = `${linePath} L ${width.toFixed(1)} ${height} L 0 ${height} Z`;

  return (
    <svg
      width={width}
      height={height}
      viewBox={`0 0 ${width} ${height}`}
      role="img"
      aria-label={label}
      className="shrink-0 overflow-visible"
    >
      <defs>
        <linearGradient id={gradId} x1="0" y1="0" x2="0" y2="1">
          <stop offset="0%" stopColor={resolvedColor} stopOpacity="0.28" />
          <stop offset="100%" stopColor={resolvedColor} stopOpacity="0.0" />
        </linearGradient>
      </defs>
      <path d={areaPath} fill={`url(#${gradId})`} />
      <path
        d={linePath}
        fill="none"
        stroke={resolvedColor}
        strokeWidth="1.85"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}
