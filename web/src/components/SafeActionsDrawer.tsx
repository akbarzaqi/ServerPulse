"use client";

import Link from "next/link";
import { useEffect, useMemo, useState, type FormEvent } from "react";
import { ApiError, api } from "@/lib/api";
import { formatDateTime, formatTaskResult } from "@/lib/format";
import {
  SAFE_ACTIONS,
  type ActionName,
  type Role,
  type Server,
  type Task,
} from "@/lib/types";
import { Modal } from "./Modal";
import { StatusBadge } from "./StatusBadge";

interface SafeActionsDrawerProps {
  open: boolean;
  onClose: () => void;
  server: Server;
  userRole: Role;
  tasks: Task[];
  onTaskCreated: (task: Task) => void;
}

const ACTION_KEYS = Object.keys(SAFE_ACTIONS) as ActionName[];

export function SafeActionsDrawer({
  open,
  onClose,
  server,
  userRole,
  tasks,
  onTaskCreated,
}: SafeActionsDrawerProps) {
  const allowedServices = useMemo(
    () => server.capabilities?.allowed_services ?? [],
    [server.capabilities?.allowed_services],
  );
  const allowedContainers = useMemo(
    () => server.capabilities?.allowed_containers ?? [],
    [server.capabilities?.allowed_containers],
  );
  const isProduction = server.tags.includes("production");
  const canExecute = userRole === "admin" || userRole === "operator";

  const [action, setAction] = useState<ActionName>("service.list");
  const [selectedService, setSelectedService] = useState(allowedServices[0] ?? "");
  const [selectedContainer, setSelectedContainer] = useState(allowedContainers[0] ?? "");
  const [tailLines, setTailLines] = useState<string>("100");
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [feedback, setFeedback] = useState<Task | null>(null);

  useEffect(() => {
    setSelectedService((prev) =>
      allowedServices.includes(prev) ? prev : (allowedServices[0] ?? ""),
    );
    setSelectedContainer((prev) =>
      allowedContainers.includes(prev) ? prev : (allowedContainers[0] ?? ""),
    );
  }, [allowedServices, allowedContainers]);

  useEffect(() => {
    if (!open) {
      setError(null);
      setFeedback(null);
    }
  }, [open]);

  useEffect(() => {
    setError(null);
    setFeedback(null);
  }, [server.id]);

  const spec = SAFE_ACTIONS[action];
  const needsService = spec.target === "service";
  const needsContainer = spec.target === "container";
  const missingTarget =
    (needsService && !selectedService) || (needsContainer && !selectedContainer);

  const handleSubmit = async (e: FormEvent) => {
    e.preventDefault();
    if (!canExecute || missingTarget) return;

    const params: Record<string, unknown> = {};
    if (needsService) params.service = selectedService;
    if (needsContainer) params.container = selectedContainer;
    if (action === "docker.logs") {
      const parsedTail = Number(tailLines.trim());
      if (tailLines.trim() === "" || !Number.isInteger(parsedTail) || parsedTail < 1 || parsedTail > 200) {
        setError("Tail lines must be a whole number between 1 and 200.");
        return;
      }
      params.tail = parsedTail;
    }

    setSubmitting(true);
    setError(null);
    setFeedback(null);
    try {
      const created = await api.createAction(server.id, action, params);
      setFeedback(created);
      onTaskCreated(created);
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Failed to submit operational action.");
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <Modal
      open={open}
      onClose={onClose}
      variant="drawer"
      title={`Safe Actions — ${server.name}`}
      description="Allowlisted systemd & Docker commands executed without shell invocation."
    >
      <div className="space-y-5">
        {isProduction && (
          <div className="rounded border border-amber-700/70 bg-amber-950/50 px-3 py-2.5 text-xs text-amber-200">
            <strong>Production guardrail:</strong> Risky actions (<code>service.restart</code>,{" "}
            <code>docker.start</code>, <code>docker.stop</code>) require dual-admin approval before dispatch.
          </div>
        )}

        {!canExecute && (
          <div className="rounded border border-slate-700 bg-slate-900 px-3 py-2.5 text-xs text-slate-300">
            Viewer role is read-only. Sign in as an Operator or Admin to run safe actions.
          </div>
        )}

        <form onSubmit={handleSubmit} className="space-y-4 rounded-lg border border-slate-800 bg-slate-900/60 p-4">
          {error && (
            <div role="alert" className="rounded border border-rose-700/70 bg-rose-950/60 px-3 py-2 text-xs text-rose-200">
              {error}
            </div>
          )}

          {feedback && (
            <div
              role="status"
              className={`rounded border px-3 py-2 text-xs ${
                feedback.status === "pending_approval"
                  ? "border-amber-700/70 bg-amber-950/60 text-amber-200"
                  : "border-emerald-700/70 bg-emerald-950/60 text-emerald-200"
              }`}
            >
              {feedback.status === "pending_approval" ? (
                <span>
                  Action requires dual-admin approval (task{" "}
                  <code className="font-mono">{feedback.id.slice(0, 8)}</code>).{" "}
                  <Link href="/approvals" className="underline hover:text-white">
                    Open Approval Queue
                  </Link>
                </span>
              ) : (
                <span>
                  Action queued (status: <strong>{feedback.status}</strong>). Output will appear below when the agent checks in.
                </span>
              )}
            </div>
          )}

          <div>
            <label htmlFor="safe-action-select" className="block text-xs font-medium text-slate-300">
              Action
            </label>
            <select
              id="safe-action-select"
              value={action}
              onChange={(e) => setAction(e.target.value as ActionName)}
              disabled={!canExecute}
              className="mt-1.5 w-full rounded border border-slate-500 bg-slate-950 px-3 py-2 text-sm text-slate-100 disabled:opacity-50"
            >
              {ACTION_KEYS.map((key) => (
                <option key={key} value={key}>
                  {SAFE_ACTIONS[key].label} ({key})
                  {SAFE_ACTIONS[key].risky ? " — risky" : ""}
                </option>
              ))}
            </select>
          </div>

          {needsService && (
            <div>
              <label htmlFor="safe-action-service" className="block text-xs font-medium text-slate-300">
                Target Service
              </label>
              {allowedServices.length === 0 ? (
                <p className="mt-1.5 rounded border border-dashed border-slate-700 bg-slate-950 px-3 py-2 text-xs text-slate-400">
                  No allowlisted services reported by this host agent.
                </p>
              ) : (
                <select
                  id="safe-action-service"
                  value={selectedService}
                  onChange={(e) => setSelectedService(e.target.value)}
                  disabled={!canExecute}
                  className="mt-1.5 w-full rounded border border-slate-500 bg-slate-950 px-3 py-2 text-sm text-slate-100 disabled:opacity-50"
                >
                  {allowedServices.map((svc) => (
                    <option key={svc} value={svc}>
                      {svc}
                    </option>
                  ))}
                </select>
              )}
            </div>
          )}

          {needsContainer && (
            <div>
              <label htmlFor="safe-action-container" className="block text-xs font-medium text-slate-300">
                Target Container
              </label>
              {allowedContainers.length === 0 ? (
                <p className="mt-1.5 rounded border border-dashed border-slate-700 bg-slate-950 px-3 py-2 text-xs text-slate-400">
                  No allowlisted containers reported by this host agent.
                </p>
              ) : (
                <select
                  id="safe-action-container"
                  value={selectedContainer}
                  onChange={(e) => setSelectedContainer(e.target.value)}
                  disabled={!canExecute}
                  className="mt-1.5 w-full rounded border border-slate-500 bg-slate-950 px-3 py-2 text-sm text-slate-100 disabled:opacity-50"
                >
                  {allowedContainers.map((ctr) => (
                    <option key={ctr} value={ctr}>
                      {ctr}
                    </option>
                  ))}
                </select>
              )}
            </div>
          )}

          {action === "docker.logs" && (
            <div>
              <label htmlFor="safe-action-tail" className="block text-xs font-medium text-slate-300">
                Tail Lines (1–200)
              </label>
              <input
                id="safe-action-tail"
                type="number"
                min={1}
                max={200}
                value={tailLines}
                onChange={(e) => setTailLines(e.target.value)}
                disabled={!canExecute}
                className="mt-1.5 w-full rounded border border-slate-500 bg-slate-950 px-3 py-2 text-sm text-slate-100 tabular-nums disabled:opacity-50"
              />
            </div>
          )}

          <button
            type="submit"
            disabled={!canExecute || missingTarget || submitting}
            className="w-full rounded bg-sky-700 px-4 py-2 text-xs font-semibold text-white hover:bg-sky-800 disabled:cursor-not-allowed disabled:opacity-50"
          >
            {submitting
              ? "Dispatching…"
              : spec.risky && isProduction
                ? "Request Action (Approval Required)"
                : "Run Action"}
          </button>
        </form>

        <div>
          <h3 className="text-xs font-semibold uppercase tracking-wider text-slate-400">
            Recent Server Tasks ({tasks.length})
          </h3>
          {tasks.length === 0 ? (
            <p className="mt-2 rounded border border-dashed border-slate-800 px-3 py-4 text-center text-xs text-slate-400">
              No actions have been executed on this server yet.
            </p>
          ) : (
            <ul className="mt-2 space-y-2.5">
              {tasks.map((tk) => {
                const output = formatTaskResult(tk.result);
                return (
                  <li key={tk.id} className="rounded border border-slate-800 bg-slate-900/70 p-3 text-xs">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="font-mono font-semibold text-slate-100">{tk.action}</span>
                      <StatusBadge value={tk.status} />
                    </div>
                    <div className="mt-1 flex flex-wrap gap-3 text-slate-400 tabular-nums">
                      <span>{formatDateTime(tk.updated_at || tk.created_at)}</span>
                      <span>source: {tk.source}</span>
                      {Object.keys(tk.params ?? {}).length > 0 && (
                        <span className="font-mono text-slate-300">
                          {JSON.stringify(tk.params)}
                        </span>
                      )}
                    </div>
                    {output && (
                      <pre className="mt-2 max-h-40 overflow-auto rounded border border-slate-800 bg-slate-950 p-2 font-mono text-[11px] text-slate-200">
                        {output}
                      </pre>
                    )}
                  </li>
                );
              })}
            </ul>
          )}
        </div>
      </div>
    </Modal>
  );
}
