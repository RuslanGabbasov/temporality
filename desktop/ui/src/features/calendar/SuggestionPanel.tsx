/**
 * Панель предложений Supervisor (§4.5): карточки с rationale.
 * По умолчанию свёрнута в одну строку «Предложения Supervisor (N)» —
 * карточки раскрываются по клику.
 * Изменения, затрагивающие других участников (requires_authority),
 * требуют явного подтверждения — Supervisor не отменяет встречи сам.
 */

import { useState } from "react";

import type { PlanningSuggestion } from "../../api/types";
import { useLocale } from "../../i18n";
import type { MessageKey } from "../../i18n";

const KIND_LABELS: Record<string, MessageKey> = {
  move_task: "calendar.suggKind.move_task",
  rebalance: "calendar.suggKind.rebalance",
  delegate: "calendar.suggKind.delegate",
  priority: "calendar.suggKind.priority",
  overload: "calendar.suggKind.overload",
  reserve_focus: "calendar.suggKind.reserve_focus",
  reserve_time: "calendar.suggKind.reserve_time",
  negotiate_time: "calendar.suggKind.negotiate_time",
};

interface SuggestionPanelProps {
  suggestions: PlanningSuggestion[];
  /** Последнее применённое действие с пояснением. */
  note: { id: string; note: string } | null;
  onApply: (suggestion: PlanningSuggestion) => void;
  onDismiss: (suggestion: PlanningSuggestion) => void;
}

export function SuggestionPanel({ suggestions, note, onApply, onDismiss }: SuggestionPanelProps) {
  const { t } = useLocale();
  const [open, setOpen] = useState(false);
  const [confirmingId, setConfirmingId] = useState<string | null>(null);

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
                const kindLabel = KIND_LABELS[suggestion.kind] !== undefined ? t(KIND_LABELS[suggestion.kind]) : suggestion.kind;
                const confirming = confirmingId === suggestion.id;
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
