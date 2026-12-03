"use client";

import { useCallback, useEffect, useState, type FormEvent } from "react";
import { EmptyState, ErrorAlert, LoadingSkeleton } from "@/components/StateBlocks";
import { StatusBadge } from "@/components/StatusBadge";
import { ApiError, api } from "@/lib/api";
import { useAuth } from "@/lib/auth-context";
import { formatDateTime } from "@/lib/format";
import type { Role, User } from "@/lib/types";

export default function UsersPage() {
  const { user: currentUser } = useAuth();
  const isAdmin = currentUser?.role === "admin";

  const [users, setUsers] = useState<User[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [role, setRole] = useState<Role>("viewer");
  const [creating, setCreating] = useState(false);
  const [formError, setFormError] = useState<string | null>(null);
  const [statusMessage, setStatusMessage] = useState<string | null>(null);

  const loadUsers = useCallback(async () => {
    if (!isAdmin) {
      setLoading(false);
      return;
    }
    setLoading(true);
    setError(null);
    try {
      const res = await api.listUsers();
      setUsers(res.items);
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Failed to load users.");
    } finally {
      setLoading(false);
    }
  }, [isAdmin]);

  useEffect(() => {
    void loadUsers();
  }, [loadUsers]);

  const handleCreate = async (e: FormEvent) => {
    e.preventDefault();
    if (!isAdmin) return;
    setCreating(true);
    setFormError(null);
    setStatusMessage(null);
    try {
      const created = await api.createUser({
        email: email.trim(),
        password,
        role,
      });
      setUsers((prev) => [...prev, created]);
      setEmail("");
      setPassword("");
      setRole("viewer");
      setStatusMessage(`Created user ${created.email} (${created.role}).`);
    } catch (err) {
      setFormError(err instanceof ApiError ? err.message : "Failed to create user.");
    } finally {
      setCreating(false);
    }
  };

  const handleRoleChange = async (targetUser: User, nextRole: Role) => {
    setStatusMessage(null);
    try {
      const updated = await api.updateUser(targetUser.id, { role: nextRole });
      setUsers((prev) => prev.map((u) => (u.id === updated.id ? updated : u)));
      setStatusMessage(`Updated role for ${updated.email} to ${updated.role}.`);
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Failed to update user role.");
    }
  };

  const handleToggleActive = async (targetUser: User) => {
    const nextActive = !(targetUser.is_active ?? true);
    setStatusMessage(null);
    try {
      const updated = await api.updateUser(targetUser.id, { is_active: nextActive });
      setUsers((prev) => prev.map((u) => (u.id === updated.id ? updated : u)));
      setStatusMessage(
        `${(updated.is_active ?? true) ? "Activated" : "Deactivated"} user ${updated.email}.`,
      );
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Failed to update user status.");
    }
  };

  if (!isAdmin) {
    return (
      <div className="space-y-4">
        <h1 className="text-2xl font-bold tracking-tight text-[#F4F4F6]">User Management</h1>
        <div
          role="alert"
          className="rounded-2xl border border-[#F59B42]/45 bg-[#2A2016] p-4 text-sm text-[#FCD4A4]"
        >
          Administrator access is required to view or manage ServerPulse users.
        </div>
      </div>
    );
  }

  return (
    <div className="space-y-6">
      <div>
        <h1 className="text-2xl font-bold tracking-tight text-[#F4F4F6]">User Management</h1>
        <p className="mt-0.5 text-sm text-[#A8A8B3]">
          Provision operator and viewer accounts and manage RBAC roles.
        </p>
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

      {error && <ErrorAlert message={error} onRetry={() => void loadUsers()} />}

      <div className="grid grid-cols-1 gap-6 lg:grid-cols-3">
        <div className="lg:col-span-2">
          {loading ? (
            <LoadingSkeleton rows={4} label="Loading users" />
          ) : users.length === 0 ? (
            <EmptyState
              title="No users found"
              description="Create an account using the form to grant dashboard access."
            />
          ) : (
            <div className="overflow-x-auto rounded-[24px] border border-white/[0.06] bg-[#222226] p-1">
              <table className="min-w-full divide-y divide-white/[0.06] text-left text-sm">
                <caption className="sr-only">Registered ServerPulse users and roles</caption>
                <thead className="text-xs uppercase tracking-wider text-[#A8A8B3]">
                  <tr>
                    <th scope="col" className="px-4 py-3.5 font-semibold">Email</th>
                    <th scope="col" className="px-4 py-3.5 font-semibold">Role</th>
                    <th scope="col" className="px-4 py-3.5 font-semibold">Status</th>
                    <th scope="col" className="px-4 py-3.5 font-semibold">Created</th>
                    <th scope="col" className="px-4 py-3.5 font-semibold">Access</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-white/[0.05]">
                  {users.map((u) => {
                    const isSelf = currentUser?.id === u.id;
                    const active = u.is_active ?? true;
                    return (
                      <tr key={u.id} className="transition hover:bg-[#2D2D32]/60 motion-reduce:transition-none">
                        <td className="px-4 py-3.5 font-medium text-[#F4F4F6]">
                          {u.email}
                          {isSelf && (
                            <span className="ml-2 font-mono text-xs font-semibold text-[#CDF744]">(you)</span>
                          )}
                        </td>
                        <td className="px-4 py-3.5">
                          <select
                            aria-label={`Role for ${u.email}`}
                            value={u.role}
                            disabled={isSelf}
                            onChange={(e) => void handleRoleChange(u, e.target.value as Role)}
                            className="min-h-[32px] rounded-full border border-[#6B6B7A] bg-[#1B1B1F] px-3 py-1 text-xs font-medium text-[#F4F4F6] disabled:opacity-50"
                          >
                            <option value="admin">admin</option>
                            <option value="operator">operator</option>
                            <option value="viewer">viewer</option>
                          </select>
                        </td>
                        <td className="px-4 py-3.5">
                          <StatusBadge value={active ? "active" : "inactive"} />
                        </td>
                        <td className="px-4 py-3.5 text-xs text-[#A8A8B3] tabular-nums">
                          {formatDateTime(u.created_at)}
                        </td>
                        <td className="px-4 py-3.5">
                          <button
                            type="button"
                            disabled={isSelf}
                            onClick={() => void handleToggleActive(u)}
                            className="min-h-[32px] rounded-full border border-[#6B6B7A] bg-[#2D2D32] px-3.5 py-1 text-xs font-semibold text-[#F4F4F6] transition hover:border-white hover:bg-[#383840] disabled:cursor-not-allowed disabled:opacity-40 motion-reduce:transition-none"
                          >
                            {active ? "Deactivate" : "Activate"}
                          </button>
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
        </div>

        <div className="h-fit rounded-[24px] border border-white/[0.06] bg-[#222226] p-5">
          <h2 className="text-base font-semibold tracking-tight text-[#F4F4F6]">Create Account</h2>
          <form onSubmit={handleCreate} className="mt-4 space-y-3.5">
            {formError && (
              <div role="alert" className="rounded-xl border border-[#FB7185]/45 bg-[#2A191E] px-3 py-2 text-xs text-[#FDA4AF]">
                {formError}
              </div>
            )}

            <div>
              <label htmlFor="create-user-email" className="block text-xs font-semibold text-[#E4E4EA]">
                User Email
              </label>
              <input
                id="create-user-email"
                type="email"
                required
                value={email}
                onChange={(e) => setEmail(e.target.value)}
                placeholder="operator@company.com"
                className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3.5 py-2 text-sm text-[#F4F4F6] placeholder:text-[#A8A8B3]"
              />
            </div>

            <div>
              <label htmlFor="create-user-password" className="block text-xs font-semibold text-[#E4E4EA]">
                Password
              </label>
              <input
                id="create-user-password"
                type="password"
                required
                minLength={8}
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                placeholder="Minimum 8 characters"
                className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3.5 py-2 text-sm text-[#F4F4F6] placeholder:text-[#A8A8B3]"
              />
            </div>

            <div>
              <label htmlFor="create-user-role" className="block text-xs font-semibold text-[#E4E4EA]">
                Role
              </label>
              <select
                id="create-user-role"
                value={role}
                onChange={(e) => setRole(e.target.value as Role)}
                className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3 py-2 text-sm text-[#F4F4F6]"
              >
                <option value="viewer">viewer (read-only)</option>
                <option value="operator">operator (run/request actions)</option>
                <option value="admin">admin (full management)</option>
              </select>
            </div>

            <button
              type="submit"
              disabled={creating}
              className="min-h-[38px] w-full rounded-full bg-[#465AE8] px-4 py-2 text-xs font-semibold text-white transition hover:bg-[#394BD4] disabled:opacity-50 motion-reduce:transition-none"
            >
              {creating ? "Creating…" : "Create User"}
            </button>
          </form>
        </div>
      </div>
    </div>
  );
}
