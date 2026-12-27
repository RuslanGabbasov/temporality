/**
 * Переключатель активной рабочей сессии в сайдбаре.
 *
 * Требование продукта: «потом он уже может начать новую сессию и это должно
 * быть самым заметным в интерфейсе и переключение сессий это ключевой UI
 * элемент». Поэтому сессия всегда на виду — рядом с проектом, а не спрятана
 * внутри раздела, — и «Новая сессия» вынесена отдельной заметной кнопкой.
 * Образец и поведение — как у ProjectSwitcher.
 */

import { useEffect, useRef, useState } from "react";

import type { WorkSession } from "../api/types";
import { Button, cx } from "../design";
import { useLocale } from "../i18n";
import { createWorkSession, listWorkSessions } from "../features/sessions/api";
import { suggestSessionTitle } from "../features/sessions/sessionsModel";
import { setActiveSession, useActiveSession } from "../features/sessions/activeSession";

export function SessionSwitcher({ onOpenSession }: { onOpenSession?: (session: WorkSession) => void }) {
  const { t } = useLocale();
  const { session, selectSession } = useActiveSession();
  const [open, setOpen] = useState(false);
  const [sessions, setSessions] = useState<WorkSession[]>([]);
  const rootRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    const onDown = (event: MouseEvent) => {
      if (rootRef.current !== null && !rootRef.current.contains(event.target as Node)) {
        setOpen(false);
      }
    };
    document.addEventListener("mousedown", onDown);
    return () => document.removeEventListener("mousedown", onDown);
  }, []);

  useEffect(() => {
    if (!open) return;
    void listWorkSessions({ archived: false })
      .then(setSessions)
      .catch(() => setSessions([]));
  }, [open]);

  const startNew = async (): Promise<void> => {
    const title = suggestSessionTitle({ now: new Date() });
    try {
      const created = await createWorkSession({ title });
      setActiveSession(created);
      setSessions((prev) => [created, ...prev]);
      setOpen(false);
      onOpenSession?.(created);
    } catch {
      // сервер недоступен — молча, работа не блокируется
    }
  };

  return (
    <div className="session-switcher" ref={rootRef}>
      <button
        type="button"
        className="session-switcher__button"
        aria-expanded={open}
        title={t("app.sessionSwitcher")}
        onClick={() => setOpen((value) => !value)}
      >
        <span className="session-switcher__dot" aria-hidden="true" />
        <span className="session-switcher__name">
          {session !== undefined ? session.title : t("app.noActiveSession")}
        </span>
      </button>
      {open && (
        <div className="session-switcher__menu">
          <ul className="session-switcher__list">
            {sessions.map((item) => (
              <li key={item.id}>
                <button
                  type="button"
                  className={cx("session-switcher__item", item.id === session?.id && "session-switcher__item--active")}
                  onClick={() => {
                    selectSession(item);
                    setOpen(false);
                    onOpenSession?.(item);
                  }}
                >
                  {item.title}
                </button>
              </li>
            ))}
            {sessions.length === 0 && <li className="session-switcher__empty">{t("app.noActiveSession")}</li>}
          </ul>
          <Button block size="sm" variant="primary" onClick={() => void startNew()}>
            {t("sessions.create.open")}
          </Button>
        </div>
      )}
    </div>
  );
}
