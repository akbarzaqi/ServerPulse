"use client";

import Link from "next/link";
import { usePathname, useRouter } from "next/navigation";
import { useEffect, useState, type ReactNode } from "react";
import { StatusBadge } from "@/components/StatusBadge";
import { DEMO_MODE } from "@/lib/api";
import { useAuth } from "@/lib/auth-context";
import type { Role } from "@/lib/types";
import { WsProvider, useWs } from "@/lib/ws-context";

const NAV_ITEMS = [
  { href: "/", label: "Overview", adminOnly: false, icon: "overview" as const },
  { href: "/alerts", label: "Alerts & Rules", adminOnly: false, icon: "alerts" as const },
  { href: "/approvals", label: "Approvals", adminOnly: false, icon: "approvals" as const },
  { href: "/audit", label: "Audit Log", adminOnly: false, icon: "audit" as const },
  { href: "/users", label: "Users", adminOnly: true, icon: "users" as const },
];

type NavIconName = (typeof NAV_ITEMS)[number]["icon"];

function NavIcon({ name }: { name: NavIconName }) {
  switch (name) {
    case "overview":
      return (
        <svg className="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
          <rect x="3" y="3" width="7" height="7" rx="2" />
          <rect x="14" y="3" width="7" height="7" rx="2" />
          <rect x="3" y="14" width="7" height="7" rx="2" />
          <rect x="14" y="14" width="7" height="7" rx="2" />
        </svg>
      );
    case "alerts":
      return (
        <svg className="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
          <path d="M18 8a6 6 0 0 0-12 0c0 7-3 9-3 9h18s-3-2-3-9" />
          <path d="M13.73 21a2 2 0 0 1-3.46 0" />
        </svg>
      );
    case "approvals":
      return (
        <svg className="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
          <path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z" />
          <path d="m9 12 2 2 4-4" />
        </svg>
      );
    case "audit":
      return (
        <svg className="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
          <circle cx="12" cy="12" r="9" />
          <path d="M12 7v5l3 2" />
        </svg>
      );
    case "users":
      return (
        <svg className="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
          <path d="M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2" />
          <circle cx="9" cy="7" r="4" />
          <path d="M22 21v-2a4 4 0 0 0-3-3.87" />
          <path d="M16 3.13a4 4 0 0 1 0 7.75" />
        </svg>
      );
  }
}

function BrandMark() {
  return (
    <svg className="h-5 w-5" viewBox="0 0 24 24" fill="none" aria-hidden="true">
      <rect x="2" y="2" width="20" height="20" rx="6" fill="#CDF744" />
      <path
        d="M5.5 13h3l2-5 3 8 2-3h3"
        stroke="#141416"
        strokeWidth="2.1"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  );
}

function getRoleInitials(role: Role): string {
  if (role === "admin") return "AD";
  if (role === "operator") return "OP";
  return "VW";
}

