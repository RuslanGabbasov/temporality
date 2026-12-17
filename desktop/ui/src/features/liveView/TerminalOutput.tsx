/**
 * Terminal Output (docs/execution-control-plane.md §10.2 D, §5.5,
 * docs/uee-execution-control-fixes.md §9): вывод stdout/stderr операции из
 * консоли ядра.
 *
 * §9.1 — потоковое обновление вместо постоянного опроса: snapshot при
 * открытии (cursor last_seq), затем подписка на поток `desktop://console-stream`
 * (SSE `/v1/agent/console/{id}/stream`, форвардится Rust Core). Возобновление
 * после переподключения — с курсора, без дублей и потерь; потеря части вывода
 * показывается явно (маркеры dropped). Polling остаётся только fallback'ом,
 * когда поток недоступен (§9.1: «не должен оставаться основным механизмом»).
 *
 * Разделение вывода и жизненного цикла (§9.1): stdout/stderr — терминальный
 * вывод в <pre>; маркеры потерь и статусы (переподключение, завершение) —
 * служебные строки рядом, а не внутри вывода.
 */

import { useCallback, useEffect, useRef, useState } from "react";

import type { EcpConsoleTail } from "../../api/ecpTypes";
import { ecpErrorMessage, fetchConsoleTail } from "../../api/ecpApi";
import { getDesktopClient } from "../../api/client";
import { useLocale } from "../../i18n";
import { TerminalIcon } from "../controlRoom/icons";
import "./TerminalOutput.css";

/** Fallback-опрос снапшота, когда поток недоступен (§9.1). */
const POLL_MS = 2_500;

/** Буфер отображения одного потока (байт текста) — большой объём не рисуется
 * целиком; вытесненное честно помечается (§9.2 «большой объём вывода»). */
export const MAX_STREAM_CHARS = 256 * 1024;

/** EcpConsoleTail с cursor-полями потока (§9.1, новые поля ядра). */
export interface EcpConsoleTailEx extends EcpConsoleTail {
  /** Последний sequence — продолжение подписки строго после него. */
  last_seq?: number;
  /** Первый sequence в replay-буфере ядра. */
  oldest_seq?: number;
  /** Чанки, вытесненные из replay-буфера ядра. */
  dropped_chunks?: number;
}

/** Событие потока консоли (`desktop://console-stream`, §9.1). */
export type ConsoleStreamEvent =
  | { kind: "chunk"; subscription_id: string; operation_id: string; stream: "stdout" | "stderr"; seq: number; text: string }
  | { kind: "dropped"; subscription_id: string; operation_id: string; from_seq: number; to_seq: number; dropped: number }
  | { kind: "done"; subscription_id: string; operation_id: string; exit_code: number | null; last_seq: number }
  | { kind: "reconnecting"; subscription_id: string; operation_id: string; attempt: number }
  | { kind: "error"; subscription_id: string; operation_id: string; message: string };

/** Потеря части вывода (честная пометка, §9.1). */
export interface OutputGap {
  fromSeq: number;
  toSeq: number;
  count: number;
}

/** Состояние секции Terminal Output (чистый reducer — тестируем без DOM). */
export interface TerminalStreamState {
  stdout: string;
  stderr: string;
  /** Потери вывода: показываются явно, не прячутся (§9.1). */
  gaps: OutputGap[];
  /** Ранний вывод, вытесненный буфером отображения (символов). */
  omittedChars: number;
  /** События жизненного цикла операции (§9.1) — отдельно от вывода. */
  lifecycle: "idle" | "running" | "reconnecting" | "done" | "error";
  exitCode: number | null;
  /** Финальный cursor потока (sequence последнего доставленного чанка). */
  lastSeq: number;
  /** Хвост усечён на стороне ядра (§6: честная пометка). */
  truncated: boolean;
  /** Чанки, вытесненные replay-буфером ядра (из snapshot). */
  droppedChunks: number;
  /** Попытка переподключения (для статуса). */
  reconnectAttempt: number;
  /** Консоли нет (операция уже вычищена) — «нет данных». */
  noData: boolean;
}

export function initialTerminalState(): TerminalStreamState {
  return {
    stdout: "",
    stderr: "",
    gaps: [],
    omittedChars: 0,
    lifecycle: "idle",
    exitCode: null,
    lastSeq: 0,
    truncated: false,
    droppedChunks: 0,
    reconnectAttempt: 0,
    noData: false,
  };
}

/** appendCapped дописывает текст с ограничением буфера: старое вытесняется
 * и честно считается (пометка «ранний вывод опущен»). */
function appendCapped(current: string, text: string): [string, number] {
  const merged = current + text;
  if (merged.length <= MAX_STREAM_CHARS) {
    return [merged, 0];
  }
  return [merged.slice(merged.length - MAX_STREAM_CHARS), merged.length - MAX_STREAM_CHARS];
}

