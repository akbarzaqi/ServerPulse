import type { ReactNode } from "react";

export type BadgeTone = "emerald" | "amber" | "rose" | "sky" | "slate";

const TONE_STYLES: Record<BadgeTone, string> = {
  emerald: "border-[#CDF744]/35 bg-[#CDF744]/14 text-[#DCF97A]",
  amber: "border-[#F59B42]/40 bg-[#F59B42]/15 text-[#FBB874]",
  rose: "border-[#FB7185]/40 bg-[#FB7185]/15 text-[#FDA4AF]",
  sky: "border-[#5B73F8]/45 bg-[#465AE8]/20 text-[#C7D2FE]",
  slate: "border-[#6B6B7A]/60 bg-[#2D2D32] text-[#E4E4EA]",
};

const DOT_STYLES: Record<BadgeTone, string> = {
  emerald: "bg-[#CDF744]",
  amber: "bg-[#F59B42]",
  rose: "bg-[#FB7185]",
  sky: "bg-[#8EA2FF]",
  slate: "bg-[#A8A8B3]",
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
      className={`inline-flex items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-[11px] font-semibold uppercase tracking-wide ${TONE_STYLES[resolvedTone]}`}
    >
      <span aria-hidden="true" className={`h-1.5 w-1.5 rounded-full ${DOT_STYLES[resolvedTone]}`} />
      <span>{label}</span>
    </span>
  );
}
