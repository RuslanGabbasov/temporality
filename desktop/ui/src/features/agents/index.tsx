/**
 * Agent Workspace (§6, §19.5): диалоги, активность агентов, артефакты.
 * Экран объединяет постановку задач, наблюдение за выполнением и результаты.
 */

import { useCallback, useEffect, useMemo, useState } from "react";

import type {
  Agent,
  AgentActivity,
  AgentTask,
  Artifact,
  ArtifactReviewCommand,
  UpdateArtifactCommand,
} from "../../api/types";
import { Spinner, Tabs, TabPanel, EmptyState } from "../../design";
import { useLocale } from "../../i18n";
import { AgentActivityPanel } from "./AgentActivityPanel";
import { ArtifactPreview } from "./ArtifactPreview";
import { ArtifactsPanel } from "./ArtifactsPanel";
import { DialogWorkspace } from "./DialogWorkspace";
import { applyReview, loadActivity, loadAgentTasks, loadAgents, loadArtifacts, reviewArtifact, updateArtifact } from "./api";
import "./agents.css";

type AgentsTab = "dialog" | "activity" | "artifacts";

export function AgentsScreen() {
  const { t } = useLocale();
  const [tab, setTab] = useState<AgentsTab>("dialog");
  const [tasks, setTasks] = useState<AgentTask[]>([]);
  const [activity, setActivity] = useState<AgentActivity[]>([]);
  const [artifacts, setArtifacts] = useState<Artifact[]>([]);
  const [agents, setAgents] = useState<Agent[]>([]);
  const [drafts, setDrafts] = useState<AgentTask[]>([]);
  const [selectedTaskId, setSelectedTaskId] = useState<string | undefined>();
  const [selectedArtifactId, setSelectedArtifactId] = useState<string | undefined>();
  const [previewArtifactId, setPreviewArtifactId] = useState<string | undefined>();
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | undefined>();

  useEffect(() => {
    let cancelled = false;
    Promise.all([loadAgentTasks(), loadActivity(), loadArtifacts(), loadAgents()])
      .then(([loadedTasks, loadedActivity, loadedArtifacts, loadedAgents]) => {
        if (cancelled) return;
        setTasks(loadedTasks);
        setActivity(loadedActivity);
        setArtifacts(loadedArtifacts);
        setAgents(loadedAgents);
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
    setPreviewArtifactId(id);
  }, []);

  // Правка артефакта: черновик на месте, approved → новая редакция (draft v+1).
  const handleArtifactEdit = useCallback(async (cmd: UpdateArtifactCommand): Promise<boolean> => {
    const updated = await updateArtifact(cmd);
    if (updated === null) return false;
    setArtifacts((prev) => prev.map((item) => (item.id === updated.id ? updated : item)));
    return true;
  }, []);

  // Новый диалог: черновой поток до первого сообщения; после отправки сервер
  // создаёт разговор с тем же ключом, поток остаётся на месте без скачков.
  const handleNewDialog = useCallback(() => {
    const id = `dialog-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 6)}`;
    const at = new Date().toISOString();
    setDrafts((prev) => [
      {
        id,
        agent_id: agents[0]?.id ?? "",
        title: t("agents.newDialog"),
        status: "idle",
        artifact_ids: [],
        created_at: at,
        updated_at: at,
      },
      ...prev,
    ]);
    setSelectedTaskId(id);
  }, [agents, t]);

  const handleDraftAgent = useCallback((id: string, agentId: string) => {
    setDrafts((prev) => prev.map((draft) => (draft.id === id ? { ...draft, agent_id: agentId } : draft)));
  }, []);

  const allTasks = useMemo(() => {
    const draftIds = new Set(drafts.map((draft) => draft.id));
    return [...drafts, ...tasks.filter((task) => !draftIds.has(task.id))];
  }, [drafts, tasks]);

  // Артефакт для предпросмотра: из списка; если чип ссылается на ещё не
  // попавший в список артефакт — минимальная заглушка, контент придёт по id.
  const previewArtifact =
    previewArtifactId === undefined
      ? null
      : (artifacts.find((item) => item.id === previewArtifactId) ?? {
          id: previewArtifactId,
          kind: "document" as const,
          title: previewArtifactId,
          created_at: new Date().toISOString(),
          current_version: "",
          versions: [],
          review_state: "pending" as const,
        });

  return (
    <div className="screen agents-screen">
      <h1>Agents</h1>
      {error && <div className="error-banner">{t("common.loadError", { error })}</div>}
      <Tabs
        tabs={[
          { id: "dialog", label: t("agents.tabDialogs") },
          { id: "activity", label: t("agents.tabActivity", { count: tasks.filter((task) => task.status !== "completed").length }) },
          { id: "artifacts", label: t("agents.tabArtifacts", { count: artifacts.length }) },
        ]}
        active={tab}
        onChange={(id) => setTab(id as AgentsTab)}
        ariaLabel={t("agents.tabsAria")}
      />
      {loading ? (
        <Spinner label={t("agents.loading")} />
      ) : (
        <>
          <TabPanel id="dialog" active={tab}>
            {tasks.length === 0 ? (
              <EmptyState
                title={t("agents.noDialogs")}
                description={t("agents.noDialogsDesc")}
              />
            ) : (
              <DialogWorkspace
                tasks={allTasks}
                artifacts={artifacts}
                agents={agents}
                draftIds={drafts.map((draft) => draft.id)}
                selectedTaskId={selectedTaskId}
                onSelectTask={setSelectedTaskId}
                onOpenArtifact={openArtifact}
                onNewDialog={handleNewDialog}
                onDraftAgent={handleDraftAgent}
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
              onEdit={handleArtifactEdit}
            />
          </TabPanel>
        </>
      )}
      <ArtifactPreview
        artifact={previewArtifact}
        onClose={() => setPreviewArtifactId(undefined)}
        onReview={handleReview}
        onOpenArtifact={openArtifact}
      />
    </div>
  );
}
