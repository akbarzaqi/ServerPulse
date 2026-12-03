export function MetricSparkline({
  values,
  color = "#38bdf8",
  label,
}: {
  values: number[];
  color?: string;
  label: string;
}) {
  if (values.length < 2) {
    return (
      <span className="inline-flex h-6 w-20 items-center justify-center text-xs text-slate-400">
        —
      </span>
    );
  }

  const width = 80;
  const height = 24;
  const min = Math.min(...values, 0);
  const max = Math.max(...values, 100);
  const span = max - min || 1;

  const points = values
    .map((v, i) => {
      const x = (i / (values.length - 1)) * width;
      const y = height - ((v - min) / span) * (height - 4) - 2;
      return `${x.toFixed(1)},${y.toFixed(1)}`;
    })
    .join(" ");

  return (
    <svg
      width={width}
      height={height}
      viewBox={`0 0 ${width} ${height}`}
      role="img"
      aria-label={label}
      className="shrink-0 overflow-visible"
    >
      <polyline
        fill="none"
        stroke={color}
        strokeWidth="1.75"
        strokeLinecap="round"
        strokeLinejoin="round"
        points={points}
      />
    </svg>
  );
}
