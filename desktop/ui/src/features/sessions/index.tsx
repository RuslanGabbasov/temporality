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
import { archiveWorkSession, createWorkSession, listWorkSessions } from "./api";
import {
  loadPinnedSessionIds,
  searchSessions,
  suggestSessionTitle,
  togglePinnedSession,
} from "./sessionsModel";
import { useWaitingState } from "../hitl/store";
import "./sessions.css";

/**
 * Сколько сессий показывать в «Других сессиях» сразу (§12.5, §19 ТЗ
 * next-ux-refactoring): «не допускать чрезмерно разреженного интерфейса, в котором
 * для просмотра небольшого объёма информации требуется постоянная прокрутка» и
 * «при увеличении количества параллельной работы интерфейс не должен
 * становиться пропорционально сложнее». Остальные раскрываются по требованию,
 * поиск по названию доступен всегда.
 */
const OTHER_SESSIONS_LIMIT = 5;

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
  // Сколько сессий показывать до «показать ещё» (§12.5, §19): при десятках
  // рабочих сессий главная не должна превращаться в бесконечный список.
  const [showAllSessions, setShowAllSessions] = useState(false);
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
  // Закрепление и архивирование (§5.3) — компактными действиями, а не кнопками
  // на пол-карточки. Закреплённые поднимаются в списке остальных сессий.
  const [pinnedIds, setPinnedIds] = useState<string[]>(() => loadPinnedSessionIds());

  const onPin = useCallback((session: WorkSession) => {
    setPinnedIds(togglePinnedSession(session.id));
  }, []);

  // Подзаголовок элемента потока (§5.2): описание, проект или сага, сводка
  // последнего существенного события и дата активности — без технических
  // счётчиков. Порядок — от самого характерного к общему.
  const sessionSubtitle = useCallback(
    (session: WorkSession): string => {
      const parts: string[] = [];
      if (session.last_change_summary !== undefined && session.last_change_summary !== "") {
        parts.push(session.last_change_summary);
      }
      if (session.description !== undefined && session.description !== "") {
        parts.push(session.description);
      }
      const project = projects.find((candidate) => candidate.id === session.project_id);
      if (project !== undefined) parts.push(project.name);
      if (session.last_activity_at !== undefined || session.updated_at !== undefined) {
        parts.push(
          t("sessions.lastActivity", {
            time: formatDue(session.last_activity_at ?? session.updated_at ?? ""),
          }),
        );
      }
      return parts.join(" · ");
    },
    [projects, t],
  );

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

  const onArchive = useCallback(
    async (session: WorkSession) => {
      try {
        await archiveWorkSession(session.id, true);
        setError(undefined);
        await reload();
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      }
    },
    [reload],
  );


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
  const otherSessions = useMemo(() => {
    const rest = visible.filter((session) => session.id !== continueSession?.id && session.archived_at === undefined);
    // Закреплённые поднимаются наверх (§5.3 «закрепление важных сессий»).
    return [...rest].sort((a, b) => Number(pinnedIds.includes(b.id)) - Number(pinnedIds.includes(a.id)));
  }, [visible, continueSession, pinnedIds]);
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
                  <span className="focus-item__meta muted">{sessionSubtitle(continueSession)}</span>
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

          {/* Остальные сессии — компактным потоком. §5.2 требует показывать
              название, описание, проект или сагу, сводку последнего
              существенного события, необходимость участия и дату активности;
              §5.3 — закрепление и архивирование. Действия спрятаны за иконками и
              не занимают место, пока не нужны. */}
          {otherSessions.length > 0 && (
            <section className="focus-stream__block">
              <h2 className="focus-stream__title">{t("sessions.focus.otherSessions")}</h2>
              {/* §12.5 и §19: при десятках рабочих сессий список не должен
                  превращаться в бесконечную простыню и заставлять скроллить
                  страницу. Показываются последние, остальные раскрываются по
                  требованию; поиск по названию доступен в шапке всегда. */}
              {(showAllSessions ? otherSessions : otherSessions.slice(0, OTHER_SESSIONS_LIMIT)).map((session) => (
                <div key={session.id} className="focus-item-row">
                  <button
                    type="button"
                    className="focus-item"
                    onClick={() => onOpenSession(session)}
                  >
                    <span className="focus-item__main">
                      <span className="focus-item__name">{session.title}</span>
                      <span className="focus-item__meta muted">{sessionSubtitle(session)}</span>
                    </span>
                    <span className="focus-item__go" aria-hidden="true">
                      →
                    </span>
                  </button>
                  <div className="focus-item__actions">
                    <button
                      type="button"
                      className="focus-item__action"
                      title={pinnedIds.includes(session.id) ? t("sessions.unpin") : t("sessions.pin")}
                      aria-label={pinnedIds.includes(session.id) ? t("sessions.unpin") : t("sessions.pin")}
                      aria-pressed={pinnedIds.includes(session.id)}
                      onClick={() => onPin(session)}
                    >
                      ★
                    </button>
                    <button
                      type="button"
                      className="focus-item__action"
                      title={t("sessions.archive")}
                      aria-label={t("sessions.archive")}
                      onClick={() => void onArchive(session)}
                    >
                      ⤓
                    </button>
                  </div>
                </div>
              ))}
              {!showAllSessions && otherSessions.length > OTHER_SESSIONS_LIMIT && (
                <button
                  type="button"
                  className="focus-item focus-item--more"
                  onClick={() => setShowAllSessions(true)}
                >
                  <span className="focus-item__main">
                    <span className="focus-item__name muted">
                      {t("sessions.focus.showMoreSessions", {
                        count: otherSessions.length - OTHER_SESSIONS_LIMIT,
                      })}
                    </span>
                  </span>
                </button>
              )}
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
