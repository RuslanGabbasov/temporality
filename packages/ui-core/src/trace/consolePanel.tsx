/**
 * Живая панель консоли операции (run_command) — общий для web и desktop.
 * Один смерженный поток stdout/stderr (строки stderr с оттенком ошибки),
 * однострочный статус сверху, кнопка копирования; вкладок и стопок подсказок
 * нет — вывод и есть интерфейс.
 *
 * Здесь вся механика: снапшот хвоста → подписка на поток → ретраи 404 →
 * «вывод потерян» → журнальная копия, пауза на скрытой вкладке, автоследование
 * за хвостом. Транспорт, подписи и буфер обмена приходят с платформы — у неё
 * своя сеть, свой язык и свои токены темы (`--console-*`).
 *
 * Бюджет (NFR-9): ровно одна подписка на раскрытую строку — создаётся при
 * раскрытии, гасится сворачиванием/размонтированием/сменой рана/скрытой
 * вкладкой одним AbortController.
 */

import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";

import { ansiSegmentColor, parseAnsiSegments, stripAnsi, type AnsiSegment } from "./ansi";
import {
  applyConsoleFrame,
  consoleURI,
  shouldAutoScroll,
  type ConsoleFrame,
  type ConsoleState,
  type ConsoleTransport,
} from "./console";

export interface ConsolePanelLabels {
  /** «в эфире» — поток идёт. */
  live: string;
  /** Вывод не восстановился (воркер перезапустился). */
  lost: string;
  /** Завершено с кодом выхода. */
  exited: (code: number) => string;
  /** Восстановлено из журнала. */
  savedCopy: string;
  /** Ждём первый чанк. */
  waiting: string;
  /** Пустой вывод. */
  empty: string;
  /** Подсказка при потерянном выводе. */
  lostHint: string;
  /** Кнопка копирования (tooltip). */
  copy: string;
  /** Кнопка возврата к хвосту. */
  toTail: string;
}

export interface ConsolePanelProps {
  operationId: string;
  /** Ран, под которым живёт операция: консоль адресуется проектом. */
  project: string;
  /** Ран этой операции: когда буфера в памяти ядра нет, вывод достаётся из
   *  журнала (tool.completed несёт до 1 КБ хвоста). */
  runId?: string;
  /** Истина, пока tool.completed/tool.failed не пришёл в трассу: этим
   *  воротами открывается подписка на поток (NFR-9: одна подписка на живую
   *  раскрытую строку). */
  live: boolean;
  transport: ConsoleTransport;
  labels: ConsolePanelLabels;
  /** Кнопка «копировать»: буфер обмена у каждой платформы свой. */
  onCopy: (text: string) => void;
  /** §8/NFR-9: отдать владельцу готовое состояние — текстовый поиск трассы
   *  работает ровно по загруженным буферам и ничего не дёргает сам. */
  onStateLoaded?: (state: ConsoleState) => void;
  className?: string;
  /** Слот справа в шапке (пока панель его не просит — пусто). */
  children?: ReactNode;
}

