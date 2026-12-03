"use client";

import Link from "next/link";
import { usePathname, useRouter } from "next/navigation";
import { useEffect, useState, type ReactNode } from "react";
import { StatusBadge } from "@/components/StatusBadge";
import { DEMO_MODE } from "@/lib/api";
import { useAuth } from "@/lib/auth-context";
import { WsProvider, useWs } from "@/lib/ws-context";

const NAV_ITEMS = [
  { href: "/", label: "Overview", adminOnly: false },
  { href: "/alerts", label: "Alerts & Rules", adminOnly: false },
  { href: "/approvals", label: "Approvals", adminOnly: false },
  { href: "/audit", label: "Audit Log", adminOnly: false },
  { href: "/users", label: "Users", adminOnly: true },
];

function WsStatusIndicator() {
  const { status } = useWs();

  const label =
    status === "connected"
      ? "Live WS Connected"
      : status === "reconnecting"
        ? "WS Reconnecting…"
        : status === "connecting"
          ? "WS Connecting…"
          : "WS Offline";

  const dotClass =
    status === "connected"
      ? "bg-emerald-400"
      : status === "reconnecting" || status === "connecting"
        ? "bg-amber-400"
        : "bg-slate-500";

  return (
    <div
      role="status"
      aria-live="polite"
      className="inline-flex items-center gap-2 rounded border border-slate-800 bg-slate-950/70 px-2.5 py-1 text-xs text-slate-300"
    >
      <span aria-hidden="true" className={`h-2 w-2 rounded-full ${dotClass}`} />
      <span>{label}</span>
    </div>
  );
}

function DashboardShell({ children }: { children: ReactNode }) {
  const pathname = usePathname();
  const { user, logout } = useAuth();
  const [mobileMenuOpen, setMobileMenuOpen] = useState(false);

  if (!user) return null;

  const visibleNav = NAV_ITEMS.filter((item) => !item.adminOnly || user.role === "admin");

  const isActive = (href: string) =>
    href === "/" ? pathname === "/" || pathname.startsWith("/servers") : pathname.startsWith(href);

  return (
    <div className="min-h-screen bg-[#0a0f1a] text-slate-100">
      <a
        href="#main-content"
        className="sr-only focus:not-sr-only focus:fixed focus:left-4 focus:top-4 focus:z-50 focus:rounded focus:bg-sky-700 focus:px-3 focus:py-2 focus:text-xs focus:font-semibold focus:text-white"
      >
        Skip to main content
      </a>

      {DEMO_MODE && (
        <div
          role="region"
          aria-label="Demo mode notice"
          className="border-b border-amber-700/60 bg-amber-950/70 px-4 py-1.5 text-center text-xs text-amber-200"
        >
          <strong>Demo Mode Active:</strong> Displaying simulated servers, 7-day synthetic telemetry, and demo approval workflows.
        </div>
      )}

      <div className="mx-auto flex min-h-[calc(100vh-2rem)] max-w-[1440px] flex-col md:flex-row">
        <header className="border-b border-slate-800 bg-[#111827] px-4 py-3 md:hidden">
          <div className="flex items-center justify-between gap-3">
            <Link href="/" className="inline-flex min-h-6 items-center px-2 py-1 font-mono text-sm font-bold tracking-wider text-sky-400">
              SERVERPULSE
            </Link>
            <div className="flex items-center gap-2">
              <StatusBadge value={user.role} />
              <button
                type="button"
                aria-expanded={mobileMenuOpen}
                aria-controls="mobile-nav"
                onClick={() => setMobileMenuOpen((v) => !v)}
                className="rounded border border-slate-500 px-2.5 py-1 text-xs font-medium text-slate-200"
              >
                {mobileMenuOpen ? "Close" : "Menu"}
              </button>
            </div>
          </div>

          {mobileMenuOpen && (
            <nav id="mobile-nav" aria-label="Primary navigation" className="mt-3 space-y-1 border-t border-slate-800 pt-3">
              {visibleNav.map((item) => (
                <Link
                  key={item.href}
                  href={item.href}
                  aria-current={isActive(item.href) ? "page" : undefined}
                  onClick={() => setMobileMenuOpen(false)}
                  className={`block rounded border px-3 py-2 text-sm font-medium ${
                    isActive(item.href)
                      ? "border-sky-700/60 bg-sky-950/80 text-sky-200"
                      : "border-transparent text-slate-300 hover:bg-slate-800"
                  }`}
                >
                  {item.label}
                </Link>
              ))}
              <div className="flex items-center justify-between pt-2">
                <WsStatusIndicator />
                <button
                  type="button"
                  onClick={() => void logout()}
                  className="rounded border border-slate-500 px-3 py-1.5 text-xs font-medium text-slate-200 hover:bg-slate-800"
                >
                  Sign out
                </button>
              </div>
            </nav>
          )}
        </header>

        <aside className="hidden w-60 shrink-0 flex-col justify-between border-r border-slate-800 bg-[#111827] p-4 md:flex">
          <div className="space-y-6">
            <div>
              <Link href="/" className="inline-flex min-h-6 items-center px-2 py-1 font-mono text-sm font-bold tracking-wider text-sky-400">
                SERVERPULSE
              </Link>
              <p className="mt-0.5 text-xs text-slate-400">Fleet &amp; Ops Console</p>
            </div>

            <nav aria-label="Primary navigation" className="space-y-1">
              {visibleNav.map((item) => (
                <Link
                  key={item.href}
                  href={item.href}
                  aria-current={isActive(item.href) ? "page" : undefined}
                  className={`flex items-center justify-between rounded px-3 py-2 text-sm font-medium transition ${
                    isActive(item.href)
                      ? "border border-sky-700/60 bg-sky-950/70 text-sky-200"
                      : "text-slate-300 hover:bg-slate-800/80 hover:text-white"
                  }`}
                >
                  <span>{item.label}</span>
                </Link>
              ))}
            </nav>
          </div>

          <div className="space-y-3 border-t border-slate-800 pt-4">
            <WsStatusIndicator />
            <div className="rounded border border-slate-800 bg-slate-950/70 p-2.5">
              <div className="flex items-center justify-between gap-2">
                <span className="truncate text-xs font-medium text-slate-200" title={user.email}>
                  {user.email}
                </span>
              </div>
              <div className="mt-1.5 flex items-center justify-between">
                <StatusBadge value={user.role} />
                <button
                  type="button"
                  onClick={() => void logout()}
                  className="inline-flex min-h-6 items-center rounded border border-slate-500 px-2 py-1 text-xs font-medium text-slate-300 hover:bg-slate-800 hover:text-white"
                >
                  Sign out
                </button>
              </div>
            </div>
          </div>
        </aside>

        <main id="main-content" className="min-w-0 flex-1 p-4 sm:p-6">
          {children}
        </main>
      </div>
    </div>
  );
}

export default function DashboardLayout({ children }: { children: ReactNode }) {
  const router = useRouter();
  const { user, loading } = useAuth();

  useEffect(() => {
    if (!loading && !user) {
      router.replace("/login");
    }
  }, [loading, user, router]);

  if (loading) {
    return (
      <main
        role="status"
        aria-live="polite"
        className="flex min-h-screen items-center justify-center bg-[#0a0f1a] text-sm text-slate-400"
      >
        Verifying session…
      </main>
    );
  }

  if (!user) return null;

  return (
    <WsProvider>
      <DashboardShell>{children}</DashboardShell>
    </WsProvider>
  );
}
