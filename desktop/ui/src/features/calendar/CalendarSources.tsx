/**
 * Multi-calendar (§4.3): объединение календарей с визуальным различием источников.
 * Включение/выключение источников фильтрует все представления.
 */

import type { CalendarSource } from "./sources";
import { useLocale } from "../../i18n";

interface CalendarSourcesProps {
  sources: CalendarSource[];
  visible: ReadonlySet<string> | null;
  onChange: (visible: Set<string> | null) => void;
}

export function CalendarSourcesList({ sources, visible, onChange }: CalendarSourcesProps) {
  const { t } = useLocale();
  const toggle = (id: string): void => {
    const next = visible === null ? new Set(sources.map((source) => source.id)) : new Set(visible);
    if (next.has(id)) {
      next.delete(id);
    } else {
      next.add(id);
    }
    onChange(next.size === sources.length ? null : next);
  };

  return (
    <section className="cal-sources" aria-label={t("calendar.calendars")}>
      <header className="cal-panel-header">
        <h3>{t("calendar.calendars")}</h3>
        {visible !== null && (
          <button type="button" className="cal-btn cal-btn--small" onClick={() => onChange(null)}>
            {t("calendar.all")}
          </button>
        )}
      </header>
      {sources.length === 0 ? (
        <p className="cal-empty">{t("calendar.sourcesEmpty")}</p>
      ) : (
        <ul className="cal-sources-list">
          {sources.map((source) => {
            const checked = visible === null || visible.has(source.id);
            return (
              <li key={source.id}>
                <label className="cal-source-row">
                  <input
                    type="checkbox"
                    checked={checked}
                    onChange={() => toggle(source.id)}
                    aria-label={t("calendar.calendarAria", { name: source.label })}
                  />
                  <span className="cal-source-dot" style={{ background: source.color }} aria-hidden="true" />
                  <span className="cal-source-label">
                    {source.label}
                    <small className="cal-source-system">
                      {source.system === "local" ? t("calendar.systemLocal") : source.system}
                    </small>
                  </span>
                  <span className="cal-source-count">{source.eventsCount + source.blocksCount}</span>
                </label>
              </li>
            );
          })}
        </ul>
      )}
    </section>
  );
}
