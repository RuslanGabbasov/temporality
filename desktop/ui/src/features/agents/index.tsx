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
import { Spinner, Tabs, TabPanel } from "../../design";
import { useLocale } from "../../i18n";
import { ensureActiveWorkSession } from "../sessions/activeSession";
import { AgentActivityPanel } from "./AgentActivityPanel";
import { ArtifactWorkspace } from "./ArtifactWorkspace";
import { BackgroundRunsPanel } from "./BackgroundRunsPanel";
import { DialogWorkspace } from "./DialogWorkspace";
import {
  applyReview,
  deleteArtifact,
  loadActivity,
  loadAgentTasks,
  loadAgents,
  loadArtifact,
  loadArtifacts,
  reviewArtifact,
  updateArtifact,
} from "./api";
import {
  consumeComposerDraft,
  consumeDialogJump,
  consumeNewDialogJump,
  consumeRunJump,
  onComposerDraft,
  onDialogJump,
  onNewDialogJump,
  onRunJump,
  type DialogJump,
} from "./navigation";
import { useReloadOnEvents, useReloadOnStateSnapshot } from "../../app/useAsync";
import "./agents.css";

type AgentsTab = "dialog" | "activity" | "runs";

/** Выбранный диалог переживает перезапуск клиента (§3.2). */
const SELECTED_DIALOG_KEY = "temporality.desktop.agents.selected-dialog";

function loadSelectedDialog(): string | undefined {
  return globalThis.localStorage?.getItem(SELECTED_DIALOG_KEY) ?? undefined;
}

