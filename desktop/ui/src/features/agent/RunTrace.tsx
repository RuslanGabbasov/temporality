/**
 * Компактный трейс рана (§6.2/§6.3): общий рендер для карточки фонового
 * рана и консоли рана в диалоге (вкладка беседы, web-desktop-parity §6.4).
 * Строки сворачиваются в секции «Ход N», поток знаний — одной сводкой.
 * Чистые помощники вынесены сюда из BackgroundRunsPanel — один язык трейса.
 */

import { useEffect, useRef, useState } from "react";

import type { AgentRunTraceEntry } from "../../api/types";
import { Icon, Markdown } from "../../design";
import { useLocale } from "../../i18n";
import { eventInfo } from "@temporality/ui-core";
import { ConsolePanel } from "./ConsolePanel";
import { ToolOutput } from "./ToolOutputView";
import { TracePreview, tracePreviewRequestOf } from "./TracePreview";

type Translate = ReturnType<typeof useLocale>["t"];

/**
 * Стабильный ключ шага трассы (§10.2): по нему переход из сообщения или ошибки
 * агента попадает на конкретный шаг, а не в начало большого журнала. Строится
 * из полей, которые есть в каждой записи — occurred_at и event.
 */
export function traceStepKey(entry: AgentRunTraceEntry): string {
  return `${entry.occurred_at}|${entry.event}`;
}

export function formatTraceTime(value: string | undefined, locale: string): string {
  if (!value) return "";
  return new Date(value).toLocaleString(locale, {
    hour: "2-digit",
    minute: "2-digit",
    day: "numeric",
    month: "short",
  });
}

export function formatTraceMs(ms: number, t: Translate): string {
  const seconds = Math.max(1, Math.round(ms / 1000));
  const minutes = Math.floor(seconds / 60);
  const rest = seconds % 60;
  if (minutes === 0) return t("agents.runs.durationSec", { seconds: rest });
  return t("agents.runs.durationMinSec", { minutes, seconds: rest });
}

// Человеческий заголовок строки трейса: тулзы — имя инструмента, модельные
// записи и итог — свои имена, остальное — локализованное имя из общего
// словаря событий (eventCatalog, тот же язык, что в веб-трейсе); последний
// фолбэк — сырой тип.
export function traceRowTitle(entry: AgentRunTraceEntry, t: Translate, locale: string): string {
  // Любое событие инструмента называется именем инструмента: в трассе
  // фонового рана человек ищет глазами именно его (shell, read_file), а не
  // тип события. `tool.started` здесь раньше не значился, и строка показывала
  // голое «tool.started» вместо имени команды. Без текста (имени) — не сырой
  // тип, а локализованное имя из словаря.
  if (entry.event.startsWith("tool.")) {
    const tool = `${entry.text ?? ""}`.trim();
    if (tool !== "") return tool;
  } else if (entry.event === "model.reasoning") {
    return t("agents.thinking");
  } else if (entry.event === "model.completed") {
    return t("agents.runs.traceResponse");
  } else if (entry.event === "agent.summary") {
    return t("agents.runs.answer");
  }
  const meta = eventInfo(entry.event);
  if (meta !== undefined) return meta[locale === "en" ? "en" : "ru"].title;
  return entry.event;
}

// События потока знаний/подсказок — в одну сводку, как в веб-трейсе.
function isKnowledgeEntry(entry: AgentRunTraceEntry): boolean {
  return entry.event.startsWith("hint.") || entry.event.startsWith("knowledge.");
}

// Свёртка трейса в секции (как foldTrace веба): записи одного хода —
// под шапкой «Ход N», поток знаний — одной сводкой в конце, старт/итог —
// отдельными строками.
type TraceSection =
  | { kind: "rows"; rows: AgentRunTraceEntry[] }
  | { kind: "turn"; turn: number; rows: AgentRunTraceEntry[] }
  | { kind: "knowledge"; rows: AgentRunTraceEntry[] };

export function foldTraceSections(trace: AgentRunTraceEntry[]): TraceSection[] {
  const sections: TraceSection[] = [];
  const knowledge: AgentRunTraceEntry[] = [];
  const pushRows = (row: AgentRunTraceEntry) => {
    const last = sections[sections.length - 1];
    if (last !== undefined && last.kind === "rows") last.rows.push(row);
    else sections.push({ kind: "rows", rows: [row] });
  };
  for (const entry of trace) {
    if (isKnowledgeEntry(entry)) {
      knowledge.push(entry);
      continue;
    }
    const turn = entry.turn ?? 0;
    if (turn > 0) {
      const last = sections[sections.length - 1];
      if (last !== undefined && last.kind === "turn" && last.turn === turn) last.rows.push(entry);
      else sections.push({ kind: "turn", turn, rows: [entry] });
      continue;
    }
    pushRows(entry);
  }
  if (knowledge.length > 0) sections.push({ kind: "knowledge", rows: knowledge });
  return sections;
}

