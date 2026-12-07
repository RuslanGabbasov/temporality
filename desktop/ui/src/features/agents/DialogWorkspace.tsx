/**
 * Диалог с агентом (§6.2): быстрый ввод, визуальный стриминг ответа, параллельные
 * независимые операции, вложения и ссылки на задачи. Состояние долгой работы живёт
 * в AgentTask, диалог — только представление.
 */

import { useEffect, useMemo, useRef, useState } from "react";

import type { AgentTask, Artifact, DialogMessage } from "../../api/types";
import { Badge, Button, EmptyState, Input, Markdown, Modal, Spinner, cx, formatTime } from "../../design";
import { getDesktopClient } from "../../api/client";
import { loadArtifacts, loadDialog, sendMessage } from "./api";
import { filterMentionOptions, insertMention, mentionTokenAt, type MentionOption } from "./mentions";
import { useLocale } from "../../i18n";
import type { MessageKey } from "../../i18n";
import {
  completeStream,
  failStream,
  isBusy,
  isComplete,
  revealStep,
  startReveal,
  waitingStream,
  type StreamState,
} from "./streaming";

export const STATUS_TITLES: Record<AgentTask["status"], MessageKey> = {
  idle: "agentStatus.idle",
  running: "agentStatus.running",
  waiting: "agentStatus.waiting",
  blocked: "agentStatus.blocked",
  failed: "agentStatus.failed",
  completed: "agentStatus.completed",
};

const STATUS_TONES: Record<AgentTask["status"], "neutral" | "accent" | "warning" | "danger" | "success"> = {
  idle: "neutral",
  running: "accent",
  waiting: "warning",
  blocked: "danger",
  failed: "danger",
  completed: "success",
};

export function StatusBadge({ status }: { status: AgentTask["status"] }) {
  const { t } = useLocale();
  return (
    <Badge tone={STATUS_TONES[status]} dot>
      {t(STATUS_TITLES[status])}
    </Badge>
  );
}

/** Примеры запросов для пустого диалога — подставляются в поле ввода. */
const EXAMPLE_KEYS: MessageKey[] = ["agents.example1", "agents.example2", "agents.example3"];

export interface DialogWorkspaceProps {
  tasks: AgentTask[];
  artifacts: Artifact[];
  selectedTaskId?: string;
  onSelectTask: (id: string) => void;
  onOpenArtifact: (id: string) => void;
}

