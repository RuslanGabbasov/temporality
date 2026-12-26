/**
 * Рабочее пространство сессии (§3.3) — то, куда человек попадает, открыв
 * сессию. Это не набор панелей мониторинга, а контекст работы:
 *
 * - краткое актуальное состояние сессии;
 * - основной рабочий диалог (или возможность начать новый);
 * - доступ к связанным задачам и результатам;
 * - ненавязчивая индикация того, что происходит без участия человека.
 *
 * Технические подробности открываются по контекстным действиям: нажал на
 * результат — увидел артефакт; нажал на ошибку — увидел диалог с диагностикой.
 * Диалоги сессии показывает тот же `DialogWorkspace`, суженный до диалогов
 * этой сессии, — отдельной реализации переписки здесь нет.
 */

import { useCallback, useEffect, useMemo, useState } from "react";

import type { Agent, AgentTask, Artifact, HITLRequestWithContext, Project, SagaBrief, Task, WorkSession } from "../../api/types";
import { Badge, Button, Card, EmptyState, Spinner, cx } from "../../design";
import type { MessageKey } from "../../i18n";
import { useLocale } from "../../i18n";
import { loadAgentTasks, loadAgents, loadArtifacts } from "../agents/api";
import { DialogWorkspace } from "../agents/DialogWorkspace";
import {
  addWorkSessionLink,
  getWorkSession,
  removeWorkSessionLink,
  sessionGitActivity,
} from "./api";
import {
  dialogIdsOf,
  linksOfKind,
  loadPersonalState,
  savePersonalState,
  sessionCardView,
  sessionNeedsHuman,
  taskIdsOf,
} from "./sessionsModel";
import { getDesktopClient } from "../../api/client";
import { inspectCheckout, listCheckouts, checkoutDiff, listRepoWorktrees } from "../repos/api";
import type {
  CheckoutDiff,
  CheckoutGitState,
  RepoWorktree,
  SessionGitActivity,
} from "../../api/types";
import { checkoutStateView } from "./checkoutState";
import {
  detectCheckoutChanges,
  loadCheckoutSnapshot,
  saveCheckoutSnapshot,
  snapshotOf,
  type CheckoutChange,
} from "./checkoutChanges";
import {
  collectSessionChanges,
  groupSessionChanges,
  hasSessionChanges,
  type SessionChange,
} from "./sessionRestore";
import { loadAgentRuns } from "../agents/api";
import "./sessions.css";

/** Человеческая формулировка изменения (§4.3): не код события, а что случилось. */
function changeLabel(change: SessionChange, translate: (key: MessageKey, vars?: Record<string, string | number>) => string): string {
  const keys: Record<SessionChange["kind"], MessageKey> = {
    run_completed: "sessions.change.runCompleted",
    run_failed: "sessions.change.runFailed",
    run_stopped: "sessions.change.runStopped",
    run_running: "sessions.change.runRunning",
    run_blocked: "sessions.change.runBlocked",
    result_appeared: "sessions.change.resultAppeared",
    human_request: "sessions.change.humanRequest",
    work_item_changed: "sessions.change.workItemChanged",
    decision_made: "sessions.change.decisionMade",
  };
  return translate(keys[change.kind], { title: change.title });
}

export interface SessionWorkspaceProps {
  /** Сессия, которую открыли. */
  sessionId: string;
  projects: Project[];
  sagas?: SagaBrief[];
  onBack: () => void;
  /** Диалог, к которому перейти при открытии (переход из центра активности, §5.4). */
  initialDialogId?: string;
  /** Открыть артефакт (результат работы агента) в общем просмотрщике. */
  onOpenArtifact?: (id: string) => void;
}