// Сводка секции для шапки «Ход N» (как в вебе): число инструментов, токены,
// плоский текст промежуточного ответа (две строки в шапке — ходы скипаются
// глазами без раскрытия) и статус хода для точки: ошибка / идёт / готов.
export interface TraceSectionSummary {
  tools: number;
  tokens: number;
  preview: string;
  status: "running" | "error" | "done";
}

export function traceSectionSummary(rows: AgentRunTraceEntry[]): TraceSectionSummary {
  let tools = 0;
  let tokens = 0;
  let running = false;

  let failed = false;

  let preview = "";

  for (const row of rows) {

    if (row.event.startsWith("tool.")) tools += 1;

    tokens += row.tokens ?? 0;

    if (row.running) running = true;

    if (row.event === "tool.failed" || row.event === "tool.blocked") failed = true;
    // Превью — последний осмысленный текст хода: ответ модели или итог;
    // reasoning не годится — это не то, что агент говорит миру.
    if ((row.event === "model.completed" || row.event === "agent.summary") && row.detail) {
      preview = row.detail;
    }
  }
  const status: TraceSectionSummary["status"] = failed ? "error" : running ? "running" : "done";
  return { tools, tokens, preview: preview.replace(/\s+/g, " ").trim().slice(0, 320), status };
}

// Модификатор строки: тулза / ошибка / рамка рана (start и статусы — приглушённые).
export function traceRowClass(entry: AgentRunTraceEntry): string {
  if (entry.event === "tool.failed" || entry.event === "tool.blocked") return "runs-trace__row runs-trace__row--error";
  if (entry.event.startsWith("tool.")) return "runs-trace__row runs-trace__row--tool";
  if (entry.event.startsWith("run.")) return "runs-trace__row runs-trace__row--muted";
  return "runs-trace__row";
}

/** Список строк трейса со свёрткой по ходам; состояние раскрытия — внутри.
 *  truncated — журнал длиннее потолка: старые ходы выпали, показывает
 *  пометку вместо молчаливой потери начала. */
