"use client";

import { useCallback, useEffect, useState, type FormEvent } from "react";
import { EmptyState, ErrorAlert, LoadingSkeleton } from "@/components/StateBlocks";
import { StatusBadge } from "@/components/StatusBadge";
import { ApiError, api } from "@/lib/api";
import { formatDateTime, formatShortId } from "@/lib/format";
import type { AuditEntry } from "@/lib/types";

export default function AuditPage() {
  const [entries, setEntries] = useState<AuditEntry[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const [action, setAction] = useState("");
  const [actor, setActor] = useState("");
  const [from, setFrom] = useState("");
  const [to, setTo] = useState("");

  const fetchLogs = useCallback(
    async (filters: { action?: string; actor?: string; from?: string; to?: string }) => {
      setLoading(true);
      setError(null);
      try {
        const res = await api.listAudit({
          action: filters.action?.trim() || undefined,
          actor: filters.actor?.trim() || undefined,
          from: filters.from ? new Date(filters.from).toISOString() : undefined,
          to: filters.to ? new Date(filters.to).toISOString() : undefined,
          limit: 200,
        });
        setEntries(res.items);
      } catch (err) {
        setError(err instanceof ApiError ? err.message : "Failed to load audit log.");
      } finally {
        setLoading(false);
      }
    },
    [],
  );

  useEffect(() => {
    void fetchLogs({});
  }, [fetchLogs]);

  const handleApply = (e: FormEvent) => {
    e.preventDefault();
    void fetchLogs({ action, actor, from, to });
  };

  const handleReset = () => {
    setAction("");
    setActor("");
    setFrom("");
    setTo("");
    void fetchLogs({});
  };

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div>
          <h1 className="text-2xl font-bold tracking-tight text-[#F4F4F6]">Immutable Audit Log</h1>
          <p className="mt-0.5 text-sm text-[#A8A8B3]">
            Strictly read-only append-only ledger of authentication, rules, enrollments, approvals, and agent task outcomes.
          </p>
        </div>
        <span className="rounded-full border border-[#5B73F8]/45 bg-[#465AE8]/20 px-3.5 py-1 text-xs font-semibold text-[#C7D2FE]">
          Read-Only Ledger
        </span>
      </div>

      <form
        onSubmit={handleApply}
        className="grid grid-cols-1 gap-3.5 rounded-[24px] border border-white/[0.06] bg-[#222226] p-5 sm:grid-cols-2 lg:grid-cols-5"
      >
        <div>
          <label htmlFor="audit-action-filter" className="block text-xs font-semibold text-[#E4E4EA]">
            Action Filter
          </label>
          <input
            id="audit-action-filter"
            type="text"
            value={action}
            onChange={(e) => setAction(e.target.value)}
            placeholder="e.g. task.approve"
            className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3 py-2 text-xs text-[#F4F4F6] placeholder:text-[#A8A8B3]"
          />
        </div>

        <div>
          <label htmlFor="audit-actor-filter" className="block text-xs font-semibold text-[#E4E4EA]">
            Actor Filter
          </label>
          <input
            id="audit-actor-filter"
            type="text"
            value={actor}
            onChange={(e) => setActor(e.target.value)}
            placeholder="user, system, agent, or UUID"
            className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3 py-2 text-xs text-[#F4F4F6] placeholder:text-[#A8A8B3]"
          />
        </div>

        <div>
          <label htmlFor="audit-from-filter" className="block text-xs font-semibold text-[#E4E4EA]">
            From
          </label>
          <input
            id="audit-from-filter"
            type="datetime-local"
            value={from}
            onChange={(e) => setFrom(e.target.value)}
            className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3 py-2 text-xs text-[#F4F4F6]"
          />
        </div>

        <div>
          <label htmlFor="audit-to-filter" className="block text-xs font-semibold text-[#E4E4EA]">
            To
          </label>
          <input
            id="audit-to-filter"
            type="datetime-local"
            value={to}
            onChange={(e) => setTo(e.target.value)}
            className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3 py-2 text-xs text-[#F4F4F6]"
          />
        </div>

        <div className="flex items-end gap-2">
          <button
            type="submit"
            className="min-h-[36px] flex-1 rounded-full bg-[#465AE8] px-3.5 py-2 text-xs font-semibold text-white transition hover:bg-[#394BD4] motion-reduce:transition-none"
          >
            Apply Filters
          </button>
          <button
            type="button"
            onClick={handleReset}
            className="min-h-[36px] rounded-full border border-[#6B6B7A] bg-[#2D2D32] px-3.5 py-2 text-xs font-semibold text-[#F4F4F6] transition hover:border-white hover:bg-[#383840] motion-reduce:transition-none"
          >
            Reset
          </button>
        </div>
      </form>

      {error && (
        <ErrorAlert
          message={error}
          onRetry={() => void fetchLogs({ action, actor, from, to })}
        />
      )}

      {loading ? (
        <LoadingSkeleton rows={6} label="Loading audit logs" />
      ) : entries.length === 0 ? (
        <EmptyState
          title="No audit records found"
          description="Try broadening your action, actor, or time range filters."
        />
      ) : (
        <div className="overflow-x-auto rounded-[24px] border border-white/[0.06] bg-[#222226] p-1">
          <table className="min-w-full divide-y divide-white/[0.06] text-left text-xs">
            <caption className="sr-only">Immutable audit log entries</caption>
            <thead className="uppercase tracking-wider text-[#A8A8B3]">
              <tr>
                <th scope="col" className="px-4 py-3.5 font-semibold">ID</th>
                <th scope="col" className="px-4 py-3.5 font-semibold">Timestamp</th>
                <th scope="col" className="px-4 py-3.5 font-semibold">Actor</th>
                <th scope="col" className="px-4 py-3.5 font-semibold">Action</th>
                <th scope="col" className="px-4 py-3.5 font-semibold">Target</th>
                <th scope="col" className="px-4 py-3.5 font-semibold">Detail</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-white/[0.05]">
              {entries.map((entry) => (
                <tr key={entry.id} className="transition hover:bg-[#2D2D32]/60 motion-reduce:transition-none">
                  <td className="px-4 py-3 font-mono text-[#A8A8B3] tabular-nums">
                    #{entry.id}
                  </td>
                  <td className="whitespace-nowrap px-4 py-3 text-[#E4E4EA] tabular-nums">
                    {formatDateTime(entry.created_at)}
                  </td>
                  <td className="px-4 py-3">
                    <div className="flex items-center gap-1.5">
                      <StatusBadge value={entry.actor_type} />
                      {entry.user_id && (
                        <code className="font-mono text-[#A8A8B3]" title={entry.user_id}>
                          {formatShortId(entry.user_id)}
                        </code>
                      )}
                    </div>
                  </td>
                  <td className="px-4 py-3 font-mono font-semibold text-[#F4F4F6]">
                    {entry.action}
                  </td>
                  <td className="px-4 py-3 font-mono text-[#E4E4EA]">
                    {entry.target_type}:{formatShortId(entry.target_id)}
                  </td>
                  <td className="max-w-md px-4 py-3 font-mono text-[11px] text-[#A8A8B3]">
                    <span className="break-all">
                      {JSON.stringify(entry.detail ?? {})}
                    </span>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
}
