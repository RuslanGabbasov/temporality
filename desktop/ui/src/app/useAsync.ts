/**
 * Мини-хук асинхронной загрузки данных экранов: состояние загрузки/ошибки
 * и перезагрузка по событиям Core (§11.3: UI питается от событий).
 */

import { useCallback, useEffect, useRef, useState } from "react";

import { getDesktopClient } from "../api/client";

export interface AsyncState<T> {
  data: T | undefined;
  loading: boolean;
  error: string | undefined;
  reload: () => void;
}

export function useAsync<T>(load: () => Promise<T>, deps: ReadonlyArray<unknown>): AsyncState<T> {
  const [data, setData] = useState<T | undefined>(undefined);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | undefined>(undefined);
  const [nonce, setNonce] = useState(0);
  const loadRef = useRef(load);
  loadRef.current = load;

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    loadRef
      .current()
      .then((result) => {
        if (cancelled) return;
        setData(result);
        setError(undefined);
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        setError(err instanceof Error ? err.message : String(err));
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [...deps, nonce]);

  const reload = useCallback(() => setNonce((n) => n + 1), []);
  return { data, loading, error, reload };
}

/**
 * Перезагрузка данных при событиях протокола (события task/inbox и т.п.).
 * `filter` позволяет сузить типы событий; по умолчанию — любые события.
 */
export function useReloadOnEvents(reload: () => void, filter?: (eventType: string) => boolean): void {
  const reloadRef = useRef(reload);
  reloadRef.current = reload;
  const filterRef = useRef(filter);
  filterRef.current = filter;

  useEffect(() => {
    return getDesktopClient().subscribe((msg) => {
      if (msg.type !== "events") return;
      // S-04/R-10: разрыв последовательности (gap-батч) — пропущенные события
      // могли не дойти, экран перечитывает данные с сервера (§5.4).
      if (msg.payload.gap) {
        reloadRef.current();
        return;
      }
      const types = msg.payload.events.map((e) => e.event_type);
      const relevant = filterRef.current ? types.some((t) => filterRef.current?.(t)) : types.length > 0;
      if (relevant) reloadRef.current();
    });
  }, []);
}

/**
 * Перезагрузка после применения снимка состояния Core (§16.3): bootstrap-снимок
 * State Sync загружается асинхронно, и списки из него (проекты, агенты),
 * прочитанные до его прихода, оставались пустыми до перезапуска. Смена фазы
 * подключения не спасала: «connected» наступает при рукопожатии WS, раньше,
 * чем доезжает HTTP-снимок. Сигнал о применённом снимке — точный триггер.
 */
export function useReloadOnStateSnapshot(reload: () => void): void {
  const reloadRef = useRef(reload);
  reloadRef.current = reload;
  useEffect(() => {
    return getDesktopClient().subscribeStateSnapshot?.(() => reloadRef.current()) ?? (() => undefined);
  }, []);
}

/**
 * Перезагрузка после восстановления WS-сессии (§5.4, R-10): `hello_ack`
 * означает новое рукопожатие — пропущенные события могли не дойти, экраны
 * перечитывают состояние с сервера вместо устаревшего оптимизма. Первый
 * `hello_ack` при старте даёт ту же сверку (R-11).
 */
export function useReloadOnReconnect(reload: () => void): void {
  const reloadRef = useRef(reload);
  reloadRef.current = reload;

  useEffect(() => {
    return getDesktopClient().subscribe((msg) => {
      if (msg.type === "hello_ack") reloadRef.current();
    });
  }, []);
}
