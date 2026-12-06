/**
 * Team OS (§5, §19.4): My Workspaces, &#1082;&#1072;&#1088;&#1090;&#1086;&#1095;&#1082;&#1072; Workspace, Team Overview,
 * Kanban, Timeline, Goals, Dependencies, Activity Feed, Waiting for Me &#1082;&#1086;&#1084;&#1072;&#1085;&#1076;&#1085;&#1086;&#1075;&#1086;
 * &#1091;&#1088;&#1086;&#1074;&#1085;&#1103;. &#1069;&#1082;&#1088;&#1072;&#1085; &#1087;&#1086;&#1082;&#1072;&#1079;&#1099;&#1074;&#1072;&#1077;&#1090; &#1085;&#1077; &#1087;&#1077;&#1088;&#1077;&#1095;&#1077;&#1085;&#1100; &#1079;&#1072;&#1076;&#1072;&#1095;, &#1072; &#1076;&#1074;&#1080;&#1078;&#1077;&#1085;&#1080;&#1077; &#1082;&#1086;&#1084;&#1072;&#1085;&#1076; &#1082; &#1088;&#1077;&#1079;&#1091;&#1083;&#1100;&#1090;&#1072;&#1090;&#1072;&#1084;.
 */

import { useEffect, useState } from "react";

import type { ActivityEntry, AgentTask, Artifact, Goal, Task } from "../../api/types";
import { EmptyState, Spinner, Tabs, TabPanel } from "../../design";
import { loadArtifacts } from "../agents/api";
import { loadTeamData, myWorkspaces } from "./api";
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
  const [view, setView] = useState<WorkspacesView>("my");
  const [bundles, setBundles] = useState<WorkspaceBundle[]>([]);
  const [goals, setGoals] = useState<Goal[]>([]);
  const [tasks, setTasks] = useState<Task[]>([]);
  const [agentTasks, setAgentTasks] = useState<AgentTask[]>([]);
  const [activity, setActivity] = useState<ActivityEntry[]>([]);
  const [artifacts, setArtifacts] = useState<Artifact[]>([]);
  const [selectedId, setSelectedId] = useState<string | undefined>();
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

  const mine = myWorkspaces(bundles);

  return (
    <div className="screen workspaces-screen">
      <h1>Workspaces</h1>
      {error && <div className="error-banner">&#1054;&#1096;&#1080;&#1073;&#1082;&#1072; &#1079;&#1072;&#1075;&#1088;&#1091;&#1079;&#1082;&#1080;: {error}</div>}
      <Tabs
        tabs={[
          { id: "my", label: `My Workspaces (${mine.length})` },
          { id: "team", label: "Team Overview" },
          { id: "kanban", label: "Kanban" },
          { id: "timeline", label: "Timeline" },
          { id: "goals", label: `Goals (${goals.length})` },
          { id: "deps", label: "Dependencies" },
          { id: "activity", label: "Activity Feed" },
          { id: "waiting", label: "Waiting for Me" },
        ]}
        active={view}
        onChange={(id) => setView(id as WorkspacesView)}
        ariaLabel="&#1055;&#1088;&#1077;&#1076;&#1089;&#1090;&#1072;&#1074;&#1083;&#1077;&#1085;&#1080;&#1103; Team OS"
      />
      {loading ? (
        <Spinner label="&#1047;&#1072;&#1075;&#1088;&#1091;&#1079;&#1082;&#1072; Team OS" />
      ) : bundles.length === 0 ? (
        <EmptyState title="Workspace &#1087;&#1086;&#1082;&#1072; &#1085;&#1077;&#1090;" description="&#1050;&#1086;&#1084;&#1072;&#1085;&#1076;&#1085;&#1099;&#1077; &#1087;&#1088;&#1086;&#1089;&#1090;&#1088;&#1072;&#1085;&#1089;&#1090;&#1074;&#1072; &#1087;&#1086;&#1103;&#1074;&#1103;&#1090;&#1089;&#1103; &#1079;&#1076;&#1077;&#1089;&#1100;." />
      ) : (
        <>
          <TabPanel id="my" active={view}>
            <MyWorkspaces
              bundles={mine}
              tasks={tasks}
              goals={goals}
              selectedId={selectedId}
              onSelect={setSelectedId}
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
