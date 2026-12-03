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
        <h1 className="text-xl font-semibold text-slate-100">User Management</h1>
        <div
          role="alert"
          className="rounded-lg border border-amber-700/70 bg-amber-950/50 p-4 text-sm text-amber-200"
        >
          Administrator access is required to view or manage ServerPulse users.
        </div>
      </div>
    );
  }

  return (
    <div className="space-y-6">
      <div>
        <h1 className="text-xl font-semibold text-slate-100">User Management</h1>
        <p className="mt-0.5 text-sm text-slate-400">
          Provision operator and viewer accounts and manage RBAC roles.
        </p>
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
            <div className="overflow-x-auto rounded-lg border border-slate-800 bg-[#111827]">
              <table className="min-w-full divide-y divide-slate-800 text-left text-sm">
                <caption className="sr-only">Registered ServerPulse users and roles</caption>
                <thead className="bg-slate-900/90 text-xs uppercase tracking-wider text-slate-400">
                  <tr>
                    <th scope="col" className="px-4 py-3 font-medium">Email</th>
                    <th scope="col" className="px-4 py-3 font-medium">Role</th>
                    <th scope="col" className="px-4 py-3 font-medium">Status</th>
                    <th scope="col" className="px-4 py-3 font-medium">Created</th>
                    <th scope="col" className="px-4 py-3 font-medium">Access</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-slate-800/80">
                  {users.map((u) => {
                    const isSelf = currentUser?.id === u.id;
                    const active = u.is_active ?? true;
                    return (
                      <tr key={u.id} className="hover:bg-slate-800/30">
                        <td className="px-4 py-3 font-medium text-slate-100">
                          {u.email}
                          {isSelf && (
                            <span className="ml-2 text-xs text-sky-400">(you)</span>
                          )}
                        </td>
                        <td className="px-4 py-3">
                          <select
                            aria-label={`Role for ${u.email}`}
                            value={u.role}
                            disabled={isSelf}
                            onChange={(e) => void handleRoleChange(u, e.target.value as Role)}
                            className="rounded border border-slate-500 bg-slate-950 px-2 py-1 text-xs text-slate-100 disabled:opacity-50"
                          >
                            <option value="admin">admin</option>
                            <option value="operator">operator</option>
                            <option value="viewer">viewer</option>
                          </select>
                        </td>
                        <td className="px-4 py-3">
                          <StatusBadge value={active ? "active" : "inactive"} />
                        </td>
                        <td className="px-4 py-3 text-xs text-slate-400 tabular-nums">
                          {formatDateTime(u.created_at)}
                        </td>
                        <td className="px-4 py-3">
                          <button
                            type="button"
                            disabled={isSelf}
                            onClick={() => void handleToggleActive(u)}
                            className="rounded border border-slate-500 px-2.5 py-1 text-xs font-medium text-slate-200 hover:border-slate-300 disabled:cursor-not-allowed disabled:opacity-40"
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

        <div className="rounded-lg border border-slate-800 bg-[#111827] p-4">
          <h2 className="text-sm font-semibold text-slate-100">Create Account</h2>
          <form onSubmit={handleCreate} className="mt-3 space-y-3">
            {formError && (
              <div role="alert" className="rounded border border-rose-700/70 bg-rose-950/60 px-3 py-2 text-xs text-rose-200">
                {formError}
              </div>
            )}

            <div>
              <label htmlFor="create-user-email" className="block text-xs font-medium text-slate-300">
                User Email
              </label>
              <input
                id="create-user-email"
                type="email"
                required
                value={email}
                onChange={(e) => setEmail(e.target.value)}
                placeholder="operator@company.com"
                className="mt-1 w-full rounded border border-slate-500 bg-slate-950 px-3 py-1.5 text-sm text-slate-100 placeholder:text-slate-400"
              />
            </div>

            <div>
              <label htmlFor="create-user-password" className="block text-xs font-medium text-slate-300">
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
                className="mt-1 w-full rounded border border-slate-500 bg-slate-950 px-3 py-1.5 text-sm text-slate-100 placeholder:text-slate-400"
              />
            </div>

            <div>
              <label htmlFor="create-user-role" className="block text-xs font-medium text-slate-300">
                Role
              </label>
              <select
                id="create-user-role"
                value={role}
                onChange={(e) => setRole(e.target.value as Role)}
                className="mt-1 w-full rounded border border-slate-500 bg-slate-950 px-2.5 py-1.5 text-sm text-slate-100"
              >
                <option value="viewer">viewer (read-only)</option>
                <option value="operator">operator (run/request actions)</option>
                <option value="admin">admin (full management)</option>
              </select>
            </div>

            <button
              type="submit"
              disabled={creating}
              className="w-full rounded bg-sky-700 px-4 py-2 text-xs font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
            >
              {creating ? "Creating…" : "Create User"}
            </button>
          </form>
        </div>
      </div>
    </div>
  );
}
