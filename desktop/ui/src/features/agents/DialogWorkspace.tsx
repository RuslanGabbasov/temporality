/**
 * Диалог с агентом (§6.2): быстрый ввод, визуальный стриминг ответа, параллельные
 * независимые операции, вложения и ссылки на задачи. Состояние долгой работы живёт
 * в AgentTask, диалог — только представление.
 */

import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";

import type { Agent, AgentTask, Artifact, DialogMessage } from "../../api/types";
import { Badge, Button, EmptyState, Markdown, Select, cx, formatTime } from "../../design";
import { getDesktopClient } from "../../api/client";
import { bytesToBase64 } from "../../api/base64";
import { cancelOperation, deleteDialog, loadDialog, sendMessage } from "./api";
import { emptyDraft, getDraftStorage, loadDrafts, saveDrafts, type ComposerDraft } from "./drafts";
import { filterMentionOptions, insertMention, mentionTokenAt, type MentionOption } from "./mentions";
import { AGENT_ACTIVE_STATUSES, buildTimeline, displayToolName, groupTimeline, type TimelineNode } from "@temporality/ui-core";
import { countWorkRuns, EventFeed, QuestionBlock } from "./TimelineBlocks";
import { DialogContextPanel, type PendingQuestionRef } from "./DialogContextPanel";
import { buildPlanView } from "./planView";
import { useActiveProject } from "../../app/activeProject";
import { StatusBadge } from "./StatusBadge";
import { ConfirmDialog } from "../../shared";
import { useLocale } from "../../i18n";
import type { MessageKey } from "../../i18n";
import {
  applyToken,
  cancelStream,
  completeStream,
  failStream,
  isBusy,
  waitingStream,
  type StreamState,
} from "./streaming";
import { CopyIcon, DialogIcon, PaperclipIcon, SendIcon, TaskIcon, TrashIcon } from "./icons";
import { deriveTurnPhase, type TurnPhase } from "./turnState";

/** Примеры запросов для пустого диалога — подставляются в поле ввода. */
const EXAMPLE_KEYS: MessageKey[] = ["agents.example1", "agents.example2", "agents.example3"];

/** Компактная подпись текущего хода (§5.4) по его фазе. */
const TURN_LABEL: Record<TurnPhase, MessageKey> = {
  idle: "agents.typing",
  working: "agents.turnWorking",
  waiting_tool: "agents.turnWaitingTool",
  waiting_user: "agents.turnWaitingUser",
  error: "agents.typing",
};

/**
 * Типы событий, обновляющие диалог (зеркало desktopDialogEventTypes сервера):
 * по ним догружается durable-история — события, а не опрос, — основной
 * механизм обновления ленты (§6). agent.completed приходит и как
 * conversation.task_result (итог фоновой задачи доставлен в разговор):
 * сервер кладёт в data.thread_id id потока диалога.
 */
const DIALOG_EVENT_TYPES = new Set([
  "run.user_note",
  "agent.message",
  "agent.summary",
  "agent.completed",
  "turn.started",
  "turn.completed",
  "turn.failed",
  "model.completed",
  "tool.started",
  "tool.completed",
  "tool.failed",
  "tool.blocked",
  "tool.requested",
  "tool.cancelled",
  "tool.denied",
  "human.requested",
  "human.answered",
  "human.cancelled",
  "human.timed_out",
  "human.rejected",
  "human.reasked",
  "agent.asked",
  "agent.answer.received",
  "agent.message.received",
  "agent.replied",
  "agent.followup_started",
  "agent.ask_expired",
  "agent.ask_undeliverable",
  "run.started",
  "run.completed",
  "run.failed",
  "artifact.authored",
  "artifact.updated",
]);

/** Активна ли операция по серверному статусу (§9/§9.3 плана UX). */
function isServerActive(task: AgentTask): boolean {
  return AGENT_ACTIVE_STATUSES.has(task.status);
}

export interface DialogWorkspaceProps {
  tasks: AgentTask[];
  artifacts: Artifact[];
  /** Каталог агентов: выбор собеседника нового диалога. */
  agents: Agent[];
  /** Черновые потоки «Новый диалог» (ещё без разговора на сервере). */
  draftIds: string[];
  selectedTaskId?: string;
  onSelectTask: (id: string) => void;
  onOpenArtifact: (id: string) => void;
  onNewDialog: () => void;
  onDraftAgent: (id: string, agentId: string) => void;
  /** Диалог удалён/заархивирован — убрать его из состояния экрана. */
  onDialogDeleted: (id: string) => void;
  /** id карточки вопроса, к которой прокрутить (переход из Waiting for Me). */
  scrollToQuestionId?: string;
}

type ThreadKind = "dialog" | "task";

/** Диалог или задача: задача — поручение с источником/ожидаемым результатом. */
function threadKindOf(task: AgentTask): ThreadKind {
  return task.source_task_id !== undefined ||
    task.workspace_id !== undefined ||
    (task.expected_result ?? "") !== ""
    ? "task"
    : "dialog";
}

/** Окно «свежих» строк по умолчанию: пара рабочих дней с запасом на выходные. */
const RECENT_DAYS = 3;

