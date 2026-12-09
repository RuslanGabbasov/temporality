/**
 * Панель предложений Supervisor (§4.5): карточки с rationale.
 * По умолчанию свёрнута в одну строку «Предложения Supervisor (N)» —
 * карточки раскрываются по клику.
 * Изменения, затрагивающие других участников (requires_authority),
 * требуют явного подтверждения — Supervisor не отменяет встречи сам.
 */

import { useMemo, useState } from "react";

import type { CalendarEvent, PlanningSuggestion, Task, TimeBlock } from "../../api/types";
import { useLocale } from "../../i18n";
import type { MessageKey } from "../../i18n";

const KIND_LABELS: Record<string, MessageKey> = {
  move_task: "calendar.suggKind.move_task",
  replan_day: "calendar.suggKind.replan_day",
  rebalance: "calendar.suggKind.rebalance",
  reduce_commitments: "calendar.suggKind.reduce_commitments",
  delegate: "calendar.suggKind.delegate",
  ask_colleague: "calendar.suggKind.ask_colleague",
  change_priority: "calendar.suggKind.change_priority",
  priority: "calendar.suggKind.priority",
  overload: "calendar.suggKind.overload",
  reserve_focus: "calendar.suggKind.reserve_focus",
  reserve_time: "calendar.suggKind.reserve_time",
  negotiate_time: "calendar.suggKind.negotiate_time",
};

interface SuggestionPanelProps {
  suggestions: PlanningSuggestion[];
  /** Задачи/блоки/события — для разрешения target_ids в названия. */
  tasks: Task[];
  blocks: TimeBlock[];
  events: CalendarEvent[];
  /** Последнее применённое действие с пояснением. */
  note: { id: string; note: string } | null;
  onApply: (suggestion: PlanningSuggestion) => void;
  onDismiss: (suggestion: PlanningSuggestion) => void;
  /** Перейти к задаче в лотке «Задачи». */
  onOpenTask?: (taskId: string) => void;
}

interface SuggestionTarget {
  id: string;
  title: string;
  kind: "task" | "block" | "event";
}

export function SuggestionPanel({ suggestions, tasks, blocks, events, note, onApply, onDismiss, onOpenTask }: SuggestionPanelProps) {
  const { t } = useLocale();
  const [open, setOpen] = useState(false);
  const [confirmingId, setConfirmingId] = useState<string | null>(null);

  // target_ids → названия: карточка должна ясно называть, о чём она пишет.
  const targetById = useMemo(() => {
    const map = new Map<string, SuggestionTarget>();
    for (const task of tasks) map.set(task.id, { id: task.id, title: task.title, kind: "task" });
    for (const block of blocks) map.set(block.id, { id: block.id, title: block.title, kind: "block" });
    for (const event of events) map.set(event.id, { id: event.id, title: event.title, kind: "event" });
    return map;
  }, [tasks, blocks, events]);

  return (
    <section className="cal-suggestions" aria-label={t("calendar.supervisorSuggestions")}>
      <button
        type="button"
        className="cal-collapse-toggle"
        aria-expanded={open}
        aria-label={t("calendar.suggestionsToggle")}
        onClick={() => setOpen((value) => !value)}
      >
        <span className="cal-collapse-title">
          <span className="cal-collapse-caret" aria-hidden="true">{open ? "▾" : "▸"}</span>
          {t("calendar.supervisorSuggestions")}
        </span>
        <span className="cal-panel-count">{suggestions.length}</span>
      </button>
      {open && (
        <>
          {note && (
            <p className="cal-suggestion-note" role="status">
              {note.note}
            </p>
          )}
          {suggestions.length === 0 ? (
            <p className="cal-empty">{t("calendar.noSuggestions")}</p>
          ) : (
            <ul className="cal-suggestion-list">
              {suggestions.map((suggestion) => {
                const kindLabel =
                  KIND_LABELS[suggestion.kind] !== undefined
                    ? t(KIND_LABELS[suggestion.kind])
                    : suggestion.kind.replace(/_/g, " ");
                const confirming = confirmingId === suggestion.id;
                const targets = suggestion.target_ids
                  .map((id) => targetById.get(id))
                  .filter((target): target is SuggestionTarget => target !== undefined);
                return (
                  <li key={suggestion.id} className="cal-suggestion-card">
                    <div className="cal-suggestion-top">
                      <span className="cal-suggestion-kind">{kindLabel}</span>
                      {suggestion.requires_authority && (
                        <span className="cal-badge cal-badge--authority" title={t("common.affectsOthers")}>
                          {t("calendar.authorityBadge")}
                        </span>
                      )}
                    </div>
                    {targets.length > 0 && (
                      <div className="cal-suggestion-targets">
                        {targets.map((target) => {
                          const label =
                            target.kind === "task"
                              ? t("calendar.suggTargetTask", { title: target.title })
                              : target.kind === "block"
                                ? t("calendar.suggTargetBlock", { title: target.title })
                                : t("calendar.suggTargetEvent", { title: target.title });
                          return target.kind === "task" && onOpenTask ? (
                            <button
                              key={target.id}
                              type="button"
                              className="cal-suggestion-target cal-suggestion-target--link"
                              title={t("calendar.suggJumpToTask")}
                              onClick={() => onOpenTask(target.id)}
                            >
                              {label}
                            </button>
                          ) : (
                            <span key={target.id} className="cal-suggestion-target">
                              {label}
                            </span>
                          );
                        })}
                      </div>
                    )}
                    <p className="cal-suggestion-summary">{suggestion.summary}</p>
                    {suggestion.rationale && <p className="cal-suggestion-rationale">{suggestion.rationale}</p>}
                    {confirming ? (
                      <div className="cal-suggestion-confirm">
                        <p>
                          {t("calendar.suggConfirmNote")}
                        </p>
                        <div className="cal-suggestion-actions">
                          <button
                            type="button"
                            className="cal-btn cal-btn--primary"
                            onClick={() => {
                              setConfirmingId(null);
                              onApply(suggestion);
                            }}
                          >
                            {t("common.confirm")}
                          </button>
                          <button type="button" className="cal-btn" onClick={() => setConfirmingId(null)}>
                            {t("common.cancel")}
                          </button>
                        </div>
                      </div>
                    ) : (
                      <div className="cal-suggestion-actions">
                        <button
                          type="button"
                          className="cal-btn cal-btn--primary"
                          onClick={() => {
                            if (suggestion.requires_authority) {
                              setConfirmingId(suggestion.id);
                            } else {
                              onApply(suggestion);
                            }
                          }}
                        >
                          {t("common.apply")}
                        </button>
                        <button type="button" className="cal-btn" onClick={() => onDismiss(suggestion)}>
                          {t("common.skip")}
                        </button>
                      </div>
                    )}
                  </li>
                );
              })}
            </ul>
          )}
        </>
      )}
    </section>
  );
}
