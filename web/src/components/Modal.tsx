"use client";

import { useEffect, useRef, type ReactNode } from "react";

interface ModalProps {
  open: boolean;
  onClose: () => void;
  title: string;
  description?: string;
  variant?: "modal" | "drawer";
  children: ReactNode;
}

export function Modal({
  open,
  onClose,
  title,
  description,
  variant = "modal",
  children,
}: ModalProps) {
  const closeBtnRef = useRef<HTMLButtonElement>(null);

  useEffect(() => {
    if (!open) return;
    closeBtnRef.current?.focus();
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") onClose();
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [open, onClose]);

  if (!open) return null;

  const isDrawer = variant === "drawer";

  return (
    <div
      className={`fixed inset-0 z-50 flex bg-black/70 backdrop-blur-xs ${
        isDrawer ? "justify-end" : "items-center justify-center p-4"
      }`}
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div
        role="dialog"
        aria-modal="true"
        aria-labelledby="sp-dialog-title"
        className={
          isDrawer
            ? "flex h-full w-full max-w-lg flex-col border-l border-slate-700 bg-[#111827] shadow-2xl"
            : "w-full max-w-lg rounded-lg border border-slate-700 bg-[#111827] shadow-2xl"
        }
      >
        <div className="flex items-start justify-between gap-4 border-b border-slate-800 px-5 py-4">
          <div>
            <h2 id="sp-dialog-title" className="text-base font-semibold text-slate-100">
              {title}
            </h2>
            {description && <p className="mt-1 text-xs text-slate-400">{description}</p>}
          </div>
          <button
            ref={closeBtnRef}
            type="button"
            onClick={onClose}
            aria-label={`Close ${title}`}
            className="rounded border border-slate-700 px-2.5 py-1 text-xs font-medium text-slate-300 hover:border-slate-500 hover:text-white"
          >
            Close
          </button>
        </div>
        <div className={isDrawer ? "flex-1 overflow-y-auto p-5" : "p-5"}>{children}</div>
      </div>
    </div>
  );
}