/**
 * mergeConsoleTail — snapshot при открытии (§9.1): снапшот заменяет вывод
 * целиком (он авторитетен и включает вытесненное), cursor продолжения —
 * tail.last_seq. null — консоли нет («нет данных», §2.5).
 */
export function mergeConsoleTail(
  state: TerminalStreamState,
  tail: EcpConsoleTailEx | null | undefined,
): TerminalStreamState {
  if (tail == null) {
    return { ...initialTerminalState(), noData: true };
  }
  return {
    ...state,
    stdout: tail.stdout_tail ?? "",
    stderr: tail.stderr_tail ?? "",
    gaps: [],
    omittedChars: 0,
    lifecycle: tail.done === true ? "done" : "running",
    exitCode: tail.exit_code ?? null,
    lastSeq: typeof tail.last_seq === "number" ? tail.last_seq : state.lastSeq,
    truncated: tail.truncated === true,
    droppedChunks: typeof tail.dropped_chunks === "number" ? tail.dropped_chunks : 0,
    reconnectAttempt: 0,
    noData: false,
  };
}

/**
 * applyConsoleStreamEvent — одно событие потока (§9.1): данные вывода с
 * sequence, маркеры потери и жизненный цикл операции обрабатываются
 * раздельно; дубли (повторная доставка того же sequence) отбрасываются.
 */
export function applyConsoleStreamEvent(
  state: TerminalStreamState,
  event: ConsoleStreamEvent,
): TerminalStreamState {
  switch (event.kind) {
    case "chunk": {
      if (event.seq !== 0 && event.seq <= state.lastSeq) {
        // Дубль после переподключения — не дублируем вывод (§9.1).
        return state;
      }
      const target = event.stream === "stderr" ? state.stderr : state.stdout;
      const [merged, omitted] = appendCapped(target, event.text);
      return {
        ...state,
        stdout: event.stream === "stderr" ? state.stdout : merged,
        stderr: event.stream === "stderr" ? merged : state.stderr,
        omittedChars: state.omittedChars + omitted,
        lastSeq: event.seq !== 0 ? Math.max(state.lastSeq, event.seq) : state.lastSeq,
        lifecycle: state.lifecycle === "done" ? "done" : "running",
      };
    }
    case "dropped":
      return {
        ...state,
        gaps: [...state.gaps, { fromSeq: event.from_seq, toSeq: event.to_seq, count: event.dropped }],
        lastSeq: Math.max(state.lastSeq, event.to_seq),
      };
    case "done":
      return {
        ...state,
        lifecycle: "done",
        exitCode: event.exit_code,
        lastSeq: Math.max(state.lastSeq, event.last_seq),
      };
    case "reconnecting":
      return {
        ...state,
        lifecycle: "reconnecting",
        reconnectAttempt: event.attempt,
      };
    case "error":
      return { ...state, lifecycle: "error" };
    default:
      return state;
  }
}

export interface TerminalOutputProps {
  operationId: string;
  project?: string;
  /** Операция ещё идёт — вывод обновляется без перезагрузки (§22.6). */
  active: boolean;
}

/** Новые подписи локализуются на месте: словарь i18n не расширяется из этой
 * ветки, а §16 требует честных RU/EN подписей. */
const MESSAGES = {
  ru: {
    gap: (n: number) => `Пропуск вывода: ${n} фрагм.`,
    omitted: "Ранний вывод опущен (буфер отображения ограничен).",
    reconnecting: (n: number) => `Переподключение (попытка ${n})…`,
    streamUnavailable: "Поток недоступен — показан последний снапшот (fallback-опрос).",
  },
  en: {
    gap: (n: number) => `Output gap: ${n} chunks.`,
    omitted: "Earlier output dropped (display buffer is bounded).",
    reconnecting: (n: number) => `Reconnecting (attempt ${n})…`,
    streamUnavailable: "Stream unavailable — showing last snapshot (polling fallback).",
  },
};

