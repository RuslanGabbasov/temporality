/**
 * Team OS (—4——13): My Workspaces, карточка Workspace, Team Overview, Kanban,
 * Timeline, Goals, Dependencies, Activity Feed, Waiting for Me. Данные — из
 * сервера через Tauri-команды `team_*`; мутации перезагружают экран. Лента
 * обновляется по WS-событию `workspaces.changed` (—10).
 */

import { useCallback, useEffect, useRef, useState } from "react";

import type { ActivityEntry, AgentTask, Artifact, Goal, GoalStatus, Task } from "../../api/types";
import { getDesktopClient } from "../../api/client";
import { EmptyState, Spinner, Tabs, TabPanel } from "../../design";
import { useLocale } from "../../i18n";
import { loadArtifacts } from "../agents/api";
import {
  archiveBudget,
  archiveGoal,
  archiveStage,
  closeDiscussion,
  createBudget,
  createDiscussion,
  createGoal,
  createStage,
  createTeamWorkspace,
  loadDiscussionMessages,
  loadTeamData,
  myWorkspaces,
  postDiscussionMessage,
  reopenDiscussion,
  reorderStages,
  setGoalStatus,
  transitionStage,
  loadActivityPage,
} from "./api";
import { KanbanView, TimelineView } from "./BoardViews";
import { consumeTaskJump, onTaskJump } from "./navigation";
import {
  ActivityFeed,
  DependenciesView,
  GoalsView,
  TeamOverview,
  TeamWaitingView,
} from "./TeamViews";
import { MyWorkspaces } from "./WorkspaceOverview";
import type { DiscussionMessage, WorkspaceBundle } from "./types";
import "./workspaces.css";

type WorkspacesView =
  | "my"
  | "team"
  | "kanban"
  | "timeline"
  | "goals"
  | "deps"
  | "activity"
  | "waiting";

const ACTIVITY_PAGE_SIZE = 20;
void ACTIVITY_PAGE_SIZE;

