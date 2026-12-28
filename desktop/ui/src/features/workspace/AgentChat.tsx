/**
 * Диалог с агентом в рабочем пространстве (§8.1 ТЗ next-ux-refactoring2).
 *
 * «Диалог — привычный основной способ взаимодействия с агентом».
 *
 * Главное правило, из которого всё остальное следует: **чат доступен всегда**.
 * Ни отсутствие рабочего каталога, ни отсутствие диалога не должны быть
 * стеной между человеком и агентом. Первое сообщение в пустой сессии создаёт
 * диалог, а папка работы указывается там же, где идёт разговор, и попадает в
 * список папок сессии.
 */

import { useCallback, useEffect, useMemo, useRef, useState } from "react";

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
import { mentionTokenAt, insertMention, type MentionOption } from "../agent/mentions";
import { useAgentStream } from "./useAgentStream";
import { useDialogFeed } from "./useDialogFeed";
import { ComposerSuggest } from "./ComposerSuggest";
import { ProgressSteps } from "./ProgressSteps";
import { extractFolders } from "./folders";

export interface AgentChatProps {
  session: WorkSession;
  dialogs: AgentTask[];
  agents: Agent[];
  runs: AgentRun[];
  activeDialogId?: string;
  loading: boolean;
  /** Каталоги сессии: подсказываются в композере и пополняются из чата. */
  folders: string[];
  onSelectDialog: (dialogId: string) => void;
  /** Сообщение в сессии без диалогов создаёт диалог с этим id. */
  onCreateDialog: (dialogId: string, firstText: string) => Promise<void>;
  /** Каталог назван в чате — он становится каталогом этой сессии. */
  onFolderMentioned: (path: string) => void;
  onChanged: () => void;
}

