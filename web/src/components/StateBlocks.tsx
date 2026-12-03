import type { ReactNode } from "react";

export function LoadingSkeleton({ rows = 4, label = "Loading data" }: { rows?: number; label?: string }) {
  return (
    <div
      role="status"
      aria-busy="true"
      aria-label={label}
      className="space-y-3 rounded-[24px] border border-white/[0.06] bg-[#222226] p-5"
    >
      <span className="sr-only">{label}</span>
      {Array.from({ length: rows }).map((_, idx) => (
        <div key={idx} className="h-11 animate-pulse rounded-2xl bg-[#2D2D32] motion-reduce:animate-none" />
      ))}
    </div>
  );
}

export function ErrorAlert({
  message,
  onRetry,
}: {
  message: string;
  onRetry?: () => void;
}) {
  return (
    <div
      role="alert"
      className="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-[#FB7185]/45 bg-[#2A191E] px-4 py-3 text-sm text-[#FDA4AF]"
    >
      <span>{message}</span>
      {onRetry && (
        <button
          type="button"
          onClick={onRetry}
          className="min-h-[32px] rounded-full border border-[#FB7185]/60 bg-[#3B1E26] px-3.5 py-1 text-xs font-semibold text-white transition hover:bg-[#4E2631] motion-reduce:transition-none"
        >
          Retry
        </button>
      )}
    </div>
  );
}

export function EmptyState({
  title,
  description,
  action,
  headingLevel = "h2",
}: {
  title: string;
  description: string;
  action?: ReactNode;
  headingLevel?: "h2" | "h3";
}) {
  const Heading = headingLevel;
  return (
    <div
      role="status"
      className="rounded-[24px] border border-dashed border-[#6B6B7A]/70 bg-[#222226]/70 px-6 py-10 text-center"
    >
      <Heading className="text-sm font-semibold text-[#F4F4F6]">{title}</Heading>
      <p className="mt-1.5 text-sm text-[#A8A8B3]">{description}</p>
      {action && <div className="mt-5 flex justify-center">{action}</div>}
    </div>
  );
}
