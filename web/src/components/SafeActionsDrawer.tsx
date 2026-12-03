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
          <div className="rounded-2xl border border-[#F59B42]/45 bg-[#2A2016] px-3.5 py-2.5 text-xs text-[#FCD4A4]">
            <strong>Production guardrail:</strong> Risky actions (<code className="font-mono">service.restart</code>,{" "}
            <code className="font-mono">docker.start</code>, <code className="font-mono">docker.stop</code>) require dual-admin approval before dispatch.
          </div>
        )}

        {!canExecute && (
          <div className="rounded-2xl border border-white/[0.08] bg-[#2D2D32] px-3.5 py-2.5 text-xs text-[#E4E4EA]">
            Viewer role is read-only. Sign in as an Operator or Admin to run safe actions.
          </div>
        )}

        <form onSubmit={handleSubmit} className="space-y-4 rounded-2xl border border-white/[0.08] bg-[#2D2D32] p-4">
          {error && (
            <div role="alert" className="rounded-xl border border-[#FB7185]/45 bg-[#2A191E] px-3 py-2 text-xs text-[#FDA4AF]">
              {error}
            </div>
          )}

          {feedback && (
            <div
              role="status"
              className={`rounded-xl border px-3 py-2.5 text-xs ${
                feedback.status === "pending_approval"
                  ? "border-[#F59B42]/45 bg-[#2A2016] text-[#FCD4A4]"
                  : "border-[#CDF744]/40 bg-[#252A1B] text-[#E7FA9E]"
              }`}
            >
              {feedback.status === "pending_approval" ? (
                <span>
                  Action requires dual-admin approval (task{" "}
                  <code className="font-mono">{feedback.id.slice(0, 8)}</code>).{" "}
                  <Link href="/approvals" className="font-semibold underline hover:text-white">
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
            <label htmlFor="safe-action-select" className="block text-xs font-semibold text-[#E4E4EA]">
              Action
            </label>
            <select
              id="safe-action-select"
              value={action}
              onChange={(e) => setAction(e.target.value as ActionName)}
              disabled={!canExecute}
              className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3 py-2 text-sm text-[#F4F4F6] disabled:opacity-50"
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
              <label htmlFor="safe-action-service" className="block text-xs font-semibold text-[#E4E4EA]">
                Target Service
              </label>
              {allowedServices.length === 0 ? (
                <p className="mt-1.5 rounded-xl border border-dashed border-[#6B6B7A] bg-[#1B1B1F] px-3 py-2 text-xs text-[#A8A8B3]">
                  No allowlisted services reported by this host agent.
                </p>
              ) : (
                <select
                  id="safe-action-service"
                  value={selectedService}
                  onChange={(e) => setSelectedService(e.target.value)}
                  disabled={!canExecute}
                  className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3 py-2 text-sm text-[#F4F4F6] disabled:opacity-50"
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
              <label htmlFor="safe-action-container" className="block text-xs font-semibold text-[#E4E4EA]">
                Target Container
              </label>
              {allowedContainers.length === 0 ? (
                <p className="mt-1.5 rounded-xl border border-dashed border-[#6B6B7A] bg-[#1B1B1F] px-3 py-2 text-xs text-[#A8A8B3]">
                  No allowlisted containers reported by this host agent.
                </p>
              ) : (
                <select
                  id="safe-action-container"
                  value={selectedContainer}
                  onChange={(e) => setSelectedContainer(e.target.value)}
                  disabled={!canExecute}
                  className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3 py-2 text-sm text-[#F4F4F6] disabled:opacity-50"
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
              <label htmlFor="safe-action-tail" className="block text-xs font-semibold text-[#E4E4EA]">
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
                className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3 py-2 text-sm text-[#F4F4F6] tabular-nums disabled:opacity-50"
              />
            </div>
          )}

          <button
            type="submit"
            disabled={!canExecute || missingTarget || submitting}
            className="min-h-[38px] w-full rounded-full bg-[#465AE8] px-4 py-2 text-xs font-semibold text-white transition hover:bg-[#394BD4] disabled:cursor-not-allowed disabled:opacity-50 motion-reduce:transition-none"
          >
            {submitting
              ? "Dispatching…"
              : spec.risky && isProduction
                ? "Request Action (Approval Required)"
                : "Run Action"}
          </button>
        </form>

        <div>
          <h3 className="text-xs font-semibold uppercase tracking-wider text-[#A8A8B3]">
            Recent Server Tasks ({tasks.length})
          </h3>
          {tasks.length === 0 ? (
            <p className="mt-2 rounded-2xl border border-dashed border-[#6B6B7A]/60 px-3 py-4 text-center text-xs text-[#A8A8B3]">
              No actions have been executed on this server yet.
            </p>
          ) : (
            <ul className="mt-2.5 space-y-2.5">
              {tasks.map((tk) => {
                const output = formatTaskResult(tk.result);
                return (
                  <li key={tk.id} className="rounded-2xl border border-white/[0.08] bg-[#2D2D32] p-3.5 text-xs">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="font-mono font-semibold text-[#F4F4F6]">{tk.action}</span>
                      <StatusBadge value={tk.status} />
                    </div>
                    <div className="mt-1.5 flex flex-wrap gap-3 text-[#A8A8B3] tabular-nums">
                      <span>{formatDateTime(tk.updated_at || tk.created_at)}</span>
                      <span>source: {tk.source}</span>
                      {Object.keys(tk.params ?? {}).length > 0 && (
                        <span className="font-mono text-[#E4E4EA]">
                          {JSON.stringify(tk.params)}
                        </span>
                      )}
                    </div>
                    {output && (
                      <pre className="mt-2.5 max-h-40 overflow-auto rounded-xl border border-white/[0.08] bg-[#1B1B1F] p-2.5 font-mono text-[11px] text-[#F4F4F6]">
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
