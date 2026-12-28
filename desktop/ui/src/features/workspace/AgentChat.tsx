/**
 * Диалог с агентом в рабочем пространстве (§8.1 ТЗ next-ux-refactoring2).
 *
 * «Диалог — привычный основной способ взаимодействия с агентом. Сохрани
 * качественную реализацию: сообщений; вложений; отправки; черновиков; трасс;
 * состояния выполнения; запросов к человеку; результатов работы. Несколько
 * диалогов в сессии должны быть доступны компактно, без множества чипов и
 * кнопок».
 *
 * Композер и лента сообщений — по образцу рабочего места разработчика:
 * сообщения агента, живой ход работы с шагами, поле ввода внизу. Никаких
 * панелей мониторинга вокруг разговора.
 */

import { useCallback, useEffect, useRef, useState } from "react";

import type {
  Agent,
  AgentRun,
  AgentTask,
  DialogMessage,
  WorkSession,
} from "../../api/types";
import { Button, cx } from "../../design";
import { useLocale } from "../../i18n";
import { loadDialog, sendMessage } from "../agent/api";
import { loadDraft, saveDraft } from "../agent/drafts";
import { ProgressSteps } from "./ProgressSteps";
import { useAgentStream } from "./useAgentStream";

export interface AgentChatProps {
  session: WorkSession;
  dialogs: AgentTask[];
  agents: Agent[];
  runs: AgentRun[];
  activeDialogId?: string;
  loading: boolean;
  onSelectDialog: (dialogId: string) => void;
  onChanged: () => void;
}