export function ConsolePanel({
  operationId,
  project,
  runId,
  live,
  transport,
  labels,
  onCopy,
  onStateLoaded,
  className,
  children,
}: ConsolePanelProps) {
  const [state, setState] = useState<ConsoleState | null>(null);
  const [savedOutput, setSavedOutput] = useState<string | null>(null);
  const [lostOutput, setLostOutput] = useState(false);
  const [copied, setCopied] = useState(false);
  const [followPaused, setFollowPaused] = useState(false);
  const scrollRef = useRef<HTMLDivElement | null>(null);
  const abortRef = useRef<AbortController | null>(null);
  const retryRef = useRef<number | null>(null);
  const missesRef = useRef(0);
  const lastOpRef = useRef("");
  // Ссылка на свежий транспорт: эффект зависит от ключей операции, а не от
  // идентичности объекта — иначе платформа, строящая transport на каждом
  // рендере, получила бы бесконечный цикл переподключений.
  const transportRef = useRef(transport);
  transportRef.current = transport;

  const stop = useCallback(() => {
    abortRef.current?.abort();
    abortRef.current = null;
    if (retryRef.current !== null) {
      window.clearTimeout(retryRef.current);
      retryRef.current = null;
    }
  }, []);

  const applyFrame = useCallback((frame: ConsoleFrame) => {
    setState((previous) => applyConsoleFrame(previous, frame));
  }, []);

  useEffect(() => {
    if (!state || !onStateLoaded) return;
    onStateLoaded(state);
  }, [state, onStateLoaded]);

  const [visibleTick, setVisibleTick] = useState(0);

  useEffect(() => {
    if (!operationId) return;
    if (document.hidden) return;
    // Счётчик промахов обнуляется ТОЛЬКО при смене операции: перезапуск по
    // тику 404-ретрая снова прогоняет этот эффект, и сброс там возвращал
    // счётчик к 1 — состояние «потеряно» никогда не включалось (вечное
    // «Ожидание вывода…» у консоли после перезапуска).
    if (lastOpRef.current !== operationId) {
      lastOpRef.current = operationId;
      missesRef.current = 0;
      setLostOutput(false);
      setSavedOutput(null);
    }
    stop();
    const controller = new AbortController();
    abortRef.current = controller;
    transportRef.current
      .loadTail(operationId, project, controller.signal)
      .then((tail) => {
        if (controller.signal.aborted) return;
        missesRef.current = 0;
        setState(tail);
        if (!live || tail.done) return;
        transportRef.current.subscribe(operationId, project, applyFrame, controller.signal, { tail: true });
      })
      .catch((failure: unknown) => {
        if (controller.signal.aborted) return;
        const message = failure instanceof Error ? failure.message : String(failure);
        // 404 на ЖИВОМ ране — ожидание до первого чанка (и сразу после
        // перезапуска, сглотнувшего буферы): короткий ретрай вместо
        // немедленного «консоль мертва». После нескольких промахов подряд
        // панель перестаёт притворяться, что ждёт: трубка вывода жила в
        // старом воркере — код выхода всё равно придёт в уведомлении.
        // Ретраи продолжаются молча.
        if (live && message.includes("404")) {
          missesRef.current += 1;
          if (missesRef.current >= 3) setLostOutput(true);
          retryRef.current = window.setTimeout(() => setVisibleTick((value) => value + 1), 2000);
          return;
        }
        const recover = transportRef.current.recoverSaved;
        if (runId && !document.hidden && recover !== undefined) {
          void recover(runId, operationId, project, controller.signal)
            .then((saved) => {
              if (controller.signal.aborted || !saved) return;
              setSavedOutput(saved);
            })
            .catch(() => {
              /* и журнальной копии нет — показываем спокойное пустое состояние */
            });
        }
      });
    return stop;
  }, [operationId, project, live, runId, applyFrame, stop, visibleTick]);

  useEffect(() => {
    const onChange = () => {
      if (document.hidden) {
        stop();
      } else {
        setVisibleTick((tick) => tick + 1);
      }
    };
    document.addEventListener("visibilitychange", onChange);
    return () => document.removeEventListener("visibilitychange", onChange);
  }, [stop]);

  // Один смерженный поток: stdout и stderr идут по мере появления; строки
  // stderr получают оттенок ошибки. ANSI-экранирования остаются в тексте —
  // на рендере они становятся цветными сегментами, а копирование снимает их.
  const merged = useMemo(() => {
    const out: Array<{ text: string; stream: "stdout" | "stderr" }> = [];
    const push = (text: string | undefined, stream: "stdout" | "stderr") => {
      if (!text) return;
      for (const line of text.split("\n")) out.push({ text: line, stream });
    };
    push(state?.stdout.text, "stdout");
    push(state?.stderr.text, "stderr");
    if (out.length > 0 && out[out.length - 1].text === "") out.pop();
    return out;
  }, [state?.stdout.text, state?.stderr.text]);

  // Автоследование: прокрутка к последней строке на каждое изменение, пока
  // читатель не отмотал вверх (followPaused).
  const shown = savedOutput !== null
    ? stripAnsi(savedOutput)
    : stripAnsi(merged.map((line) => line.text).join("\n"));

  useEffect(() => {
    if (followPaused) return;
    const node = scrollRef.current;
    if (!node) return;
    node.scrollTop = node.scrollHeight;
  }, [shown, followPaused]);

  const streamLive = live && !state?.done && !savedOutput;
  const hasContent = shown.length > 0;
  const copyAll = useCallback(() => {
    onCopy(shown);
    setCopied(true);
    window.setTimeout(() => setCopied(false), 1500);
  }, [shown, onCopy]);

  if (!operationId) return null;

  /** ANSI-aware рендер строки: SGR-цвета становятся цветом span'а, stderr
   *  держит свой отттенок там, где последовательность цвета не задала.
   *  Сегмент несёт имя палитры — ansiSegmentColor резолвит его (сначала rgb,
   *  затем палитра платформы). */
  function renderSegments(text: string, fallbackColor?: string): ReactNode {
    const segments = parseAnsiSegments(text);
    if (segments.length === 0) return " ";
    return segments.map((segment: AnsiSegment, index: number) => (
      <span
        key={index}
        style={{
          color: ansiSegmentColor(segment) ?? fallbackColor,
          fontWeight: segment.bold === true ? 600 : undefined,
        }}
      >
        {segment.text}
      </span>
    ));
  }

  function renderAnsiLines(text: string): ReactNode {
    const lines = text.split("\n");
    if (lines.length > 1 && lines[lines.length - 1] === "") lines.pop();
    return lines.map((line, index) => <div key={index}>{renderSegments(line) || " "}</div>);
  }

  const classes = className === undefined ? "console-panel" : `console-panel ${className}`;

  return (
    <div className={classes}>
      {/* Однострочный статус: живая точка / код выхода, пометка копии,
          действие копирования. Всё остальное было шумом. */}
      <div className="console-panel__head">
        {streamLive && !lostOutput ? (
          <span className="console-panel__status console-panel__status--live">⌁ {labels.live}</span>
        ) : lostOutput ? (
          <span className="console-panel__status console-panel__status--lost">␥ {labels.lost}</span>
        ) : state?.done ? (
          <span
            className={`console-panel__status ${
              state.exitCode ? "console-panel__status--fail" : "console-panel__status--ok"
            }`}
          >
            {labels.exited(state.exitCode ?? 0)}
          </span>
        ) : savedOutput !== null ? (
          <span className="console-panel__status console-panel__status--saved">{labels.savedCopy}</span>
        ) : (
          <span className="console-panel__status console-panel__status--uri">
            console://{consoleURI(operationId).replace("console://", "")}
          </span>
        )}
        <span className="console-panel__spacer" />
        {children}
        {hasContent && (
          <button
            type="button"
            className={`console-panel__copy${copied ? " console-panel__copy--done" : ""}`}
            title={labels.copy}
            onClick={copyAll}
          >
            {copied ? "✓" : "⧉"}
          </button>
        )}
      </div>
      <div
        ref={scrollRef}
        className="console-panel__body"
        onScroll={() => {
          const node = scrollRef.current;
          if (!node) return;
          setFollowPaused(!shouldAutoScroll(node.scrollHeight - node.scrollTop - node.clientHeight));
        }}
        role="log"
        aria-live={streamLive ? "polite" : "off"}
      >
        {!hasContent ? (
          <span className="console-panel__empty">
            {lostOutput
              ? labels.lostHint
              : streamLive
                ? labels.waiting
                : labels.empty}
          </span>
        ) : savedOutput !== null ? (
          renderAnsiLines(shown)
        ) : (
          merged.map((line, index) => (
            <div
              key={index}
              className={`console-panel__line${line.stream === "stderr" ? " console-panel__line--error" : ""}`}
            >
              {renderSegments(line.text, line.stream === "stderr" ? "var(--console-fail, #f7768e)" : undefined)}
            </div>
          ))
        )}
      </div>
      {followPaused && (
        <button
          type="button"
          className="console-panel__tail"
          onClick={() => {
            setFollowPaused(false);
            const node = scrollRef.current;
            if (node) node.scrollTop = node.scrollHeight;
          }}
        >
          ↓ {labels.toTail}
        </button>
      )}
    </div>
  );
}
