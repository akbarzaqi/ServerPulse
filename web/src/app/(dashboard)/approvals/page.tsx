"use client";

import Link from "next/link";
import { useCallback, useEffect, useMemo, useState } from "react";
import { EmptyState, ErrorAlert, LoadingSkeleton } from "@/components/StateBlocks";
import { StatusBadge } from "@/components/StatusBadge";
import { ApiError, api } from "@/lib/api";
import { useAuth } from "@/lib/auth-context";
import { formatDateTime, formatShortId, formatTaskResult } from "@/lib/format";
import type { Server, Task, User, WsEvent } from "@/lib/types";
import { useWsSubscription } from "@/lib/ws-context";

export default function ApprovalsPage() {
  const { user } = useAuth();
  const isAdmin = user?.role === "admin";

  const [tasks, setTasks] = useState<Task[]>([]);
  const [servers, setServers] = useState<Server[]>([]);
  const [users, setUsers] = useState<User[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [busyTaskId, setBusyTaskId] = useState<string | null>(null);
  const [tab, setTab] = useState<"pending" | "all">("pending");
  const [statusMessage, setStatusMessage] = useState<string | null>(null);

  const loadData = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const [taskRes, srvRes] = await Promise.all([api.listTasks({ limit: 200 }), api.listServers()]);
      setTasks(taskRes.items);
      setServers(srvRes.items);

      if (isAdmin) {
        try {
          const userRes = await api.listUsers();
          setUsers(userRes.items);
        } catch {
          // Non-fatal if user lookup is unavailable in mocked/partial environments.
        }
      }
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Failed to load approval tasks.");
    } finally {
      setLoading(false);
    }
  }, [isAdmin]);

  useEffect(() => {
    void loadData();
  }, [loadData]);

  useWsSubscription((event: WsEvent) => {
    if (event.type !== "task.update") return;
    const incoming = event.payload;
    setTasks((prev) => {
      const exists = prev.some((t) => t.id === incoming.id);
      return exists
        ? prev.map((t) => (t.id === incoming.id ? incoming : t))
        : [incoming, ...prev];
    });
  });

  const serverMap = useMemo(() => {
    const m: Record<string, Server> = {};
    for (const s of servers) m[s.id] = s;
    return m;
  }, [servers]);

  const userMap = useMemo(() => {
    const m: Record<string, User> = {};
    for (const u of users) m[u.id] = u;
    return m;
  }, [users]);

  const pendingTasks = useMemo(
    () => tasks.filter((t) => t.status === "pending_approval"),
    [tasks],
  );

  const visibleTasks = tab === "pending" ? pendingTasks : tasks;

  const handleDecision = async (taskId: string, decision: "approve" | "reject") => {
    if (!isAdmin) return;
    setBusyTaskId(taskId);
    setError(null);
    setStatusMessage(null);
    try {
      const updated =
        decision === "approve" ? await api.approveTask(taskId) : await api.rejectTask(taskId);
      setTasks((prev) => prev.map((t) => (t.id === updated.id ? updated : t)));
      setStatusMessage(
        `${decision === "approve" ? "Approved" : "Rejected"} task ${formatShortId(taskId)}.`,
      );
    } catch (err) {
      setError(err instanceof ApiError ? err.message : `Failed to ${decision} task.`);
    } finally {
      setBusyTaskId(null);
    }
  };

  const formatRequester = (requestedBy?: string) => {
    if (!requestedBy) return "system";
    if (user && requestedBy === user.id) return `${user.email} (you)`;
    return userMap[requestedBy]?.email ?? formatShortId(requestedBy);
  };

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-4">
        <div>
          <h1 className="text-xl font-semibold text-slate-100">Production Approvals &amp; Tasks</h1>
          <p className="mt-0.5 text-sm text-slate-400">
            Dual-admin review queue for risky actions on production-tagged servers.
          </p>
        </div>

        <div
          role="group"
          aria-label="Approval views"
          className="inline-flex rounded border border-slate-500 bg-slate-900 p-0.5"
        >
          <button
            type="button"
            aria-pressed={tab === "pending"}
            onClick={() => setTab("pending")}
            className={`rounded px-3 py-1.5 text-xs font-semibold tabular-nums ${
              tab === "pending" ? "bg-sky-700 text-white" : "text-slate-300 hover:text-white"
            }`}
          >
            Pending Approval ({pendingTasks.length})
          </button>
          <button
            type="button"
            aria-pressed={tab === "all"}
            onClick={() => setTab("all")}
            className={`rounded px-3 py-1.5 text-xs font-semibold tabular-nums ${
              tab === "all" ? "bg-sky-700 text-white" : "text-slate-300 hover:text-white"
            }`}
          >
            All Action Tasks ({tasks.length})
          </button>
        </div>
      </div>

      <div
        role="status"
        aria-live="polite"
        className={
          statusMessage
            ? "rounded-lg border border-emerald-700/70 bg-emerald-950/50 px-4 py-2.5 text-xs text-emerald-200"
            : "sr-only"
        }
      >
        {statusMessage ?? ""}
      </div>

      {!isAdmin && (
        <div className="rounded-lg border border-slate-700 bg-slate-900/70 px-4 py-3 text-xs text-slate-300">
          Dual-admin policy: only an <strong>admin</strong> user (different from the requester) can approve or reject pending production actions.
        </div>
      )}

      {error && <ErrorAlert message={error} onRetry={() => void loadData()} />}

      {loading ? (
        <LoadingSkeleton rows={4} label="Loading tasks" />
      ) : visibleTasks.length === 0 ? (
        <EmptyState
          title={tab === "pending" ? "No pending production approvals" : "No action tasks recorded"}
          description={
            tab === "pending"
              ? "Risky actions dispatched to production servers will pause here for secondary admin review."
              : "Operational commands run via Safe Actions or auto-remediation will appear here."
          }
        />
      ) : (
        <ul className="space-y-3">
          {visibleTasks.map((task) => {
            const srv = serverMap[task.server_id];
            const isSelfRequested = Boolean(user && task.requested_by === user.id);
            const isPending = task.status === "pending_approval";
            const approveDisabled = !isAdmin || isSelfRequested || busyTaskId === task.id;
            const rejectDisabled = !isAdmin || busyTaskId === task.id;
            const output = formatTaskResult(task.result);

            return (
              <li
                key={task.id}
                data-testid={`approval-row-${task.id}`}
                className="rounded-lg border border-slate-800 bg-[#111827] p-4"
              >
                <div className="flex flex-wrap items-start justify-between gap-4">
                  <div className="space-y-1.5">
                    <div className="flex flex-wrap items-center gap-2">
                      <Link
                        href={`/servers/${task.server_id}`}
                        className="text-sm font-semibold text-sky-300 hover:underline"
                      >
                        {srv?.name ?? task.server_id}
                      </Link>
                      <StatusBadge value={task.status} />
                      <code className="rounded border border-slate-700 bg-slate-950 px-2 py-0.5 font-mono text-xs text-slate-200">
                        {task.action}
                      </code>
                      {Object.keys(task.params ?? {}).length > 0 && (
                        <code className="font-mono text-xs text-slate-400">
                          {JSON.stringify(task.params)}
                        </code>
                      )}
                    </div>

                    <div className="flex flex-wrap gap-4 text-xs text-slate-400 tabular-nums">
                      <span>Requested by: {formatRequester(task.requested_by)}</span>
                      <span>Source: {task.source}</span>
                      <span>Created: {formatDateTime(task.created_at)}</span>
                    </div>

                    {isPending && isSelfRequested && (
                      <p className="text-xs font-medium text-amber-300">
                        Requester cannot self-approve — a second administrator must review this task.
                      </p>
                    )}

                    {isPending && !isAdmin && (
                      <p className="text-xs text-slate-400">
                        Admin role required to approve or reject.
                      </p>
                    )}
                  </div>

                  {isPending && (
                    <div className="flex shrink-0 items-center gap-2">
                      <button
                        type="button"
                        disabled={approveDisabled}
                        onClick={() => void handleDecision(task.id, "approve")}
                        className="rounded bg-emerald-700 px-3.5 py-1.5 text-xs font-semibold text-white hover:bg-emerald-800 disabled:cursor-not-allowed disabled:opacity-40"
                      >
                        Approve
                      </button>
                      <button
                        type="button"
                        disabled={rejectDisabled}
                        onClick={() => void handleDecision(task.id, "reject")}
                        className="rounded border border-rose-700/70 bg-rose-950/70 px-3.5 py-1.5 text-xs font-semibold text-rose-200 hover:bg-rose-900 disabled:cursor-not-allowed disabled:opacity-40"
                      >
                        Reject
                      </button>
                    </div>
                  )}
                </div>

                {output && (
                  <pre className="mt-3 max-h-40 overflow-auto rounded border border-slate-800 bg-slate-950 p-2.5 font-mono text-[11px] text-slate-200">
                    {output}
                  </pre>
                )}
              </li>
            );
          })}
        </ul>
      )}
    </div>
  );
}
