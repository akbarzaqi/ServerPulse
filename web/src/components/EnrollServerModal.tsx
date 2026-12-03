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
            <div role="alert" className="rounded-xl border border-[#FB7185]/45 bg-[#2A191E] px-3.5 py-2.5 text-xs text-[#FDA4AF]">
              {error}
            </div>
          )}

          <div>
            <label htmlFor="enroll-server-name" className="block text-xs font-semibold text-[#E4E4EA]">
              Server Name
            </label>
            <input
              id="enroll-server-name"
              type="text"
              required
              value={serverName}
              onChange={(e) => setServerName(e.target.value)}
              placeholder="e.g. prod-web-02"
              className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3.5 py-2.5 text-sm text-[#F4F4F6] placeholder:text-[#A8A8B3]"
            />
          </div>

          <div>
            <label htmlFor="enroll-server-tags" className="block text-xs font-semibold text-[#E4E4EA]">
              Tags (comma-separated)
            </label>
            <input
              id="enroll-server-tags"
              type="text"
              value={tagsRaw}
              onChange={(e) => setTagsRaw(e.target.value)}
              placeholder="production, api, us-east"
              className="mt-1.5 w-full rounded-xl border border-[#6B6B7A] bg-[#1B1B1F] px-3.5 py-2.5 text-sm text-[#F4F4F6] placeholder:text-[#A8A8B3]"
            />
            <p className="mt-1.5 text-xs text-[#A8A8B3]">
              Servers tagged <code className="font-mono text-[#F59B42]">production</code> require dual-admin approval for risky actions.
            </p>
          </div>

          <div className="flex justify-end gap-2.5 pt-2">
            <button
              type="button"
              onClick={handleClose}
              className="min-h-[36px] rounded-full border border-[#6B6B7A] bg-[#2D2D32] px-4 py-2 text-xs font-semibold text-[#F4F4F6] transition hover:bg-[#383840] motion-reduce:transition-none"
            >
              Cancel
            </button>
            <button
              type="submit"
              disabled={submitting}
              className="min-h-[36px] rounded-full bg-[#465AE8] px-5 py-2 text-xs font-semibold text-white transition hover:bg-[#394BD4] disabled:opacity-50 motion-reduce:transition-none"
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
            className="rounded-2xl border border-[#CDF744]/40 bg-[#252A1B] p-3.5 text-xs text-[#E7FA9E]"
          >
            Single-use token generated for <strong>{created.server_name}</strong>. Expires{" "}
            <span className="tabular-nums">{formatDateTime(created.expires_at)}</span>. Copy this now — the raw token is never shown again.
          </div>

          <div>
            <p className="text-xs font-semibold text-[#E4E4EA]">One-time Token</p>
            <code className="mt-1.5 block break-all rounded-xl border border-white/[0.08] bg-[#1B1B1F] p-3 font-mono text-xs text-[#CDF744]">
              {created.token}
            </code>
          </div>

          <div>
            <div className="flex items-center justify-between gap-2">
              <p className="text-xs font-semibold text-[#E4E4EA]">Agent Enrollment Command</p>
              <div className="flex items-center gap-2">
                <span role="status" aria-live="polite" className="sr-only">
                  {copied ? "Enrollment command copied to clipboard." : ""}
                </span>
                <button
                  type="button"
                  onClick={handleCopy}
                  className="min-h-[30px] rounded-full border border-[#6B6B7A] bg-[#2D2D32] px-3 py-1 text-xs font-semibold text-[#F4F4F6] transition hover:border-[#CDF744] hover:text-white motion-reduce:transition-none"
                >
                  {copied ? "Copied!" : "Copy Command"}
                </button>
              </div>
            </div>
            {copyError && (
              <p role="alert" className="mt-1.5 text-xs text-[#FDA4AF]">
                {copyError}
              </p>
            )}
            <pre className="mt-1.5 overflow-x-auto rounded-xl border border-white/[0.08] bg-[#1B1B1F] p-3 font-mono text-xs text-[#F4F4F6]">
              {enrollCommand}
            </pre>
          </div>

          <div className="flex justify-end">
            <button
              type="button"
              onClick={handleClose}
              className="min-h-[36px] rounded-full bg-[#465AE8] px-5 py-2 text-xs font-semibold text-white transition hover:bg-[#394BD4] motion-reduce:transition-none"
            >
              Done
            </button>
          </div>
        </div>
      )}
    </Modal>
  );
}