export function DialogWorkspace({
  tasks,
  artifacts,
  selectedTaskId,
  onSelectTask,
  onOpenArtifact,
}: DialogWorkspaceProps) {
  const { t } = useLocale();
  const [messages, setMessages] = useState<Record<string, DialogMessage[]>>({});
  const [streams, setStreams] = useState<Record<string, StreamState>>({});
  const [draft, setDraft] = useState("");
  const [draftAttachments, setDraftAttachments] = useState<string[]>([]);
  const [attachOpen, setAttachOpen] = useState(false);
  const [attachChoices, setAttachChoices] = useState<Artifact[]>([]);
  const [attachLoading, setAttachLoading] = useState(false);
  const [attachQuery, setAttachQuery] = useState("");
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

  // Выбор артефакта: свежие вперёд, поиск по названию (длинный список
  // без фильтра нечитаем).
  const filteredAttachments = useMemo(() => {
    const needle = attachQuery.trim().toLowerCase();
    const sorted = [...attachChoices].sort((a, b) => b.created_at.localeCompare(a.created_at));
    return needle === ""
      ? sorted
      : sorted.filter(
          (artifact) =>
            artifact.title.toLowerCase().includes(needle) || artifact.id.toLowerCase().includes(needle),
        );
  }, [attachChoices, attachQuery]);

  function applyMention(option: MentionOption): void {
    if (mentionToken === null) return;
    const result = insertMention(draft, mentionToken, option);
    setDraft(result.text);
    setMentionSuppressed(true);
  }

  /** Название артефакта по id: из пропсов или из свежего списка выбора. */
  const attachmentTitle = (id: string): string =>
    artifacts.find((a) => a.id === id)?.title ?? attachChoices.find((a) => a.id === id)?.title ?? id;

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
          setMessages((prev) => {
            const current = prev[threadId] ?? [];
            const known = new Set(current.map((message) => message.id));
            const fresh = dialog.filter((message) => !known.has(message.id));
            if (fresh.length === 0) return prev;
            return { ...prev, [threadId]: [...current, ...fresh] };
          });
        })
        .catch(() => undefined);
    }, 5000);
    return () => clearInterval(timer);
  }, [threadId]);

  // Список артефактов для вложения загружается при открытии выбора (§6.2).
  useEffect(() => {
    if (!attachOpen) return;
    let cancelled = false;
    setAttachLoading(true);
    loadArtifacts()
      .then((list) => {
        if (cancelled) return;
        setAttachChoices(list);
        setAttachLoading(false);
      })
      .catch(() => {
        if (cancelled) return;
        setAttachChoices([]);
        setAttachLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [attachOpen]);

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

  const busyCount = Object.values(streams).filter(isBusy).length;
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
      const bytes = new Uint8Array(await file.arrayBuffer());
      let binary = "";
      for (let offset = 0; offset < bytes.length; offset += 0x8000) {
        binary += String.fromCharCode(...bytes.subarray(offset, offset + 0x8000));
      }
      const artifact = await getDesktopClient().invoke<Artifact>("upload_chat_attachment", {
        name: file.name,
        data_base64: btoa(binary),
        dataBase64: btoa(binary),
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
    setDraft("");
    setDraftAttachments([]);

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

  return (
    <div className="dialog-workspace">
      <aside className="thread-list">
        <div className="thread-list__header">
          <span>{t("agents.dialogsAndTasks")}</span>
          {busyCount > 0 && (
            <Badge tone="accent" dot title={t("agents.parallelOps")}>
              {t("agents.activeBadge", { count: busyCount })}
            </Badge>
          )}
        </div>
        {tasks.length === 0 && <EmptyState compact title={t("agents.noTasks")} />}
        {tasks.map((task) => {
          const stream = streams[task.id];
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
                {stream && isBusy(stream) && <span className="stream-dot" aria-label={t("agents.generating")} />}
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
              <div>
                <h2>{thread.title}</h2>
                <div className="dialog-pane__meta">
                  <StatusBadge status={thread.status} />
                  {thread.stage && <Badge tone="info">{t("workspaces.stageLabel", { value: thread.stage })}</Badge>}
                  {thread.workspace_id && <Badge tone="neutral">{t("agents.workspaceLabel", { id: thread.workspace_id })}</Badge>}
                  {thread.source_task_id && <Badge tone="neutral">{t("agents.taskLabel", { id: thread.source_task_id })}</Badge>}
                </div>
              </div>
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
              {(threadMessages ?? []).map((message, index) => {
                const stream = streams[threadId];
                const isLast = index === (threadMessages?.length ?? 0) - 1;
                const streaming = Boolean(stream && isBusy(stream) && isLast && message.role === "agent");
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
                        <Markdown content={streaming ? stream!.shown : message.content} />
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
                <Button size="sm" variant="secondary" onClick={() => setAttachOpen(true)}>
                  {t("agents.attachArtifact")}
                </Button>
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
                <span className="composer__hint">
                  {busyCount > 0
                    ? t("agents.generatingHint", { count: busyCount })
                    : t("agents.composerHint")}
                </span>
                <Button variant="primary" onClick={() => void send()} disabled={!draft.trim()}>
                  {t("agents.send")}
                </Button>
              </div>
            </footer>

            <Modal
              open={attachOpen}
              title={t("agents.pickArtifact")}
              onClose={() => setAttachOpen(false)}
              size="sm"
            >
              {attachLoading ? (
                <Spinner />
              ) : attachChoices.length === 0 ? (
                <EmptyState title={t("agents.noArtifacts")} description={t("agents.noArtifactsDesc")} />
              ) : (
                <>
                  <Input
                    value={attachQuery}
                    onValueChange={setAttachQuery}
                    placeholder={t("agents.searchArtifacts")}
                  />
                  <div className="composer__picker-list">
                    {filteredAttachments.map((artifact) => (
                      <button
                        key={artifact.id}
                        type="button"
                        className="chip chip--link"
                        onClick={() => {
                          setDraftAttachments((prev) =>
                            prev.includes(artifact.id) ? prev : [...prev, artifact.id],
                          );
                          setAttachOpen(false);
                        }}
                      >
                        {artifact.title}
                      </button>
                    ))}
                    {filteredAttachments.length === 0 && (
                      <p className="composer__picker-empty">{t("agents.noArtifacts")}</p>
                    )}
                  </div>
                </>
              )}
            </Modal>
          </>
        )}
      </section>
    </div>
  );
}
