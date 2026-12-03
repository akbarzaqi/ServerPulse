"use client";

import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  type ReactNode,
} from "react";
import { getToken } from "./api";
import { useAuth } from "./auth-context";
import type { WsEvent } from "./types";
import { useWebSocket, type WsConnectionState } from "./ws";

type WsListener = (event: WsEvent) => void;

interface WsContextValue {
  status: WsConnectionState;
  lastEventAt: string | null;
  subscribe: (listener: WsListener) => () => void;
}

const WsContext = createContext<WsContextValue | null>(null);

export function WsProvider({ children }: { children: ReactNode }) {
  const { user } = useAuth();
  const listenersRef = useRef<Set<WsListener>>(new Set());

  const handleEvent = useCallback((event: WsEvent) => {
    for (const listener of listenersRef.current) {
      listener(event);
    }
  }, []);

  const token = user ? getToken() : null;
  const { status, lastEventAt } = useWebSocket({
    enabled: Boolean(user && token),
    token,
    onEvent: handleEvent,
  });

  const subscribe = useCallback((listener: WsListener) => {
    listenersRef.current.add(listener);
    return () => {
      listenersRef.current.delete(listener);
    };
  }, []);

  const value = useMemo<WsContextValue>(
    () => ({ status, lastEventAt, subscribe }),
    [status, lastEventAt, subscribe],
  );

  return <WsContext.Provider value={value}>{children}</WsContext.Provider>;
}

export function useWs() {
  const ctx = useContext(WsContext);
  if (!ctx) {
    return {
      status: "disconnected" as WsConnectionState,
      lastEventAt: null,
      subscribe: () => () => {},
    };
  }
  return ctx;
}

export function useWsSubscription(handler: WsListener): void {
  const { subscribe } = useWs();
  const handlerRef = useRef(handler);
  handlerRef.current = handler;

  useEffect(() => {
    return subscribe((ev) => handlerRef.current(ev));
  }, [subscribe]);
}
