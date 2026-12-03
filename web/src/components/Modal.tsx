"use client";

import { useEffect, useId, useRef, type ReactNode } from "react";

interface ModalProps {
  open: boolean;
  onClose: () => void;
  title: string;
  description?: string;
  variant?: "modal" | "drawer";
  children: ReactNode;
}

const FOCUSABLE_SELECTOR =
  'a[href], button:not([disabled]), textarea:not([disabled]), input:not([disabled]), select:not([disabled]), [tabindex]:not([tabindex="-1"])';

function getFocusableElements(container: HTMLElement | null): HTMLElement[] {
  if (!container) return [];
  return Array.from(container.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR)).filter(
    (el) => !el.hasAttribute("disabled") && el.getAttribute("aria-hidden") !== "true" && el.tabIndex >= 0,
  );
}

export function Modal({
  open,
  onClose,
  title,
  description,
  variant = "modal",
  children,
}: ModalProps) {
  const baseId = useId();
  const titleId = `${baseId}-title`;
  const descId = `${baseId}-desc`;
  const dialogRef = useRef<HTMLDivElement>(null);
  const closeBtnRef = useRef<HTMLButtonElement>(null);
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;

  useEffect(() => {
    if (!open) return;
    const previousActive =
      document.activeElement instanceof HTMLElement ? document.activeElement : null;

    closeBtnRef.current?.focus();

    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        onCloseRef.current();
        return;
      }
      if (e.key !== "Tab") return;

      const focusables = getFocusableElements(dialogRef.current);
      if (focusables.length === 0) {
        e.preventDefault();
        return;
      }

      const first = focusables[0];
      const last = focusables[focusables.length - 1];
      const active = document.activeElement;
      const inside = active !== null && Boolean(dialogRef.current?.contains(active));

      if (e.shiftKey) {
        if (active === first || !inside) {
          e.preventDefault();
          last.focus();
        }
      } else if (active === last || !inside) {
        e.preventDefault();
        first.focus();
      }
    };

    window.addEventListener("keydown", onKeyDown);
    return () => {
      window.removeEventListener("keydown", onKeyDown);
      if (previousActive && previousActive.isConnected) {
        previousActive.focus();
      }
    };
  }, [open]);

  if (!open) return null;

  const isDrawer = variant === "drawer";

  return (
    <div
      className={`fixed inset-0 z-50 flex bg-black/75 backdrop-blur-xs ${
        isDrawer ? "justify-end" : "items-center justify-center p-4"
      }`}
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div
        ref={dialogRef}
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        aria-describedby={description ? descId : undefined}
        className={
          isDrawer
            ? "flex h-full w-full max-w-lg flex-col rounded-l-[24px] border-l border-[#6B6B7A]/50 bg-[#222226] shadow-2xl"
            : "flex max-h-[calc(100vh-2rem)] w-full max-w-lg flex-col rounded-[24px] border border-[#6B6B7A]/50 bg-[#222226] shadow-2xl"
        }
      >
        <div className="flex shrink-0 items-start justify-between gap-4 border-b border-white/[0.08] px-6 py-4">
          <div>
            <h2 id={titleId} className="text-base font-semibold text-[#F4F4F6]">
              {title}
            </h2>
            {description && (
              <p id={descId} className="mt-1 text-xs text-[#A8A8B3]">
                {description}
              </p>
            )}
          </div>
          <button
            ref={closeBtnRef}
            type="button"
            onClick={onClose}
            aria-label={`Close ${title}`}
            className="min-h-[32px] rounded-full border border-[#6B6B7A] bg-[#2D2D32] px-3.5 py-1 text-xs font-semibold text-[#F4F4F6] transition hover:border-white hover:bg-[#383840] motion-reduce:transition-none"
          >
            Close
          </button>
        </div>
        <div className="flex-1 overflow-y-auto p-6">{children}</div>
      </div>
    </div>
  );
}
