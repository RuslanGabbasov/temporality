/**
 * Team OS (§5, §19.4): My Workspaces, карточка Workspace, Team Overview,
 * Kanban, Timeline, Goals, Dependencies, Activity Feed, Waiting for Me командного
 * уровня. Экран показывает не перечень задач, а движение команд к результатам.
 */

import { useEffect, useState } from "react";

import type { ActivityEntry, AgentTask, Artifact, Goal, Task } from "../../api/types";
import { EmptyState, Spinner, Tabs, TabPanel } from "../../design";
import { useLocale } from "../../i18n";
import { loadArtifacts } from "../agents/api";
import { loadTeamData, myWorkspaces, createGoal } from "./api";
import { KanbanView, TimelineView } from "./BoardViews";
import {
  ActivityFeed,
  DependenciesView,
  GoalsView,
  TeamOverview,
  TeamWaitingView,
} from "./TeamViews";
import { MyWorkspaces } from "./WorkspaceOverview";
import type { WorkspaceBundle } from "./types";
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

export function WorkspacesScreen() {
  const { t } = useLocale();
  const [view, setView] = useState<WorkspacesView>("my");
  const [bundles, setBundles] = useState<WorkspaceBundle[]>([]);
  const [goals, setGoals] = useState<Goal[]>([]);
  const [tasks, setTasks] = useState<Task[]>([]);
  const [agentTasks, setAgentTasks] = useState<AgentTask[]>([]);
  const [activity, setActivity] = useState<ActivityEntry[]>([]);
  const [artifacts, setArtifacts] = useState<Artifact[]>([]);
  const [selectedId, setSelectedId] = useState<string | undefined>();
  const [me, setMe] = useState("");
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | undefined>();

  useEffect(() => {
    let cancelled = false;
    Promise.all([loadTeamData(), loadArtifacts()])
      .then(([data, loadedArtifacts]) => {
        if (cancelled) return;
        setBundles(data.bundles);
        setGoals(data.goals);
        setTasks(data.tasks);
        setAgentTasks(data.agentTasks);
        setMe(data.currentUser);
        setActivity(data.activity);
        setArtifacts(loadedArtifacts);
        setSelectedId((prev) => prev ?? data.bundles[0]?.workspace.id);
        setLoading(false);
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        setError(err instanceof Error ? err.message : String(err));
        setLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, []);

  const mine = myWorkspaces(bundles, me);

  // Создание цели проекта: цель сразу появляется в списке (Goal ↔ Saga).
  const handleCreateGoal = (workspaceId: string, title: string) => {
    void createGoal({ title, workspace_id: workspaceId }).then((goal) => {
      if (goal !== null) setGoals((prev) => [...prev, goal]);
    });
  };

  return (
    <div className="screen workspaces-screen">
      <h1>Workspaces</h1>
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
            />
          </TabPanel>
          <TabPanel id="team" active={view}>
            <TeamOverview bundles={bundles} tasks={tasks} goals={goals} agentTasks={agentTasks} />
          </TabPanel>
          <TabPanel id="kanban" active={view}>
            <KanbanView tasks={tasks} />
          </TabPanel>
          <TabPanel id="timeline" active={view}>
            <TimelineView tasks={tasks} />
          </TabPanel>
          <TabPanel id="goals" active={view}>
            <GoalsView goals={goals} bundles={bundles} />
          </TabPanel>
          <TabPanel id="deps" active={view}>
            <DependenciesView bundles={bundles} />
          </TabPanel>
          <TabPanel id="activity" active={view}>
            <ActivityFeed activity={activity} bundles={bundles} />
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
