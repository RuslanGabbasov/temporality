/**
 * Компактный трейс рана (§6.2/§6.3): общий рендер для карточки фонового
 * рана и консоли рана в диалоге (вкладка беседы, web-desktop-parity §6.4).
 * Строки сворачиваются в секции «Ход N», поток знаний — одной сводкой.
 * Чистые помощники вынесены сюда из BackgroundRunsPanel — один язык трейса.
 */

import { useState } from "react";

import type { AgentRunTraceEntry } from "../../api/types";
import { Markdown } from "../../design";
import { useLocale } from "../../i18n";
import { eventInfo } from "@temporality/ui-core";

type Translate = ReturnType<typeof useLocale>["t"];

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
  if (entry.event === "tool.running" || entry.event === "tool.completed" || entry.event === "tool.failed" || entry.event === "tool.blocked") {
    return `⚙ ${entry.text ?? ""}`.trim();
  }
  if (entry.event === "model.reasoning") return t("agents.thinking");
  if (entry.event === "model.completed") return t("agents.runs.traceResponse");
  if (entry.event === "agent.summary") return t("agents.runs.answer");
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

// Модификатор строки: тулза / ошибка / рамка рана (start и статусы — приглушённые).
export function traceRowClass(entry: AgentRunTraceEntry): string {
  if (entry.event === "tool.failed" || entry.event === "tool.blocked") return "runs-trace__row runs-trace__row--error";
  if (entry.event.startsWith("tool.")) return "runs-trace__row runs-trace__row--tool";
  if (entry.event.startsWith("run.")) return "runs-trace__row runs-trace__row--muted";
  return "runs-trace__row";
}

/** Список строк трейса со свёрткой по ходам; состояние раскрытия — внутри. */
export function RunTraceList({ trace }: { trace: AgentRunTraceEntry[] }) {
  const { t, locale } = useLocale();
  const [expanded, setExpanded] = useState<Set<number>>(new Set());
  const [collapsedTurns, setCollapsedTurns] = useState<Set<string>>(new Set());
  const [knowledgeOpen, setKnowledgeOpen] = useState(false);

  const toggleRow = (index: number) => {
    setExpanded((prev) => {
      const next = new Set(prev);
      if (next.has(index)) next.delete(index);
      else next.add(index);
      return next;
    });
  };

  const sections = foldTraceSections(trace);
  let cursor = 0;
  const renderRow = (entry: AgentRunTraceEntry) => {
    const index = cursor++;
    const body = entry.detail ?? "";
    const open = body !== "" && expanded.has(index);
    const expandable = body !== "";
    const classes = expandable
      ? `${traceRowClass(entry)} runs-trace__row--expandable`
      : traceRowClass(entry);
    return (
      <li key={`${entry.occurred_at}-${index}`} className={classes}>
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
            <span className="runs-trace__chevron" aria-hidden="true">{open ? "▾" : "▸"}</span>
          )}
        </button>
        {open &&
          (entry.markdown ? (
            <Markdown content={body} className="runs-trace__body" />
          ) : (
            <pre className="runs-trace__body runs-trace__body--raw">{body}</pre>
          ))}
      </li>
    );
  };
  return (
    <ul className="runs-trace">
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
        const tokens = section.rows.reduce((sum, row) => sum + (row.tokens ?? 0), 0);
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
              {section.kind === "knowledge" ? (
                <span className="runs-trace__badge">
                  {t("agents.runs.traceHints", { count: section.rows.length })}
                </span>
              ) : (
                tokens > 0 && (
                  <span className="runs-trace__badge">
                    {t("agents.runs.traceTokens", { count: tokens })}
                  </span>
                )
              )}
              <span className="runs-trace__chevron" aria-hidden="true">{open ? "▾" : "▸"}</span>
            </button>
            {open && <ul className="runs-trace__group-body">{section.rows.map(renderRow)}</ul>}
          </li>
        );
      })}
    </ul>
  );
}