export function WorkspacesScreen() {
  const { t } = useLocale();
  const [view, setView] = useState<WorkspacesView>("my");
  const [bundles, setBundles] = useState<WorkspaceBundle[]>([]);
  const [goals, setGoals] = useState<Goal[]>([]);
  const [tasks, setTasks] = useState<Task[]>([]);
  const [agentTasks, setAgentTasks] = useState<AgentTask[]>([]);
  const [activity, setActivity] = useState<ActivityEntry[]>([]);
  const [activityCursor, setActivityCursor] = useState<string | undefined>();
  const [activityHasMore, setActivityHasMore] = useState(false);
  const [activityLoading, setActivityLoading] = useState(false);
  const [artifacts, setArtifacts] = useState<Artifact[]>([]);
  const [selectedId, setSelectedId] = useState<string | undefined>();
  // Задача, на которую указывает переход «к задаче» (Waiting for Me, §6.5):
  // подсветка карточки на канбане.
  const [focusTaskId, setFocusTaskId] = useState<string | undefined>();
  const [me, setMe] = useState("");
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | undefined>();
  const selectedRef = useRef<string | undefined>(undefined);
  selectedRef.current = selectedId;

  /** Полная перезагрузка Team OS (после мутаций и по WS-событиям). */
  const reload = useCallback(() => {
    Promise.all([loadTeamData(), loadArtifacts()])
      .then(([data, loadedArtifacts]) => {
        setBundles(data.bundles);
        setGoals(data.goals);
        setTasks(data.tasks);
        setAgentTasks(data.agentTasks);
        setMe(data.currentUser);
        setArtifacts(loadedArtifacts);
        setSelectedId((prev) => prev ?? data.bundles[0]?.workspace.id);
        setLoading(false);
      })
      .catch((err: unknown) => {
        setError(err instanceof Error ? err.message : String(err));
        setLoading(false);
      });
  }, []);

  /** Первая страница активности выбранного workspace (—10). */
  const reloadActivity = useCallback((workspaceId: string | undefined) => {
    if (!workspaceId) {
      setActivity([]);
      setActivityCursor(undefined);
      setActivityHasMore(false);
      return;
    }
    setActivityLoading(true);
    loadActivityPage(workspaceId)
      .then((page) => {
        setActivity(page.items);
        setActivityCursor(page.next_cursor);
        setActivityHasMore(page.has_more);
        setActivityLoading(false);
      })
      .catch(() => {
        setActivity([]);
        setActivityCursor(undefined);
        setActivityHasMore(false);
        setActivityLoading(false);
      });
  }, []);

  useEffect(() => {
    reload();
  }, [reload]);

  // Переход «к задаче» из Waiting for Me: открываем канбан и подсвечиваем
  // карточку. Пока раздел не открыт, событие откладывается — забираем
  // отложенное при монтировании.
  useEffect(() => onTaskJump((next) => {
    consumeTaskJump(); // доставлено живьём — не оставляем отложенную копию
    setView("kanban");
    setFocusTaskId(next.taskId);
  }), []);

  useEffect(() => {
    const pending = consumeTaskJump();
    if (!pending) return;
    setView("kanban");
    setFocusTaskId(pending.taskId);
  }, []);

  // Активность подгружается при выборе workspace и на мутации ленты.
  useEffect(() => {
    reloadActivity(selectedId);
  }, [selectedId, reloadActivity]);

  // WS-события: мутации Team OS эмитят `workspaces.changed` — обновляем списки
  // workspace/goals/stages/discussions/activity (—10).
  useEffect(() => {
    return getDesktopClient().subscribe((msg) => {
      if (msg.type !== "events") return;
      const relevant = msg.payload.events.some((e) => e.event_type === "workspaces.changed");
      if (!relevant) return;
      reload();
      reloadActivity(selectedRef.current);
    });
  }, [reload, reloadActivity]);

  /** Дозагрузка активности по next_cursor (старые записи в конец). */
  const loadMoreActivity = () => {
    const workspaceId = selectedId;
    if (!workspaceId || activityCursor === undefined || activityLoading) return;
    setActivityLoading(true);
    loadActivityPage(workspaceId, activityCursor)
      .then((page) => {
        setActivity((prev) => [...prev, ...page.items]);
        setActivityCursor(page.next_cursor);
        setActivityHasMore(page.has_more);
        setActivityLoading(false);
      })
      .catch(() => setActivityLoading(false));
  };

  /** Обёртка мутаций: после успеха — перезагрузка; ошибка — в баннер. */
  const runMutation = (action: () => Promise<unknown>) => {
    action()
      .then(() => {
        setError(undefined);
        reload();
        reloadActivity(selectedRef.current);
      })
      .catch((err: unknown) => {
        setError(err instanceof Error ? err.message : String(err));
      });
  };

  const mine = myWorkspaces(bundles, me);

  const handleCreateGoal = (workspaceId: string, title: string) => {
    void createGoal({ title, workspace_id: workspaceId }).then((goal) => {
      if (goal !== null) {
        setGoals((prev) => [...prev, goal]);
      } else {
        setError(t("workspaces.actionFailed"));
      }
    });
  };

  const handleSetGoalStatus = (goalId: string, status: GoalStatus) => {
    runMutation(async () => {
      const updated = await setGoalStatus(goalId, status);
      if (updated === null) throw new Error(t("workspaces.actionFailed"));
      setGoals((prev) => prev.map((goal) => (goal.id === goalId ? updated : goal)));
    });
  };

  const handleArchiveGoal = (goalId: string) => {
    runMutation(async () => {
      const archived = await archiveGoal(goalId);
      if (!archived) throw new Error(t("workspaces.actionFailed"));
      setGoals((prev) => prev.filter((goal) => goal.id !== goalId));
    });
  };

  const handleCreateStage = (workspaceId: string, title: string) => {
    runMutation(() => createStage(workspaceId, title));
  };

  const handleReorderStages = (workspaceId: string, stageIds: string[]) => {
    runMutation(() => reorderStages(workspaceId, stageIds));
  };

  const handleTransitionStage = (stageId: string, status: string) => {
    runMutation(() => transitionStage(stageId, status));
  };

  const handleArchiveStage = (stageId: string) => {
    runMutation(() => archiveStage(stageId));
  };

  const handleCreateDiscussion = (workspaceId: string, title: string) => {
    runMutation(() => createDiscussion(workspaceId, title));
  };

  const handleLoadMessages = (discussionId: string): Promise<DiscussionMessage[]> =>
    loadDiscussionMessages(discussionId);

  const handlePostMessage = (discussionId: string, body: string) => {
    runMutation(() =>
      postDiscussionMessage(discussionId, body).then((message) => {
        // Сообщение добавится после перезагрузки; локально не дублируем.
        return message;
      }),
    );
  };

  const handleCloseDiscussion = (discussionId: string) => {
    runMutation(() => closeDiscussion(discussionId));
  };

  const handleReopenDiscussion = (discussionId: string) => {
    runMutation(() => reopenDiscussion(discussionId));
  };

  const handleCreateBudget = (workspaceId: string, limitUsd: number) => {
    runMutation(() => createBudget("workspace", workspaceId, { limit_usd: limitUsd }));
  };

  const handleArchiveBudget = (budgetId: string) => {
    runMutation(() => archiveBudget(budgetId));
  };

  const handleCreateWorkspace = () => {
    const name = window.prompt(t("workspaces.workspaceNameLabel"))?.trim() ?? "";
    if (name === "") return;
    runMutation(() => createTeamWorkspace(name));
  };

  // Detail-компонент получает только хендлеры реального режима; в mock-режиме
  // сообщения не загружаются (фикстуры не содержат тредов).
  const detailHandlers = {
    onCreateStage: handleCreateStage,
    onReorderStages: handleReorderStages,
    onTransitionStage: handleTransitionStage,
    onArchiveStage: handleArchiveStage,
    onCreateDiscussion: handleCreateDiscussion,
    onLoadMessages: handleLoadMessages,
    onPostMessage: handlePostMessage,
    onCloseDiscussion: handleCloseDiscussion,
    onReopenDiscussion: handleReopenDiscussion,
    onCreateBudget: handleCreateBudget,
    onArchiveBudget: handleArchiveBudget,
  };

  return (
    <div className="screen workspaces-screen">
      <div className="workspace-header">
        <h1>{t("nav.workspaces")}</h1>
        <button type="button" className="chip" onClick={handleCreateWorkspace}>
          {t("workspaces.newWorkspace")}
        </button>
      </div>
      {error && <div className="error-banner">{t("workspaces.loadError", { error })}</div>}
      <Tabs
        tabs={[
          { id: "my", label: t("workspaces.tabMy", { count: mine.length }) },
          { id: "team", label: t("workspaces.tabTeam") },
          { id: "kanban", label: t("workspaces.tabKanban") },
          { id: "timeline", label: t("workspaces.tabTimeline") },
          { id: "goals", label: t("workspaces.tabGoals", { count: goals.length }) },
          { id: "deps", label: t("workspaces.tabDeps") },
          { id: "activity", label: t("workspaces.tabActivity") },
          { id: "waiting", label: "Waiting for Me" },
        ]}
        active={view}
        onChange={(id) => setView(id as WorkspacesView)}
        ariaLabel={t("workspaces.viewsAria")}
      />
      {loading ? (
        <Spinner label={t("workspaces.loading")} />
      ) : bundles.length === 0 ? (
        <EmptyState title={t("workspaces.empty")} description={t("workspaces.emptyDesc")} />
      ) : (
        <>
          <TabPanel id="my" active={view}>
            <MyWorkspaces
              bundles={mine}
              tasks={tasks}
              goals={goals}
              currentUserId={me}
              selectedId={selectedId}
              onSelect={setSelectedId}
              onCreateGoal={handleCreateGoal}
              handlers={detailHandlers}
            />
          </TabPanel>
          <TabPanel id="team" active={view}>
            <TeamOverview bundles={bundles} tasks={tasks} goals={goals} agentTasks={agentTasks} />
          </TabPanel>
          <TabPanel id="kanban" active={view}>
            <KanbanView tasks={tasks} focusTaskId={focusTaskId} />
          </TabPanel>
          <TabPanel id="timeline" active={view}>
            <TimelineView tasks={tasks} />
          </TabPanel>
          <TabPanel id="goals" active={view}>
            <GoalsView
              goals={goals}
              bundles={bundles}
              onSetStatus={handleSetGoalStatus}
              onArchive={handleArchiveGoal}
            />
          </TabPanel>
          <TabPanel id="deps" active={view}>
            <DependenciesView bundles={bundles} />
          </TabPanel>
          <TabPanel id="activity" active={view}>
            <ActivityFeed
              activity={activity}
              bundles={bundles}
              hasMore={activityHasMore}
              loadingMore={activityLoading}
              onLoadMore={loadMoreActivity}
            />
          </TabPanel>
          <TabPanel id="waiting" active={view}>
            <TeamWaitingView
              bundles={bundles}
              tasks={tasks}
              goals={goals}
              agentTasks={agentTasks}
              artifacts={artifacts}
            />
          </TabPanel>
        </>
      )}
    </div>
  );
}