export function TerminalOutput({ operationId, project, active }: TerminalOutputProps) {
  const { t, locale } = useLocale();
  const m = MESSAGES[locale];
  const [state, setState] = useState<TerminalStreamState>(initialTerminalState());
  const [loaded, setLoaded] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // streaming: "unknown" — пробуем поток, "on" — поток идёт, "off" — fallback.
  const [streaming, setStreaming] = useState<"unknown" | "on" | "off">("unknown");
  const subscriptionRef = useRef<string | null>(null);

  const load = useCallback(async () => {
    try {
      const next = await fetchConsoleTail(operationId, project);
      setState((prev) => mergeConsoleTail(prev, next as EcpConsoleTailEx | null));
      setLoaded(true);
      setError(null);
    } catch (failure) {
      setError(ecpErrorMessage(failure));
      setLoaded(true);
    }
  }, [operationId, project]);

  useEffect(() => {
    setState(initialTerminalState());
    setLoaded(false);
    setError(null);
    setStreaming("unknown");
    void load();
  }, [load]);

  // Потоковый Terminal Output (§9.1): подписка на desktop://console-stream,
  // продолжение с cursor снапшота (last_seq) — без дублей и потерь. Подписка
  // начинается после загрузки снапшота: cursor продолжения обязан быть
  // известен (иначе replay-хвост задублировал бы снапшот).
  useEffect(() => {
    if (!active || !loaded || state.lifecycle === "done") return;
    if (subscriptionRef.current !== null) return;
    const subscriptionId = `term:${operationId}:${Date.now()}`;
    let cancelled = false;
    let unlisten: (() => void) | undefined;
    void (async () => {
      try {
        const { listen } = await import("@tauri-apps/api/event");
        unlisten = await listen<ConsoleStreamEvent>("desktop://console-stream", (event) => {
          if (cancelled || event.payload.subscription_id !== subscriptionId) return;
          setState((prev) => applyConsoleStreamEvent(prev, event.payload));
          if (event.payload.kind === "error") {
            // Поток завершился ошибкой — честный fallback на опрос.
            subscriptionRef.current = null;
            setStreaming("off");
          }
        });
        await getDesktopClient().invoke("ecp_console_stream_start", {
          subscription_id: subscriptionId,
          operation_id: operationId,
          project,
          from_seq: state.lastSeq,
        });
        if (cancelled) return;
        subscriptionRef.current = subscriptionId;
        setStreaming("on");
      } catch {
        // Tauri недоступен (браузерный dev/mock) или команда не поддержана —
        // §9.1: polling остаётся fallback'ом.
        if (!cancelled) {
          subscriptionRef.current = null;
          setStreaming("off");
        }
      }
    })();
    return () => {
      cancelled = true;
      unlisten?.();
      if (subscriptionRef.current === subscriptionId) {
        subscriptionRef.current = null;
        void getDesktopClient()
          .invoke("ecp_console_stream_stop", { subscription_id: subscriptionId })
          .catch(() => undefined);
      }
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [active, operationId, project, loaded]);

  // Fallback-опрос (§9.1): только когда поток недоступен.
  useEffect(() => {
    if (!active || streaming === "on" || state.lifecycle === "done") return;
    const timer = globalThis.setInterval(() => void load(), POLL_MS);
    return () => globalThis.clearInterval(timer);
  }, [active, streaming, state.lifecycle, load]);

  const stdout = state.stdout;
  const stderr = state.stderr;
  const empty = loaded && stdout === "" && stderr === "" && state.gaps.length === 0;

  return (
    <section className="ecp-section">
      <h3>
        <TerminalIcon /> {t("ecp.live.terminal")}
        {state.lifecycle === "done" && (
          <span className="ecp-muted">
            {" "}
            {t("ecp.live.terminalExit", { code: state.exitCode ?? "—" })}
          </span>
        )}
      </h3>
      {error !== null && <p className="ecp-status ecp-status--error">{error}</p>}
      {!loaded && error === null && <p className="ecp-status">{t("ecp.loading")}</p>}
      {/* События жизненного цикла (§9.1) — отдельно от терминального вывода. */}
      {state.lifecycle === "reconnecting" && (
        <p className="ecp-terminal__lifecycle">{m.reconnecting(state.reconnectAttempt)}</p>
      )}
      {state.lifecycle === "error" && (
        <p className="ecp-terminal__lifecycle ecp-status--error">{m.streamUnavailable}</p>
      )}
      {empty && error === null && (
        <p className="ecp-section__empty">{t("ecp.live.noSectionData")}</p>
      )}
      {!empty && (
        <>
          {stdout !== "" && (
            <pre className="ecp-terminal" aria-label="stdout">
              {stdout}
            </pre>
          )}
          {stderr !== "" && (
            <pre className="ecp-terminal ecp-terminal--stderr" aria-label="stderr">
              {stderr}
            </pre>
          )}
          {/* Потери вывода показываются явно (§9.1 «отображение потери»). */}
          {state.gaps.map((gap) => (
            <p key={`${gap.fromSeq}-${gap.toSeq}`} className="ecp-terminal__gap">
              {m.gap(gap.count)}
            </p>
          ))}
          {state.omittedChars > 0 && <p className="ecp-terminal__gap">{m.omitted}</p>}
          {(state.truncated || state.droppedChunks > 0) && (
            <p className="ecp-status">{t("ecp.live.terminalTruncated")}</p>
          )}
        </>
      )}
    </section>
  );
}
