/**
 * Диалог с агентом (§6.2): быстрый ввод, визуальный стриминг ответа, параллельные
 * независимые операции, вложения и ссылки на задачи. Состояние долгой работы живёт
 * в AgentTask, диалог — только представление.
 */

import { useEffect, useMemo, useRef, useState } from "react";

import type { Agent, AgentTask, Artifact, DialogMessage } from "../../api/types";
import { Badge, Button, EmptyState, Markdown, Select, cx, formatTime } from "../../design";
import { getDesktopClient } from "../../api/client";
import { bytesToBase64 } from "../../api/base64";
import { cancelOperation, loadDialog, sendMessage } from "./api";
import { emptyDraft, getDraftStorage, loadDrafts, saveDrafts, type ComposerDraft } from "./drafts";
import { filterMentionOptions, insertMention, mentionTokenAt, type MentionOption } from "./mentions";
import { AGENT_ACTIVE_STATUSES, buildTimeline, groupTimeline } from "@temporality/ui-core";
import { ActivityGroup, DelegationBlock, QuestionBlock, ToolCallBlock } from "./TimelineBlocks";
import { buildContextModel } from "./contextModel";
import { DialogContextPanel } from "./DialogContextPanel";
import { StatusBadge } from "./StatusBadge";
import { useLocale } from "../../i18n";
import type { MessageKey } from "../../i18n";
import {
  cancelStream,
  completeStream,
  failStream,
  isBusy,
  isComplete,
  revealStep,
  startReveal,
  waitingStream,
  type StreamState,
} from "./streaming";

