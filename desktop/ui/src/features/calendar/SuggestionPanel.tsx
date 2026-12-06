/**
 * Панель предложений Supervisor (§4.5): карточки с rationale.
 * Изменения, затрагивающие других участников (requires_authority),
 * требуют явного подтверждения — Supervisor не отменяет встречи сам.
 */

import { useState } from "react";

import type { PlanningSuggestion } from "../../api/types";

const KIND_LABELS: Record<string, string> = {
  move_task: "Перенос задачи",
  rebalance: "Перераспределение времени",
  delegate: "Делегирование",
  priority: "Приоритеты",
  overload: "Перегрузка",
  reserve_focus: "Резерв времени",
  reserve_time: "Резерв времени",
  negotiate_time: "Согласование времени",
};

interface SuggestionPanelProps {
  suggestions: PlanningSuggestion[];
  /** Последнее применённое действие с пояснением. */
  note: { id: string; note: string } | null;
  onApply: (suggestion: PlanningSuggestion) => void;
  onDismiss: (suggestion: PlanningSuggestion) => void;
}

export function SuggestionPanel({ suggestions, note, onApply, onDismiss }: SuggestionPanelProps) {
  const [confirmingId, setConfirmingId] = useState<string | null>(null);

  return (
    <section className="cal-suggestions" aria-label="Предложения Supervisor">
      <header className="cal-panel-header">
        <h3>Предложения Supervisor</h3>
        <span className="cal-panel-count">{suggestions.length}</span>
      </header>
      {note && (
        <p className="cal-suggestion-note" role="status">
          {note.note}
        </p>
      )}
      {suggestions.length === 0 ? (
        <p className="cal-empty">Предложений нет — расписание сбалансировано.</p>
      ) : (
        <ul className="cal-suggestion-list">
          {suggestions.map((suggestion) => {
            const kindLabel = KIND_LABELS[suggestion.kind] ?? suggestion.kind;
            const confirming = confirmingId === suggestion.id;
            return (
              <li key={suggestion.id} className="cal-suggestion-card">
                <div className="cal-suggestion-top">
                  <span className="cal-suggestion-kind">{kindLabel}</span>
                  {suggestion.requires_authority && (
                    <span className="cal-badge cal-badge--authority" title="Изменение затрагивает других участников">
                      полномочия
                    </span>
                  )}
                </div>
                <p className="cal-suggestion-summary">{suggestion.summary}</p>
                {suggestion.rationale && <p className="cal-suggestion-rationale">{suggestion.rationale}</p>}
                {confirming ? (
                  <div className="cal-suggestion-confirm">
                    <p>
                      Действие затрагивает других участников. Изменение календаря или договорённостей
                      применяется только с вашего явного подтверждения.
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
                        Подтвердить
                      </button>
                      <button type="button" className="cal-btn" onClick={() => setConfirmingId(null)}>
                        Отмена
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
                      Применить
                    </button>
                    <button type="button" className="cal-btn" onClick={() => onDismiss(suggestion)}>
                      Пропустить
                    </button>
                  </div>
                )}
              </li>
            );
          })}
        </ul>
      )}
    </section>
  );
}