export function RunTraceList({
  trace,
  truncated = false,
  focusStepKey,
  project,
}: {
  trace: AgentRunTraceEntry[];
  truncated?: boolean;
  /**
   * Проект рана: им адресуются endpoint'ы превью картинок (trace_image,
   * storage_read_file). Без него превью не строится — строки остаются
   * раскрытыми только по телу вызова.
   */
  project?: string;
  /**
   * Шаг, на который нужно попасть (§10.2): переход из сообщения или ошибки
   * агента должен открывать конкретный шаг, а не начало большого журнала.
   * Ключ шага строится из occurred_at + event — они есть в каждой записи.
   */
  focusStepKey?: string;
}) {
  const { t, locale } = useLocale();
  const [expanded, setExpanded] = useState<Set<number>>(new Set());
  const [collapsedTurns, setCollapsedTurns] = useState<Set<string>>(new Set());
  const [knowledgeOpen, setKnowledgeOpen] = useState(false);
  const focusRef = useRef<HTMLLIElement | null>(null);

  // Переход к шагу (§10.2): раскрываем его и прокручиваем в поле зрения. Иначе
  // пользователь попадал в начало большого журнала и искал нужный шаг глазами.
  useEffect(() => {
    if (focusStepKey === undefined) return;
    const index = trace.findIndex((entry) => traceStepKey(entry) === focusStepKey);
    if (index < 0) return;
    setExpanded((prev) => {
      const next = new Set(prev);
      next.add(index);
      return next;
    });
    // Прокрутка после кадра: строка должна успеть раскрыться. В окружениях без
    // scrollIntoView (тесты, старые движки) подсветка работает и без прокрутки.
    const timer = setTimeout(() => {
      focusRef.current?.scrollIntoView?.({ behavior: "smooth", block: "center" });
    }, 60);
    return () => clearTimeout(timer);
  }, [focusStepKey, trace]);

  const toggleRow = (index: number) => {
    setExpanded((prev) => {
      const next = new Set(prev);
      if (next.has(index)) next.delete(index);
      else next.add(index);
      return next;
    });
  };

  const sections = foldTraceSections(trace);
  const turnCount = sections.reduce((sum, section) => (section.kind === "turn" ? sum + 1 : sum), 0);
  let cursor = 0;
  const renderRow = (entry: AgentRunTraceEntry) => {
    const index = cursor++;
    const body = entry.detail ?? "";
    // Раскрывается строка и по телу вызова, и по превью, и по живой консоли:
    // у run_command с operation_id тела может не быть — панель сама дотянется
    // до снапшота, и строка без операции была бы мёртвой.
    const expandable =
      body !== "" || tracePreviewRequestOf(entry) !== null || entry.operation_id !== undefined;
    const open = expandable && expanded.has(index);
    const isFocus = focusStepKey !== undefined && traceStepKey(entry) === focusStepKey;
    const classes = expandable
      ? `${traceRowClass(entry)} runs-trace__row--expandable${isFocus ? " runs-trace__row--focused" : ""}`
      : `${traceRowClass(entry)}${isFocus ? " runs-trace__row--focused" : ""}`;
    return (
      <li
        key={`${entry.occurred_at}-${index}`}
        className={classes}
        ref={isFocus ? focusRef : undefined}
        data-step-key={traceStepKey(entry)}
      >
        <button
          type="button"
          className="runs-trace__head"
          disabled={!expandable}
          aria-expanded={expandable ? open : undefined}
          onClick={() => toggleRow(index)}
        >
          <span className="runs-trace__time">{formatTraceTime(entry.occurred_at, locale)}</span>
          <span className="runs-trace__event">{traceRowTitle(entry, t, locale)}</span>
          {entry.text && !entry.event.startsWith("tool.") && (
            <span className="runs-trace__text">{entry.text}</span>
          )}
          {entry.tokens !== undefined && entry.tokens > 0 && (
            <span className="runs-trace__badge">{t("agents.runs.traceTokens", { count: entry.tokens })}</span>
          )}
          {entry.duration_ms !== undefined && entry.duration_ms > 0 && (
            <span className="runs-trace__badge">{formatTraceMs(entry.duration_ms, t)}</span>
          )}
          {entry.exit_code !== undefined && entry.exit_code !== 0 && (
            <span className="runs-trace__badge runs-trace__badge--error">exit {entry.exit_code}</span>
          )}
          {entry.running && (
            <span className="runs-trace__badge runs-trace__badge--live">{t("agents.runs.traceRunning")}</span>
          )}
          {expandable && (
            <Icon name={open ? "chevronDown" : "chevronRight"} size={13} className="runs-trace__chevron" />
          )}
        </button>
        {open && (
          <>
            {entry.operation_id !== undefined ? (
              /* У строки есть операция консоли: вывод живёт в панели (она сама
                 возьмёт detail фолбэком и подключит поток, пока строка live),
                 тело вызова дублировать не нужно. */
              <ConsolePanel entry={entry} project={project} />
            ) : (
              body !== "" &&
              (entry.markdown ? (
                <Markdown content={body} className="runs-trace__body" />
              ) : (
                /* Тело вызова инструмента — консоль, JSON или документ: каждое
                   показывается так, как это читается, а не серым текстом. */
                <ToolOutput text={body} />
              ))
            )}
            {/* Превью под телом (или вместо него): картинка, которую агент
                видел, и фрагмент записанного файла. */}
            <TracePreview project={project} entry={entry} />
          </>
        )}
      </li>
    );
  };
  return (
    <ul className="runs-trace">
      {truncated && (
        <li className="runs-trace__note">{t("agents.runs.traceTruncated", { count: turnCount })}</li>
      )}
      {sections.map((section) => {
        if (section.kind === "rows") return section.rows.map(renderRow);
        const key = section.kind === "turn" ? `turn-${section.turn}` : "knowledge";
        const open = section.kind === "turn" ? !collapsedTurns.has(key) : knowledgeOpen;
        const toggle = () => {
          if (section.kind === "turn") {
            setCollapsedTurns((prev) => {
              const next = new Set(prev);
              if (next.has(key)) next.delete(key);
              else next.add(key);
              return next;
            });
          } else {
            setKnowledgeOpen((value) => !value);
          }
        };
        const summary = section.kind === "turn" ? traceSectionSummary(section.rows) : null;
        return (
          <li key={key} className="runs-trace__group">
            <button
              type="button"
              className="runs-trace__group-head"
              aria-expanded={open}
              onClick={toggle}
            >
              <span className="runs-trace__group-title">
                {section.kind === "turn"
                  ? t("agents.runs.traceTurn", { turn: section.turn })
                  : t("agents.runs.traceKnowledge")}
              </span>
              {summary !== null && summary.tools > 0 && (
                <span className="runs-trace__group-tools"><Icon name="settings" size={13} /> {summary.tools}</span>
              )}
              {summary !== null && summary.tokens > 0 && (
                <span className="runs-trace__group-tokens">
                  {t("agents.runs.traceTokens", { count: summary.tokens })}
                </span>
              )}
              {summary !== null && summary.preview !== "" && (
                <span className="runs-trace__group-preview">{summary.preview}</span>
              )}
              {section.kind === "knowledge" ? (
                <span className="runs-trace__badge">
                  {t("agents.runs.traceHints", { count: section.rows.length })}
                </span>
              ) : (
                <span className="runs-trace__group-time">
                  {formatTraceTime(section.rows[0]?.occurred_at, locale)}
                </span>
              )}
              {summary !== null && (
                <span
                  className={`runs-trace__group-dot runs-trace__group-dot--${summary.status}`}
                  aria-hidden="true"
                />
              )}
              <Icon name={open ? "chevronDown" : "chevronRight"} size={13} className="runs-trace__chevron" />
            </button>
            {open && <ul className="runs-trace__group-body">{section.rows.map(renderRow)}</ul>}
          </li>
        );
      })}
    </ul>
  );
}
