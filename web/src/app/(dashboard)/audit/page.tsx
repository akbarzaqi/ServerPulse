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
          <h1 className="text-xl font-semibold text-slate-100">Immutable Audit Log</h1>
          <p className="mt-0.5 text-sm text-slate-400">
            Strictly read-only append-only ledger of authentication, rules, enrollments, approvals, and agent task outcomes.
          </p>
        </div>
        <span className="rounded border border-sky-700/70 bg-sky-950/60 px-3 py-1 text-xs font-medium text-sky-200">
          Read-Only Ledger
        </span>
      </div>

      <form
        onSubmit={handleApply}
        className="grid grid-cols-1 gap-3 rounded-lg border border-slate-800 bg-[#111827] p-4 sm:grid-cols-2 lg:grid-cols-5"
      >
        <div>
          <label htmlFor="audit-action-filter" className="block text-xs font-medium text-slate-300">
            Action Filter
          </label>
          <input
            id="audit-action-filter"
            type="text"
            value={action}
            onChange={(e) => setAction(e.target.value)}
            placeholder="e.g. task.approve"
            className="mt-1 w-full rounded border border-slate-500 bg-slate-950 px-3 py-1.5 text-xs text-slate-100 placeholder:text-slate-400"
          />
        </div>

        <div>
          <label htmlFor="audit-actor-filter" className="block text-xs font-medium text-slate-300">
            Actor Filter
          </label>
          <input
            id="audit-actor-filter"
            type="text"
            value={actor}
            onChange={(e) => setActor(e.target.value)}
            placeholder="user, system, agent, or UUID"
            className="mt-1 w-full rounded border border-slate-500 bg-slate-950 px-3 py-1.5 text-xs text-slate-100 placeholder:text-slate-400"
          />
        </div>

        <div>
          <label htmlFor="audit-from-filter" className="block text-xs font-medium text-slate-300">
            From
          </label>
          <input
            id="audit-from-filter"
            type="datetime-local"
            value={from}
            onChange={(e) => setFrom(e.target.value)}
            className="mt-1 w-full rounded border border-slate-500 bg-slate-950 px-3 py-1.5 text-xs text-slate-100"
          />
        </div>

        <div>
          <label htmlFor="audit-to-filter" className="block text-xs font-medium text-slate-300">
            To
          </label>
          <input
            id="audit-to-filter"
            type="datetime-local"
            value={to}
            onChange={(e) => setTo(e.target.value)}
            className="mt-1 w-full rounded border border-slate-500 bg-slate-950 px-3 py-1.5 text-xs text-slate-100"
          />
        </div>

        <div className="flex items-end gap-2">
          <button
            type="submit"
            className="flex-1 rounded bg-sky-700 px-3 py-1.5 text-xs font-semibold text-white hover:bg-sky-800"
          >
            Apply Filters
          </button>
          <button
            type="button"
            onClick={handleReset}
            className="rounded border border-slate-500 px-3 py-1.5 text-xs font-medium text-slate-200 hover:bg-slate-800"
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
        <div className="overflow-x-auto rounded-lg border border-slate-800 bg-[#111827]">
          <table className="min-w-full divide-y divide-slate-800 text-left text-xs">
            <caption className="sr-only">Immutable audit log entries</caption>
            <thead className="bg-slate-900/90 uppercase tracking-wider text-slate-400">
              <tr>
                <th scope="col" className="px-4 py-3 font-medium">ID</th>
                <th scope="col" className="px-4 py-3 font-medium">Timestamp</th>
                <th scope="col" className="px-4 py-3 font-medium">Actor</th>
                <th scope="col" className="px-4 py-3 font-medium">Action</th>
                <th scope="col" className="px-4 py-3 font-medium">Target</th>
                <th scope="col" className="px-4 py-3 font-medium">Detail</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-slate-800/80">
              {entries.map((entry) => (
                <tr key={entry.id} className="hover:bg-slate-800/30">
                  <td className="px-4 py-2.5 font-mono text-slate-400 tabular-nums">
                    #{entry.id}
                  </td>
                  <td className="whitespace-nowrap px-4 py-2.5 text-slate-300 tabular-nums">
                    {formatDateTime(entry.created_at)}
                  </td>
                  <td className="px-4 py-2.5">
                    <div className="flex items-center gap-1.5">
                      <StatusBadge value={entry.actor_type} />
                      {entry.user_id && (
                        <code className="font-mono text-slate-400" title={entry.user_id}>
                          {formatShortId(entry.user_id)}
                        </code>
                      )}
                    </div>
                  </td>
                  <td className="px-4 py-2.5 font-mono font-semibold text-slate-100">
                    {entry.action}
                  </td>
                  <td className="px-4 py-2.5 font-mono text-slate-300">
                    {entry.target_type}:{formatShortId(entry.target_id)}
                  </td>
                  <td className="max-w-md px-4 py-2.5 font-mono text-[11px] text-slate-300">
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