function WsStatusIndicator({ compact = false }: { compact?: boolean }) {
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
      ? "bg-[#CDF744]"
      : status === "reconnecting" || status === "connecting"
        ? "bg-[#F59B42]"
        : "bg-[#7E7E8A]";

  if (compact) {
    return (
      <div
        role="status"
        aria-live="polite"
        title={label}
        className="flex h-11 w-11 items-center justify-center rounded-full bg-[#2D2D32] text-[#F4F4F6]"
      >
        <span aria-hidden="true" className={`h-2.5 w-2.5 rounded-full ${dotClass}`} />
        <span className="sr-only">{label}</span>
      </div>
    );
  }

  return (
    <div
      role="status"
      aria-live="polite"
      className="inline-flex items-center gap-2 rounded-full border border-white/[0.08] bg-[#1B1B1F] px-3 py-1.5 text-xs text-[#E4E4EA]"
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
    <div className="min-h-screen bg-[#161619] text-[#F4F4F6]">
      <a
        href="#main-content"
        className="sr-only focus:not-sr-only focus:fixed focus:left-4 focus:top-4 focus:z-50 focus:rounded-full focus:bg-[#CDF744] focus:px-4 focus:py-2 focus:text-xs focus:font-bold focus:text-[#141416]"
      >
        Skip to main content
      </a>

      {DEMO_MODE && (
        <div
          role="region"
          aria-label="Demo mode notice"
          className="border-b border-[#F59B42]/30 bg-[#241C14] px-4 py-1.5 text-center text-xs text-[#FCD4A4]"
        >
          <strong>Demo Mode Active:</strong> Displaying simulated servers, 7-day synthetic telemetry, and demo approval workflows.
        </div>
      )}

      <div className="mx-auto flex min-h-[calc(100vh-2rem)] max-w-[1440px] flex-col md:flex-row">
        {/* Mobile Header */}
        <header className="border-b border-white/[0.06] bg-[#222226] px-4 py-3 md:hidden">
          <div className="flex items-center justify-between gap-3">
            <Link
              href="/"
              className="inline-flex min-h-[36px] items-center gap-2.5 font-sans text-sm font-bold tracking-tight text-[#F4F4F6]"
            >
              <BrandMark />
              <span>ServerPulse</span>
            </Link>
            <div className="flex items-center gap-2">
              <StatusBadge value={user.role} />
              <button
                type="button"
                aria-expanded={mobileMenuOpen}
                aria-controls="mobile-nav"
                onClick={() => setMobileMenuOpen((v) => !v)}
                className="min-h-[36px] rounded-full border border-[#6B6B7A] bg-[#2D2D32] px-3.5 py-1 text-xs font-semibold text-[#F4F4F6]"
              >
                {mobileMenuOpen ? "Close" : "Menu"}
              </button>
            </div>
          </div>

          {mobileMenuOpen && (
            <nav id="mobile-nav" aria-label="Primary navigation" className="mt-3 space-y-1.5 border-t border-white/[0.08] pt-3">
              {visibleNav.map((item) => (
                <Link
                  key={item.href}
                  href={item.href}
                  aria-current={isActive(item.href) ? "page" : undefined}
                  onClick={() => setMobileMenuOpen(false)}
                  className={`flex items-center gap-3 rounded-2xl px-3.5 py-2.5 text-sm font-semibold transition motion-reduce:transition-none ${
                    isActive(item.href)
                      ? "bg-[#CDF744] text-[#141416]"
                      : "bg-[#2D2D32]/60 text-[#E4E4EA] hover:bg-[#383840]"
                  }`}
                >
                  <NavIcon name={item.icon} />
                  <span>{item.label}</span>
                </Link>
              ))}
              <div className="flex items-center justify-between pt-2">
                <WsStatusIndicator />
                <button
                  type="button"
                  onClick={() => void logout()}
                  className="min-h-[36px] rounded-full border border-[#6B6B7A] bg-[#2D2D32] px-4 py-1.5 text-xs font-semibold text-[#F4F4F6] hover:bg-[#383840]"
                >
                  Sign out
                </button>
              </div>
            </nav>
          )}
        </header>

        {/* Desktop Floating Icon Rail */}
        <aside
          className={`hidden w-20 shrink-0 flex-col items-center justify-between py-6 pl-3 pr-1 md:sticky md:top-0 md:flex md:self-start md:overflow-y-auto ${
            DEMO_MODE ? "md:h-[calc(100dvh-2rem)]" : "md:h-dvh"
          }`}
        >
          <Link
            href="/"
            aria-label="ServerPulse home"
            title="ServerPulse"
            className="flex h-11 w-11 items-center justify-center rounded-2xl border border-white/[0.06] bg-[#222226] transition hover:border-[#CDF744]/60 motion-reduce:transition-none"
          >
            <BrandMark />
          </Link>

          <nav
            aria-label="Primary navigation"
            className="flex flex-col gap-2 rounded-full border border-white/[0.06] bg-[#222226] p-2"
          >
            {visibleNav.map((item) => {
              const active = isActive(item.href);
              return (
                <Link
                  key={item.href}
                  href={item.href}
                  aria-label={item.label}
                  title={item.label}
                  aria-current={active ? "page" : undefined}
                  className={`flex h-11 w-11 items-center justify-center rounded-full transition motion-reduce:transition-none ${
                    active
                      ? "bg-[#CDF744] text-[#141416]"
                      : "bg-[#2D2D32] text-[#A8A8B3] hover:bg-[#383840] hover:text-white"
                  }`}
                >
                  <NavIcon name={item.icon} />
                  <span className="sr-only">{item.label}</span>
                </Link>
              );
            })}
          </nav>

          <div className="flex flex-col items-center gap-2 rounded-full border border-white/[0.06] bg-[#222226] p-2">
            <WsStatusIndicator compact />

            <button
              type="button"
              onClick={() => void logout()}
              aria-label="Sign out"
              title="Sign out"
              className="flex h-11 w-11 items-center justify-center rounded-full bg-[#2D2D32] text-[#A8A8B3] transition hover:bg-[#383840] hover:text-white motion-reduce:transition-none"
            >
              <svg className="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4" />
                <polyline points="16 17 21 12 16 7" />
                <line x1="21" y1="12" x2="9" y2="12" />
              </svg>
              <span className="sr-only">Sign out</span>
            </button>

            <div
              title={`${user.email} (${user.role})`}
              className="flex h-11 w-11 items-center justify-center rounded-full border border-white/[0.12] bg-[#465AE8] text-xs font-bold tracking-wider text-white"
            >
              <span aria-hidden="true">{getRoleInitials(user.role)}</span>
              <span className="sr-only">{user.role}</span>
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
        className="flex min-h-screen items-center justify-center bg-[#161619] text-sm text-[#A8A8B3]"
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
