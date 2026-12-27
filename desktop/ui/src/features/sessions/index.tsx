/**
 * «Рабочие сессии» (§3.1) — главная страница Desktop после запуска.
 *
 * Это не каталог репозиториев и не список проектов, а список рабочих
 * контекстов, к которым человек быстро возвращается. На карточке только то,
 * что нужно для выбора: название, предмет работы, проект или сага, краткое
 * резюме последнего существенного изменения, требуется ли участие и когда
 * была активность. Никаких счётчиков репозиториев, диалогов и запусков.
 *
 * Закрепление и персональная позиция — личное дело (§2.2): они хранятся на
 * машине и не меняют рабочее место других участников команды.
 */

import { useCallback, useEffect, useMemo, useState } from "react";

import type { Project, SagaBrief, WorkSession } from "../../api/types";
import { Button, Card, EmptyState, Input, Spinner } from "../../design";
import { formatDue } from "../../design/format";
import { useLocale } from "../../i18n";
import { createWorkSession, listWorkSessions } from "./api";
import { searchSessions, suggestSessionTitle } from "./sessionsModel";
import { useWaitingState } from "../hitl/store";
import "./sessions.css";

export interface SessionsScreenProps {
  projects: Project[];
  sagas?: SagaBrief[];
  /** Открыть сессию в её рабочем пространстве (§3.3). */
  onOpenSession: (session: WorkSession) => void;
  /** Открыть центр активности — для элементов, требующих решения (§3.2). */
  onOpenActivity?: () => void;
}

