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
import { Badge, Button, Card, EmptyState, Input, Spinner, Tooltip } from "../../design";
import { formatDue } from "../../design/format";
import type { MessageKey } from "../../i18n";
import { useLocale } from "../../i18n";
import {
  archiveWorkSession,
  createWorkSession,
  listWorkSessions,
} from "./api";
import {
  loadPinnedSessionIds,
  pendingRefsFromItems,
  searchSessions,
  sessionCardView,
  sessionNeedsHuman,
  splitSessions,
  togglePinnedSession,
  validateSessionDraft,
} from "./sessionsModel";
import { useWaitingState } from "../hitl/store";
import "./sessions.css";

export interface SessionsScreenProps {
  projects: Project[];
  sagas?: SagaBrief[];
  /**
   * Явные ссылки ожидающих участие — для тестов и внешних источников. В
   * приложении не передаются: экран берёт их из очереди центра активности
   * (`useWaitingState`), которая и есть единственный источник этого состояния.
   */
  pendingRefs?: { dialogIds?: string[]; runIds?: string[]; sessionIds?: string[] };
  /** Открыть сессию в её рабочем пространстве (§3.3). */
  onOpenSession: (session: WorkSession) => void;
}

export function SessionsScreen({ projects, sagas = [], pendingRefs, onOpenSession }: SessionsScreenProps) {
  const { t } = useLocale();
  const [sessions, setSessions] = useState<WorkSession[]>([]);
  // Очередь центра активности — единственный источник «требуется участие»
  // (§3.1, §3.2). Раньше экран ждал проп pendingRefs, который в приложении не
  // передавал никто, и индикатор не показывался никогда.
  const waiting = useWaitingState();
  const livePendingRefs = useMemo(
    () => pendingRefs ?? pendingRefsFromItems(waiting.items),
    [pendingRefs, waiting.items],
  );
  const [pinnedIds, setPinnedIds] = useState<string[]>(() => loadPinnedSessionIds());
  const [query, setQuery] = useState("");
  const [showArchive, setShowArchive] = useState(false);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | undefined>();
  const [creating, setCreating] = useState(false);
  const [draftTitle, setDraftTitle] = useState("");
  const [draftDescription, setDraftDescription] = useState("");
  const [draftProject, setDraftProject] = useState("");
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

  const projectName = useCallback(
    (projectId: string | undefined): string | undefined =>
      projectId === undefined || projectId === "" ? undefined : projects.find((p) => p.id === projectId)?.name ?? projectId,
    [projects],
  );

  const sagaTitle = useCallback(
    (sagaId: string | undefined): string | undefined =>
      sagaId === undefined || sagaId === "" ? undefined : sagas.find((s) => s.saga_id === sagaId)?.title ?? sagaId,
    [sagas],
  );

  const visible = useMemo(() => searchSessions(sessions, query), [sessions, query]);
  const split = useMemo(
    () => splitSessions(visible, pinnedIds, showArchive),
    [visible, pinnedIds, showArchive],
  );

  const onCreate = useCallback(async () => {
    const validation = validateSessionDraft({ title: draftTitle });
    if (!validation.ok) {
      setError(t((validation.messageKey ?? "sessions.create.titleRequired") as MessageKey));
      return;
    }
    setBusy(true);
    try {
      const created = await createWorkSession({
        title: draftTitle.trim(),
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
  }, [draftTitle, draftDescription, draftProject, onOpenSession, reload, t]);

  const onArchive = useCallback(
    async (session: WorkSession, archived: boolean) => {
      try {
        await archiveWorkSession(session.id, archived);
        setError(undefined);
        await reload();
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      }
    },
    [reload],
  );

  const onPin = useCallback((session: WorkSession) => {
    setPinnedIds(togglePinnedSession(session.id));
  }, []);

  if (loading) {
    return (
      <div className="screen sessions-screen">
        <Spinner label={t("sessions.loading")} />
      </div>
    );
  }

  const renderSession = (session: WorkSession) => {
    const view = sessionCardView(session, {
      projectName: projectName(session.project_id),
      sagaTitle: sagaTitle(session.saga_id),
      needsHuman: sessionNeedsHuman(session, livePendingRefs),
    });
    const pinned = pinnedIds.includes(session.id);
    return (
      <Card
        key={session.id}
        className="session-card"
        title={view.title}
        subtitle={view.description}
        onClick={() => onOpenSession(session)}
      >
        <div className="session-card__meta">
          {view.context !== undefined && <Badge tone="info">{view.context}</Badge>}
          {view.needsHuman && <Badge tone="warning">{t("sessions.needsHuman")}</Badge>}
          {view.lastActivity !== undefined && (
            <span className="muted">{t("sessions.lastActivity", { time: formatDue(view.lastActivity) })}</span>
          )}
        </div>
        {view.lastChange !== undefined && <p className="session-card__change">{view.lastChange}</p>}
        <div className="session-card__actions">
          <Tooltip label={pinned ? t("sessions.unpin") : t("sessions.pin")} placement="bottom">
            <Button
              variant="ghost"
              size="sm"
              onClick={(event) => {
                event.stopPropagation();
                onPin(session);
              }}
            >
              {pinned ? t("sessions.pinned") : t("sessions.pin")}
            </Button>
          </Tooltip>
          <Button
            variant="ghost"
            size="sm"
            onClick={(event) => {
              event.stopPropagation();
              void onArchive(session, !showArchive);
            }}
          >
            {showArchive ? t("sessions.unarchive") : t("sessions.archive")}
          </Button>
        </div>
      </Card>
    );
  };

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
          <Button variant="secondary" onClick={() => setShowArchive((open) => !open)}>
            {showArchive ? t("sessions.showActive") : t("sessions.showArchive")}
          </Button>
          <Button onClick={() => setCreating((open) => !open)}>{t("sessions.create.open")}</Button>
        </div>
      </div>
      {error && <div className="error-banner">{error}</div>}

      {creating && (
        <Card className="session-create">
          <p className="muted">{t("sessions.create.hint")}</p>
          <Input
            value={draftTitle}
            onValueChange={setDraftTitle}
            placeholder={t("sessions.create.titlePlaceholder")}
            aria-label={t("sessions.create.titleLabel")}
          />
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

      {split.pinned.length === 0 && split.recent.length === 0 ? (
        <EmptyState
          title={showArchive ? t("sessions.emptyArchiveTitle") : t("sessions.emptyTitle")}
          description={showArchive ? t("sessions.emptyArchiveHint") : t("sessions.emptyHint")}
        />
      ) : (
        <div className="sessions-list">
          {split.pinned.length > 0 && (
            <>
              <h2 className="sessions-group">{t("sessions.pinnedGroup")}</h2>
              {split.pinned.map(renderSession)}
            </>
          )}
          {split.recent.length > 0 && (
            <>
              {split.pinned.length > 0 && <h2 className="sessions-group">{t("sessions.recentGroup")}</h2>}
              {split.recent.map(renderSession)}
            </>
          )}
        </div>
      )}
    </div>
  );
}
