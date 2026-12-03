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
  getToken?: () => string | null;
  refreshToken?: () => Promise<unknown>;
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
  getToken,
  refreshToken,
  url = WS_URL,
  onEvent,
}: UseWebSocketOptions): UseWebSocketResult {
  const getTokenRef = useRef(getToken);
  getTokenRef.current = getToken;
  const refreshTokenRef = useRef(refreshToken);
  refreshTokenRef.current = refreshToken;

  const initialToken = getToken ? getToken() : token;
  const [status, setStatus] = useState<WsConnectionState>(
    enabled && initialToken ? "connecting" : "disconnected",
  );
  const [lastEventAt, setLastEventAt] = useState<string | null>(null);
  const onEventRef = useRef(onEvent);
  onEventRef.current = onEvent;

  useEffect(() => {
    if (!enabled || (!token && !getTokenRef.current) || typeof WebSocket === "undefined") {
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

    const resolveToken = () => getTokenRef.current?.() ?? token ?? null;

    const scheduleReconnect = (shouldRefresh: boolean) => {
      if (disposed) return;
      clearTimer();
      setStatus("reconnecting");
      const delay = Math.min(MAX_RECONNECT_MS, BASE_RECONNECT_MS * 2 ** attempt);
      attempt += 1;
      reconnectTimer = setTimeout(() => {
        if (disposed) return;
        if (shouldRefresh && refreshTokenRef.current) {
          void refreshTokenRef.current()
            .catch(() => {
              // Refresh failed; connect() checks resolveToken() and either disconnects or retries on backoff.
            })
            .finally(() => {
              if (!disposed) connect();
            });
          return;
        }
        connect();
      }, delay);
    };

    const connect = () => {
      if (disposed) return;
      const currentToken = resolveToken();
      if (!currentToken) {
        if (attempt === 0 && refreshTokenRef.current) {
          scheduleReconnect(true);
        } else {
          setStatus("disconnected");
        }
        return;
      }

      let opened = false;
      setStatus(attempt === 0 ? "connecting" : "reconnecting");

      try {
        socket = new WebSocket(buildWsUrl(url, currentToken));
      } catch {
        scheduleReconnect(false);
        return;
      }

      socket.onopen = () => {
        if (disposed) return;
        opened = true;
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

      socket.onclose = (event: CloseEvent) => {
        if (disposed) return;
        const shouldRefresh = event?.code === 1008 || !opened;
        scheduleReconnect(shouldRefresh);
      };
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