export function DialogWorkspace({
  tasks,
  artifacts,
  agents,
  draftIds,
  selectedTaskId,
  onSelectTask,
  onOpenArtifact,
  onNewDialog,
  onDraftAgent,
  onDialogDeleted,
  scrollToQuestionId,
}: DialogWorkspaceProps) {
  const { t, locale } = useLocale();
  const { projectId: activeProjectId } = useActiveProject();
  const [messages, setMessages] = useState<Record<string, DialogMessage[]>>({});
  const [streams, setStreams] = useState<Record<string, StreamState>>({});
  // Черновики композера по потокам (§4.6): несохранённый текст и вложения
  // переживают переключение потоков и перезапуск приложения.
  const [drafts, setDrafts] = useState<Record<string, ComposerDraft>>(() => loadDrafts(getDraftStorage()));
  // Фильтр списка потоков: тип (все/диалоги/задачи) и показ старых —
  // минималистично; по умолчанию видны только актуальные строки.
  const [typeFilter, setTypeFilter] = useState<ThreadKind | "all">("all");
  const [showOlder, setShowOlder] = useState(false);
  // Поиск по списку диалогов и контекстная панель (§3.2/§9): панель
  // сворачивается, её открытое состояние — часть композиции рабочего места.
  const [query, setQuery] = useState("");
  const [contextOpen, setContextOpen] = useState(false);
  const [deleteTarget, setDeleteTarget] = useState<AgentTask | null>(null);
  const [mentionIndex, setMentionIndex] = useState(0);
  const [mentionSuppressed, setMentionSuppressed] = useState(false);
  const [loadError, setLoadError] = useState<string | undefined>();
  const bottomRef = useRef<HTMLDivElement | null>(null);
  const messagesRef = useRef<HTMLDivElement | null>(null);
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const stickToBottom = useRef(true);

  const threadId =
    selectedTaskId !== undefined && tasks.some((task) => task.id === selectedTaskId)
      ? selectedTaskId
      : tasks[0]?.id;
  const thread = tasks.find((t) => t.id === threadId);
  const agentName =
    thread !== undefined ? agents.find((agent) => agent.id === thread.agent_id)?.name : undefined;
  const threadMessages = threadId ? messages[threadId] : undefined;
  const isDraft = threadId !== undefined && draftIds.includes(threadId);
  // Текущий черновик композера — из карты черновиков активного потока.
  const draftEntry = (threadId !== undefined ? drafts[threadId] : undefined) ?? emptyDraft();
  const draft = draftEntry.text;
  const draftAttachments = draftEntry.attachments;
  const setDraft = (text: string): void => {
    if (threadId === undefined) return;
    setDrafts((prev) => ({ ...prev, [threadId]: { ...(prev[threadId] ?? emptyDraft()), text } }));
  };
  const setDraftAttachments = (update: (prev: string[]) => string[]): void => {
    if (threadId === undefined) return;
    setDrafts((prev) => {
      const current = prev[threadId] ?? emptyDraft();
      return { ...prev, [threadId]: { ...current, attachments: update(current.attachments) } };
    });
  };

  // Черновики сохраняются отложенно: не пишем в хранилище на каждый символ.
  useEffect(() => {
    const timer = setTimeout(() => saveDrafts(getDraftStorage(), drafts), 300);
    return () => clearTimeout(timer);
  }, [drafts]);
  // Единая лента общения и исполнения (§4.1 плана UX): переписка, ходы,
  // блоки инструментов и вопросы HITL — в одной хронологии; соседние
  // технические строки сворачиваются в группу активности, а «Ход N завершён»
  // молчит при model-строках (тихая семантика веба — в buildTimeline).
  const timeline = useMemo(() => {
    return buildTimeline(threadMessages ?? [], (key, vars) => t(key as MessageKey, vars), locale);
  }, [threadMessages, t, locale]);
  const nodes = useMemo(() => groupTimeline(timeline), [timeline]);
  // План и ожидающие решения (§9.2/§9.4) — контекстная панель, без дубля
  // переписки: источник — события той же ленты.
  const plan = useMemo(() => buildPlanView(threadMessages ?? []), [threadMessages]);
  const pendingQuestions = useMemo<PendingQuestionRef[]>(
    () =>
      timeline.flatMap((item) =>
        item.kind === "question" && item.state === "pending"
          ? [{ id: item.id, text: item.question }]
          : [],
      ),
    [timeline],
  );
  // Длительность шагов трассы: секунды с предыдущего элемента ленты.
  const elapsedById = useMemo(() => {
    const map = new Map<string, number>();
    let prev: number | undefined;
    for (const item of timeline) {
      const at = new Date(item.kind === "message" ? item.message.created_at : item.at).getTime();
      if (!Number.isFinite(at)) continue;
      if (prev !== undefined) {
        const delta = (at - prev) / 1000;
        if (delta >= 0.5) map.set(item.kind === "message" ? item.message.id : item.id, delta);
      }
      prev = at;
    }
    return map;
  }, [timeline]);
  // Упоминания «@»: автосаггест по задачам и артефактам (аналог MentionMenu веба).
  const mentionOptions = useMemo<MentionOption[]>(
    () => [
      ...tasks.map((task) => ({
        value: task.id,
        label: task.title,
        sub: t("agents.agentRole"),
        rank: 1,
      })),
      ...artifacts.map((artifact) => ({
        value: artifact.id,
        label: artifact.title,
        sub: t("agents.artifacts"),
        rank: 2,
      })),
    ],
    [tasks, artifacts, t],
  );
  const mentionToken = mentionSuppressed ? null : mentionTokenAt(draft);
  const mentionMatches =
    mentionToken !== null ? filterMentionOptions(mentionOptions, mentionToken.query).slice(0, 8) : [];
  const mentionOpen = mentionMatches.length > 0;

  function applyMention(option: MentionOption): void {
    if (mentionToken === null) return;
    const result = insertMention(draft, mentionToken, option);
    setDraft(result.text);
    setMentionSuppressed(true);
  }

  /** Название артефакта по id: из пропсов. */
  const attachmentTitle = (id: string): string =>
    artifacts.find((a) => a.id === id)?.title ?? id;

  // Загрузка диалога при выборе потока.
  useEffect(() => {
    if (!threadId || messages[threadId] !== undefined) return;
    let cancelled = false;
    loadDialog(threadId)
      .then((dialog) => {
        if (!cancelled) setMessages((prev) => ({ ...prev, [threadId]: dialog }));
      })
      .catch((err: unknown) => {
        if (!cancelled) setLoadError(err instanceof Error ? err.message : String(err));
      });
    return () => {
      cancelled = true;
    };
  }, [threadId, messages]);

  // Живой поток токенов и durable-догрузка (§6): дельты текста идут по
  // token_stream, события журнала догружают историю с debounce. Механизм
  // работает для всех потоков, а не только выбранного (§7.1); опрос — только
  // редкая страховка целостности выбранного потока.
  const messagesCache = useRef<Record<string, DialogMessage[]>>({});
  messagesCache.current = messages;
  const tasksCache = useRef<AgentTask[]>(tasks);
  tasksCache.current = tasks;
  const runToTask = useRef(new Map<string, string>());
  const refreshTimers = useRef(new Map<string, ReturnType<typeof setTimeout>>());

  // Догрузка истории диалога: журнал авторитетен, свежие сообщения
  // дописываются в ленту; новый ответ агента закрывает живой поток —
  // durable-сообщение заменяет собой временный блок генерации.
  const refreshThread = useCallback((id: string): void => {
    void loadDialog(id)
      .then((dialog) => {
        const current = messagesCache.current[id] ?? [];
        const known = new Set(current.map((message) => message.id));
        const fresh = dialog.filter((message) => !known.has(message.id));
        if (fresh.length > 0) {
          setMessages((prev) => ({ ...prev, [id]: [...(prev[id] ?? []), ...fresh] }));
        }
        const arrivedAgent = fresh.some((message) => message.role === "agent");
        if (arrivedAgent) {
          setStreams((prev) => {
            const state = prev[id];
            if (state === undefined || !isBusy(state)) return prev;
            return { ...prev, [id]: completeStream(state) };
          });
        }
      })
      .catch(() => undefined);
  }, []);

  const scheduleRefresh = useCallback(
    (id: string): void => {
      if (refreshTimers.current.has(id)) return;
      refreshTimers.current.set(
        id,
        setTimeout(() => {
          refreshTimers.current.delete(id);
          refreshThread(id);
        }, 400),
      );
    },
    [refreshThread],
  );

  useEffect(() => {
    // Поток/событие → поток-задача: события несут context.run/context.task,
    // для conversation-ходов ключ потока токенов выводится из пары run/task.
    // Итог фоновой задачи (conversation.task_result, тип agent.completed) несёт
    // поток в data.thread_id/task_id/run_id — journal-контекста у него нет.
    const dataString = (value: unknown): string => (typeof value === "string" ? value : "");
    const resolveThread = (taskId: string, runId: string, dialogThread = ""): string | undefined => {
      const candidates = [dialogThread, taskId, runToTask.current.get(runId) ?? "", runId];
      for (const candidate of candidates) {
        if (candidate !== "" && tasksCache.current.some((task) => task.id === candidate)) {
          return candidate;
        }
      }
      return undefined;
    };
    return getDesktopClient().subscribe((msg) => {
      if (msg.type === "token_stream") {
        const chunk = msg.payload;
        const id = resolveThread(chunk.task_id, chunk.run_id);
        if (id === undefined) return;
        setStreams((prev) => {
          const current = prev[id];
          const base = current !== undefined && isBusy(current) ? current : waitingStream();
          return { ...prev, [id]: applyToken(base, chunk) };
        });
        return;
      }
      if (msg.type !== "events") return;
      const dirty = new Set<string>();
      for (const env of msg.payload.events) {
        const runId = env.context?.run ?? dataString(env.data?.run_id);
        const taskId = env.context?.task ?? dataString(env.data?.task_id);
        const dialogThread = dataString(env.data?.thread_id);
        if (runId !== "" && taskId !== "") runToTask.current.set(runId, taskId);
        const id = resolveThread(taskId, runId, dialogThread);
        if (id !== undefined && DIALOG_EVENT_TYPES.has(env.event_type)) dirty.add(id);
      }
      for (const id of dirty) {
        if (id === threadId || messagesCache.current[id] !== undefined) scheduleRefresh(id);
      }
    });
  }, [threadId, scheduleRefresh]);

  // Страховочный догон выбранного потока: события — основной механизм
  // доставки, полинг — редкая проверка целостности (§6).
  useEffect(() => {
    if (!threadId) return;
    const timer = setInterval(() => refreshThread(threadId), 20000);
    return () => clearInterval(timer);
  }, [threadId, refreshThread]);

  useEffect(() => {
    const timers = refreshTimers.current;
    return () => {
      for (const timer of timers.values()) clearTimeout(timer);
    };
  }, []);

  // Авто-скролл «прилипает» к низу: прокручиваем при новых репликах, пока
  // пользователь сам не отмотал вверх — тогда позиция сохраняется.
  useEffect(() => {
    const el = messagesRef.current;
    if (el === null) return;
    const onScroll = () => {
      stickToBottom.current = el.scrollHeight - el.scrollTop - el.clientHeight < 96;
    };
    el.addEventListener("scroll", onScroll, { passive: true });
    return () => el.removeEventListener("scroll", onScroll);
  }, [threadId]);

  useEffect(() => {
    if (stickToBottom.current) {
      bottomRef.current?.scrollIntoView({ behavior: "smooth", block: "end" });
    }
  }, [threadMessages, streams]);

  // Прокрутка к карточке вопроса (§10): переход из Waiting for Me или панели
  // контекста срабатывает один раз на запрос, когда карточка уже отрисована.
  const jumpToQuestion = useCallback((questionId: string): void => {
    document
      .getElementById(`question-${questionId}`)
      ?.scrollIntoView({ behavior: "smooth", block: "center" });
  }, []);
  const consumedJump = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (scrollToQuestionId === undefined || consumedJump.current === scrollToQuestionId) return;
    if (document.getElementById(`question-${scrollToQuestionId}`) === null) return;
    consumedJump.current = scrollToQuestionId;
    jumpToQuestion(scrollToQuestionId);
  }, [scrollToQuestionId, threadMessages, jumpToQuestion]);

  // Активные операции (§9): клиентский стрим ИЛИ известный «в полёте» статус
  // сервера. Неизвестные состояния активностью не считаются (§9.3).
  const activeCount = useMemo(() => {
    const ids = new Set<string>([...tasks.map((task) => task.id), ...Object.keys(streams)]);
    let count = 0;
    for (const id of ids) {
      const task = tasks.find((candidate) => candidate.id === id);
      const stream = streams[id];
      if ((stream !== undefined && isBusy(stream)) || (task !== undefined && isServerActive(task))) {
        count += 1;
      }
    }
    return count;
  }, [tasks, streams]);
  const currentStream = threadId !== undefined ? streams[threadId] : undefined;
  const currentBusy = currentStream !== undefined && isBusy(currentStream);
  const currentActive = currentBusy || (thread !== undefined && isServerActive(thread));
  // Технические значения причины блокировки показываем по-человечески (§3.3):
  // «cancelled»/«failed» — это статусы, а не причины для пользователя.
  const blockedReason = thread?.blocked_reason ?? "";
  const blockerText =
    blockedReason === "cancelled"
      ? t("agents.workStopped")
      : thread?.status === "failed" || blockedReason === "failed"
        ? t("agents.workFailed")
        : blockedReason;
  const [notice, setNotice] = useState<string | null>(null);

  // Короткая обратная связь над полем ввода («Скопировано», «Задача создана»).
  function flashNotice(text: string): void {
    setNotice(text);
    setTimeout(() => setNotice(null), 2500);
  }

  async function copyMessage(content: string): Promise<void> {
    try {
      await navigator.clipboard.writeText(content);
      flashNotice(t("common.copied"));
    } catch {
      // без доступа к буферу обмена молча пропускаем
    }
  }

  async function createTaskFromAnswer(content: string): Promise<void> {
    const firstLine = content.split("\n").find((line) => line.trim().length > 0)?.trim() ?? "";
    try {
      await getDesktopClient().invoke("create_task", {
        cmd: {
          text: firstLine.slice(0, 120),
          title: firstLine.slice(0, 120),
          description: content,
          project_id: activeProjectId,
        },
      });
      flashNotice(t("agents.taskFromAnswerCreated"));
    } catch {
      flashNotice(t("common.error"));
    }
  }

  // Файл → артефакт на сервере → чип вложения к сообщению.
  async function uploadFile(file: File): Promise<void> {
    try {
      const data = bytesToBase64(new Uint8Array(await file.arrayBuffer()));
      const artifact = await getDesktopClient().invoke<Artifact>("upload_chat_attachment", {
        name: file.name,
        data_base64: data,
        dataBase64: data,
      });
      setDraftAttachments((prev) => [...prev, artifact.id]);
      flashNotice(artifact.title);
    } catch {
      flashNotice(t("common.error"));
    }
  }

  useEffect(() => {
    setMentionIndex(0);
  }, [draft]);

  // Остановка генерации или операции (§4.6/§9.2): сервер — источник истины;
  // при неизвестном состоянии поток не закрываем — статус уточнит опрос (§9.3).
  async function stopGeneration(): Promise<void> {
    if (!threadId) return;
    const lastUserMessageId =
      [...(threadMessages ?? [])].reverse().find((message) => message.role === "user")?.id ?? "";
    const outcome = await cancelOperation(threadId, lastUserMessageId);
    if (outcome === "failed") {
      flashNotice(t("agents.stopFailed"));
      return;
    }
    setStreams((prev) => {
      const state = prev[threadId];
      if (state === undefined) return prev;
      return { ...prev, [threadId]: cancelStream(state) };
    });
    flashNotice(outcome === "stopped" ? t("agents.generationStopped") : t("agents.alreadyFinished"));
  }

  async function send(): Promise<void> {
    const text = draft.trim();
    if (!text || !threadId) return;
    const attachments = [...draftAttachments];
    const userMessage: DialogMessage = {
      id: `local-user-${Date.now()}`,
      role: "user",
      content: text,
      created_at: new Date().toISOString(),
      done: true,
      attachment_ids: attachments,
      linked_task_ids: [],
    };
    setMessages((prev) => ({ ...prev, [threadId]: [...(prev[threadId] ?? []), userMessage] }));
    setStreams((prev) => ({ ...prev, [threadId]: waitingStream() }));
    setDrafts((prev) => ({ ...prev, [threadId]: emptyDraft() }));

    const reply = await sendMessage({
      agent_id: thread?.agent_id,
      agent_task_id: threadId,
      text,
      attachment_ids: attachments,
      project_id: activeProjectId,
    });
    if (!reply) {
      // Текст пользователя не теряем (§8.2): сообщение возвращается в черновик.
      setMessages((prev) => ({
        ...prev,
        [threadId]: (prev[threadId] ?? []).filter((message) => message.id !== userMessage.id),
      }));
      setDrafts((prev) => ({
        ...prev,
        [threadId]: { ...(prev[threadId] ?? emptyDraft()), text, attachments },
      }));
      setStreams((prev) => ({ ...prev, [threadId]: failStream(t("agents.noReply")) }));
      return;
    }
    if (reply.role === "user") {
      // Серверное эхо заменяет оптимистичное сообщение (не дублирует его).
      setMessages((prev) => ({
        ...prev,
        [threadId]: (prev[threadId] ?? []).map((message) =>
          message.id === userMessage.id ? reply : message,
        ),
      }));
      setStreams((prev) => ({ ...prev, [threadId]: waitingStream() }));
      return;
    }
    setMessages((prev) => ({ ...prev, [threadId]: [...(prev[threadId] ?? []), reply] }));
    // Синхронный ответ уже durable: поток сразу закрывается, текст
    // показывается из сообщения — без имитации печати (§6).
    setStreams((prev) => ({ ...prev, [threadId]: completeStream(waitingStream()) }));
  }

  /** Остановка локальной операции из ленты (§5.4): отмена запроса на сервере и
   *  узле; состояние придёт событием журнала (tool.cancelled). */
  const cancelTool = (requestId: string): void => {
    void getDesktopClient()
      .invoke("cancel_tool_request", { requestId, request_id: requestId })
      .catch(() => flashNotice(t("agents.stopFailed")));
  };

  // Удаление диалога (§3.2): черновой поток убирается локально, серверный —
  // командой; сервер решает, удалить разговор или заархивировать историю.
  const confirmDeleteDialog = (): void => {
    const target = deleteTarget;
    if (target === null) return;
    if (draftIds.includes(target.id)) {
      onDialogDeleted(target.id);
      return;
    }
    void deleteDialog(target.id).then((ok) => {
      if (ok) {
        onDialogDeleted(target.id);
      } else {
        flashNotice(t("agents.deleteFailed"));
      }
    });
  };

  // Список потоков: по умолчанию — активные и за последние дни; старые
  // раскрываются фильтром. Сортировка: активные/свежие сверху.
  const isThreadActive = (task: AgentTask): boolean =>
    (streams[task.id] !== undefined && isBusy(streams[task.id]!)) || isServerActive(task);
  const { visibleThreads, hiddenOlderCount } = useMemo(() => {
    const cutoff = Date.now() - RECENT_DAYS * 24 * 60 * 60 * 1000;
    const needle = query.trim().toLowerCase();
    const matching = tasks.filter((task) => {
      if (typeFilter !== "all" && threadKindOf(task) !== typeFilter) return false;
      if (needle === "") return true;
      return [task.title, task.stage, task.expected_result].some((field) =>
        (field ?? "").toLowerCase().includes(needle),
      );
    });
    const recent = matching.filter(
      (task) => task.id === threadId || isThreadActive(task) || new Date(task.updated_at).getTime() >= cutoff,
    );
    const byRecency = (a: AgentTask, b: AgentTask): number => {
      const byActive = Number(isThreadActive(b)) - Number(isThreadActive(a));
      if (byActive !== 0) return byActive;
      return new Date(b.updated_at).getTime() - new Date(a.updated_at).getTime();
    };
    return {
      visibleThreads: [...(showOlder ? matching : recent)].sort(byRecency),
      hiddenOlderCount: matching.length - recent.length,
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [tasks, typeFilter, showOlder, query, threadId, streams]);

  return (
    <div
      className={cx(
        "dialog-workspace",
        contextOpen && thread !== undefined && "dialog-workspace--with-context",
      )}
    >
      <aside className="thread-list">
        <div className="thread-list__header">
          <div className="thread-list__title">{t("agents.dialogsAndTasks")}</div>
          <div className="thread-list__actions">
            <Button size="sm" variant="secondary" onClick={onNewDialog}>
              {t("agents.newDialog")}
            </Button>
            {activeCount > 0 && (
              <Badge tone="accent" dot title={t("agents.parallelOps")}>
                {t("agents.activeBadge", { count: activeCount })}
              </Badge>
            )}
          </div>
        </div>
        <div className="thread-list__search">
          <input
            type="search"
            value={query}
            placeholder={t("agents.searchPlaceholder")}
            onChange={(event) => setQuery(event.target.value)}
          />
        </div>
        <div className="thread-list__filter">
          {(
            [
              ["all", "agents.filterAll"],
              ["dialog", "agents.filterDialogs"],
              ["task", "agents.filterTasks"],
            ] as const
          ).map(([kind, key]) => (
            <button
              key={kind}
              type="button"
              className={cx("thread-filter", typeFilter === kind && "thread-filter--active")}
              aria-pressed={typeFilter === kind}
              onClick={() => setTypeFilter(kind)}
            >
              {t(key)}
            </button>
          ))}
        </div>
        {visibleThreads.length === 0 && (
          <EmptyState compact title={query.trim() === "" ? t("agents.noTasks") : t("agents.searchEmpty")} />
        )}
        {visibleThreads.map((task) => {
          const stream = streams[task.id];
          const active = (stream !== undefined && isBusy(stream)) || isServerActive(task);
          return (
            <div key={task.id} className="thread-item-wrap">
              <button
                type="button"
                className={cx("thread-item", task.id === threadId && "thread-item--active")}
                onClick={() => onSelectTask(task.id)}
              >
                <span className="thread-item__title">{task.title}</span>
                <span className="thread-item__meta">
                  <span
                    className="thread-item__kind"
                    title={threadKindOf(task) === "task" ? t("agents.rowTask") : t("agents.rowDialog")}
                    aria-label={threadKindOf(task) === "task" ? t("agents.rowTask") : t("agents.rowDialog")}
                  >
                    {threadKindOf(task) === "task" ? <TaskIcon /> : <DialogIcon />}
                  </span>
                  <StatusBadge status={task.status} />
                  {active && <span className="stream-dot" aria-label={t("agents.generating")} />}
                </span>
                {task.stage && <span className="thread-item__stage">{task.stage}</span>}
              </button>
              <button
                type="button"
                className="thread-item__delete"
                title={t("agents.deleteDialog")}
                aria-label={t("agents.deleteDialog")}
                onClick={() => setDeleteTarget(task)}
              >
                <TrashIcon />
              </button>
            </div>
          );
        })}
        {/* Старые потоки — в конце списка (как в вебе), а не в шапке фильтров. */}
        {hiddenOlderCount > 0 && (
          <button
            type="button"
            className="thread-filter thread-filter--ghost thread-list__more"
            onClick={() => setShowOlder((value) => !value)}
          >
            {showOlder ? t("agents.hideOlder") : t("agents.showOlder", { count: hiddenOlderCount })}
          </button>
        )}
      </aside>

      <section className="dialog-pane">
        {loadError && <div className="error-banner">{t("agents.dialogLoadError", { error: loadError })}</div>}
        {!thread || !threadId ? (
          <EmptyState
            className="dialog-pane__empty"
            title={t("agents.workspaceEmpty")}
            description={t("agents.workspaceEmptyDesc")}
            action={
              <Button variant="primary" onClick={onNewDialog}>
                {t("agents.createFirstDialog")}
              </Button>
            }
          />
        ) : (
          <>
            <header className="dialog-pane__header">
              <h2>{thread.title}</h2>
              <div className="dialog-pane__meta">
                {agentName !== undefined && <span className="dialog-pane__agent">{agentName}</span>}
                <StatusBadge status={thread.status} />
                <Button
                  size="sm"
                  variant={contextOpen ? "secondary" : "ghost"}
                  aria-expanded={contextOpen}
                  onClick={() => setContextOpen((open) => !open)}
                >
                  {t("agents.contextPanel")}
                </Button>
              </div>
            </header>

            {thread.status === "completed" && (
              <div className="info-banner">{t("agents.workCompleted")}</div>
            )}
            {blockerText !== "" && <div className="info-banner info-banner--danger">{blockerText}</div>}

            <div className="dialog-messages" ref={messagesRef}>
              {(threadMessages ?? []).length === 0 && (
                <div className="dialog-empty">
                  <h3>{t("agents.emptyDialog")}</h3>
                  <p className="dialog-empty__hint">{t("agents.emptyDialogHint")}</p>
                  <div className="dialog-suggestions">
                    {EXAMPLE_KEYS.map((key) => (
                      <button
                        key={key}
                        type="button"
                        className="chip chip--link"
                        onClick={() => setDraft(t(key))}
                      >
                        {t(key)}
                      </button>
                    ))}
                  </div>
                </div>
              )}
              {(() => {
                // Рендер как в веб-клиенте: пузыри сообщений, между ними —
                // тихая лента активности хода (общий ChatStreamLines),
                // вопросы HITL — интерактивные карточки.
                const blocks: ReactNode[] = [];
                let feed: TimelineNode[] = [];
                // Последняя группа работы развёрнута (текущая/свежая), остальные
                // свёрнуты в сводку — лента читается как история, а не лог (§5.1).
                const totalFeeds = countWorkRuns(nodes);
                let feedIndex = 0;
                const flushFeed = (): void => {
                  if (feed.length === 0) return;
                  const hasRunning = feed.some(
                    (node) => node.type === "tool" && node.item.state === "running",
                  );
                  blocks.push(
                    <EventFeed
                      key={`feed-${blocks.length}`}
                      nodes={feed}
                      elapsed={elapsedById}
                      onCancelTool={cancelTool}
                      defaultOpen={hasRunning || feedIndex === totalFeeds - 1}
                    />,
                  );
                  feedIndex += 1;
                  feed = [];
                };
                for (const node of nodes) {
                  if (node.type === "activity" || node.type === "tool" || node.type === "delegation") {
                    feed.push(node);
                    continue;
                  }
                  flushFeed();
                  if (node.type === "question") {
                    blocks.push(
                      <div key={node.item.id} id={`question-${node.item.id}`}>
                        <QuestionBlock item={node.item} />
                      </div>,
                    );
                    continue;
                  }
                  const message = node.item.message as DialogMessage;
                  const attachmentIds = message.attachment_ids ?? [];
                  const linkedTaskIds = message.linked_task_ids ?? [];
                  // Пустые служебные сообщения — технический шум (§5.3):
                  // без текста и ссылок они только растягивают ленту.
                  if (
                    message.content.trim() === "" &&
                    attachmentIds.length === 0 &&
                    linkedTaskIds.length === 0
                  ) {
                    continue;
                  }
                  blocks.push(
                    <div
                      key={message.id}
                      className={cx("message", message.role === "user" && "message--user")}
                    >
                      <div className="message__meta">
                        <span className="message__time">{formatTime(new Date(message.created_at))}</span>
                      </div>
                      <div className="message__content">
                        {message.role === "user" ? (
                          <span className="message__plain">{message.content}</span>
                        ) : (
                          <Markdown content={message.content} onArtifactRef={onOpenArtifact} />
                        )}
                      </div>
                      {message.content.trim().length > 0 && (
                        <div className="message__actions">
                          <Button
                            size="sm"
                            variant="ghost"
                            icon={<CopyIcon />}
                            title={t("common.copy")}
                            aria-label={t("common.copy")}
                            onClick={() => void copyMessage(message.content)}
                          />
                          {message.role === "agent" && (
                            <Button
                              size="sm"
                              variant="ghost"
                              icon={<TaskIcon />}
                              onClick={() => void createTaskFromAnswer(message.content)}
                            >
                              {t("agents.createTaskFromAnswer")}
                            </Button>
                          )}
                        </div>
                      )}
                      {(attachmentIds.length > 0 || linkedTaskIds.length > 0) && (
                        <div className="message__links">
                          {attachmentIds.map((id) => (
                            <button
                              key={id}
                              type="button"
                              className="chip chip--link"
                              onClick={() => onOpenArtifact(id)}
                            >
                              📎 {attachmentTitle(id)}
                            </button>
                          ))}
                          {linkedTaskIds.map((id) => {
                            const run = tasks.find((candidate) => candidate.id === id);
                            if (run === undefined) {
                              return (
                                <span key={id} className="chip">
                                  {t("agents.taskLabel", { id })}
                                </span>
                              );
                            }
                            // Карточка запуска (§5): ссылка на ран с компактным
                            // прогрессом — клик открывает его диалог.
                            return (
                              <button
                                key={id}
                                type="button"
                                className="run-chip"
                                title={t("agents.openRun")}
                                onClick={() => onSelectTask(run.id)}
                              >
                                <span className={cx("run-chip__dot", `run-chip__dot--${run.status}`)} />
                                <span className="run-chip__title">{run.title}</span>
                                {run.turns !== undefined && run.turns > 0 && (
                                  <span className="run-chip__meta">
                                    {t("agents.runTurns", { count: run.turns })}
                                  </span>
                                )}
                                <span className="run-chip__arrow" aria-hidden="true">→</span>
                              </button>
                            );
                          })}
                        </div>
                      )}
                    </div>,
                  );
                }
                flushFeed();
                // Живой блок генерации (§5.4/§6): текст появляется по мере
                // прихода дельт, пока durable-сообщение не заменило его.
                if (currentStream !== undefined && isBusy(currentStream)) {
                  const phase = deriveTurnPhase(nodes, currentStream);
                  const liveReasoning = currentStream.reasoning ?? "";
                  const liveTool = currentStream.tool ?? "";
                  const liveArgs = currentStream.args ?? "";
                  blocks.push(
                    <div key="stream-live" className="message message--agent message--live">
                      <div className="message__typing">
                        <span className="cursor" /> {t(TURN_LABEL[phase])}
                      </div>
                      {liveReasoning !== "" && currentStream.shown === "" && (
                        <div className="stream-thinking">
                          <span className="stream-thinking__label">💭 {t("agents.thinking")}</span>
                          <p>{liveReasoning}</p>
                        </div>
                      )}
                      {liveTool !== "" && (
                        <div className="stream-tool">
                          ⚙ {displayToolName(liveTool)}
                          {liveArgs !== "" ? `: …${liveArgs.slice(-100)}` : ""}
                        </div>
                      )}
                      {currentStream.shown !== "" && (
                        <div className="message__content">
                          <Markdown content={currentStream.shown} onArtifactRef={onOpenArtifact} />
                          <span className="cursor" />
                        </div>
                      )}
                    </div>,
                  );
                }
                return blocks;
              })()}
              <div ref={bottomRef} />
            </div>

            <footer className="composer">
              <div className="composer__attachments">
                {draftAttachments.map((id) => (
                  <button
                    key={id}
                    type="button"
                    className="chip chip--link"
                    onClick={() =>
                      setDraftAttachments((prev) => prev.filter((attached) => attached !== id))
                    }
                    title={t("agents.removeAttachment")}
                  >
                    ✕ {attachmentTitle(id)}
                  </button>
                ))}
                <Button
                  size="sm"
                  variant="ghost"
                  icon={<PaperclipIcon />}
                  title={t("agents.sendFile")}
                  aria-label={t("agents.sendFile")}
                  onClick={() => fileInputRef.current?.click()}
                />
                <input
                  ref={fileInputRef}
                  type="file"
                  multiple
                  className="composer__file-input"
                  onChange={(event) => {
                    const files = Array.from(event.target.files ?? []);
                    event.target.value = "";
                    for (const file of files) void uploadFile(file);
                  }}
                />
              </div>
              <div className="composer__input-wrap">
                {mentionOpen && (
                  <ul className="mention-menu" role="listbox">
                    {mentionMatches.map((option, index) => (
                      <li key={option.value}>
                        <button
                          type="button"
                          className={cx(
                            "mention-option",
                            index === mentionIndex && "mention-option--active",
                          )}
                          onMouseDown={(event) => {
                            event.preventDefault();
                            applyMention(option);
                          }}
                        >
                          <span className="mention-option__label">{option.label}</span>
                          {option.sub !== undefined && (
                            <span className="mention-option__sub">{option.sub}</span>
                          )}
                        </button>
                      </li>
                    ))}
                  </ul>
                )}
                <textarea
                  className="composer__input"
                  value={draft}
                  placeholder={t("agents.composerPlaceholder")}
                  onChange={(e) => {
                    setDraft(e.target.value);
                    setMentionSuppressed(false);
                  }}
                  onKeyDown={(e) => {
                    if (mentionOpen) {
                      if (e.key === "ArrowDown") {
                        e.preventDefault();
                        setMentionIndex((index) => (index + 1) % mentionMatches.length);
                        return;
                      }
                      if (e.key === "ArrowUp") {
                        e.preventDefault();
                        setMentionIndex((index) => (index - 1 + mentionMatches.length) % mentionMatches.length);
                        return;
                      }
                      if (e.key === "Enter" || e.key === "Tab") {
                        e.preventDefault();
                        applyMention(mentionMatches[mentionIndex] ?? mentionMatches[0]);
                        return;
                      }
                      if (e.key === "Escape") {
                        e.preventDefault();
                        setMentionSuppressed(true);
                        return;
                      }
                    }
                    if (e.key === "Enter" && !e.shiftKey) {
                      e.preventDefault();
                      void send();
                    }
                  }}
                />
              </div>
              <div className="composer__actions">
                {notice !== null && <span className="composer__notice">{notice}</span>}
                {currentStream?.phase === "error" && (
                  <span className="composer__error">{currentStream.error}</span>
                )}
                {isDraft && (
                  <Select
                    className="composer__agent"
                    label={t("agents.dialogAgent")}
                    value={thread?.agent_id ?? ""}
                    options={agents.map((agent) => ({ value: agent.id, label: agent.name }))}
                    onValueChange={(agentId) => threadId && onDraftAgent(threadId, agentId)}
                  />
                )}
                <span className="composer__hint">
                  {activeCount > 0
                    ? t("agents.generatingHint", { count: activeCount })
                    : t("agents.composerHint")}
                </span>
                {currentActive && (
                  <Button variant="danger" onClick={() => void stopGeneration()}>
                    {t("agents.stopGeneration")}
                  </Button>
                )}
                <Button
                  variant="primary"
                  icon={<SendIcon />}
                  title={t("agents.send")}
                  aria-label={t("agents.send")}
                  onClick={() => void send()}
                  disabled={!draft.trim()}
                />
              </div>
            </footer>
          </>
        )}
      </section>
      {contextOpen && thread !== undefined && threadId !== undefined && (
        <DialogContextPanel
          task={thread}
          artifacts={artifacts}
          plan={plan}
          pendingQuestions={pendingQuestions}
          onOpenArtifact={onOpenArtifact}
          onJumpToQuestion={jumpToQuestion}
          onClose={() => setContextOpen(false)}
        />
      )}
      <ConfirmDialog
        open={deleteTarget !== null}
        title={t("agents.deleteDialog")}
        description={t("agents.deleteDialogConfirm")}
        onConfirm={confirmDeleteDialog}
        onClose={() => setDeleteTarget(null)}
      />
    </div>
  );
}
