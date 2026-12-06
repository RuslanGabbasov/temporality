/**
 * Agent Workspace (§6, §19.5): &#1076;&#1080;&#1072;&#1083;&#1086;&#1075;&#1080;, &#1072;&#1082;&#1090;&#1080;&#1074;&#1085;&#1086;&#1089;&#1090;&#1100; &#1072;&#1075;&#1077;&#1085;&#1090;&#1086;&#1074;, &#1072;&#1088;&#1090;&#1077;&#1092;&#1072;&#1082;&#1090;&#1099;.
 * &#1069;&#1082;&#1088;&#1072;&#1085; &#1086;&#1073;&#1098;&#1077;&#1076;&#1080;&#1085;&#1103;&#1077;&#1090; &#1087;&#1086;&#1089;&#1090;&#1072;&#1085;&#1086;&#1074;&#1082;&#1091; &#1079;&#1072;&#1076;&#1072;&#1095;, &#1085;&#1072;&#1073;&#1083;&#1102;&#1076;&#1077;&#1085;&#1080;&#1077; &#1079;&#1072; &#1074;&#1099;&#1087;&#1086;&#1083;&#1085;&#1077;&#1085;&#1080;&#1077;&#1084; &#1080; &#1088;&#1077;&#1079;&#1091;&#1083;&#1100;&#1090;&#1072;&#1090;&#1099;.
 */

import { useCallback, useEffect, useState } from "react";

import type {
  AgentActivity,
  AgentTask,
  Artifact,
  ArtifactReviewCommand,
} from "../../api/types";
import { Spinner, Tabs, TabPanel, EmptyState } from "../../design";
import { AgentActivityPanel } from "./AgentActivityPanel";
import { ArtifactsPanel } from "./ArtifactsPanel";
import { DialogWorkspace } from "./DialogWorkspace";
import { applyReview, loadActivity, loadAgentTasks, loadArtifacts, reviewArtifact } from "./api";
import "./agents.css";

type AgentsTab = "dialog" | "activity" | "artifacts";

export function AgentsScreen() {
  const [tab, setTab] = useState<AgentsTab>("dialog");
  const [tasks, setTasks] = useState<AgentTask[]>([]);
  const [activity, setActivity] = useState<AgentActivity[]>([]);
  const [artifacts, setArtifacts] = useState<Artifact[]>([]);
  const [selectedTaskId, setSelectedTaskId] = useState<string | undefined>();
  const [selectedArtifactId, setSelectedArtifactId] = useState<string | undefined>();
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | undefined>();

  useEffect(() => {
    let cancelled = false;
    Promise.all([loadAgentTasks(), loadActivity(), loadArtifacts()])
      .then(([loadedTasks, loadedActivity, loadedArtifacts]) => {
        if (cancelled) return;
        setTasks(loadedTasks);
        setActivity(loadedActivity);
        setArtifacts(loadedArtifacts);
        setSelectedTaskId((prev) => prev ?? loadedTasks[0]?.id);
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

  const handleReview = useCallback(
    (artifact: Artifact, action: ArtifactReviewCommand["action"], comment: string) => {
      void reviewArtifact({
        artifact_id: artifact.id,
        version_id: artifact.current_version,
        action,
        comment: comment.trim() || undefined,
      }).then((updated) => {
        const next = updated ?? applyReview(artifact, action);
        setArtifacts((prev) => prev.map((item) => (item.id === next.id ? next : item)));
      });
    },
    [],
  );

  const openArtifact = useCallback((id: string) => {
    setTab("artifacts");
    setSelectedArtifactId(id);
  }, []);

  return (
    <div className="screen agents-screen">
      <h1>Agents</h1>
      {error && <div className="error-banner">&#1054;&#1096;&#1080;&#1073;&#1082;&#1072; &#1079;&#1072;&#1075;&#1088;&#1091;&#1079;&#1082;&#1080;: {error}</div>}
      <Tabs
        tabs={[
          { id: "dialog", label: "&#1044;&#1080;&#1072;&#1083;&#1086;&#1075;&#1080;" },
          { id: "activity", label: `&#1040;&#1082;&#1090;&#1080;&#1074;&#1085;&#1086;&#1089;&#1090;&#1100; (${tasks.filter((t) => t.status !== "completed").length})` },
          { id: "artifacts", label: `&#1040;&#1088;&#1090;&#1077;&#1092;&#1072;&#1082;&#1090;&#1099; (${artifacts.length})` },
        ]}
        active={tab}
        onChange={(id) => setTab(id as AgentsTab)}
        ariaLabel="&#1056;&#1072;&#1079;&#1076;&#1077;&#1083;&#1099; Agent Workspace"
      />
      {loading ? (
        <Spinner label="&#1047;&#1072;&#1075;&#1088;&#1091;&#1079;&#1082;&#1072; Agent Workspace" />
      ) : (
        <>
          <TabPanel id="dialog" active={tab}>
            {tasks.length === 0 ? (
              <EmptyState
                title="&#1044;&#1080;&#1072;&#1083;&#1086;&#1075;&#1086;&#1074; &#1087;&#1086;&#1082;&#1072; &#1085;&#1077;&#1090;"
                description="&#1047;&#1072;&#1076;&#1072;&#1095;&#1080; &#1072;&#1075;&#1077;&#1085;&#1090;&#1086;&#1074; &#1080; &#1076;&#1080;&#1072;&#1083;&#1086;&#1075;&#1080; &#1087;&#1086;&#1103;&#1074;&#1103;&#1090;&#1089;&#1103; &#1079;&#1076;&#1077;&#1089;&#1100;."
              />
            ) : (
              <DialogWorkspace
                tasks={tasks}
                artifacts={artifacts}
                selectedTaskId={selectedTaskId}
                onSelectTask={setSelectedTaskId}
                onOpenArtifact={openArtifact}
              />
            )}
          </TabPanel>
          <TabPanel id="activity" active={tab}>
            <AgentActivityPanel tasks={tasks} activity={activity} />
          </TabPanel>
          <TabPanel id="artifacts" active={tab}>
            <ArtifactsPanel
              artifacts={artifacts}
              selectedId={selectedArtifactId}
              onSelect={setSelectedArtifactId}
              onReview={handleReview}
            />
          </TabPanel>
        </>
      )}
    </div>
  );
}