/** Примеры запросов для пустого диалога — подставляются в поле ввода. */
const EXAMPLE_KEYS: MessageKey[] = ["agents.example1", "agents.example2", "agents.example3"];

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
}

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
}: DialogWorkspaceProps) {
  const { t, locale } = useLocale();
  const [messages, setMessages] = useState<Record<string, DialogMessage[]>>({});
  const [streams, setStreams] = useState<Record<string, StreamState>>({});
  // Черновики композера по потокам (§4.6): несохранённый текст и вложения
  // переживают переключение потоков и перезапуск приложения.
  const [drafts, setDrafts] = useState<Record<string, ComposerDraft>>(() => loadDrafts(getDraftStorage()));
  const [catalogOpen, setCatalogOpen] = useState(false);
  // Контекстная панель (§3.2): сворачивается; на узких окнах стартует свёрнутой.
  const [panelOpen, setPanelOpen] = useState(
    () => typeof window === "undefined" || window.innerWidth >= 1200,
  );
  const [mentionIndex, setMentionIndex] = useState(0);
  const [mentionSuppressed, setMentionSuppressed] = useState(false);
  const [loadError, setLoadError] = useState<string | undefined>();
  const bottomRef = useRef<HTMLDivElement | null>(null);
  const messagesRef = useRef<HTMLDivElement | null>(null);
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const stickToBottom = useRef(true);

  const threadId = selectedTaskId ?? tasks[0]?.id;
  const thread = tasks.find((t) => t.id === threadId);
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
  // Пузыри — переписка; ходы агента живут в тихой ленте активности
  // (как в веб-версии — прогресс не засоряет таймлайн).
  // Единая лента общения и исполнения (§4.1 плана UX): переписка, ходы,
  // блоки инструментов и вопросы HITL — в одной хронологии; соседние
  // технические строки сворачиваются в группу активности.
  const timeline = useMemo(
    () => buildTimeline(threadMessages ?? [], (key, vars) => t(key as MessageKey, vars), locale),
    [threadMessages, t, locale],
  );
  const nodes = useMemo(() => groupTimeline(timeline), [timeline]);
  const contextModel = useMemo(
    () => buildContextModel(thread, threadMessages ?? [], timeline, artifacts),
    [thread, threadMessages, timeline, artifacts],
  );
  const lastMessageId = useMemo(() => {
    for (let i = timeline.length - 1; i >= 0; i -= 1) {
      const item = timeline[i]!;
      if (item.kind === "message") return item.message.id;
    }
    return undefined;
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

  // Артефакты-вложения из каталога (§4.6): уже прикреплённые не показываем.
  const attachableArtifacts = useMemo(
    () => artifacts.filter((artifact) => !draftAttachments.includes(artifact.id)),
    [artifacts, draftAttachments],
  );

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

  // Ответы ассистента приходят асинхронно (ход в conversation-движке):
  // пока поток открыт, подтягиваем новые сообщения и дописываем их в ленту.
  useEffect(() => {
    if (!threadId) return;
    const timer = setInterval(() => {
      void loadDialog(threadId)
        .then((dialog) => {
          const arrived: string[] = [];
          setMessages((prev) => {
            const current = prev[threadId] ?? [];
            const known = new Set(current.map((message) => message.id));
            const fresh = dialog.filter((message) => !known.has(message.id));
            if (fresh.length === 0) return prev;
            const reply = fresh.filter((message) => message.role === "agent").pop();
            if (reply !== undefined) arrived.push(reply.content);
            return { ...prev, [threadId]: [...current, ...fresh] };
          });
          // Ответ агента закрывает ожидание: поток проявляет его текст
          // (визуальный стриминг), а не висит индикатором вечно.
          const arrivedReply = arrived[arrived.length - 1];
          if (arrivedReply !== undefined) {
            setStreams((prev) => {
              const state = prev[threadId];
              if (state === undefined || !isBusy(state)) return prev;
              return { ...prev, [threadId]: startReveal(arrivedReply) };
            });
          }
        })
        .catch(() => undefined);
    }, 5000);
    return () => clearInterval(timer);
  }, [threadId]);

  // Тик визуального стриминга: параллельные потоки развиваются независимо;
  // без активных потоков таймер не работает (§18.2).
  const streamingActive = Object.values(streams).some((state) => state.phase === "streaming");
  useEffect(() => {
    if (!streamingActive) return;
    const timer = setInterval(() => {
      setStreams((prev) => {
        let changed = false;
        const next: Record<string, StreamState> = {};
        for (const [key, state] of Object.entries(prev)) {
          if (state.phase === "streaming" && !isComplete(state)) {
            next[key] = revealStep(state, 3);
            changed = true;
          } else if (state.phase === "streaming" && isComplete(state)) {
            next[key] = completeStream(state);
            changed = true;
          } else {
            next[key] = state;
          }
        }
        return changed ? next : prev;
      });
    }, 60);
    return () => clearInterval(timer);
  }, [streamingActive]);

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
    });
    if (!reply) {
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
    setStreams((prev) => ({ ...prev, [threadId]: startReveal(reply.content) }));
  }

  /** Остановка локальной операции из ленты (§5.4): отмена запроса на сервере и
   *  узле; состояние придёт событием журнала (tool.cancelled). */
  const cancelTool = (requestId: string): void => {
    void getDesktopClient()
      .invoke("cancel_tool_request", { requestId, request_id: requestId })
      .catch(() => flashNotice(t("agents.stopFailed")));
  };

  return (
    <div className={cx("dialog-workspace", panelOpen && "dialog-workspace--panel")}>
      <aside className="thread-list">
        <div className="thread-list__header">
          <span>{t("agents.dialogsAndTasks")}</span>
          <Button size="sm" variant="secondary" onClick={onNewDialog}>
            {t("agents.newDialog")}
          </Button>
          {activeCount > 0 && (
            <Badge tone="accent" dot title={t("agents.parallelOps")}>
              {t("agents.activeBadge", { count: activeCount })}
            </Badge>
          )}
        </div>
        {tasks.length === 0 && <EmptyState compact title={t("agents.noTasks")} />}
        {tasks.map((task) => {
          const stream = streams[task.id];
          const active = (stream !== undefined && isBusy(stream)) || isServerActive(task);
          return (
            <button
              key={task.id}
              type="button"
              className={cx("thread-item", task.id === threadId && "thread-item--active")}
              onClick={() => onSelectTask(task.id)}
            >
              <span className="thread-item__title">{task.title}</span>
              <span className="thread-item__meta">
                <StatusBadge status={task.status} />
                {active && <span className="stream-dot" aria-label={t("agents.generating")} />}
              </span>
              {task.stage && <span className="thread-item__stage">{task.stage}</span>}
            </button>
          );
        })}
      </aside>

      <section className="dialog-pane">
        {loadError && <div className="error-banner">{t("agents.dialogLoadError", { error: loadError })}</div>}
        {!thread || !threadId ? (
          <EmptyState title={t("agents.selectDialog")} description={t("agents.selectDialogDesc")} />
        ) : (
          <>
            <header className="dialog-pane__header">
              <h2>{thread.title}</h2>
              <Button
                size="sm"
                variant="ghost"
                aria-pressed={panelOpen}
                onClick={() => setPanelOpen((open) => !open)}
              >
                {t("agents.contextPanel")}
              </Button>
            </header>

            {thread.status === "completed" && (
              <div className="info-banner">{t("agents.workCompleted")}</div>
            )}
            {thread.blocked_reason && (
              <div className="info-banner info-banner--danger">{thread.blocked_reason}</div>
            )}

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
              {nodes.map((node) => {
                if (node.type === "activity") {
                  return <ActivityGroup key={`act-${node.items[0]!.id}`} items={node.items} />;
                }
                if (node.type === "tool") {
                  return <ToolCallBlock key={node.item.id} item={node.item} onCancel={cancelTool} />;
                }
                if (node.type === "question") {
                  return <QuestionBlock key={node.item.id} item={node.item} />;
                }
                if (node.type === "delegation") {
                  return <DelegationBlock key={node.item.id} item={node.item} />;
                }
                const message = node.item.message as DialogMessage;
                const stream = streams[threadId];
                const streaming = Boolean(
                  stream && isBusy(stream) && message.id === lastMessageId && message.role === "agent",
                );
                const attachmentIds = message.attachment_ids ?? [];
                const linkedTaskIds = message.linked_task_ids ?? [];
                return (
                  <div
                    key={message.id}
                    className={cx("message", message.role === "user" && "message--user")}
                  >
                    <div className="message__meta">
                      <Badge tone={message.role === "user" ? "accent" : "neutral"}>
                        {message.role === "user" ? t("agents.you") : message.role === "agent" ? t("agents.agentRole") : message.role}
                      </Badge>
                      <span className="message__time">{formatTime(new Date(message.created_at))}</span>
                      {streaming && <span className="stream-cursor">{t("agents.typing")}</span>}
                    </div>
                    <div className="message__content">
                      {message.role === "user" ? (
                        <span className="message__plain">{message.content}</span>
                      ) : (
                        <Markdown
                          content={streaming ? stream!.shown : message.content}
                          onArtifactRef={onOpenArtifact}
                        />
                      )}
                      {streaming && <span className="cursor" />}
                    </div>
                    {message.role === "agent" && !streaming && message.content.trim().length > 0 && (
                      <div className="message__actions">
                        <Button size="sm" variant="ghost" onClick={() => void copyMessage(message.content)}>
                          {t("common.copy")}
                        </Button>
                        <Button size="sm" variant="ghost" onClick={() => void createTaskFromAnswer(message.content)}>
                          {t("agents.createTaskFromAnswer")}
                        </Button>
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
                        {linkedTaskIds.map((id) => (
                          <span key={id} className="chip">
                            задача: {id}
                          </span>
                        ))}
                      </div>
                    )}
                  </div>
                );
              })}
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
                <Button size="sm" variant="secondary" onClick={() => fileInputRef.current?.click()}>
                  {t("agents.sendFile")}
                </Button>
                <input
                  ref={fileInputRef}
                  type="file"
                  className="composer__file-input"
                  onChange={(event) => {
                    const file = event.target.files?.[0];
                    event.target.value = "";
                    if (file !== undefined) void uploadFile(file);
                  }}
                />
                <Button size="sm" variant="secondary" onClick={() => setCatalogOpen((open) => !open)}>
                  {t("agents.attachFromCatalog")}
                </Button>
              </div>
              {catalogOpen && (
                <div className="dialog-suggestions">
                  <span className="composer__hint">{t("agents.pickArtifact")}</span>
                  {attachableArtifacts.length === 0 && (
                    <span className="muted">{t("agents.noArtifactsToAttach")}</span>
                  )}
                  {attachableArtifacts.map((artifact) => (
                    <button
                      key={artifact.id}
                      type="button"
                      className="chip chip--link"
                      onClick={() => {
                        setDraftAttachments((prev) => [...prev, artifact.id]);
                        setCatalogOpen(false);
                      }}
                    >
                      📎 {artifact.title}
                    </button>
                  ))}
                </div>
              )}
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
                <Button variant="primary" onClick={() => void send()} disabled={!draft.trim()}>
                  {t("agents.send")}
                </Button>
              </div>
            </footer>
          </>
        )}
      </section>
      {panelOpen && thread !== undefined && (
        <DialogContextPanel
          thread={thread}
          model={contextModel}
          agents={agents}
          onOpenArtifact={onOpenArtifact}
        />
      )}
    </div>
  );
}
