"use client";

import { useRouter } from "next/navigation";
import { useEffect, useState, type FormEvent } from "react";
import { ApiError, DEMO_MODE } from "@/lib/api";
import { useAuth } from "@/lib/auth-context";
import type { Role } from "@/lib/types";

const DEMO_ROLES: Array<{ role: Role; title: string; summary: string; badge: string }> = [
  {
    role: "admin",
    title: "Demo Admin",
    badge: "AD",
    summary: "Full control: users, enrollment, alert rules, and dual-admin approvals.",
  },
  {
    role: "operator",
    title: "Demo Operator",
    badge: "OP",
    summary: "Monitor telemetry and dispatch or request safe server actions.",
  },
  {
    role: "viewer",
    title: "Demo Viewer",
    badge: "VW",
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
    <main className="flex min-h-screen items-center justify-center bg-[#161619] px-4 py-10">
      <div className="w-full max-w-md space-y-6 rounded-[28px] border border-white/[0.06] bg-[#222226] p-7 shadow-2xl">
        <div className="flex items-start justify-between gap-3">
          <div>
            <div className="inline-flex items-center gap-2">
              <svg className="h-6 w-6" viewBox="0 0 24 24" fill="none" aria-hidden="true">
                <rect x="2" y="2" width="20" height="20" rx="6" fill="#CDF744" />
                <path
                  d="M5.5 13h3l2-5 3 8 2-3h3"
                  stroke="#141416"
                  strokeWidth="2.1"
                  strokeLinecap="round"
                  strokeLinejoin="round"
                />
              </svg>
              <span className="font-mono text-xs font-bold uppercase tracking-widest text-[#CDF744]">
                ServerPulse
              </span>
            </div>
            <h1 className="mt-3 text-xl font-bold tracking-tight text-[#F4F4F6]">
              Sign in to Infrastructure Console
            </h1>
            <p className="mt-1 text-sm text-[#A8A8B3]">
              Real-time host telemetry, smart alerting, and audited operational actions.
            </p>
          </div>
        </div>

        {error && (
          <div
            role="alert"
            className="rounded-2xl border border-[#FB7185]/45 bg-[#2A191E] px-3.5 py-2.5 text-sm text-[#FDA4AF]"
          >
            {error}
          </div>
        )}

        <form onSubmit={handleSubmit} className="space-y-4">
          <div>
            <label htmlFor="login-email" className="block text-xs font-semibold text-[#E4E4EA]">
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
              className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3.5 py-2.5 text-sm text-[#F4F4F6] placeholder:text-[#A8A8B3]"
            />
          </div>

          <div>
            <label htmlFor="login-password" className="block text-xs font-semibold text-[#E4E4EA]">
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
              className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3.5 py-2.5 text-sm text-[#F4F4F6] placeholder:text-[#A8A8B3]"
            />
          </div>

          <button
            type="submit"
            disabled={busy !== null}
            className="min-h-[42px] w-full rounded-full bg-[#465AE8] px-4 py-2.5 text-sm font-semibold text-white transition hover:bg-[#394BD4] disabled:opacity-50 motion-reduce:transition-none"
          >
            {busy === "credentials" ? "Signing in…" : "Sign in"}
          </button>
        </form>

        {DEMO_MODE && (
          <section
            aria-label="Demo Mode Quick Access"
            className="border-t border-white/[0.08] pt-5"
          >
            <div className="mb-3 flex items-center justify-between">
              <h2 className="text-xs font-semibold uppercase tracking-wider text-[#F59B42]">
                Demo Mode — Instant Role Access
              </h2>
              <span className="rounded-full border border-[#F59B42]/45 bg-[#2A2016] px-2.5 py-0.5 text-[11px] font-semibold text-[#FCD4A4]">
                Simulated Fleet
              </span>
            </div>

            <div className="space-y-2.5">
              {DEMO_ROLES.map((item) => (
                <button
                  key={item.role}
                  type="button"
                  disabled={busy !== null}
                  onClick={() => handleDemo(item.role)}
                  className="flex w-full items-center gap-3 rounded-2xl border border-[#6B6B7A]/60 bg-[#2D2D32] px-3.5 py-2.5 text-left transition hover:border-[#CDF744] hover:bg-[#34343B] disabled:opacity-50 motion-reduce:transition-none"
                >
                  <span className="flex h-9 w-9 shrink-0 items-center justify-center rounded-full bg-[#1B1B1F] font-mono text-xs font-bold text-[#CDF744]">
                    {item.badge}
                  </span>
                  <span className="flex flex-col">
                    <span className="text-sm font-semibold text-[#F4F4F6]">
                      {busy === item.role ? `Signing in as ${item.title}…` : item.title}
                    </span>
                    <span className="mt-0.5 text-xs text-[#A8A8B3]">{item.summary}</span>
                  </span>
                </button>
              ))}
            </div>
          </section>
        )}
      </div>
    </main>
  );
}
