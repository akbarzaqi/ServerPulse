"use client";

import { useRouter } from "next/navigation";
import { useEffect, useState, type FormEvent } from "react";
import { ApiError, DEMO_MODE } from "@/lib/api";
import { useAuth } from "@/lib/auth-context";
import type { Role } from "@/lib/types";

const DEMO_ROLES: Array<{ role: Role; title: string; summary: string }> = [
  {
    role: "admin",
    title: "Demo Admin",
    summary: "Full control: users, enrollment, alert rules, and dual-admin approvals.",
  },
  {
    role: "operator",
    title: "Demo Operator",
    summary: "Monitor telemetry and dispatch or request safe server actions.",
  },
  {
    role: "viewer",
    title: "Demo Viewer",
    summary: "Read-only access to dashboards, alerts, and immutable audit logs.",
  },
];

export default function LoginPage() {
  const router = useRouter();
  const { user, loading, login, demoLogin } = useAuth();

  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (!loading && user) {
      router.replace("/");
    }
  }, [loading, user, router]);

  const handleSubmit = async (e: FormEvent) => {
    e.preventDefault();
    setBusy("credentials");
    setError(null);
    try {
      await login(email.trim(), password);
      router.replace("/");
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Unable to sign in.");
    } finally {
      setBusy(null);
    }
  };

  const handleDemo = async (role: Role) => {
    setBusy(role);
    setError(null);
    try {
      await demoLogin(role);
      router.replace("/");
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Demo sign-in failed.");
    } finally {
      setBusy(null);
    }
  };

  return (
    <main className="flex min-h-screen items-center justify-center bg-[#0a0f1a] px-4 py-10">
      <div className="w-full max-w-md space-y-6 rounded-lg border border-slate-800 bg-[#111827] p-6 shadow-xl">
        <div>
          <p className="font-mono text-xs font-semibold uppercase tracking-widest text-sky-400">
            ServerPulse
          </p>
          <h1 className="mt-1 text-xl font-semibold text-slate-100">
            Sign in to Infrastructure Console
          </h1>
          <p className="mt-1 text-sm text-slate-400">
            Real-time host telemetry, smart alerting, and audited operational actions.
          </p>
        </div>

        {error && (
          <div
            role="alert"
            className="rounded border border-rose-700/70 bg-rose-950/60 px-3 py-2 text-sm text-rose-200"
          >
            {error}
          </div>
        )}

        <form onSubmit={handleSubmit} className="space-y-4">
          <div>
            <label htmlFor="login-email" className="block text-xs font-medium text-slate-300">
              Email
            </label>
            <input
              id="login-email"
              type="email"
              required
              autoComplete="email"
              value={email}
              onChange={(e) => setEmail(e.target.value)}
              placeholder="admin@serverpulse.local"
              className="mt-1.5 w-full rounded border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-slate-100 placeholder:text-slate-500"
            />
          </div>

          <div>
            <label htmlFor="login-password" className="block text-xs font-medium text-slate-300">
              Password
            </label>
            <input
              id="login-password"
              type="password"
              required
              autoComplete="current-password"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              placeholder="••••••••"
              className="mt-1.5 w-full rounded border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-slate-100 placeholder:text-slate-500"
            />
          </div>

          <button
            type="submit"
            disabled={busy !== null}
            className="w-full rounded bg-sky-700 px-4 py-2.5 text-sm font-semibold text-white hover:bg-sky-600 disabled:opacity-50"
          >
            {busy === "credentials" ? "Signing in…" : "Sign in"}
          </button>
        </form>

        {DEMO_MODE && (
          <section
            aria-label="Demo Mode Quick Access"
            className="border-t border-slate-800 pt-5"
          >
            <div className="mb-3 flex items-center justify-between">
              <h2 className="text-xs font-semibold uppercase tracking-wider text-amber-300">
                Demo Mode — Instant Role Access
              </h2>
              <span className="rounded border border-amber-700/70 bg-amber-950/60 px-2 py-0.5 text-[11px] font-medium text-amber-200">
                Simulated Fleet
              </span>
            </div>

            <div className="space-y-2">
              {DEMO_ROLES.map((item) => (
                <button
                  key={item.role}
                  type="button"
                  disabled={busy !== null}
                  onClick={() => handleDemo(item.role)}
                  className="flex w-full flex-col items-start rounded border border-slate-700 bg-slate-900/80 px-3.5 py-2.5 text-left transition hover:border-sky-500 hover:bg-slate-800 disabled:opacity-50"
                >
                  <span className="text-sm font-semibold text-slate-100">
                    {busy === item.role ? `Signing in as ${item.title}…` : item.title}
                  </span>
                  <span className="mt-0.5 text-xs text-slate-400">{item.summary}</span>
                </button>
              ))}
            </div>
          </section>
        )}
      </div>
    </main>
  );
}
