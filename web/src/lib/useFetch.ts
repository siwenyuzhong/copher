"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import { api } from "./api";

export function useFetch<T>(path: string | null, deps: unknown[] = []) {
  const [data, setData] = useState<T | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(!!path);
  const pathRef = useRef(path);
  const inFlight = useRef(new Map<string, Promise<void>>());
  pathRef.current = path;

  const run = useCallback((p: string) => {
    const pending = inFlight.current.get(p);
    if (pending) return pending;
    setLoading(true);
    const request = (async () => {
      try {
        const next = await api<T>(p);
        if (pathRef.current === p) {
          setData(next);
          setError(null);
        }
      } catch (e) {
        if (pathRef.current === p) setError(String((e as Error)?.message || e));
      } finally {
        inFlight.current.delete(p);
        if (pathRef.current === p) setLoading(false);
      }
    })();
    inFlight.current.set(p, request);
    return request;
  }, []);

  const reload = useCallback(() => {
    const p = pathRef.current;
    return p ? run(p) : undefined;
  }, [run]);

  useEffect(() => {
    if (!path) {
      setLoading(false);
      return;
    }
    void run(path);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [path, ...deps]);

  return { data, error, loading, reload };
}
