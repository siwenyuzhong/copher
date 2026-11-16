"use client";

import { useCallback, useEffect, useState } from "react";
import { api } from "./api";

export function useFetch<T>(path: string | null, deps: unknown[] = []) {
  const [data, setData] = useState<T | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(!!path);

  const run = useCallback(
    async (p: string) => {
      setLoading(true);
      try {
        setData(await api<T>(p));
        setError(null);
      } catch (e) {
        setError(String((e as Error)?.message || e));
      } finally {
        setLoading(false);
      }
    },
    // 每次调用都重新请求，deps 由调用方决定
    [],
  );

  useEffect(() => {
    if (!path) {
      setLoading(false);
      return;
    }
    void run(path);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [path, ...deps]);

  return { data, error, loading, reload: () => (path ? run(path) : undefined) };
}
