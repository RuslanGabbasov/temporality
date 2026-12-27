/**
 * Диалог с агентом (§6.2): быстрый ввод, визуальный стриминг ответа, параллельные
 * независимые операции, вложения и ссылки на задачи. Состояние долгой работы живёт
 * в AgentTask, диалог — только представление.
 */

import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";

import type { Agent, AgentRun, AgentRunDetail, AgentTask, Artifact, DialogMessage, FolderCompletion } from "../../api/types";
import { Badge, Button, EmptyState, Markdown, Select, cx, formatTime } from "../../design";
import { getDesktopClient } from "../../api/client";
import { bytesToBase64 } from "../../api/base64";
import {
  addRunInstruction,
  cancelOperation,
  cancelTurn,
  deleteDialog,
  loadAgentRunDetail,
  loadAgentRuns,
  loadDialog,
  sendMessage,
  startRun,
  stopRun,
} from "./api";
import {
  composeAttachmentNote,
  emptyDraft,
  getDraftStorage,
  hasPendingAttachments,
  loadDrafts,
  patchAttachment,
  readyArtifactIds,
  removeAttachment,
  saveDrafts,
  type ComposerDraft,
  type DraftAttachment,
} from "./drafts";
import { filterMentionOptions, insertMention, mentionInsertText, mentionTokenAt, type MentionOption } from "./mentions";
import { completeFolder } from "./folderComplete";
import { folderOptionsFromCompletion, folderQueryOf, insertionCompletes } from "./folderSuggest";
import {
  isActiveRun,
  linkedRunIds,
  resolveSendAction,
  resolveStopActions,
  runIdsForThread,
} from "./sendSemantics";
import { requestRunJump } from "./navigation";
import { RunTabView } from "./RunTabView";
import { AGENT_ACTIVE_STATUSES, buildTimeline, displayToolName, groupTimeline, type TimelineNode } from "@temporality/ui-core";
import { ThinkingBlock } from "@temporality/ui-core/chat/thinking";
import "@temporality/ui-core/chat/thinking.css";
import { countWorkRuns, EventFeed, QuestionBlock } from "./TimelineBlocks";
import {
  ACTIVITY_DETAIL_LEVELS,
  filterTimelineByLevel,
  type ActivityDetailLevel,
} from "./activityDetailLevel";

