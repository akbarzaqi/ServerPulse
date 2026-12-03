"use client";

import Link from "next/link";
import { useCallback, useEffect, useMemo, useState, type FormEvent } from "react";
import { EmptyState, ErrorAlert, LoadingSkeleton } from "@/components/StateBlocks";
import { StatusBadge } from "@/components/StatusBadge";
import { ApiError, api } from "@/lib/api";
import { useAuth } from "@/lib/auth-context";
import { formatDateTime } from "@/lib/format";
import type {
  AlertEvent,
  AlertRule,
  CreateRuleInput,
  RuleMetric,
  RuleOperator,
  Server,
  Severity,
  WsEvent,
} from "@/lib/types";
import { useWsSubscription } from "@/lib/ws-context";

const OPERATOR_LABELS: Record<RuleOperator, string> = {
  gt: ">",
  gte: ">=",
  lt: "<",
  lte: "<=",
};

export default function AlertsPage() {
  const { user } = useAuth();
  const isAdmin = user?.role === "admin";

  const [alerts, setAlerts] = useState<AlertEvent[]>([]);
  const [rules, setRules] = useState<AlertRule[]>([]);
  const [servers, setServers] = useState<Server[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const [statusFilter, setStatusFilter] = useState<string>("all");
  const [severityFilter, setSeverityFilter] = useState<string>("all");

  // Rule Builder state
  const [ruleName, setRuleName] = useState("");
  const [scopeType, setScopeType] = useState<"all" | "server" | "tag">("all");
  const [scopeServerId, setScopeServerId] = useState("");
  const [scopeTag, setScopeTag] = useState("production");
  const [metric, setMetric] = useState<RuleMetric>("cpu");
  const [operator, setOperator] = useState<RuleOperator>("gt");
  const [threshold, setThreshold] = useState<string>("85");
  const [durationSec, setDurationSec] = useState<string>("60");
  const [cooldownSec, setCooldownSec] = useState<string>("300");
  const [severity, setSeverity] = useState<Severity>("warning");
  const [remediateAction, setRemediateAction] = useState<string>("");
  const [remediateTarget, setRemediateTarget] = useState<string>("");
  const [ruleSubmitting, setRuleSubmitting] = useState(false);
  const [ruleError, setRuleError] = useState<string | null>(null);
  const [statusMessage, setStatusMessage] = useState<string | null>(null);

  const loadData = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const [alertRes, ruleRes, srvRes] = await Promise.all([
        api.listAlerts({ limit: 200 }),
        api.listRules(),
        api.listServers(),
      ]);
      setAlerts(alertRes.items);
      setRules(ruleRes.items);
      setServers(srvRes.items);
      if (srvRes.items.length > 0) {
        setScopeServerId((prev) => prev || srvRes.items[0].id);
      }
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Failed to load alerts and rules.");
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadData();
  }, [loadData]);

  useWsSubscription((event: WsEvent) => {
    if (event.type !== "alert.event") return;
    const incoming = event.payload;
    setAlerts((prev) => {
      const exists = prev.some((a) => a.id === incoming.id);
      return exists
        ? prev.map((a) => (a.id === incoming.id ? incoming : a))
        : [incoming, ...prev];
    });
  });

  const serverMap = useMemo(() => {
    const map: Record<string, Server> = {};
    for (const s of servers) map[s.id] = s;
    return map;
  }, [servers]);

  const groupedAlerts = useMemo(() => {
    const filtered = alerts.filter((a) => {
      if (statusFilter !== "all" && a.status !== statusFilter) return false;
      if (severityFilter !== "all" && a.severity !== severityFilter) return false;
      return true;
    });

    const groups: Record<string, AlertEvent[]> = {};
    for (const al of filtered) {
      if (!groups[al.server_id]) groups[al.server_id] = [];
      groups[al.server_id].push(al);
    }

    return Object.entries(groups).map(([serverId, items]) => {
      const sorted = [...items].sort((a, b) => {
        if (a.status !== b.status) return a.status === "firing" ? -1 : 1;
        return new Date(b.started_at).getTime() - new Date(a.started_at).getTime();
      });
      return {
        serverId,
        server: serverMap[serverId],
        items: sorted,
        firingCount: sorted.filter((i) => i.status === "firing").length,
      };
    });
  }, [alerts, statusFilter, severityFilter, serverMap]);

  const handleCreateRule = async (e: FormEvent) => {
    e.preventDefault();
    if (!isAdmin) return;
    const name = ruleName.trim();
    if (!name) {
      setRuleError("Rule name is required.");
      return;
    }

    const parsedThreshold = Number(threshold.trim());
    if (threshold.trim() === "" || !Number.isFinite(parsedThreshold)) {
      setRuleError("Threshold must be a valid number.");
      return;
    }

    const parsedDuration = Number(durationSec.trim());
    if (durationSec.trim() === "" || !Number.isFinite(parsedDuration) || parsedDuration < 0) {
      setRuleError("Duration must be a non-negative number.");
      return;
    }

    const parsedCooldown = Number(cooldownSec.trim());
    if (cooldownSec.trim() === "" || !Number.isFinite(parsedCooldown) || parsedCooldown < 0) {
      setRuleError("Cooldown must be a non-negative number.");
      return;
    }

    const payload: Partial<CreateRuleInput> = {
      name,
      metric,
      operator,
      threshold: parsedThreshold,
      duration_sec: Math.round(parsedDuration),
      cooldown_sec: Math.round(parsedCooldown),
      severity,
      channel: "telegram",
      enabled: true,
    };

    if (scopeType === "server" && scopeServerId) payload.server_id = scopeServerId;
    if (scopeType === "tag" && scopeTag.trim()) payload.tag_filter = scopeTag.trim();

    if (remediateAction) {
      const target = remediateTarget.trim();
      if (!target) {
        setRuleError("Specify the target service or container for auto-remediation.");
        return;
      }
      const key = remediateAction === "service.restart" ? "service" : "container";
      payload.auto_remediate_action = {
        action: remediateAction,
        params: { [key]: target },
      };
    }

    setRuleSubmitting(true);
    setRuleError(null);
    setStatusMessage(null);
    try {
      const created = await api.createRule(payload);
      setRules((prev) => [created, ...prev]);
      setRuleName("");
      setRemediateAction("");
      setRemediateTarget("");
      setStatusMessage(`Created alert rule "${created.name}".`);
    } catch (err) {
      setRuleError(err instanceof ApiError ? err.message : "Failed to create alert rule.");
    } finally {
      setRuleSubmitting(false);
    }
  };

  const handleToggleRule = async (rule: AlertRule) => {
    if (!isAdmin) return;
    setStatusMessage(null);
    try {
      const updated = await api.updateRule(rule.id, { enabled: !rule.enabled });
      setRules((prev) => prev.map((r) => (r.id === updated.id ? updated : r)));
      setStatusMessage(`${updated.enabled ? "Enabled" : "Disabled"} alert rule "${updated.name}".`);
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Failed to update alert rule.");
    }
  };

  const handleDeleteRule = async (ruleId: string) => {
    if (!isAdmin) return;
    setStatusMessage(null);
    const targetName = rules.find((r) => r.id === ruleId)?.name ?? ruleId;
    try {
      await api.deleteRule(ruleId);
      setRules((prev) => prev.filter((r) => r.id !== ruleId));
      setStatusMessage(`Deleted alert rule "${targetName}".`);
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Failed to delete alert rule.");
    }
  };

  return (
    <div className="space-y-7">
      <div className="flex flex-wrap items-center justify-between gap-4">
        <div>
          <h1 className="text-2xl font-bold tracking-tight text-[#F4F4F6]">Alerts &amp; Rules</h1>
          <p className="mt-0.5 text-sm text-[#A8A8B3]">
            Threshold incidents, statistical anomalies, disk predictions, and auto-remediation policies.
          </p>
        </div>

        <div className="flex flex-wrap items-center gap-2.5">
          <select
            aria-label="Alert status filter"
            value={statusFilter}
            onChange={(e) => setStatusFilter(e.target.value)}
            className="min-h-[38px] rounded-full border border-[#6B6B7A] bg-[#222226] px-3.5 py-1.5 text-xs font-medium text-[#F4F4F6]"
          >
            <option value="all">All statuses</option>
            <option value="firing">Firing only</option>
            <option value="resolved">Resolved only</option>
          </select>

          <select
            aria-label="Alert severity filter"
            value={severityFilter}
            onChange={(e) => setSeverityFilter(e.target.value)}
            className="min-h-[38px] rounded-full border border-[#6B6B7A] bg-[#222226] px-3.5 py-1.5 text-xs font-medium text-[#F4F4F6]"
          >
            <option value="all">All severities</option>
            <option value="critical">Critical</option>
            <option value="warning">Warning</option>
            <option value="info">Info</option>
          </select>
        </div>
      </div>

      <div
        role="status"
        aria-live="polite"
        className={
          statusMessage
            ? "rounded-2xl border border-[#CDF744]/40 bg-[#252A1B] px-4 py-2.5 text-xs text-[#E7FA9E]"
            : "sr-only"
        }
      >
        {statusMessage ?? ""}
      </div>

      {error && <ErrorAlert message={error} onRetry={() => void loadData()} />}

      <section aria-label="Incidents grouped by server" className="space-y-4">
        <h2 className="text-base font-semibold tracking-tight text-[#F4F4F6]">
          Incidents Grouped by Server
        </h2>

        {loading ? (
          <LoadingSkeleton rows={4} label="Loading alerts" />
        ) : groupedAlerts.length === 0 ? (
          <EmptyState
            headingLevel="h3"
            title="No alerts match current filters"
            description="Active threshold breaches, anomalies, and disk capacity warnings will appear here grouped by server."
          />
        ) : (
          <div className="space-y-4">
            {groupedAlerts.map((group) => (
              <div
                key={group.serverId}
                className="rounded-[24px] border border-white/[0.06] bg-[#222226] p-5"
              >
                <div className="mb-3.5 flex flex-wrap items-center justify-between gap-2 border-b border-white/[0.06] pb-3">
                  <div className="flex items-center gap-2.5">
                    <Link
                      href={`/servers/${group.serverId}`}
                      className="text-sm font-semibold text-[#8EA2FF] transition hover:text-[#CDF744] hover:underline motion-reduce:transition-none"
                    >
                      {group.server?.name ?? group.serverId}
                    </Link>
                    {group.server && <StatusBadge value={group.server.status} />}
                  </div>
                  <span className="font-mono text-xs font-medium text-[#A8A8B3] tabular-nums">
                    {group.firingCount} firing · {group.items.length} total
                  </span>
                </div>

                <ul className="space-y-2.5">
                  {group.items.map((al) => (
                    <li
                      key={al.id}
                      className="flex flex-wrap items-start justify-between gap-3 rounded-2xl border border-white/[0.05] bg-[#2D2D32] px-4 py-3 text-xs"
                    >
                      <div className="space-y-1.5">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <StatusBadge value={al.status} />
                          <StatusBadge value={al.severity} />
                          <span className="rounded-full border border-white/[0.08] bg-[#1B1B1F] px-2 py-0.5 font-mono text-[11px] text-[#E4E4EA]">
                            {al.kind}
                          </span>
                        </div>
                        <p className="text-sm text-[#F4F4F6]">{al.message}</p>
                        {al.details && Object.keys(al.details).length > 0 && (
                          <p className="font-mono text-[11px] text-[#A8A8B3]">
                            {Object.entries(al.details)
                              .map(([k, v]) => `${k}=${String(v)}`)
                              .join(" · ")}
                          </p>
                        )}
                      </div>

                      <div className="text-right text-[#A8A8B3] tabular-nums">
                        <p>Started: {formatDateTime(al.started_at)}</p>
                        {al.resolved_at && <p>Resolved: {formatDateTime(al.resolved_at)}</p>}
                      </div>
                    </li>
                  ))}
                </ul>
              </div>
            ))}
          </div>
        )}
      </section>

      <section aria-label="Alert rules and builder" className="grid grid-cols-1 gap-6 lg:grid-cols-3">
        <div className="space-y-3.5 lg:col-span-2">
          <h2 className="text-base font-semibold tracking-tight text-[#F4F4F6]">
            Configured Alert Rules ({rules.length})
          </h2>

          {loading ? (
            <LoadingSkeleton rows={3} label="Loading alert rules" />
          ) : rules.length === 0 ? (
            <EmptyState
              headingLevel="h3"
              title="No alert rules configured"
              description="Admins can define threshold rules and optional bounded auto-remediation."
            />
          ) : (
            <div className="space-y-3">
              {rules.map((rule) => (
                <div
                  key={rule.id}
                  className="flex flex-wrap items-center justify-between gap-3 rounded-[24px] border border-white/[0.06] bg-[#222226] p-5"
                >
                  <div className="space-y-1.5">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="text-sm font-semibold text-[#F4F4F6]">{rule.name}</span>
                      <StatusBadge value={rule.severity} />
                      <StatusBadge value={rule.enabled ? "active" : "inactive"}>
                        {rule.enabled ? "enabled" : "disabled"}
                      </StatusBadge>
                    </div>
                    <p className="font-mono text-xs text-[#E4E4EA] tabular-nums">
                      {rule.metric} {OPERATOR_LABELS[rule.operator]} {rule.threshold} · for{" "}
                      {rule.duration_sec}s · cooldown {rule.cooldown_sec}s · scope:{" "}
                      {rule.server_id
                        ? serverMap[rule.server_id]?.name ?? rule.server_id
                        : rule.tag_filter
                          ? `tag:${rule.tag_filter}`
                          : "all servers"}
                    </p>
                    {rule.auto_remediate_action && (
                      <p className="font-mono text-xs text-[#8EA2FF]">
                        Auto-remediate: {rule.auto_remediate_action.action}{" "}
                        {JSON.stringify(rule.auto_remediate_action.params ?? {})}
                      </p>
                    )}
                  </div>

                  {isAdmin && (
                    <div className="flex items-center gap-2">
                      <button
                        type="button"
                        onClick={() => void handleToggleRule(rule)}
                        className="min-h-[34px] rounded-full border border-[#6B6B7A] bg-[#2D2D32] px-3.5 py-1 text-xs font-semibold text-[#F4F4F6] transition hover:border-white hover:bg-[#383840] motion-reduce:transition-none"
                      >
                        {rule.enabled ? "Disable" : "Enable"}
                      </button>
                      <button
                        type="button"
                        onClick={() => void handleDeleteRule(rule.id)}
                        className="min-h-[34px] rounded-full border border-[#FB7185]/45 bg-[#2A191E] px-3.5 py-1 text-xs font-semibold text-[#FDA4AF] transition hover:bg-[#3B1E26] motion-reduce:transition-none"
                      >
                        Delete
                      </button>
                    </div>
                  )}
                </div>
              ))}
            </div>
          )}
        </div>

        <div className="h-fit rounded-[24px] border border-white/[0.06] bg-[#222226] p-5">
          <h2 className="text-base font-semibold tracking-tight text-[#F4F4F6]">Rule Builder</h2>
          {!isAdmin ? (
            <p className="mt-2 text-xs text-[#A8A8B3]">
              Admin role is required to create, enable, or delete alert rules.
            </p>
          ) : (
            <form onSubmit={handleCreateRule} className="mt-4 space-y-3.5">
              {ruleError && (
                <div role="alert" className="rounded-xl border border-[#FB7185]/45 bg-[#2A191E] px-3 py-2 text-xs text-[#FDA4AF]">
                  {ruleError}
                </div>
              )}

              <div>
                <label htmlFor="rule-name" className="block text-xs font-semibold text-[#E4E4EA]">
                  Rule Name
                </label>
                <input
                  id="rule-name"
                  type="text"
                  required
                  value={ruleName}
                  onChange={(e) => setRuleName(e.target.value)}
                  placeholder="e.g. High CPU Sustained"
                  className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3.5 py-2 text-sm text-[#F4F4F6] placeholder:text-[#A8A8B3]"
                />
              </div>

              <div className="grid grid-cols-2 gap-2.5">
                <div>
                  <label htmlFor="rule-metric" className="block text-xs font-semibold text-[#E4E4EA]">
                    Metric
                  </label>
                  <select
                    id="rule-metric"
                    value={metric}
                    onChange={(e) => setMetric(e.target.value as RuleMetric)}
                    className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3 py-2 text-sm text-[#F4F4F6]"
                  >
                    <option value="cpu">cpu (%)</option>
                    <option value="ram">ram (%)</option>
                    <option value="disk">disk (%)</option>
                    <option value="load">load (1m)</option>
                    <option value="net_in">net_in (B/s)</option>
                    <option value="net_out">net_out (B/s)</option>
                  </select>
                </div>

                <div>
                  <label htmlFor="rule-operator" className="block text-xs font-semibold text-[#E4E4EA]">
                    Operator
                  </label>
                  <select
                    id="rule-operator"
                    value={operator}
                    onChange={(e) => setOperator(e.target.value as RuleOperator)}
                    className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3 py-2 text-sm text-[#F4F4F6]"
                  >
                    <option value="gt">&gt; (gt)</option>
                    <option value="gte">&gt;= (gte)</option>
                    <option value="lt">&lt; (lt)</option>
                    <option value="lte">&lt;= (lte)</option>
                  </select>
                </div>
              </div>

              <div className="grid grid-cols-3 gap-2.5">
                <div>
                  <label htmlFor="rule-threshold" className="block text-xs font-semibold text-[#E4E4EA]">
                    Threshold
                  </label>
                  <input
                    id="rule-threshold"
                    type="number"
                    step="any"
                    value={threshold}
                    onChange={(e) => setThreshold(e.target.value)}
                    className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3 py-2 text-sm text-[#F4F4F6] tabular-nums"
                  />
                </div>
                <div>
                  <label htmlFor="rule-duration" className="block text-xs font-semibold text-[#E4E4EA]">
                    Duration (s)
                  </label>
                  <input
                    id="rule-duration"
                    type="number"
                    min={0}
                    value={durationSec}
                    onChange={(e) => setDurationSec(e.target.value)}
                    className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3 py-2 text-sm text-[#F4F4F6] tabular-nums"
                  />
                </div>
                <div>
                  <label htmlFor="rule-cooldown" className="block text-xs font-semibold text-[#E4E4EA]">
                    Cooldown (s)
                  </label>
                  <input
                    id="rule-cooldown"
                    type="number"
                    min={0}
                    value={cooldownSec}
                    onChange={(e) => setCooldownSec(e.target.value)}
                    className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3 py-2 text-sm text-[#F4F4F6] tabular-nums"
                  />
                </div>
              </div>

              <div className="grid grid-cols-2 gap-2.5">
                <div>
                  <label htmlFor="rule-severity" className="block text-xs font-semibold text-[#E4E4EA]">
                    Severity
                  </label>
                  <select
                    id="rule-severity"
                    value={severity}
                    onChange={(e) => setSeverity(e.target.value as Severity)}
                    className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3 py-2 text-sm text-[#F4F4F6]"
                  >
                    <option value="info">info</option>
                    <option value="warning">warning</option>
                    <option value="critical">critical</option>
                  </select>
                </div>

                <div>
                  <label htmlFor="rule-scope" className="block text-xs font-semibold text-[#E4E4EA]">
                    Target Scope
                  </label>
                  <select
                    id="rule-scope"
                    value={scopeType}
                    onChange={(e) => setScopeType(e.target.value as "all" | "server" | "tag")}
                    className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3 py-2 text-sm text-[#F4F4F6]"
                  >
                    <option value="all">All servers</option>
                    <option value="tag">By tag</option>
                    <option value="server">Specific server</option>
                  </select>
                </div>
              </div>

              {scopeType === "tag" && (
                <div>
                  <label htmlFor="rule-tag" className="block text-xs font-semibold text-[#E4E4EA]">
                    Tag Filter
                  </label>
                  <input
                    id="rule-tag"
                    type="text"
                    value={scopeTag}
                    onChange={(e) => setScopeTag(e.target.value)}
                    placeholder="production"
                    className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3.5 py-2 text-sm text-[#F4F4F6] placeholder:text-[#A8A8B3]"
                  />
                </div>
              )}

              {scopeType === "server" && (
                <div>
                  <label htmlFor="rule-server" className="block text-xs font-semibold text-[#E4E4EA]">
                    Target Server
                  </label>
                  <select
                    id="rule-server"
                    value={scopeServerId}
                    onChange={(e) => setScopeServerId(e.target.value)}
                    className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3 py-2 text-sm text-[#F4F4F6]"
                  >
                    {servers.map((s) => (
                      <option key={s.id} value={s.id}>
                        {s.name}
                      </option>
                    ))}
                  </select>
                </div>
              )}

              <div className="border-t border-white/[0.08] pt-3.5">
                <label htmlFor="rule-remediate" className="block text-xs font-semibold text-[#E4E4EA]">
                  Optional Auto-Remediation (max 3/hr)
                </label>
                <select
                  id="rule-remediate"
                  value={remediateAction}
                  onChange={(e) => setRemediateAction(e.target.value)}
                  className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3 py-2 text-sm text-[#F4F4F6]"
                >
                  <option value="">None (alert only)</option>
                  <option value="service.restart">service.restart</option>
                  <option value="docker.start">docker.start</option>
                  <option value="docker.stop">docker.stop</option>
                </select>
              </div>

              {remediateAction && (
                <div>
                  <label htmlFor="rule-remediate-target" className="block text-xs font-semibold text-[#E4E4EA]">
                    {remediateAction === "service.restart" ? "Service Name" : "Container Name"}
                  </label>
                  <input
                    id="rule-remediate-target"
                    type="text"
                    value={remediateTarget}
                    onChange={(e) => setRemediateTarget(e.target.value)}
                    placeholder={remediateAction === "service.restart" ? "nginx" : "api-gateway"}
                    className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3.5 py-2 text-sm text-[#F4F4F6] placeholder:text-[#A8A8B3]"
                  />
                </div>
              )}

              <button
                type="submit"
                disabled={ruleSubmitting}
                className="min-h-[38px] w-full rounded-full bg-[#465AE8] px-4 py-2 text-xs font-semibold text-white transition hover:bg-[#394BD4] disabled:opacity-50 motion-reduce:transition-none"
              >
                {ruleSubmitting ? "Creating…" : "Create Rule"}
              </button>
            </form>
          )}
        </div>
      </section>
    </div>
  );
}
