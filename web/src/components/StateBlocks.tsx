import type { ReactNode } from "react";

export function LoadingSkeleton({ rows = 4, label = "Loading data" }: { rows?: number; label?: string }) {
  return (
    <div
      role="status"
      aria-busy="true"
      aria-label={label}
      className="space-y-3 rounded-lg border border-slate-800 bg-slate-900/70 p-4"
    >
      <span className="sr-only">{label}</span>
      {Array.from({ length: rows }).map((_, idx) => (
        <div key={idx} className="h-10 animate-pulse motion-reduce:animate-none rounded bg-slate-800/80" />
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
      className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-rose-700/70 bg-rose-950/60 px-4 py-3 text-sm text-rose-200"
    >
      <span>{message}</span>
      {onRetry && (
        <button
          type="button"
          onClick={onRetry}
          className="rounded border border-rose-500/60 bg-rose-900/70 px-3 py-1 text-xs font-semibold text-white hover:bg-rose-800"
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
      className="rounded-lg border border-dashed border-slate-700 bg-slate-900/50 px-6 py-10 text-center"
    >
      <Heading className="text-sm font-semibold text-slate-200">{title}</Heading>
      <p className="mt-1 text-sm text-slate-400">{description}</p>
      {action && <div className="mt-4 flex justify-center">{action}</div>}
    </div>
  );
}
