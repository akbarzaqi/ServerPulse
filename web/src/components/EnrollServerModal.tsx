"use client";

import { useState, type FormEvent } from "react";
import { API_URL, ApiError, api } from "@/lib/api";
import { formatDateTime } from "@/lib/format";
import type { EnrollmentToken } from "@/lib/types";
import { Modal } from "./Modal";

interface EnrollServerModalProps {
  open: boolean;
  onClose: () => void;
}

export function EnrollServerModal({ open, onClose }: EnrollServerModalProps) {
  const [serverName, setServerName] = useState("");
  const [tagsRaw, setTagsRaw] = useState("production");
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [created, setCreated] = useState<EnrollmentToken | null>(null);
  const [copied, setCopied] = useState(false);
  const [copyError, setCopyError] = useState<string | null>(null);

  const handleClose = () => {
    setError(null);
    setCopied(false);
    setCopyError(null);
    setCreated(null);
    setServerName("");
    onClose();
  };

  const handleSubmit = async (e: FormEvent) => {
    e.preventDefault();
    const trimmedName = serverName.trim();
    if (!trimmedName) {
      setError("Server name is required.");
      return;
    }

    const tags = tagsRaw
      .split(",")
      .map((t) => t.trim())
      .filter(Boolean);

    setSubmitting(true);
    setError(null);
    setCopied(false);
    setCopyError(null);
    try {
      const tok = await api.createEnrollToken(trimmedName, tags);
      setCreated(tok);
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Failed to generate enrollment token.");
    } finally {
      setSubmitting(false);
    }
  };

  const enrollCommand = created
    ? `serverpulse-agent enroll --url ${API_URL} --token ${created.token} --services nginx --containers app`
    : "";

  const handleCopy = async () => {
    if (!enrollCommand) return;
    setCopyError(null);
    if (typeof navigator === "undefined" || !navigator.clipboard?.writeText) {
      setCopied(false);
      setCopyError("Clipboard unavailable — copy the command manually");
      return;
    }
    try {
      await navigator.clipboard.writeText(enrollCommand);
      setCopied(true);
    } catch {
      setCopied(false);
      setCopyError("Clipboard unavailable — copy the command manually");
    }
  };

  return (
    <Modal
      open={open}
      onClose={handleClose}
      title="Enroll New Server"
      description="Generate a single-use, 15-minute token to connect a Linux host agent."
    >
      {!created ? (
        <form onSubmit={handleSubmit} className="space-y-4">
          {error && (
            <div role="alert" className="rounded border border-rose-700/70 bg-rose-950/60 px-3 py-2 text-xs text-rose-200">
              {error}
            </div>
          )}

          <div>
            <label htmlFor="enroll-server-name" className="block text-xs font-medium text-slate-300">
              Server Name
            </label>
            <input
              id="enroll-server-name"
              type="text"
              required
              value={serverName}
              onChange={(e) => setServerName(e.target.value)}
              placeholder="e.g. prod-web-02"
              className="mt-1.5 w-full rounded border border-slate-500 bg-slate-950 px-3 py-2 text-sm text-slate-100 placeholder:text-slate-400"
            />
          </div>

          <div>
            <label htmlFor="enroll-server-tags" className="block text-xs font-medium text-slate-300">
              Tags (comma-separated)
            </label>
            <input
              id="enroll-server-tags"
              type="text"
              value={tagsRaw}
              onChange={(e) => setTagsRaw(e.target.value)}
              placeholder="production, api, us-east"
              className="mt-1.5 w-full rounded border border-slate-500 bg-slate-950 px-3 py-2 text-sm text-slate-100 placeholder:text-slate-400"
            />
            <p className="mt-1 text-xs text-slate-400">
              Servers tagged <code className="text-amber-300">production</code> require dual-admin approval for risky actions.
            </p>
          </div>

          <div className="flex justify-end gap-2 pt-2">
            <button
              type="button"
              onClick={handleClose}
              className="rounded border border-slate-500 px-3 py-2 text-xs font-medium text-slate-200 hover:bg-slate-800"
            >
              Cancel
            </button>
            <button
              type="submit"
              disabled={submitting}
              className="rounded bg-sky-700 px-4 py-2 text-xs font-semibold text-white hover:bg-sky-800 disabled:opacity-50"
            >
              {submitting ? "Generating…" : "Generate Token"}
            </button>
          </div>
        </form>
      ) : (
        <div className="space-y-4">
          <div
            role="status"
            aria-live="polite"
            className="rounded border border-emerald-700/70 bg-emerald-950/50 p-3 text-xs text-emerald-200"
          >
            Single-use token generated for <strong>{created.server_name}</strong>. Expires{" "}
            <span className="tabular-nums">{formatDateTime(created.expires_at)}</span>. Copy this now — the raw token is never shown again.
          </div>

          <div>
            <p className="text-xs font-medium text-slate-300">One-time Token</p>
            <code className="mt-1 block break-all rounded border border-slate-700 bg-slate-950 p-2.5 font-mono text-xs text-sky-300">
              {created.token}
            </code>
          </div>

          <div>
            <div className="flex items-center justify-between gap-2">
              <p className="text-xs font-medium text-slate-300">Agent Enrollment Command</p>
              <div className="flex items-center gap-2">
                <span role="status" aria-live="polite" className="sr-only">
                  {copied ? "Enrollment command copied to clipboard." : ""}
                </span>
                <button
                  type="button"
                  onClick={handleCopy}
                  className="rounded border border-slate-500 px-2.5 py-1 text-xs font-medium text-slate-200 hover:border-sky-400 hover:text-white"
                >
                  {copied ? "Copied!" : "Copy Command"}
                </button>
              </div>
            </div>
            {copyError && (
              <p role="alert" className="mt-1.5 text-xs text-rose-300">
                {copyError}
              </p>
            )}
            <pre className="mt-1 overflow-x-auto rounded border border-slate-700 bg-slate-950 p-3 font-mono text-xs text-slate-200">
              {enrollCommand}
            </pre>
          </div>

          <div className="flex justify-end">
            <button
              type="button"
              onClick={handleClose}
              className="rounded bg-sky-700 px-4 py-2 text-xs font-semibold text-white hover:bg-sky-800"
            >
              Done
            </button>
          </div>
        </div>
      )}
    </Modal>
  );
}