/** Подписи режимов детализации (§8.3). */
const DETAIL_LEVEL_KEYS: Record<ActivityDetailLevel, MessageKey> = {
  brief: "agents.detailLevel.brief",
  normal: "agents.detailLevel.normal",
  detailed: "agents.detailLevel.detailed",
};
import { DialogContextPanel, type PendingQuestionRef } from "./DialogContextPanel";
import { buildPlanView } from "./planView";
import { useActiveProject } from "../../app/activeProject";
import { useReloadOnEvents, useReloadOnReconnect } from "../../app/useAsync";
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
import {
  ContinueIcon,
  CopyIcon,
  DialogIcon,
  InterruptIcon,
  PaperclipIcon,
  PlayIcon,
  RetryIcon,
  SendIcon,
  StopIcon,
  TaskIcon,
  TrashIcon,
} from "./icons";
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
  /** Черновик, подготовленный снаружи (§20 «работать в этой папке»):
   *  подставляется в композер выбранного потока один раз на значение. */
  prefillDraft?: string;
  /** Черновик подставлен — экран сбрасывает запрос, чтобы он не повторился. */
  onPrefillConsumed?: () => void;
  /**
   * Не показывать собственный список диалогов (§7.2, §17 ТЗ next-ux-refactoring).
   *
   * В рабочей сессии диалоги уже показаны компактным переключателем, и
   * второй список рядом с ним — прямое дублирование навигации, которое ТЗ
   * запрещает. Экран агентов, где список — единственная навигация, оставляет
   * его включённым. Возможности не теряются: выбор, создание и закрытие
   * диалога доступны из переключателя сессии.
   */
  hideThreadList?: boolean;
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
  prefillDraft,
  onPrefillConsumed,
  hideThreadList = false,
}: DialogWorkspaceProps) {
  const { t, locale } = useLocale();
  const { projectId: activeProjectId } = useActiveProject();
  const [messages, setMessages] = useState<Record<string, DialogMessage[]>>({});
  const [streams, setStreams] = useState<Record<string, StreamState>>({});
  // Черновики композера по потокам (§4.6): несохранённый текст и вложения
  // переживают переключение потоков и перезапуск приложения.
  const [drafts, setDrafts] = useState<Record<string, ComposerDraft>>(() => loadDrafts(getDraftStorage()));
  // Вкладки беседы (web-desktop-parity §6.4): «Диалог» и по вкладке на ран
  // потока — у каждой своя консоль трейса и свой ввод (см. RunTabView).
  const [activeTab, setActiveTab] = useState<"dialog" | string>("dialog");
  const [runDetail, setRunDetail] = useState<AgentRunDetail | null>(null);
  const [runDetailLoading, setRunDetailLoading] = useState(false);
  const [runNotice, setRunNotice] = useState<string | null>(null);
  // Фоновые раны: адресаты инструкций, статусы для баннера и кнопок R-04/R-06.
  const [runs, setRuns] = useState<AgentRun[]>([]);
  // Инструкции, отправленные в Run (локальная презентация до прихода
  // журнальной копии — web-конвенция addendum у исходного сообщения).
  const [addenda, setAddenda] = useState<Record<string, { text: string; at: string; runId: string }[]>>({});
  // Файлы на повторную загрузку (A-06): живут в памяти сессии.
  const pendingFiles = useRef(new Map<string, File>());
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
  // Агент выбирается один раз — при создании беседы. Как только появилось
  // первое сообщение, беседа начата: смена агента посреди разговора меняла
  // адресата у уже идущего диалога. Имя агента при этом видно в шапке
  // (dialog-pane__agent), поэтому вместо селекта ничего не показываем.
  const conversationStarted = (threadMessages?.length ?? 0) > 0;
  const canChangeAgent = isDraft && !conversationStarted;
  // Текущий черновик композера — из карты черновиков активного потока.
  const draftEntry = (threadId !== undefined ? drafts[threadId] : undefined) ?? emptyDraft();
  const draft = draftEntry.text;
  const draftAttachments = draftEntry.attachments;
  const setDraft = (text: string): void => {
    if (threadId === undefined) return;
    setDrafts((prev) => ({ ...prev, [threadId]: { ...(prev[threadId] ?? emptyDraft()), text } }));
  };
  const setDraftAttachments = (update: (prev: DraftAttachment[]) => DraftAttachment[]): void => {
    if (threadId === undefined) return;
    setDrafts((prev) => {
      const current = prev[threadId] ?? emptyDraft();
      return { ...prev, [threadId]: { ...current, attachments: update(current.attachments) } };
    });
  };

  // Черновик «работать в этой папке» (§20): приходит из раздела репозиториев
  // вместе с переходом в диалог. Подставляем в выбранный поток, не затирая
  // уже набранное: пользователь мог печатать, пока экран переключался.
  useEffect(() => {
    if (prefillDraft === undefined || prefillDraft === "" || threadId === undefined) return;
    setDrafts((prev) => {
      const current = prev[threadId] ?? emptyDraft();
      const text = current.text.trim() === "" ? prefillDraft : `${prefillDraft}${current.text}`;
      return { ...prev, [threadId]: { ...current, text } };
    });
    setActiveTab("dialog");
    onPrefillConsumed?.();
  }, [prefillDraft, threadId, onPrefillConsumed]);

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
  // Режим детализации отображения агентской работы (§8.3): краткий, обычный,
  // подробный. Режим определяет отображение, а не полноту хранения данных.
  const [detailLevel, setDetailLevel] = useState<ActivityDetailLevel>("normal");
  const visibleNodes = useMemo(() => filterTimelineByLevel(nodes, detailLevel), [nodes, detailLevel]);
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
  // Упоминания «@»: автосаггест по задачам и артефактам (аналог MentionMenu веба)
  // плюс рабочая папка `@folder:<путь>` — её путь дописывается руками, меню
  // вставляет каркас. Виды проставляются явно: в текст уходит каноническая
  // форма `@<kind>:<id>`, которую ядро резолвит при старте рана.
  const mentionOptions = useMemo<MentionOption[]>(
    () => [
      {
        value: "folder",
        label: t("agents.mentionFolder"),
        sub: t("agents.mentionFolderHint"),
        insert: "@folder:",
        rank: 0,
      },
      ...tasks.map((task) => ({
        value: task.id,
        label: task.title,
        sub: t("agents.agentRole"),
        kind: "task",
        rank: 1,
      })),
      ...artifacts.map((artifact) => ({
        value: artifact.id,
        label: artifact.title,
        sub: t("agents.artifacts"),
        kind: "artifact",
        rank: 2,
      })),
    ],
    [tasks, artifacts, t],
  );
  const mentionToken = mentionSuppressed ? null : mentionTokenAt(draft);
  // `@folder:…` — это не поиск по реестру, а ДОПОЛНЕНИЕ ПУТИ: каталоги
  // приходят с машины пользователя, начиная с домашнего каталога, как в
  // редакторе. Без подсказок механизмом рабочей папки никто не пользуется.
  const folderQuery = mentionToken === null ? null : folderQueryOf(mentionToken.query);
  const [folderCompletion, setFolderCompletion] = useState<FolderCompletion | null>(null);
  useEffect(() => {
    if (folderQuery === null) {
      setFolderCompletion(null);
      return;
    }
    let cancelled = false;
    // Запрос на каждое нажатие не нужен: меню обновляется, когда человек
    // притормаживает набор.
    const timer = globalThis.setTimeout(() => {
      void completeFolder(folderQuery)
        .then((completion) => {
          if (!cancelled) setFolderCompletion(completion);
        })
        .catch(() => {
          // Дополнение — подсказка: без неё путь по-прежнему можно набрать.
          if (!cancelled) setFolderCompletion(null);
        });
    }, 100);
    return () => {
      cancelled = true;
      globalThis.clearTimeout?.(timer);
    };
  }, [folderQuery]);

  const folderOptions = useMemo<MentionOption[]>(() => {
    if (folderQuery === null || folderCompletion === null) return [];
    return folderOptionsFromCompletion(folderCompletion, {
      choose: (display: string) => t("agents.mentionFolderChoose", { path: display }),
      hint: t("agents.mentionFolderHint"),
    });
  }, [folderQuery, folderCompletion, t]);

  const mentionMatches =
    mentionToken === null
      ? []
      : folderQuery !== null
        ? folderOptions.slice(0, 8)
        : filterMentionOptions(mentionOptions, mentionToken.query).slice(0, 8);
  const mentionOpen = mentionMatches.length > 0;

  function applyMention(option: MentionOption): void {
    if (mentionToken === null) return;
    const inserted = mentionInsertText(option);
    const result = insertMention(draft, mentionToken, option);
    setDraft(result.text);
    // Пробел на конце — выбор закончен, меню закрываем. Каталог вставляется
    // со слэшем: дополнение продолжается внутрь, как в оболочке.
    setMentionSuppressed(insertionCompletes(inserted));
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

  // Фоновые раны пользователя: адресаты инструкций (C-04/R-05) и статусы для
  // «Продолжить»/«Остановить» (R-04/R-06). Источник истины — сервер; список
  // догружается по событиям ранов и после reconnect (R-10).
  const refreshRuns = useCallback((): void => {
    void loadAgentRuns()
      .then((loaded) => setRuns(loaded))
      .catch(() => undefined);
  }, []);
  useEffect(() => {
    refreshRuns();
  }, [refreshRuns]);
  useReloadOnEvents(refreshRuns, (eventType) =>
    eventType.startsWith("run.") || eventType === "model.nudged" || eventType === "agent.completed",
  );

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
      // Дебаунс нужен, чтобы схлопнуть пачку событий в одно перечитывание, но
      // 400 мс на КАЖДЫЙ ответ агента — это заметная пауза после каждой реплики:
      // ответ уже пришёл, а лента обновляется ещё через треть секунды. 80 мс
      // схлопывают ту же пачку, но ответ появляется сразу.
      refreshTimers.current.set(
        id,
        setTimeout(() => {
          refreshTimers.current.delete(id);
          refreshThread(id);
        }, 80),
      );
    },
    [refreshThread],
  );

  // R-10/R-11: после восстановления WS и при старте перечитываем загруженные
  // истории с сервера — устаревший оптимизм не показывается, активные Run
  // продолжают обновляться без повторного запуска (§5.4).
  useReloadOnReconnect(() => {
    for (const id of Object.keys(messagesCache.current)) refreshThread(id);
    refreshRuns();
  });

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
      // R-10/S-04: gap-батч — пропущенные события могли не дойти; все
      // загруженные потоки перечитываются с сервера (§5.4).
      if (msg.payload.gap) {
        for (const id of Object.keys(messagesCache.current)) refreshThread(id);
        refreshRuns();
        return;
      }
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
  // Раны потока (C-04): связь по correlation_id сообщений, по linked_task_ids
  // (ядро кладёт туда id запущенного рана) и по совпадению id треда. Раньше
  // брался только correlation_id, а desktopDialogFromConversation ставит туда
  // id РАЗГОВОРА — поэтому ран, запущенный из диалога, к треду не
  // привязывался, и вкладка с ним не появлялась никогда.
  const threadRunIds = useMemo(
    () =>
      new Set([
        ...(threadId !== undefined ? runIdsForThread(threadId, threadMessages ?? []) : []),
        ...(threadId !== undefined ? linkedRunIds(threadMessages ?? []) : []),
        ...(threadId !== undefined ? [threadId] : []),
      ]),
    [threadId, threadMessages],
  );
  const threadRuns = useMemo(
    () => runs.filter((run) => threadRunIds.has(run.run_id)),
    [runs, threadRunIds],
  );
  const threadActiveRun = threadRuns.find((run) => isActiveRun(run));
  const interruptedRun = threadRuns.find(
    (run) => run.status === "failed" || run.status === "cancelled",
  );
  // Адресат инструкции больше не выбирается в композере: у каждого рана
  // потока своя вкладка со своей консолью и своим вводом (§6.4).
  const tabRuns = useMemo(() => {
    const active = threadRuns.filter((run) => isActiveRun(run));
    const rest = threadRuns.filter((run) => !isActiveRun(run));
    return [...active, ...rest];
  }, [threadRuns]);
  const activeRunTab =
    activeTab !== "dialog" ? threadRuns.find((run) => run.run_id === activeTab) : undefined;
  const reloadRunTab = useCallback(async () => {
    if (activeTab === "dialog") return;
    setRunDetailLoading(true);
    try {
      const loaded = await loadAgentRunDetail(activeTab);
      if (loaded !== null) setRunDetail(loaded);
    } catch {
      /* карточка остаётся прежней — обновится следующим тиком */
    } finally {
      setRunDetailLoading(false);
    }
  }, [activeTab]);
  useEffect(() => {
    setRunDetail(null);
    setRunNotice(null);
    void reloadRunTab();
  }, [reloadRunTab]);
  // Живой Run меняется на глазах — трейс вкладки обновляется по событиям.
  useReloadOnEvents(
    () => void reloadRunTab(),
    (eventType) =>
      activeTab !== "dialog" &&
      (eventType.startsWith("run.") || eventType.startsWith("tool.") ||
        eventType === "agent.completed" || eventType === "model.nudged" || eventType === "model.completed"),
  );
  const stopActions = resolveStopActions({
    streamOrigin: currentBusy ? currentStream?.origin : undefined,
    threadHasRun: threadRuns.length > 0,
    hasActiveRun: threadActiveRun !== undefined,
  });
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

  // Обратная связь консоли рана (вкладка беседы) — отдельно от композера.
  function flashRunNotice(text: string): void {
    setRunNotice(text);
    setTimeout(() => setRunNotice(null), 2500);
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

  // Файл → запись вложения с жизненным циклом (§4.5, A-02..A-06): «локальный
  // файл» → «загрузка» → «принят сервером». Ошибка локальна для файла и
  // позволяет повторить загрузку, не теряя остальные вложения.
  function uploadFile(file: File, existingId?: string): void {
    const localId =
      existingId ?? `file-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 6)}`;
    pendingFiles.current.set(localId, file);
    const entry: DraftAttachment = {
      id: localId,
      name: file.name,
      size: file.size,
      mime: file.type === "" ? undefined : file.type,
      status: "uploading",
      error: undefined,
    };
    setDrafts((prev) => {
      const current = prev[threadId ?? ""] ?? emptyDraft();
      const attachments =
        existingId === undefined
          ? [...current.attachments, entry]
          : current.attachments.map((item) => (item.id === localId ? entry : item));
      return { ...prev, [threadId ?? ""]: { ...current, attachments } };
    });
    void (async () => {
      try {
        const data = bytesToBase64(new Uint8Array(await file.arrayBuffer()));
        const artifact = await getDesktopClient().invoke<Artifact>("upload_chat_attachment", {
          name: file.name,
          data_base64: data,
          dataBase64: data,
        });
        setDrafts((prev) => {
          const current = prev[threadId ?? ""] ?? emptyDraft();
          return {
            ...prev,
            [threadId ?? ""]: {
              ...current,
              attachments: current.attachments.map((item) =>
                item.id === localId
                  ? { ...item, status: "ready" as const, artifact_id: artifact.id, error: undefined }
                  : item,
              ),
            },
          };
        });
      } catch (err: unknown) {
        setDrafts((prev) => {
          const current = prev[threadId ?? ""] ?? emptyDraft();
          return {
            ...prev,
            [threadId ?? ""]: patchAttachment(current, localId, {
              status: "error",
              error: err instanceof Error ? err.message : String(err),
            }),
          };
        });
      }
    })();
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

  /** Черновик активного потока целиком (для восстановления при неуспехе). */
  const currentDraft = (): ComposerDraft =>
    (threadId !== undefined ? drafts[threadId] : undefined) ?? emptyDraft();

  /**
   * Прерывание текущего хода ответа (R-06, `cancel_turn`): только ход
   * conversation-движка; Run не останавливается — для него есть отдельное
   * действие. Сервер честно отвечает not_in_flight, если ход уже завершён.
   */
  async function interruptTurn(): Promise<void> {
    if (!threadId) return;
    const lastUserMessageId =
      [...(threadMessages ?? [])].reverse().find((message) => message.role === "user")?.id ?? "";
    try {
      const result = await cancelTurn(threadId, lastUserMessageId);
      if (result.status === "cancelled") {
        setStreams((prev) => {
          const state = prev[threadId];
          if (state === undefined) return prev;
          return { ...prev, [threadId]: cancelStream(state) };
        });
        flashNotice(t("agents.turnInterrupted"));
      } else {
        flashNotice(t("agents.turnNotInFlight"));
        refreshThread(threadId);
      }
    } catch {
      flashNotice(t("agents.stopFailed"));
    }
  }

  /**
   * Остановка ВСЕГО Run (R-07, `stop_run`): сервер подтверждает
   * `cancel_requested` — остановка запрошена, но ещё не наступила (§5.4).
   */
  async function stopRunAction(): Promise<void> {
    const run = threadActiveRun;
    if (run === undefined) return;
    try {
      const result = await stopRun(run.run_id, run.project ?? activeProjectId ?? "");
      if (result.status === "cancel_requested") {
        flashNotice(t("agents.runStopRequested"));
        refreshRuns();
      } else {
        flashNotice(result.detail ?? t("agents.runStopFailed"));
        refreshRuns();
      }
    } catch {
      flashNotice(t("agents.runStopFailed"));
    }
  }

  /**
   * «Продолжить» прерванный Run (R-04): новый заход той же задачи — сервер
   * подставляет хвост прерванного прошлого запуска (web-сценарий continueRun).
   * Подтверждение — серверный run_id нового запуска (§5.4).
   */
  async function continueRunAction(run: AgentRun): Promise<void> {
    const taskId = run.task_id ?? "";
    if (taskId === "") {
      flashNotice(t("agents.runContinueNoTask"));
      return;
    }
    try {
      const started = await startRun({
        task_id: taskId,
        project_id: run.project ?? activeProjectId,
        agent_id: run.agent_id ?? thread?.agent_id,
        hint_query: draft.trim() || undefined,
      });
      flashNotice(t("agents.runContinueStarted", { id: started.run_id }));
      refreshRuns();
      refreshThread(threadId ?? run.run_id);
    } catch {
      flashNotice(t("agents.runContinueFailed"));
    }
  }

  /**
   * Докинуть сообщение в ход живого Run (add_run_instruction, §5.2) — ввод
   * консоли рана на его вкладке. true — сервер принял; иначе текст остаётся
   * в консоли без ложного «успеха» (§5.4).
   */
  async function sendRunInstruction(run: AgentRun, text: string): Promise<boolean> {
    if (threadId === undefined) return false;
    const resolution = resolveSendAction({
      mode: "instruction",
      threadId,
      text,
      targetRunId: run.run_id,
      runs: [run],
    });
    if (!resolution.ok) {
      flashRunNotice(t("agents.instructionNotActive"));
      return false;
    }
    try {
      const result = await addRunInstruction(
        run.run_id,
        run.project ?? activeProjectId ?? "",
        text,
        `desktop-${Date.now().toString(36)}`,
      );
      if (result.status === "accepted") {
        setAddenda((prev) => ({
          ...prev,
          [threadId]: [
            ...(prev[threadId] ?? []),
            { text, at: new Date().toISOString(), runId: run.run_id },
          ],
        }));
        flashRunNotice(t("agents.instructionSent", { id: run.run_id }));
        return true;
      }
      // Сервер ответил stale/not_found — не «успех» и не автоматический
      // новый Run: пользователь решает сам (§5.4).
      flashRunNotice(
        result.status === "stale" ? t("agents.instructionStale") : t("agents.instructionFailed"),
      );
      return false;
    } catch {
      flashRunNotice(t("agents.instructionFailed"));
      return false;
    }
  }

  /**
   * Запуск нового независимого Run из черновика (start_run, C-05) — явная
   * кнопка «Новый ран», а не режим композера.
   */
  async function startRunFromDraft(): Promise<void> {
    const text = draft.trim();
    if (!threadId || text === "") return;
    const draftAtSend = currentDraft();
    // §4.5: незавершённые загрузки не отправляются молча — файл либо ждёт
    // подтверждения, либо пользователь убирает его из списка.
    if (hasPendingAttachments(draftAtSend)) {
      flashNotice(t("agents.attachmentUploading"));
      return;
    }
    const attachmentNote = composeAttachmentNote(draftAtSend.attachments);
    const fullText = attachmentNote === "" ? text : `${text}\n\n${attachmentNote}`;
    setDrafts((prev) => ({ ...prev, [threadId]: emptyDraft() }));
    try {
      const started = await startRun({
        project_id: activeProjectId,
        agent_id: thread?.agent_id,
        title: text.split("\n")[0]!.slice(0, 80),
        prompt: fullText,
        hint_query: text,
      });
      setStreams((prev) => ({ ...prev, [threadId]: waitingStream("run", started.run_id) }));
      flashNotice(t("agents.runStarted", { id: started.run_id }));
      refreshRuns();
    } catch {
      setDrafts((prev) => ({ ...prev, [threadId]: { ...draftAtSend, text } }));
      flashNotice(t("agents.runStartFailed"));
    }
  }

  /**
   * Отправка из композера (C-04, §5.2): сообщение в Conversation никогда не
   * продолжает текущий Run молча — у ранов свои вкладки и свой ввод (§6.4).
   */
  async function send(): Promise<void> {
    const text = draft.trim();
    if (!threadId) return;
    const resolution = resolveSendAction({
      mode: "message",
      threadId,
      text,
      runs: [],
    });
    if (!resolution.ok) {
      flashNotice(t("agents.sendEmpty"));
      return;
    }
    const draftAtSend = currentDraft();
    // §4.5: незавершённые загрузки не отправляются молча — файл либо ждёт
    // подтверждения, либо пользователь убирает его из списка.
    if (hasPendingAttachments(draftAtSend)) {
      flashNotice(t("agents.attachmentUploading"));
      return;
    }
    const attachmentIds = readyArtifactIds(draftAtSend);
    const attachmentNote = composeAttachmentNote(draftAtSend.attachments);
    const fullText = attachmentNote === "" ? text : `${text}\n\n${attachmentNote}`;

    // send_message: сообщение в Conversation (не инструкция и не запуск).
    const userMessage: DialogMessage = {
      id: `local-user-${Date.now()}`,
      role: "user",
      content: text,
      created_at: new Date().toISOString(),
      done: true,
      attachment_ids: attachmentIds,
      linked_task_ids: [],
    };
    setMessages((prev) => ({ ...prev, [threadId]: [...(prev[threadId] ?? []), userMessage] }));
    setStreams((prev) => ({ ...prev, [threadId]: waitingStream() }));
    setDrafts((prev) => ({ ...prev, [threadId]: emptyDraft() }));

    const reply = await sendMessage({
      agent_id: thread?.agent_id,
      agent_task_id: threadId,
      text: fullText,
      attachment_ids: attachmentIds,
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
        [threadId]: { ...draftAtSend, text },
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
        hideThreadList && "dialog-workspace--no-list",
      )}
    >
      {!hideThreadList && (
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
      )}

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
                {/* §8.3: три режима детализации агентской работы. */}
                <Select
                  className="dialog-pane__detail-level"
                  label={t("agents.detailLevel")}
                  value={detailLevel}
                  options={ACTIVITY_DETAIL_LEVELS.map((level) => ({
                    value: level,
                    label: t(DETAIL_LEVEL_KEYS[level]),
                  }))}
                  onValueChange={(value) => setDetailLevel(value as ActivityDetailLevel)}
                />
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
            {/* Общий баннер остановки и баннер конкретного прерванного Run
                говорили об одном и том же двумя плашками подряд. Когда известен
                прерванный Run, показываем один баннер — он точнее (называет ран)
                и несёт действие «Продолжить». Общий текст остаётся для случаев,
                когда Run неизвестен или причина остановки другая. */}
            {blockerText !== "" && (interruptedRun === undefined || blockedReason !== "cancelled") && (
              <div className="info-banner info-banner--danger">{blockerText}</div>
            )}
            {/* R-04: прерванный Run можно продолжить — новый заход той же
                задачи с серверным подтверждением (web-сценарий «Продолжить»).
                Кнопка прижата вправо, а не приклеена к тексту. */}
            {interruptedRun !== undefined && (
              <div className="info-banner info-banner--danger info-banner--action" role="status">
                <span className="info-banner__text">
                  {t("agents.runInterruptedBanner", {
                    title: interruptedRun.title,
                    id: interruptedRun.run_id,
                  })}
                </span>
                <Button
                  size="sm"
                  variant="primary"
                  icon={<ContinueIcon />}
                  title={t("agents.runContinue")}
                  onClick={() => void continueRunAction(interruptedRun)}
                >
                  {t("agents.runContinue")}
                </Button>
              </div>
            )}

            {/* Вкладки беседы (§6.4): «Диалог» и по вкладке на ран потока —
                у рана своя консоль трейса и свой ввод «докинуть в ход». */}
            {tabRuns.length > 0 && (
              <div className="dialog-tabs" role="tablist" aria-label={t("agents.tabsLabel") ?? "Conversation sections"}>
                <button
                  type="button"
                  role="tab"
                  aria-selected={activeTab === "dialog"}
                  className={cx("dialog-tab", activeTab === "dialog" && "dialog-tab--active")}
                  onClick={() => setActiveTab("dialog")}
                >
                  {t("agents.tabDialog")}
                </button>
                {tabRuns.map((run) => (
                  <button
                    key={run.run_id}
                    type="button"
                    role="tab"
                    aria-selected={activeTab === run.run_id}
                    className={cx("dialog-tab", activeTab === run.run_id && "dialog-tab--active")}
                    title={`${run.title} · #${run.run_id.slice(-6)}`}
                    onClick={() => setActiveTab(run.run_id)}
                  >
                    <span className={cx("dialog-tab__dot", `dialog-tab__dot--${run.status}`)} aria-hidden="true" />
                    <span className="dialog-tab__label">
                      {run.title !== "" ? run.title : `#${run.run_id.slice(-6)}`}
                    </span>
                  </button>
                ))}
              </div>
            )}
            {activeTab !== "dialog" && activeRunTab !== undefined && (
              <RunTabView
                run={activeRunTab}
                detail={runDetail}
                loading={runDetailLoading}
                notice={runNotice}
                onInstruction={(text) => sendRunInstruction(activeRunTab, text)}
                onStop={() => void stopRunAction()}
                onContinue={() => void continueRunAction(activeRunTab)}
              />
            )}
            {activeTab === "dialog" && (
            <>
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
                for (const node of visibleNodes) {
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
                          {attachmentIds.map((id) => {
                            const attachment = artifacts.find((a) => a.id === id);
                            return (
                              <button
                                key={id}
                                type="button"
                                className="chip chip--link"
                                title={
                                  attachment?.mime_type !== undefined
                                    ? `${attachmentTitle(id)} · ${attachment.mime_type}`
                                    : attachmentTitle(id)
                                }
                                onClick={() => onOpenArtifact(id)}
                              >
                                📎 {attachmentTitle(id)}
                              </button>
                            );
                          })}
                          {linkedTaskIds.map((id) => {
                            // Ядро кладёт в linked_task_ids id запущенного РАНА
                            // (desktopConversationLinks предпочитает RunID), а ищем мы
                            // среди задач агентов — там только TaskID. Поэтому раньше
                            // поиск не срабатывал и вместо ссылки рисовался простой
                            // текст: «ссылки на фоновый ран нет, перейти к нему я не
                            // могу». Сначала проверяем раны.
                            const backgroundRun = runs.find((candidate) => candidate.run_id === id);
                            if (backgroundRun !== undefined) {
                              return (
                                <button
                                  key={id}
                                  type="button"
                                  className="run-chip"
                                  title={t("agents.openRun")}
                                  onClick={() => requestRunJump({ runId: backgroundRun.run_id })}
                                >
                                  <span className={cx("run-chip__dot", `run-chip__dot--${backgroundRun.status}`)} />
                                  <span className="run-chip__title">{backgroundRun.title}</span>
                                  <span className="run-chip__arrow" aria-hidden="true">
                                    →
                                  </span>
                                </button>
                              );
                            }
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
                // Инструкции активному Run (C-04/R-05): показываются строками
                // addendum (web-конвенция) — это НЕ сообщения в Conversation.
                for (const addendum of addenda[threadId] ?? []) {
                  blocks.push(
                    <div key={`addendum-${addendum.at}`} className="message message--user message--addendum">
                      <div className="message__meta">
                        <span className="message__time">{formatTime(new Date(addendum.at))}</span>
                        <span className="message__addendum-target">
                          {t("agents.addendumTo", { id: addendum.runId })}
                        </span>
                      </div>
                      <div className="message__content">
                        <span className="message__plain">{addendum.text}</span>
                      </div>
                    </div>,
                  );
                }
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
                      {currentStream.shown === "" && (liveReasoning !== "" || currentStream.label !== undefined) && (
                        <ThinkingBlock
                          live
                          label={currentStream.label}
                          reasoning={liveReasoning}
                          // Счётчик секунд тикает внутри блока: раньше он жил в
                          // состоянии этого компонента и заставлял весь чат
                          // перерисовываться каждую секунду генерации.
                          since={currentStream.reasoningAt}
                          labels={{
                            title: t("agents.thinking"),
                            seconds: (s) => t("agents.thinking_seconds", { seconds: s }),
                          }}
                        />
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
              {/* Вложения показываются только когда они есть: пустая строка с
                  одной скрепкой над полем ввода занимала место впустую, пока
                  ничего не приложено. Кнопка прикрепления — в строке действий. */}
              {draftAttachments.length > 0 && (
              <div className="composer__attachments">
                {draftAttachments.map((item) => (
                  <span
                    key={item.id}
                    className={cx(
                      "chip attachment-chip",
                      item.status === "error" && "attachment-chip--error",
                    )}
                    title={
                      item.mime !== undefined
                        ? `${item.name} · ${item.mime}${item.error ? ` · ${item.error}` : ""}`
                        : item.name
                    }
                  >
                    {item.status === "uploading" && <span className="stream-dot" aria-label={t("agents.attachmentUploading")} />}
                    {item.status === "error" && (
                      <button
                        type="button"
                        className="attachment-chip__retry"
                        title={t("agents.attachmentRetry")}
                        aria-label={t("agents.attachmentRetry")}
                        onClick={() => {
                          const file = pendingFiles.current.get(item.id);
                          if (file !== undefined) uploadFile(file, item.id);
                        }}
                      >
                        <RetryIcon />
                      </button>
                    )}
                    <span className="attachment-chip__name">
                      {item.name}
                      {item.status === "uploading" ? ` · ${t("agents.attachmentUploading")}` : ""}
                      {item.status === "error" ? ` · ${t("agents.attachmentError")}` : ""}
                    </span>
                    <button
                      type="button"
                      className="attachment-chip__remove"
                      title={t("agents.removeAttachment")}
                      aria-label={t("agents.removeAttachment")}
                      onClick={() =>
                        setDraftAttachments((prev) => removeAttachment({ text: draft, attachments: prev }, item.id).attachments)
                      }
                    >
                      ✕
                    </button>
                  </span>
                ))}
              </div>
              )}
              <input
                ref={fileInputRef}
                type="file"
                multiple
                className="composer__file-input"
                onChange={(event) => {
                  const files = Array.from(event.target.files ?? []);
                  event.target.value = "";
                  for (const file of files) uploadFile(file);
                }}
              />
              {/* Поле ввода занимает всю высоту композера, кнопки — столбцом
                  справа. Прежняя отдельная строка под кнопки и была тем
                  местом, которое пропадало впустую: под полем оставалась
                  полоса высотой в кнопку, занятая тремя значками. */}
              <div className="composer__main">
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
                  {/* Скрепка — плавающая кнопка внутри поля, в правом нижнем
                      углу: место под отдельную кнопку в строке действий больше
                      не нужно. */}
                  <Button
                    className="composer__attach"
                    size="sm"
                    variant="ghost"
                    icon={<PaperclipIcon />}
                    title={t("agents.sendFile")}
                    aria-label={t("agents.sendFile")}
                    onClick={() => fileInputRef.current?.click()}
                  />
                </div>
                {/* Кнопки действия — столбцом справа от поля ввода. */}
                <div className="composer__buttons">
                  {/* R-06: прерывание хода и остановка Run — разные действия с
                      разной серверной семантикой, оба — иконками. */}
                  {stopActions.canCancelTurn && (
                    <Button
                      variant="secondary"
                      icon={<InterruptIcon />}
                      title={t("agents.interruptTurn")}
                      aria-label={t("agents.interruptTurn")}
                      onClick={() => void interruptTurn()}
                    />
                  )}
                  {stopActions.canStopRun && (
                    <Button
                      variant="danger"
                      icon={<StopIcon />}
                      title={t("agents.stopRun")}
                      aria-label={t("agents.stopRun")}
                      onClick={() => void stopRunAction()}
                    />
                  )}
                  {currentActive && !stopActions.canCancelTurn && !stopActions.canStopRun && threadRuns.length === 0 && (
                    <Button
                      variant="danger"
                      icon={<StopIcon />}
                      title={t("agents.stopGeneration")}
                      aria-label={t("agents.stopGeneration")}
                      onClick={() => void stopGeneration()}
                    />
                  )}
                  <Button
                    variant="secondary"
                    icon={<PlayIcon />}
                    title={t("agents.newRun")}
                    aria-label={t("agents.newRun")}
                    onClick={() => void startRunFromDraft()}
                    disabled={!draft.trim()}
                  />
                  <Button
                    variant="primary"
                    icon={<SendIcon />}
                    title={t("agents.send")}
                    aria-label={t("agents.send")}
                    onClick={() => void send()}
                    disabled={!draft.trim()}
                  />
                </div>
              </div>
              {/* Строка под полем появляется только когда есть что показать:
                  выбор агента в новом диалоге, уведомление об отправке или
                  ошибка генерации. В обычной беседе её нет вовсе. */}
              {(canChangeAgent || notice !== null || currentStream?.phase === "error") && (
                <div className="composer__meta">
                  {/* Агент выбирается один раз — в начале беседы. После первого
                      сообщения селект исчезает: имя агента уже показано в шапке
                      диалога, а менять адресата у идущего разговора незачем. */}
                  {canChangeAgent && (
                    <Select
                      className="composer__agent"
                      label={t("agents.dialogAgent")}
                      value={thread?.agent_id ?? ""}
                      options={agents.map((agent) => ({ value: agent.id, label: agent.name }))}
                      onValueChange={(agentId) => threadId && onDraftAgent(threadId, agentId)}
                    />
                  )}
                  {notice !== null && <span className="composer__notice">{notice}</span>}
                  {currentStream?.phase === "error" && (
                    <span className="composer__error">{currentStream.error}</span>
                  )}
                </div>
              )}
            </footer>
            </>
            )}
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
