import type { ReactNode } from "react";

export type BadgeTone = "emerald" | "amber" | "rose" | "sky" | "slate";

const TONE_STYLES: Record<BadgeTone, string> = {
  emerald: "border-emerald-700/70 bg-emerald-950/70 text-emerald-200",
  amber: "border-amber-700/70 bg-amber-950/70 text-amber-200",
  rose: "border-rose-700/70 bg-rose-950/70 text-rose-200",
  sky: "border-sky-700/70 bg-sky-950/70 text-sky-200",
  slate: "border-slate-700 bg-slate-800/80 text-slate-200",
};

const DOT_STYLES: Record<BadgeTone, string> = {
  emerald: "bg-emerald-400",
  amber: "bg-amber-400",
  rose: "bg-rose-400",
  sky: "bg-sky-400",
  slate: "bg-slate-400",
};

const STATUS_MAP: Record<string, { tone: BadgeTone; label: string }> = {
  online: { tone: "emerald", label: "online" },
  offline: { tone: "rose", label: "offline" },
  unknown: { tone: "slate", label: "unknown" },
  firing: { tone: "rose", label: "firing" },
  resolved: { tone: "emerald", label: "resolved" },
  critical: { tone: "rose", label: "critical" },
  warning: { tone: "amber", label: "warning" },
  info: { tone: "sky", label: "info" },
  pending_approval: { tone: "amber", label: "pending approval" },
  queued: { tone: "sky", label: "queued" },
  dispatched: { tone: "sky", label: "dispatched" },
  succeeded: { tone: "emerald", label: "succeeded" },
  failed: { tone: "rose", label: "failed" },
  rejected: { tone: "rose", label: "rejected" },
  expired: { tone: "slate", label: "expired" },
  admin: { tone: "sky", label: "admin" },
  operator: { tone: "amber", label: "operator" },
  viewer: { tone: "slate", label: "viewer" },
  active: { tone: "emerald", label: "active" },
  inactive: { tone: "rose", label: "inactive" },
};

export function StatusBadge({
  value,
  tone,
  children,
}: {
  value: string;
  tone?: BadgeTone;
  children?: ReactNode;
}) {
  const mapped = STATUS_MAP[value.toLowerCase()] ?? { tone: "slate" as BadgeTone, label: value };
  const resolvedTone = tone ?? mapped.tone;
  const label = children ?? mapped.label;

  return (
    <span
      className={`inline-flex items-center gap-1.5 rounded border px-2 py-0.5 text-xs font-medium uppercase tracking-wide ${TONE_STYLES[resolvedTone]}`}
    >
      <span aria-hidden="true" className={`h-1.5 w-1.5 rounded-full ${DOT_STYLES[resolvedTone]}`} />
      <span>{label}</span>
    </span>
  );
}