export function AgentChat({
  session,
  dialogs,
  agents,
  runs,
  activeDialogId,
  loading,
  onSelectDialog,
  onChanged,
}: AgentChatProps) {
  const { t } = useLocale();
  const [messages, setMessages] = useState<DialogMessage[]>([]);
  const [text, setText] = useState("");
  const [sending, setSending] = useState(false);
  const [error, setError] = useState<string | undefined>();
  const feedRef = useRef<HTMLDivElement | null>(null);

  const dialog = dialogs.find((item) => item.id === activeDialogId) ?? dialogs[0];
  const stream = useAgentStream(dialog?.id);
  const agentName = agents.find((agent) => agent.id === dialog?.agent_id)?.name;

  // Черновик композера переживает переключение сессий и перезапуск (§8.1).
  useEffect(() => {
    setText(dialog === undefined ? "" : loadDraft(dialog.id));
    setError(undefined);
  }, [dialog?.id]);

  useEffect(() => {
    if (dialog === undefined) {
      setMessages([]);
      return;
    }
    let cancelled = false;
    void loadDialog(dialog.id)
      .then((loaded) => {
        if (!cancelled) setMessages(loaded);
      })
      .catch((err: unknown) => {
        if (!cancelled) setError(err instanceof Error ? err.message : String(err));
      });
    return () => {
      cancelled = true;
    };
  }, [dialog?.id, dialog?.updated_at]);

  // Новое сообщение появляется сразу после ответа, без ручного обновления.
  const scrollToEnd = useCallback(() => {
    const node = feedRef.current;
    if (node !== null) node.scrollTop = node.scrollHeight;
  }, []);
  useEffect(scrollToEnd, [messages.length, stream?.shown, scrollToEnd]);

  const send = useCallback(async () => {
    const value = text.trim();
    if (value === "" || sending) return;
    setSending(true);
    setError(undefined);
    const optimistic: DialogMessage = {
      id: `local-${Date.now()}`,
      role: "user",
      content: value,
      created_at: new Date().toISOString(),
      done: true,
    } as DialogMessage;
    setMessages((prev) => [...prev, optimistic]);
    setText("");
    if (dialog !== undefined) saveDraft(dialog.id, "");
    try {
      // Рабочая папка передаётся явно: локальный инструмент получит её как
      // рабочую директорию, а не возьмёт из того, какая сессия открыта (§7.1).
      const reply = await sendMessage({
        agent_task_id: dialog?.id ?? session.id,
        text: value,
        attachment_ids: [],
        project_id: session.project_id,
      });
      if (reply !== null) setMessages((prev) => [...prev, reply]);
      onChanged();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setSending(false);
    }
  }, [text, sending, dialog, session, onChanged]);

  if (loading) {
    return (
      <aside className="chat chat--loading">
        <p className="muted">{t("chat.loading")}</p>
      </aside>
    );
  }

  if (dialog === undefined) {
    return (
      <aside className="chat">
        <div className="chat__empty">
          <p className="chat__empty-title">{t("chat.emptyTitle")}</p>
          <p className="muted">{t("chat.emptyHint")}</p>
        </div>
      </aside>
    );
  }

  const running = dialog.status === "running" || dialog.status === "waiting";
  const dialogRuns = runs.filter((run) => run.task_id === dialog.id);

  return (
    <aside className="chat" aria-label={t("chat.label")}>
      <header className="chat__head">
        {dialogs.length > 1 ? (
          // Несколько диалогов в сессии — компактный выбор, а не ряд чипов
          // над разговором (§8.1).
          <select
            className="chat__dialog-select"
            value={dialog.id}
            aria-label={t("chat.dialogSelect")}
            onChange={(event) => onSelectDialog(event.target.value)}
          >
            {dialogs.map((item) => (
              <option key={item.id} value={item.id}>
                {item.title}
              </option>
            ))}
          </select>
        ) : (
          <h2 className="chat__dialog-title">{dialog.title}</h2>
        )}
        <div className="chat__head-meta">
          {agentName !== undefined && <span className="muted">{agentName}</span>}
          <span className={cx("chat__status", `chat__status--${dialog.status}`)}>
            <span className="chat__status-dot" aria-hidden="true" />
            {t(`agentStatus.${dialog.status}`)}
          </span>
        </div>
      </header>

      <div className="chat__feed" ref={feedRef}>
        {messages.map((message) => (
          <article
            key={message.id}
            className={cx("msg", message.role === "user" ? "msg--user" : "msg--agent")}
          >
            {message.role !== "user" && (
              <header className="msg__head">
                <span className="msg__avatar" aria-hidden="true">
                  ✳
                </span>
                <strong>{agentName ?? t("chat.agent")}</strong>
                <time className="muted">{formatClock(message.created_at)}</time>
              </header>
            )}
            <div className="msg__body">{message.content}</div>
          </article>
        ))}

        {/* Живой ход работы агента: что он делает прямо сейчас (§8.2). */}
        {(running || stream !== undefined) && (
          <ProgressSteps stream={stream} runs={dialogRuns} status={dialog.status} />
        )}
      </div>

      {error !== undefined && <div className="error-banner">{error}</div>}

      <div className="chat__composer">
        <textarea
          className="chat__input"
          value={text}
          rows={3}
          placeholder={t("chat.placeholder")}
          aria-label={t("chat.inputLabel")}
          onChange={(event) => {
            setText(event.target.value);
            if (dialog !== undefined) saveDraft(dialog.id, event.target.value);
          }}
          onKeyDown={(event) => {
            if (event.key === "Enter" && !event.shiftKey) {
              event.preventDefault();
              void send();
            }
          }}
        />
        <div className="chat__composer-row">
          <span className="chat__composer-space" />
          <Button
            variant="primary"
            className="chat__send"
            disabled={sending || text.trim() === ""}
            aria-label={t("chat.send")}
            onClick={() => void send()}
          >
            ↑
          </Button>
        </div>
      </div>
    </aside>
  );
}

function formatClock(iso: string | undefined): string {
  if (iso === undefined) return "";
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  return `${String(date.getHours()).padStart(2, "0")}:${String(date.getMinutes()).padStart(2, "0")}`;
}