export function SessionWorkspace({
  sessionId,
  projects,
  sagas = [],
  onBack,
  initialDialogId,
  onOpenArtifact,
}: SessionWorkspaceProps) {
  const { t } = useLocale();
  const [current, setCurrent] = useState<WorkSession | undefined>(undefined);
  const [agentTasks, setAgentTasks] = useState<AgentTask[]>([]);
  const [artifacts, setArtifacts] = useState<Artifact[]>([]);
  const [agents, setAgents] = useState<Agent[]>([]);
  const [tasks, setTasks] = useState<Task[]>([]);
  const [draftIds, setDraftIds] = useState<string[]>([]);
  const [selectedDialogId, setSelectedDialogId] = useState<string | undefined>();
  const [linkDialogOpen, setLinkDialogOpen] = useState(false);
  const [relatedOpen, setRelatedOpen] = useState(false);
  const [error, setError] = useState<string | undefined>();
  const [loading, setLoading] = useState(true);
  // Восстановление сессии (§4): что изменилось с последнего посещения и как
  // там рабочие копии. Обновляется постепенно (§4.4) — сводка показывается
  // сразу из уже известных данных, а проверка копий догоняет её.
  const [changes, setChanges] = useState<SessionChange[]>([]);
  const [checkoutStates, setCheckoutStates] = useState<CheckoutGitState[]>([]);
  const [checkoutsChecking, setCheckoutsChecking] = useState(false);
  const [restoreReady, setRestoreReady] = useState(false);
  // Изменения копий с прошлого осмотра (§6.3) и подробности по запросу:
  // worktree репозитория и diff открываются контекстным действием (§9.2).
  const [checkoutChanges, setCheckoutChanges] = useState<Record<string, CheckoutChange[]>>({});
  const [worktrees, setWorktrees] = useState<Record<string, RepoWorktree[]>>({});
  const [openDiff, setOpenDiff] = useState<string | undefined>();
  const [diff, setDiff] = useState<CheckoutDiff | undefined>();
  const [diffLoading, setDiffLoading] = useState(false);
  // Git-активность агентов (§6.4): что агент изменил, где и с каким итогом.
  const [gitActivity, setGitActivity] = useState<SessionGitActivity | undefined>();
  const [gitActivityOpen, setGitActivityOpen] = useState(false);

  // Персональное состояние рабочего места (§2.2, §9.4): выбранный диалог
  // переживает уход из сессии и возврат в неё. Переход из центра активности
  // (§5.4) ведёт сразу к своему диалогу — он важнее сохранённого.
  useEffect(() => {
    const personal = loadPersonalState(sessionId);
    setSelectedDialogId(initialDialogId ?? personal.dialogId);
    setRelatedOpen(personal.detailsOpen ?? false);
  }, [sessionId, initialDialogId]);

  const reload = useCallback(async () => {
    try {
      const [loadedSession, loadedTasks, loadedAgents, loadedArtifacts, loadedWorkItems] = await Promise.all([
        getWorkSession(sessionId),
        loadAgentTasks().catch(() => [] as AgentTask[]),
        loadAgents().catch(() => [] as Agent[]),
        loadArtifacts().catch(() => [] as Artifact[]),
        getDesktopClient()
          .invoke<Task[]>("list_tasks")
          .catch(() => [] as Task[]),
      ]);
      setCurrent(loadedSession);
      setAgentTasks(loadedTasks);
      setAgents(loadedAgents);
      setArtifacts(loadedArtifacts);
      setTasks(loadedWorkItems);
      setError(undefined);
      // Сводка «пока вас не было» (§4.1, §4.3) — из уже загруженных
      // формальных данных: статусы запусков, work items, запросы к человеку.
      // Ничего не выдумываем: модели здесь нет, только фактическое состояние.
      const lastSeenAt = loadPersonalState(sessionId).lastSeenAt;
      const loadedRuns = await loadAgentRuns().catch(() => []);
      const loadedHitl = await getDesktopClient()
        .invoke<HITLRequestWithContext[]>("list_hitl_requests")
        .catch(() => [] as HITLRequestWithContext[]);
      setChanges(
        collectSessionChanges({
          session: loadedSession,
          lastSeenAt,
          runs: loadedRuns,
          tasks: loadedWorkItems,
          hitl: loadedHitl,
          artifacts: loadedArtifacts,
        }),
      );
      setRestoreReady(true);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  }, [sessionId]);

  useEffect(() => {
    void reload();
  }, [reload]);

  // Рабочие копии сессии (§4.2): проверка идёт ОТДЕЛЬНО от восстановления
  // состояния сессии и не задерживает открытие (§4.4). Git читается, ничего
  // не меняется — ни pull, ни fetch.
  useEffect(() => {
    let cancelled = false;
    setCheckoutsChecking(true);
    void (async () => {
      try {
        const checkouts = await listCheckouts().catch(() => []);
        const sessionCheckouts = checkouts.filter((checkout) =>
          (current?.links ?? []).some(
            (link) => link.kind === "checkout" && link.ref_id === checkout.repository_id,
          ),
        );
        const states = await Promise.all(
          sessionCheckouts.map((checkout) => inspectCheckout(checkout.path).catch(() => undefined)),
        );
        if (cancelled) return;
        const found = states.filter((state): state is CheckoutGitState => state !== undefined);
        setCheckoutStates(found);
        // Что изменилось с прошлого осмотра (§6.3): ветка, коммит. Снимок
        // сохраняется после показа — в следующий раз сравним с этим.
        const changes: Record<string, CheckoutChange[]> = {};
        for (const state of found) {
          changes[state.path] = detectCheckoutChanges(state, loadCheckoutSnapshot(state.path));
          saveCheckoutSnapshot(state.path, snapshotOf(state));
        }
        setCheckoutChanges(changes);
      } finally {
        if (!cancelled) setCheckoutsChecking(false);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [current, sessionId]);

  // Подробности копии по запросу (§9.2, уровень 3): worktree репозитория и
  // diff. Ни то, ни другое не показывается постоянно.
  const showWorktrees = useCallback(async (path: string) => {
    if (worktrees[path] !== undefined) {
      setWorktrees((prev) => {
        const next = { ...prev };
        delete next[path];
        return next;
      });
      return;
    }
    const list = await listRepoWorktrees(path).catch(() => [] as RepoWorktree[]);
    setWorktrees((prev) => ({ ...prev, [path]: list }));
  }, [worktrees]);

  // Git-активность агентов (§6.4) — по запросу: человек спрашивает, что
  // агент изменил, и получает фактические операции, а не общее «работа
  // идёт». Источник — git.* события журнала, ничего не додумывается.
  const showGitActivity = useCallback(async () => {
    if (gitActivityOpen) {
      setGitActivityOpen(false);
      return;
    }
    setGitActivityOpen(true);
    if (gitActivity !== undefined) return;
    try {
      setGitActivity(await sessionGitActivity(sessionId));
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      setGitActivity(undefined);
    }
  }, [gitActivityOpen, gitActivity, sessionId]);

  const showDiff = useCallback(async (path: string) => {
    if (openDiff === path) {
      setOpenDiff(undefined);
      setDiff(undefined);
      return;
    }
    setOpenDiff(path);
    setDiffLoading(true);
    try {
      setDiff(await checkoutDiff(path));
    } catch (err) {
      setDiff({ path, staged: false, diff: "", truncated: false, files: [], error: err instanceof Error ? err.message : String(err) });
    } finally {
      setDiffLoading(false);
    }
  }, [openDiff]);

  // Диалоги сессии — те, что связаны с ней (§2.1): одна сессия ведёт несколько
  // линий общения с агентами, и все они видны здесь.
  const sessionDialogIds = useMemo(() => (current === undefined ? [] : dialogIdsOf(current)), [current]);
  const sessionDialogs = useMemo(
    () => agentTasks.filter((task) => sessionDialogIds.includes(task.id)),
    [agentTasks, sessionDialogIds],
  );

  // Основной диалог: сохранённый за человеком, иначе первый в сессии.
  const activeDialogId = useMemo(() => {
    if (selectedDialogId !== undefined && sessionDialogIds.includes(selectedDialogId)) return selectedDialogId;
    return sessionDialogIds[0];
  }, [selectedDialogId, sessionDialogIds]);

  useEffect(() => {
    if (activeDialogId === undefined) return;
    savePersonalState(sessionId, { dialogId: activeDialogId });
  }, [activeDialogId, sessionId]);

  // Ненавязчивая индикация того, что происходит без участия человека (§3.3):
  // одна тихая строка вместо панели счётчиков.
  const backgroundNote = useMemo(() => {
    const running = sessionDialogs.filter((task) => task.status === "running" || task.status === "waiting");
    const blocked = sessionDialogs.filter((task) => task.status === "blocked" || task.status === "failed");
    if (blocked.length > 0) return { key: "sessions.workspace.blocked" as MessageKey, count: blocked.length, tone: "warning" as const };
    if (running.length > 0) return { key: "sessions.workspace.running" as MessageKey, count: running.length, tone: "info" as const };
    return null;
  }, [sessionDialogs]);

  const projectName =
    current === undefined || current.project_id === undefined || current.project_id === ""
      ? undefined
      : projects.find((project) => project.id === current.project_id)?.name ?? current.project_id;
  const sagaTitle =
    current === undefined || current.saga_id === undefined || current.saga_id === ""
      ? undefined
      : sagas.find((saga) => saga.saga_id === current.saga_id)?.title ?? current.saga_id;
  const view =
    current === undefined
      ? undefined
      : sessionCardView(current, {
          projectName,
          sagaTitle,
          needsHuman: sessionNeedsHuman(current),
        });

  // Связанные work items и результаты (§3.3): доступны, но не занимают
  // основное место — раскрываются по запросу.
  const linkedTaskIds = useMemo(() => (current === undefined ? [] : taskIdsOf(current)), [current]);
  const linkedTasks = useMemo(
    () => tasks.filter((task) => linkedTaskIds.includes(task.id)),
    [tasks, linkedTaskIds],
  );
  const sessionArtifacts = useMemo(() => {
    const ids = new Set(sessionDialogIds);
    return artifacts.filter((artifact) => (artifact.agent_task_id ?? artifact.task_id) !== undefined && ids.has(artifact.agent_task_id ?? artifact.task_id ?? ""));
  }, [artifacts, sessionDialogIds]);

  // Диалоги, которые можно добавить в сессию: ещё не связанные с ней.
  const linkableDialogs = useMemo(
    () => agentTasks.filter((task) => !sessionDialogIds.includes(task.id)),
    [agentTasks, sessionDialogIds],
  );

  const onAddDialog = useCallback(
    async (dialogId: string) => {
      try {
        await addWorkSessionLink(sessionId, "dialog", dialogId);
        setLinkDialogOpen(false);
        setSelectedDialogId(dialogId);
        await reload();
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      }
    },
    [sessionId, reload],
  );

  const onRemoveDialog = useCallback(
    async (dialogId: string) => {
      try {
        await removeWorkSessionLink(sessionId, "dialog", dialogId);
        if (selectedDialogId === dialogId) setSelectedDialogId(undefined);
        await reload();
      } catch (err) {
        setError(err instanceof Error ? err.message : String(err));
      }
    },
    [sessionId, reload, selectedDialogId],
  );

  // Новый диалог в сессии: черновик живёт до первого сообщения, связь с
  // сессией появляется сразу — диалог принадлежит контексту работы (§2.1).
  const onNewDialog = useCallback(() => {
    const id = `dialog-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 6)}`;
    const at = new Date().toISOString();
    setDraftIds((prev) => [id, ...prev]);
    setAgentTasks((prev) => [
      {
        id,
        agent_id: agents[0]?.id ?? "",
        title: t("sessions.workspace.newDialogTitle"),
        status: "idle",
        artifact_ids: [],
        created_at: at,
        updated_at: at,
      },
      ...prev,
    ]);
    setSelectedDialogId(id);
    void addWorkSessionLink(sessionId, "dialog", id)
      .then(() => reload())
      .catch((err: unknown) => setError(err instanceof Error ? err.message : String(err)));
  }, [agents, sessionId, reload, t]);

  const onSelectDialog = useCallback((id: string) => {
    setSelectedDialogId(id);
  }, []);

  const onToggleRelated = useCallback(() => {
    setRelatedOpen((open) => {
      const next = !open;
      savePersonalState(sessionId, { detailsOpen: next });
      return next;
    });
  }, [sessionId]);

  // Отметка о посещении (§4.1): в следующий раз сводка покажет, что
  // изменилось после этого момента. Сохраняем ПОСЛЕ показа, а не до.
  useEffect(() => {
    if (!restoreReady) return;
    savePersonalState(sessionId, { lastSeenAt: new Date().toISOString() });
  }, [restoreReady, sessionId]);

  const changeGroups = useMemo(() => groupSessionChanges(changes), [changes]);

  if (loading) {
    return (
      <div className="screen session-workspace">
        <Spinner label={t("sessions.workspace.loading")} />
      </div>
    );
  }

  // Сессия не найдена (удалили или недоступна): честный отказ вместо пустого
  // рабочего пространства, в котором нечего делать.
  if (current === undefined || view === undefined) {
    return (
      <div className="screen session-workspace">
        <EmptyState
          title={t("sessions.workspace.missingTitle")}
          description={error ?? t("sessions.workspace.missingHint")}
          action={
            <Button variant="secondary" onClick={onBack}>
              {t("sessions.workspace.back")}
            </Button>
          }
        />
      </div>
    );
  }

  return (
    <div className="screen session-workspace">
      <header className="session-workspace__head">
        <Button variant="ghost" size="sm" onClick={onBack}>
          {t("sessions.workspace.back")}
        </Button>
        <div className="session-workspace__title">
          <h1>{view.title}</h1>
          {view.context !== undefined && <span className="muted">{view.context}</span>}
        </div>
        <div className="session-workspace__status">
          {view.needsHuman && <Badge tone="warning">{t("sessions.needsHuman")}</Badge>}
          {backgroundNote !== null && (
            <span className={cx("session-workspace__note", `session-workspace__note--${backgroundNote.tone}`)}>
              {t(backgroundNote.key, { count: backgroundNote.count })}
            </span>
          )}
        </div>
      </header>

      {view.description !== undefined && <p className="session-workspace__subject">{view.description}</p>}
      {view.lastChange !== undefined && (
        <p className="session-workspace__change">
          <span className="muted">{t("sessions.workspace.lastChange")}</span> {view.lastChange}
        </p>
      )}
      {error && <div className="error-banner">{error}</div>}

      {/* Восстановление сессии (§4.1, §4.3): что изменилось с момента
          последнего посещения. Сводка строится из фактического состояния —
          формальными механизмами, без выдумок модели. */}
      {restoreReady && hasSessionChanges(changes) && (
        <section className="session-workspace__restore">
          <h2>{t("sessions.workspace.sinceLastVisit")}</h2>
          <ul className="session-workspace__items">
            {changeGroups.attention.map((change) => (
              <li key={`${change.kind}-${change.ref_id ?? change.title}`} className="session-workspace__item session-workspace__item--attention">
                <span>{changeLabel(change, t)}</span>
                {change.detail !== undefined && <span className="muted">{change.detail}</span>}
              </li>
            ))}
            {changeGroups.happened.map((change) => (
              <li key={`${change.kind}-${change.ref_id ?? change.title}`} className="session-workspace__item">
                <span>{changeLabel(change, t)}</span>
                {change.detail !== undefined && <span className="muted">{change.detail}</span>}
              </li>
            ))}
          </ul>
        </section>
      )}

      {/* Рабочие копии (§4.2, §4.4): состояние Git читается постепенно и не
          задерживает работу. Ничего не обновляется автоматически. */}
      {(checkoutsChecking || checkoutStates.length > 0) && (
        <section className="session-workspace__checkouts">
          <h2>{t("sessions.workspace.checkouts")}</h2>
          {checkoutsChecking && <p className="muted">{t("sessions.workspace.checkoutsChecking")}</p>}
          <ul className="session-workspace__items">
            {checkoutStates.map((state) => {
              const view = checkoutStateView(state);
              const changes = checkoutChanges[state.path] ?? [];
              const repoWorktrees = worktrees[state.path];
              const diffOpen = openDiff === state.path;
              return (
                <li key={state.path} className="session-workspace__item session-workspace__item--checkout">
                  <div className="session-workspace__checkout-head">
                    <span className="session-workspace__item-path">{state.path}</span>
                    <Badge tone={view.needsAttention ? "warning" : "neutral"}>{view.summary}</Badge>
                    <span className="muted">{t(view.adviceKey as MessageKey, view.adviceVars)}</span>
                  </div>
                  {/* Что изменилось с прошлого осмотра (§6.3): ветка, коммит. */}
                  {changes.map((change) => (
                    <span key={change.kind} className="session-workspace__item">
                      <Badge tone="info">
                        {t(`sessions.checkout.${change.kind}` as MessageKey, { detail: change.detail ?? "" })}
                      </Badge>
                    </span>
                  ))}
                  {/* Подробности по контекстному действию (§9.2, уровень 3): */}
                  <div className="session-workspace__checkout-actions">
                    <Button variant="ghost" size="sm" onClick={() => void showDiff(state.path)}>
                      {diffOpen ? t("sessions.checkout.hideDiff") : t("sessions.checkout.showDiff")}
                    </Button>
                    <Button variant="ghost" size="sm" onClick={() => void showWorktrees(state.path)}>
                      {repoWorktrees === undefined ? t("sessions.checkout.showWorktrees") : t("sessions.checkout.hideWorktrees")}
                    </Button>
                  </div>
                  {repoWorktrees !== undefined && (
                    <ul className="session-workspace__items">
                      {repoWorktrees.map((worktree) => (
                        <li key={worktree.path} className="session-workspace__item">
                          <span className="session-workspace__item-path">{worktree.path}</span>
                          {worktree.branch !== undefined && <Badge tone="neutral">{worktree.branch}</Badge>}
                          {worktree.main && <Badge tone="info">{t("sessions.checkout.mainWorktree")}</Badge>}
                          {worktree.detached && <Badge tone="warning">{t("sessions.checkout.detached")}</Badge>}
                          {worktree.prunable && <Badge tone="warning">{t("sessions.checkout.prunable")}</Badge>}
                        </li>
                      ))}
                    </ul>
                  )}
                  {diffOpen && (
                    <div className="session-workspace__diff">
                      {diffLoading && <p className="muted">{t("sessions.checkout.diffLoading")}</p>}
                      {!diffLoading && diff?.error !== undefined && (
                        <p className="muted">{t("sessions.checkout.diffError", { error: diff.error })}</p>
                      )}
                      {!diffLoading && diff !== undefined && diff.error === undefined && (
                        <>
                          {diff.files.length === 0 ? (
                            <p className="muted">{t("sessions.checkout.diffEmpty")}</p>
                          ) : (
                            <>
                              <span className="muted">{t("sessions.checkout.diffFiles", { count: diff.files.length })}</span>
                              {diff.truncated && <span className="muted">{t("sessions.checkout.diffTruncated")}</span>}
                              <pre className="session-workspace__diff-text">{diff.diff}</pre>
                            </>
                          )}
                        </>
                      )}
                    </div>
                  )}
                </li>
              );
            })}
          </ul>
        </section>
      )}

      {/* Что изменили агенты (§6.4): по запросу, не постоянно (§9.2). */}
      <section className="session-workspace__git">
        <Button variant="ghost" size="sm" onClick={() => void showGitActivity()} aria-expanded={gitActivityOpen}>
          {gitActivityOpen ? t("sessions.gitActivity.hide") : t("sessions.gitActivity.show")}
        </Button>
        {gitActivityOpen && gitActivity !== undefined && (
          <div className="session-workspace__git-body">
            {gitActivity.events.length === 0 ? (
              <p className="muted">{t("sessions.gitActivity.empty")}</p>
            ) : (
              <>
                {gitActivity.commits.length > 0 && (
                  <div className="session-workspace__related-group">
                    <h3>{t("sessions.gitActivity.commits")}</h3>
                    <ul className="session-workspace__items">
                      {gitActivity.commits.map((commit) => (
                        <li key={commit.sha} className="session-workspace__item">
                          <Badge tone="info">{commit.sha}</Badge>
                          {commit.branch !== undefined && <span className="muted">{commit.branch}</span>}
                          {commit.author !== undefined && <span className="muted">{commit.author}</span>}
                        </li>
                      ))}
                    </ul>
                  </div>
                )}
                {gitActivity.branches.length > 0 && (
                  <p className="muted">
                    {t("sessions.gitActivity.branches", { list: gitActivity.branches.join(", ") })}
                  </p>
                )}
                {gitActivity.files.length > 0 && (
                  <p className="muted">{t("sessions.gitActivity.files", { list: gitActivity.files.join(", ") })}</p>
                )}
                {gitActivity.conflicts.length > 0 && (
                  <p className="repo-warning">
                    {t("sessions.gitActivity.conflicts", { count: gitActivity.conflicts.length })}
                  </p>
                )}
                <ul className="session-workspace__items">
                  {gitActivity.events.slice(-10).map((event) => (
                    <li key={event.event_id} className="session-workspace__item">
                      <span>{t("sessions.gitActivity.event", { operation: event.operation, result: event.result })}</span>
                      {event.repository !== undefined && (
                        <span className="session-workspace__item-path">{event.repository}</span>
                      )}
                      {event.branch !== undefined && <Badge tone="neutral">{event.branch}</Badge>}
                    </li>
                  ))}
                </ul>
              </>
            )}
          </div>
        )}
      </section>

      {/* Связанные задачи и результаты (§3.3): доступны по запросу, а не
          занимают основное место рабочего пространства. */}
      <section className="session-workspace__related">
        <Button variant="ghost" size="sm" onClick={onToggleRelated} aria-expanded={relatedOpen}>
          {t("sessions.workspace.related")}
        </Button>
        {relatedOpen && (
          <div className="session-workspace__related-body">
            <div className="session-workspace__related-group">
              <h3>{t("sessions.workspace.workItems")}</h3>
              {linkedTasks.length === 0 ? (
                <p className="muted">{t("sessions.workspace.workItemsEmpty")}</p>
              ) : (
                <ul className="session-workspace__items">
                  {linkedTasks.map((task) => (
                    <li key={task.id} className="session-workspace__item">
                      <span>{task.title}</span>
                      <Badge tone="neutral">{task.status}</Badge>
                    </li>
                  ))}
                </ul>
              )}
            </div>
            <div className="session-workspace__related-group">
              <h3>{t("sessions.workspace.results")}</h3>
              {sessionArtifacts.length === 0 ? (
                <p className="muted">{t("sessions.workspace.resultsEmpty")}</p>
              ) : (
                <ul className="session-workspace__items">
                  {sessionArtifacts.map((artifact) => (
                    <li key={artifact.id} className="session-workspace__item">
                      <button
                        type="button"
                        className="chip chip--link"
                        onClick={() => onOpenArtifact?.(artifact.id)}
                      >
                        {artifact.title}
                      </button>
                    </li>
                  ))}
                </ul>
              )}
            </div>
            <div className="session-workspace__related-group">
              <h3>{t("sessions.workspace.links")}</h3>
              <ul className="session-workspace__items">
                {linksOfKind(current, "repository").map((link) => (
                  <li key={`repo-${link.ref_id}`} className="session-workspace__item">
                    <span className="muted">{t("sessions.workspace.repository")}</span> {link.ref_id}
                  </li>
                ))}
                {linksOfKind(current, "checkout").map((link) => (
                  <li key={`checkout-${link.ref_id}`} className="session-workspace__item">
                    <span className="muted">{t("sessions.workspace.checkout")}</span> {link.ref_id}
                  </li>
                ))}
              </ul>
            </div>
          </div>
        )}
      </section>

      {/* Диалоги сессии: один или несколько, основной открыт (§3.3, §12 этап 1). */}
      <section className="session-workspace__dialogs">
        <div className="session-workspace__dialogs-bar">
          <span className="muted">{t("sessions.workspace.dialogs")}</span>
          <Button variant="ghost" size="sm" onClick={() => setLinkDialogOpen((open) => !open)}>
            {t("sessions.workspace.linkDialog")}
          </Button>
        </div>
        {linkDialogOpen && (
          <Card className="session-workspace__link">
            {linkableDialogs.length === 0 ? (
              <p className="muted">{t("sessions.workspace.linkDialogEmpty")}</p>
            ) : (
              <ul className="session-workspace__items">
                {linkableDialogs.slice(0, 20).map((dialog) => (
                  <li key={dialog.id} className="session-workspace__item">
                    <button type="button" className="chip chip--link" onClick={() => void onAddDialog(dialog.id)}>
                      {dialog.title}
                    </button>
                  </li>
                ))}
              </ul>
            )}
          </Card>
        )}
        {sessionDialogs.length === 0 ? (
          <EmptyState
            title={t("sessions.workspace.emptyDialogsTitle")}
            description={t("sessions.workspace.emptyDialogsHint")}
            action={
              <Button onClick={onNewDialog}>{t("sessions.workspace.newDialog")}</Button>
            }
          />
        ) : (
          <div className="session-workspace__dialog-pane">
            {sessionDialogs.map((dialog) => (
              <span key={dialog.id} className="session-workspace__dialog-chip">
                <button
                  type="button"
                  className={cx("chip", "chip--link", dialog.id === activeDialogId && "chip--active")}
                  onClick={() => onSelectDialog(dialog.id)}
                >
                  {dialog.title}
                </button>
                <button
                  type="button"
                  className="session-workspace__dialog-remove"
                  title={t("sessions.workspace.unlinkDialog")}
                  aria-label={t("sessions.workspace.unlinkDialog")}
                  onClick={() => void onRemoveDialog(dialog.id)}
                >
                  ✕
                </button>
              </span>
            ))}
            <DialogWorkspace
              tasks={sessionDialogs}
              artifacts={artifacts}
              agents={agents}
              draftIds={draftIds}
              selectedTaskId={activeDialogId}
              onSelectTask={onSelectDialog}
              onOpenArtifact={(id) => onOpenArtifact?.(id)}
              onNewDialog={onNewDialog}
              onDraftAgent={(id, agentId) =>
                setAgentTasks((prev) => prev.map((task) => (task.id === id ? { ...task, agent_id: agentId } : task)))
              }
              onDialogDeleted={(id) => {
                setAgentTasks((prev) => prev.filter((task) => task.id !== id));
                setSelectedDialogId((prev) => (prev === id ? undefined : prev));
              }}
            />
          </div>
        )}
      </section>
    </div>
  );
}