export function AgentChat({
  session,
  dialogs,
  agents,
  runs,
  activeDialogId,
  loading,
  folders,
  onSelectDialog,
  onCreateDialog,
  onFolderMentioned,
  onChanged,
}: AgentChatProps) {
  const { t } = useLocale();
  const [messages, setMessages] = useState<DialogMessage[]>([]);
  const [text, setText] = useState("");
  const [sending, setSending] = useState(false);
  const [error, setError] = useState<string | undefined>();
  const [caret, setCaret] = useState(0);
  const feedRef = useRef<HTMLDivElement | null>(null);
  const inputRef = useRef<HTMLTextAreaElement | null>(null);
  // Диалог, созданный прямо этим сообщением. Его нельзя ни сбрасывать, ни
  // перезагружать с сервера: на сервере он ещё пуст, а сообщение уже показано.
  const justCreated = useRef<string | undefined>(undefined);

  const dialog = dialogs.find((item) => item.id === activeDialogId) ?? dialogs[0];
  const draftKey = dialog?.id ?? `session:${session.id}`;
  const stream = useAgentStream(dialog?.id);
  const agentName = agents.find((agent) => agent.id === dialog?.agent_id)?.name;

  // Ответ агента приходит асинхронно: лента узнаёт о нём сама — по событиям
  // журнала и страховочному догону. Без этого сообщение уходило, а ответ не
  // появлялся вовсе.
  useDialogFeed({
    dialogId: dialog?.id,
    isJustCreated: (id) => justCreated.current === id,
    onHistory: (id, history) => {
      if (id !== dialog?.id) return;
      setMessages((prev) => mergeHistory(prev, history));
    },
    onAgentReply: () => undefined,
  });

  // Черновик переживает переключение сессий и перезапуск.
  useEffect(() => {
    if (justCreated.current !== undefined && justCreated.current === draftKey) return;
    setText(loadDraft(draftKey));
    setError(undefined);
    setMessages([]);
  }, [draftKey]);

  useEffect(() => {
    if (dialog === undefined) return;
    // Только что созданный диалог не перезагружается: история на сервере ещё
    // пуста и стёрла бы сообщение, которое человек только что отправил.
    if (justCreated.current === dialog.id) {
      justCreated.current = undefined;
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

  const scrollToEnd = useCallback(() => {
    const node = feedRef.current;
    if (node !== null) node.scrollTop = node.scrollHeight;
  }, []);
  useEffect(scrollToEnd, [messages.length, stream?.shown, scrollToEnd]);

  // Подсказка упоминаний в конце текста: `@folder:` открывает каталоги.
  const mention = useMemo(() => mentionTokenAt(text.slice(0, caret)), [text, caret]);

  const pickMention = useCallback(
    (option: MentionOption) => {
      if (mention === null) return;
      const next = insertMention(text, mention, option);
      setText(next.text);
      setCaret(next.caret);
      inputRef.current?.focus();
    },
    [mention, text],
  );

  const send = useCallback(async () => {
    const value = text.trim();
    if (value === "" || sending) return;
    setSending(true);
    setError(undefined);

    // Папка, названная в разговоре, становится папкой сессии: так человек
    // указывает рабочее место агента там же, где ставит задачу.
    for (const path of extractFolders(value)) onFolderMentioned(path);

    const optimistic: DialogMessage = {
      id: `local-${Date.now()}`,
      role: "user",
      content: value,
      created_at: new Date().toISOString(),
      done: true,
      attachment_ids: [],
      linked_task_ids: [],
    } as DialogMessage;
    setMessages((prev) => [...prev, optimistic]);
    setText("");
    setCaret(0);
    saveDraft(draftKey, "");

    try {
      // Диалога ещё нет — первое сообщение его создаёт. Чат не бывает
      // «недоступен, пока что-нибудь не настроено».
      let dialogId = dialog?.id;
      if (dialogId === undefined) {
        // Порядок важен: сначала помечаем диалог своим, потом просим его
        // создать. Иначе список диалогов обновится, диалог станет активным, и
        // эффект смены диалога сотрёт только что отправленное сообщение.
        const created = `dialog-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 6)}`;
        justCreated.current = created;
        dialogId = created;
        await onCreateDialog(created, value);
        onSelectDialog(created);
      }
      const reply = await sendMessage({
        agent_task_id: dialogId,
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
  }, [text, sending, dialog, session, draftKey, onCreateDialog, onFolderMentioned, onChanged, t]);

  if (loading) {
    return (
      <aside className="chat chat--loading">
        <p className="muted">{t("chat.loading")}</p>
      </aside>
    );
  }

  const running = dialog !== undefined && (dialog.status === "running" || dialog.status === "waiting");
  const dialogRuns = runs.filter((run) => run.task_id === dialog?.id);

  return (
    <aside className="chat" aria-label={t("chat.label")}>
      <header className="chat__head">
        {dialog === undefined ? (
          <h2 className="chat__dialog-title">{t("chat.newDialog")}</h2>
        ) : dialogs.length > 1 ? (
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
          {dialog !== undefined && (
            <span className={cx("chat__status", `chat__status--${dialog.status}`)}>
              <span className="chat__status-dot" aria-hidden="true" />
              {t(`agentStatus.${dialog.status}` as never)}
            </span>
          )}
        </div>
      </header>

      <div className="chat__feed" ref={feedRef}>
        {messages.length === 0 && dialog === undefined && (
          <div className="chat__empty">
            <p className="chat__empty-title">{t("chat.emptyTitle")}</p>
            <p className="muted">{t("chat.emptyHint")}</p>
          </div>
        )}
        {messages.map((message) => (
          <article key={message.id} className={cx("msg", message.role === "user" ? "msg--user" : "msg--agent")}>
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
        {dialog !== undefined && (running || stream !== undefined) && (
          <ProgressSteps stream={stream} runs={dialogRuns} status={dialog.status} />
        )}
      </div>

      {error !== undefined && <div className="error-banner">{error}</div>}

      <div className="chat__composer">
        {mention !== null && (
          <ComposerSuggest query={mention.query} folders={folders} onPick={pickMention} />
        )}
        <textarea
          ref={inputRef}
          className="chat__input"
          value={text}
          rows={3}
          placeholder={t("chat.placeholder")}
          aria-label={t("chat.inputLabel")}
          onChange={(event) => {
            setText(event.target.value);
            setCaret(event.target.selectionStart ?? event.target.value.length);
            saveDraft(draftKey, event.target.value);
          }}
          onKeyUp={(event) => setCaret(event.currentTarget.selectionStart ?? 0)}
          onClick={(event) => setCaret(event.currentTarget.selectionStart ?? 0)}
          onKeyDown={(event) => {
            if (event.key === "Enter" && !event.shiftKey) {
              event.preventDefault();
              void send();
            }
          }}
        />
        <div className="chat__composer-row">
          {/* Подсказка про папку: её можно назвать прямо здесь. */}
          <span className="chat__composer-hint muted">{t("chat.folderHint")}</span>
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

/**
 * История с сервера — источник истины, но показанное человеком не исчезает:
 * его оптимистичное сообщение заменяется серверным, как только оно пришло, и
 * не двоится в ленте.
 */
function mergeHistory(shown: DialogMessage[], history: DialogMessage[]): DialogMessage[] {
  if (history.length === 0) return shown;
  const serverIds = new Set(history.map((message) => message.id));
  const serverTexts = new Set(history.filter((m) => m.role === "user").map((m) => m.content.trim()));
  // Локальные сообщения остаются только те, которых сервер ещё не знает.
  const pending = shown.filter(
    (message) =>
      !serverIds.has(message.id) &&
      message.id.startsWith("local-") &&
      !serverTexts.has(message.content.trim()),
  );
  return [...history, ...pending];
}

function formatClock(iso: string | undefined): string {
  if (iso === undefined) return "";
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  return `${String(date.getHours()).padStart(2, "0")}:${String(date.getMinutes()).padStart(2, "0")}`;
}