export function AgentsScreen() {
  const { t } = useLocale();
  const [tab, setTab] = useState<AgentsTab>("dialog");
  const [tasks, setTasks] = useState<AgentTask[]>([]);
  const [activity, setActivity] = useState<AgentActivity[]>([]);
  const [artifacts, setArtifacts] = useState<Artifact[]>([]);
  const [agents, setAgents] = useState<Agent[]>([]);
  const [drafts, setDrafts] = useState<AgentTask[]>([]);
  const [selectedTaskId, setSelectedTaskId] = useState<string | undefined>(() => loadSelectedDialog());
  // Артефакт открыт на рабочей поверхности (§11) и переход к карточке
  // вопроса из внешнего раздела (§10).
  const [workspaceArtifactId, setWorkspaceArtifactId] = useState<string | undefined>();
  const [jump, setJump] = useState<DialogJump | undefined>();
  // Черновик, подготовленный разделом репозиториев (§20 «работать в этой папке»).
  const [prefillDraft, setPrefillDraft] = useState<string | undefined>();
  // Переход к карточке Run из уведомления (N-06): вкладка «Раны» + карточка.
  const [runJumpId, setRunJumpId] = useState<string | undefined>();
  // Шаг трассы, к которому ведёт переход (§10.2): чтобы попадать на конкретный
  // шаг, а не в начало большого журнала.
  const [runJumpStep, setRunJumpStep] = useState<string | undefined>();
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | undefined>();
  const [tasksVersion, setTasksVersion] = useState(0);
  const [loadVersion, setLoadVersion] = useState(0);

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
  }, [loadVersion]);

  // Каталог агентов живёт в снимке State Sync: прочитанный до загрузки
  // bootstrap-снимка, он оставался пустым («пустой список агентов при новом
  // диалоге») — перечитываем по сигналу «снимок применён» (§16.3).
  useReloadOnStateSnapshot(useCallback(() => setLoadVersion((version) => version + 1), []));

  // Задачи/раны живут в событиях: карточки запуска в ленте диалога должны
  // показывать свежий статус и прогресс без перезахода на экран (§5).
  useReloadOnEvents(
    useCallback(() => setTasksVersion((version) => version + 1), []),
    (type) => type.startsWith("run.") || type.startsWith("task."),
  );

  useEffect(() => {
    let cancelled = false;
    void loadAgentTasks()
      .then((loaded) => {
        if (cancelled) return;
        setTasks(loaded);
        setSelectedTaskId((prev) => prev ?? loaded[0]?.id);
      })
      .catch(() => undefined);
    return () => {
      cancelled = true;
    };
  }, [tasksVersion]);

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

  const selectDialog = useCallback((id: string) => {
    setSelectedTaskId(id);
    globalThis.localStorage?.setItem(SELECTED_DIALOG_KEY, id);
  }, []);

  const openArtifact = useCallback((id: string) => {
    setWorkspaceArtifactId(id);
  }, []);

  // Артефакт мог не попасть в список (ссылка в ответе агента) — догружаем
  // объект для просмотрщика.
  useEffect(() => {
    const id = workspaceArtifactId;
    if (id === undefined || artifacts.some((item) => item.id === id)) return;
    let cancelled = false;
    void loadArtifact(id).then((full) => {
      if (!cancelled && full !== null) {
        setArtifacts((prev) => (prev.some((item) => item.id === id) ? prev : [full, ...prev]));
      }
    });
    return () => {
      cancelled = true;
    };
  }, [workspaceArtifactId, artifacts]);

  // Переход из Waiting for Me и доски активности (§10): открываем раздел,
  // вкладку диалога и прокручиваем к нужной карточке. Пока экран не
  // смонтирован, событие откладывается — забираем отложенное при монтировании
  // (иначе выбор диалога и скролл терялись: раздел переключался «в никуда»).
  useEffect(() => onDialogJump((next) => {
    consumeDialogJump(); // доставлено живьём — не оставляем отложенную копию
    setTab("dialog");
    selectDialog(next.taskId);
    setJump(next);
  }), [selectDialog]);

  useEffect(() => {
    const pending = consumeDialogJump();
    if (!pending) return;
    setTab("dialog");
    selectDialog(pending.taskId);
    setJump(pending);
  }, [selectDialog]);

  // Переход из уведомления к фоновому Run (N-06): вкладка «Раны», карточка
  // Run открывается с контекстом. Если известен конкретный шаг трассы —
  // попадаем на него (§10.2), а не в начало журнала.
  useEffect(() => onRunJump((next) => {
    consumeRunJump();
    setTab("runs");
    setRunJumpId(next.runId);
    setRunJumpStep(next.stepKey);
  }), []);

  useEffect(() => {
    const pending = consumeRunJump();
    if (!pending) return;
    setTab("runs");
    setRunJumpId(pending.runId);
    setRunJumpStep(pending.stepKey);
  }, []);

  // Черновик из раздела репозиториев (§20): «работать в этой папке» кладёт в
  // композер `@folder:<путь>`. Как и переходы, событие может прийти до
  // монтирования экрана — забираем отложенную копию при монтировании.
  useEffect(() => onComposerDraft((text) => {
    consumeComposerDraft();
    setTab("dialog");
    setPrefillDraft(text);
  }), []);

  useEffect(() => {
    const pending = consumeComposerDraft();
    if (!pending) return;
    setTab("dialog");
    setPrefillDraft(pending);
  }, []);

  // Новый диалог: черновой поток до первого сообщения; после отправки сервер
  // создаёт разговор с тем же ключом, поток остаётся на месте без скачков.
  //
  // Начало работы само создаёт рабочую сессию: человек не должен сначала
  // придумывать имя и разбираться, что с чем связано. Сессия получает имя из
  // того, с кем он начинает (агент), и дальше в ней живёт вся эта работа.
  const handleNewDialog = useCallback(() => {
    const id = `dialog-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 6)}`;
    const at = new Date().toISOString();
    const agentName = agents[0]?.name;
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
    globalThis.localStorage?.setItem(SELECTED_DIALOG_KEY, id);
    void ensureActiveWorkSession({ agentName });
  }, [agents, t]);

  // Новый диалог извне (§13 «Командная палитра и быстрые действия»): горячая
  // клавиша и палитра просят создать диалог тем же путём, что и кнопка.
  // Эффект стоит ниже объявления handleNewDialog — иначе тот ещё не создан.
  useEffect(() => {
    const open = () => {
      consumeNewDialogJump();
      setTab("dialog");
      handleNewDialog();
    };
    const unsubscribe = onNewDialogJump(open);
    if (consumeNewDialogJump()) open();
    return unsubscribe;
  }, [handleNewDialog]);

  const handleDraftAgent = useCallback((id: string, agentId: string) => {
    setDrafts((prev) => prev.map((draft) => (draft.id === id ? { ...draft, agent_id: agentId } : draft)));
  }, []);

  // Диалог удалён/заархивирован (§3.2): убираем из состояния и выбора.
  const handleDialogDeleted = useCallback((id: string) => {
    setDrafts((prev) => prev.filter((draft) => draft.id !== id));
    setTasks((prev) => prev.filter((task) => task.id !== id));
    setSelectedTaskId((prev) => (prev === id ? undefined : prev));
  }, []);

  // Удаление артефакта (§11): закрываем просмотрщик и убираем из списка.
  const handleDeleteArtifact = useCallback(async (id: string): Promise<boolean> => {
    const ok = await deleteArtifact(id);
    if (ok) {
      setArtifacts((prev) => prev.filter((item) => item.id !== id));
      setWorkspaceArtifactId((prev) => (prev === id ? undefined : prev));
    }
    return ok;
  }, []);

  const allTasks = useMemo(() => {
    const draftIds = new Set(drafts.map((draft) => draft.id));
    return [...drafts, ...tasks.filter((task) => !draftIds.has(task.id))];
  }, [drafts, tasks]);

  // Правка артефакта на рабочей поверхности: черновик на месте, approved →
  // новая редакция (как в разделе «Артефакты»).
  const handleEdit = useCallback(async (cmd: UpdateArtifactCommand): Promise<boolean> => {
    const updated = await updateArtifact(cmd);
    if (updated === null) return false;
    setArtifacts((prev) => prev.map((item) => (item.id === updated.id ? updated : item)));
    return true;
  }, []);

  const workspaceArtifact =
    workspaceArtifactId === undefined
      ? undefined
      : artifacts.find((item) => item.id === workspaceArtifactId);

  return (
    <div className="screen agents-screen">
      <div className="agents-screen__bar">
        <h1>{t("nav.agents")}</h1>
        <Tabs
          className="agents-screen__tabs"
          tabs={[
            { id: "dialog", label: t("agents.tabDialogs") },
            {
              id: "activity",
              label: t("agents.tabActivity", {
                count: tasks.filter((task) => task.status !== "completed").length,
              }),
            },
            {
              id: "runs",
              label: t("agents.tabRuns"),
            },
          ]}
          active={tab}
          onChange={(id) => setTab(id as AgentsTab)}
          ariaLabel={t("agents.tabsAria")}
        />
      </div>
      {error && <div className="error-banner">{t("common.loadError", { error })}</div>}
      {loading ? (
        <Spinner label={t("agents.loading")} />
      ) : (
        <>
          <TabPanel className="agents-screen__panel" id="dialog" active={tab}>
            <DialogWorkspace
              tasks={allTasks}
              artifacts={artifacts}
              agents={agents}
              draftIds={drafts.map((draft) => draft.id)}
              selectedTaskId={selectedTaskId}
              onSelectTask={selectDialog}
              onOpenArtifact={openArtifact}
              onNewDialog={handleNewDialog}
              onDraftAgent={handleDraftAgent}
              onDialogDeleted={handleDialogDeleted}
              scrollToQuestionId={jump?.questionId}
              prefillDraft={prefillDraft}
              onPrefillConsumed={() => setPrefillDraft(undefined)}
            />
          </TabPanel>
          <TabPanel className="agents-screen__panel" id="activity" active={tab}>
            <AgentActivityPanel tasks={tasks} activity={activity} />
          </TabPanel>
          <TabPanel className="agents-screen__panel" id="runs" active={tab}>
            <BackgroundRunsPanel openRunId={runJumpId} openStepKey={runJumpStep} />
          </TabPanel>
        </>
      )}
      {workspaceArtifact !== undefined && (
        <ArtifactWorkspace
          artifacts={artifacts}
          artifactId={workspaceArtifact.id}
          onReview={handleReview}
          onEdit={handleEdit}
          onDelete={handleDeleteArtifact}
          onBack={() => setWorkspaceArtifactId(undefined)}
        />
      )}
    </div>
  );
}