export function SessionsScreen({
  projects,
  onOpenSession,
  onOpenActivity,
}: SessionsScreenProps) {
  const { t } = useLocale();
  const [sessions, setSessions] = useState<WorkSession[]>([]);
  // Очередь центра активности — единственный источник «требуется участие»
  // (§3.1, §3.2). Раньше экран ждал проп pendingRefs, который в приложении не
  // передавал никто, и индикатор не показывался никогда.
  const waiting = useWaitingState();
  const [query, setQuery] = useState("");
  const [showArchive, setShowArchive] = useState(false);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | undefined>();
  const [creating, setCreating] = useState(false);
  const [draftTitle, setDraftTitle] = useState("");
  const [draftDescription, setDraftDescription] = useState("");
  const [draftProject, setDraftProject] = useState("");
  // Имя, которое получит сессия, если человек не станет его вводить: показываем
  // его прямо в поле и под ним — название подбирается, а не требуется.
  const suggestedTitle = useMemo(
    () =>
      suggestSessionTitle({
        explicit: draftTitle,
        projectName: projects.find((project) => project.id === draftProject)?.name,
        now: new Date(),
      }),
    [draftTitle, draftProject, projects],
  );
  const [busy, setBusy] = useState(false);

  const reload = useCallback(async () => {
    try {
      const loaded = await listWorkSessions({ archived: showArchive });
      setSessions(loaded);
      setError(undefined);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  }, [showArchive]);

  useEffect(() => {
    void reload();
  }, [reload]);

  const visible = useMemo(() => searchSessions(sessions, query), [sessions, query]);
  // Поток управления фокусом (§3.2): не каталог сессий с закреплением и архивом
  // на каждой карточке, а ответ на вопрос «куда вернуться и что требует
  // внимания прямо сейчас».
  const continueSession = useMemo(() => {
    const candidates = visible.filter((session) => session.archived_at === undefined);
    const byActivity = [...candidates].sort(
      (a, b) => Date.parse(b.last_activity_at ?? b.updated_at ?? "") - Date.parse(a.last_activity_at ?? a.updated_at ?? ""),
    );
    return byActivity[0];
  }, [visible]);
  const otherSessions = useMemo(
    () => visible.filter((session) => session.id !== continueSession?.id && session.archived_at === undefined),
    [visible, continueSession],
  );
  // Требует решения — из очереди центра активности, единственного источника
  // этого состояния; решённые и отложенные в поток не попадают.
  const needsYou = useMemo(
    () => waiting.items.filter((item) => !item.resolved && item.deferred_until === undefined),
    [waiting.items],
  );

  const onCreate = useCallback(async () => {
    // Название не обязательно: если человек его не ввёл, сессия получает
    // подобранное имя. Раньше пустое поле было ошибкой — когнитивная
    // сложность вываливалась на человека до начала работы.
    const title = suggestSessionTitle({
      explicit: draftTitle,
      projectName: projects.find((project) => project.id === draftProject)?.name,
      now: new Date(),
    });
    setBusy(true);
    try {
      const created = await createWorkSession({
        title,
        description: draftDescription.trim(),
        projectId: draftProject,
      });
      setCreating(false);
      setDraftTitle("");
      setDraftDescription("");
      setDraftProject("");
      setError(undefined);
      await reload();
      onOpenSession(created);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }, [draftTitle, draftDescription, draftProject, projects, onOpenSession, reload]);

  if (loading) {
    return (
      <div className="screen sessions-screen">
        <Spinner label={t("sessions.loading")} />
      </div>
    );
  }

  return (
    <div className="screen sessions-screen">
      <div className="sessions-screen__bar">
        <h1>{t("nav.sessions")}</h1>
        <div className="sessions-screen__tools">
          <Input
            value={query}
            onValueChange={setQuery}
            placeholder={t("sessions.searchPlaceholder")}
            aria-label={t("sessions.searchPlaceholder")}
          />
          <Button variant="ghost" size="sm" onClick={() => setShowArchive((open) => !open)}>
            {showArchive ? t("sessions.showActive") : t("sessions.showArchive")}
          </Button>
          <Button variant="primary" onClick={() => setCreating((open) => !open)}>
            {t("sessions.create.open")}
          </Button>
        </div>
      </div>
      {error && <div className="error-banner">{error}</div>}

      {creating && (
        <Card className="session-create">
          <p className="muted">{t("sessions.create.hint")}</p>
          <Input
            value={draftTitle}
            onValueChange={setDraftTitle}
            placeholder={suggestedTitle}
            aria-label={t("sessions.create.titleLabel")}
          />
          <p className="muted session-create__suggest">{t("sessions.create.suggested", { title: suggestedTitle })}</p>
          <Input
            value={draftDescription}
            onValueChange={setDraftDescription}
            placeholder={t("sessions.create.descriptionPlaceholder")}
            aria-label={t("sessions.create.descriptionLabel")}
          />
          <div className="session-create__row">
            <select
              className="session-create__project"
              value={draftProject}
              onChange={(event) => setDraftProject(event.target.value)}
              aria-label={t("sessions.create.projectLabel")}
            >
              <option value="">{t("sessions.create.noProject")}</option>
              {projects.map((project) => (
                <option key={project.id} value={project.id}>
                  {project.name}
                </option>
              ))}
            </select>
            <Button onClick={() => void onCreate()} disabled={busy}>
              {t("sessions.create.submit")}
            </Button>
          </div>
        </Card>
      )}

      {showArchive ? (
        <ArchivedSessions sessions={visible} onOpenSession={onOpenSession} />
      ) : (
        <div className="focus-stream">
          {/* Продолжить работу: активная сессия — то, к чему человек
              возвращается. Это и есть управление фокусом, а не каталог. */}
          {continueSession !== undefined && (
            <section className="focus-stream__block">
              <h2 className="focus-stream__title">{t("sessions.focus.continue")}</h2>
              <button
                type="button"
                className="focus-item focus-item--primary"
                onClick={() => onOpenSession(continueSession)}
              >
                <span className="focus-item__main">
                  <span className="focus-item__name">{continueSession.title}</span>
                  <span className="focus-item__meta muted">
                    {t("sessions.lastActivity", {
                      time: formatDue(continueSession.last_activity_at ?? continueSession.updated_at ?? continueSession.created_at),
                    })}
                  </span>
                </span>
                <span className="focus-item__go" aria-hidden="true">
                  →
                </span>
              </button>
            </section>
          )}

          {/* Требует решения: то, что ждёт человека прямо сейчас — из очереди
              центра активности, единственного источника этого состояния. */}
          {needsYou.length > 0 && (
            <section className="focus-stream__block">
              <h2 className="focus-stream__title">{t("sessions.focus.needsYou")}</h2>
              {needsYou.slice(0, 5).map((item) => (
                <button
                  key={item.id}
                  type="button"
                  className="focus-item"
                  onClick={() => onOpenActivity?.()}
                  disabled={onOpenActivity === undefined}
                >
                  <span className="focus-item__main">
                    <span className="focus-item__name">{item.title}</span>
                    {item.detail !== undefined && <span className="focus-item__meta muted">{item.detail}</span>}
                  </span>
                  <span className="focus-item__go" aria-hidden="true">
                    →
                  </span>
                </button>
              ))}
              {needsYou.length > 5 && (
                <button type="button" className="focus-item focus-item--more" onClick={() => onOpenActivity?.()}>
                  <span className="focus-item__main">
                    <span className="focus-item__name muted">{t("sessions.focus.moreInActivity")}</span>
                  </span>
                </button>
              )}
            </section>
          )}

          {/* Остальные сессии — компактным потоком, а не карточками с
              закреплением и архивированием на каждой. */}
          {otherSessions.length > 0 && (
            <section className="focus-stream__block">
              <h2 className="focus-stream__title">{t("sessions.focus.otherSessions")}</h2>
              {otherSessions.map((session) => (
                <button
                  key={session.id}
                  type="button"
                  className="focus-item"
                  onClick={() => onOpenSession(session)}
                >
                  <span className="focus-item__main">
                    <span className="focus-item__name">{session.title}</span>
                    {session.last_change_summary !== undefined && session.last_change_summary !== "" && (
                      <span className="focus-item__meta muted">{session.last_change_summary}</span>
                    )}
                  </span>
                  <span className="focus-item__go" aria-hidden="true">
                    →
                  </span>
                </button>
              ))}
            </section>
          )}

          {continueSession === undefined && needsYou.length === 0 && otherSessions.length === 0 && (
            <EmptyState title={t("sessions.emptyTitle")} description={t("sessions.emptyHint")} />
          )}
        </div>
      )}
    </div>
  );
}

/** Архив остаётся доступным, но вторичным — это не рабочий поток. */
function ArchivedSessions({
  sessions,
  onOpenSession,
}: {
  sessions: WorkSession[];
  onOpenSession: (session: WorkSession) => void;
}) {
  const { t } = useLocale();
  if (sessions.length === 0) {
    return <EmptyState title={t("sessions.emptyArchiveTitle")} description={t("sessions.emptyArchiveHint")} />;
  }
  return (
    <div className="sessions-list">
      <h2 className="sessions-group">{t("sessions.recentGroup")}</h2>
      {sessions.map((session) => (
        <button key={session.id} type="button" className="focus-item" onClick={() => onOpenSession(session)}>
          <span className="focus-item__main">
            <span className="focus-item__name">{session.title}</span>
          </span>
          <span className="focus-item__go" aria-hidden="true">
            →
          </span>
        </button>
      ))}
    </div>
  );
}
