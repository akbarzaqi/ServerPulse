"use client";

import { useEffect, useRef, useState } from "react";
import { WS_URL } from "./api";
import type { WsEvent } from "./types";

export type WsConnectionState = "disconnected" | "connecting" | "connected" | "reconnecting";

const BASE_RECONNECT_MS = 1000;
const MAX_RECONNECT_MS = 30_000;

/**
 * Appends the JWT access token via `?token=` query parameter because browser
 * WebSocket APIs cannot send custom Authorization headers during the upgrade.
 */
export function buildWsUrl(baseUrl: string, token: string): string {
  const normalized = baseUrl.replace(/^http(s?):\/\//i, "ws$1://");
  const url = new URL(normalized);
  url.searchParams.set("token", token);
  return url.toString();
}

export interface UseWebSocketOptions {
  enabled?: boolean;
  token?: string | null;
  url?: string;
  onEvent?: (event: WsEvent) => void;
}

export interface UseWebSocketResult {
  status: WsConnectionState;
  lastEventAt: string | null;
}

function isWsEvent(value: unknown): value is WsEvent {
  return Boolean(
    value &&
      typeof value === "object" &&
      "type" in value &&
      typeof (value as { type: unknown }).type === "string" &&
      "payload" in value,
  );
}

export function useWebSocket({
  enabled = true,
  token = null,
  url = WS_URL,
  onEvent,
}: UseWebSocketOptions): UseWebSocketResult {
  const [status, setStatus] = useState<WsConnectionState>(
    enabled && token ? "connecting" : "disconnected",
  );
  const [lastEventAt, setLastEventAt] = useState<string | null>(null);
  const onEventRef = useRef(onEvent);
  onEventRef.current = onEvent;

  useEffect(() => {
    if (!enabled || !token || typeof WebSocket === "undefined") {
      setStatus("disconnected");
      return;
    }

    let disposed = false;
    let attempt = 0;
    let socket: WebSocket | null = null;
    let reconnectTimer: ReturnType<typeof setTimeout> | null = null;

    const clearTimer = () => {
      if (reconnectTimer !== null) {
        clearTimeout(reconnectTimer);
        reconnectTimer = null;
      }
    };

    const connect = () => {
      if (disposed) return;
      setStatus(attempt === 0 ? "connecting" : "reconnecting");

      try {
        socket = new WebSocket(buildWsUrl(url, token));
      } catch {
        scheduleReconnect();
        return;
      }

      socket.onopen = () => {
        if (disposed) return;
        attempt = 0;
        setStatus("connected");
      };

      socket.onmessage = (msg: MessageEvent) => {
        if (disposed || typeof msg.data !== "string") return;
        try {
          const parsed: unknown = JSON.parse(msg.data);
          if (isWsEvent(parsed)) {
            setLastEventAt(parsed.timestamp ?? new Date().toISOString());
            onEventRef.current?.(parsed);
          }
        } catch {
          // Ignore malformed non-JSON frames.
        }
      };

      socket.onerror = () => {
        // Close handler manages reconnect transitions uniformly.
      };

      socket.onclose = () => {
        if (disposed) return;
        scheduleReconnect();
      };
    };

    const scheduleReconnect = () => {
      if (disposed) return;
      clearTimer();
      setStatus("reconnecting");
      const delay = Math.min(MAX_RECONNECT_MS, BASE_RECONNECT_MS * 2 ** attempt);
      attempt += 1;
      reconnectTimer = setTimeout(connect, delay);
    };

    connect();

    return () => {
      disposed = true;
      clearTimer();
      if (socket) {
        socket.onopen = null;
        socket.onmessage = null;
        socket.onerror = null;
        socket.onclose = null;
        socket.close();
      }
    };
  }, [enabled, token, url]);

  return { status, lastEventAt };
}
