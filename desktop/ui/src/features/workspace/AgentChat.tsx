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
import { Button, Icon, Markdown, cx } from "../../design";
import { openInWindow } from "../../app/openInWindow";
import { linkFragmentsInMarkdown, type FragmentRef } from "./fragments";
import { useLocale } from "../../i18n";
import { loadDialog, sendMessage, editMessage } from "../agent/api";
import { openStorageWindow } from "../storage/api";
import { loadDraft, saveDraft } from "../agent/drafts";
import { mentionTokenAt, insertMention, type MentionOption } from "../agent/mentions";
import { suggestKeyAction } from "../agent/suggestKeys";
import { useComposerSuggestions } from "./useComposerSuggestions";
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
  /** Какому диалогу принадлежит каждый запуск сессии: run_id → dialog_id. */
  runOwners?: Record<string, string>;
  activeDialogId?: string;
  loading: boolean;
  /** Каталоги сессии: подсказываются в композере и пополняются из чата. */
  folders: string[];
  onSelectDialog: (dialogId: string) => void;
  /** Сообщение в сессии без диалогов создаёт диалог с этим id. */
  onCreateDialog: (dialogId: string, firstText: string) => Promise<void>;
  /** Каталог назван в чате — он становится каталогом этой сессии. */
  onFolderMentioned: (path: string) => void;
  /** Открыть фрагмент кода, над которым работал агент, во вкладке изменений. */
  onOpenFragment?: (ref: FragmentRef) => void;
  onChanged: () => void;
}

export function AgentChat({
  session,
  dialogs,
  agents,
  runs,
  runOwners,
  activeDialogId,
  loading,
  folders,
  onSelectDialog,
  onCreateDialog,
  onFolderMentioned,
  onOpenFragment,
  onChanged,
}: AgentChatProps) {
  const { t } = useLocale();
  const [messages, setMessages] = useState<DialogMessage[]>([]);
  const [text, setText] = useState("");
  const [sending, setSending] = useState(false);
  const [error, setError] = useState<string | undefined>();
  // Ход агента, ответа которого ждём: пока он идёт, чат говорит об этом, а не
  // молчит. Раньше после отправки не было ничего — сообщение уходило в
  // пустоту, и через минуту просто появлялся готовый ответ.
  const [awaitingSince, setAwaitingSince] = useState<number | undefined>();
  const [elapsed, setElapsed] = useState(0);
  // Правка отправленного сообщения: id исправляемого и набираемый текст.
  // Правка перезапускает разговор с этого шага, поэтому состояние живёт рядом
  // с отправкой, а не в отдельном диалоге.
  const [editingId, setEditingId] = useState<string | undefined>();
  const [editingText, setEditingText] = useState("");
  const [savingEdit, setSavingEdit] = useState(false);
  const [caret, setCaret] = useState(0);
  // Выбранный стрелками вариант подсказки и закрыт ли список человеком по
  // Escape. Список и поле ввода живут в одном состоянии: без этого стрелки
  // ничего не выбирали, а Enter отправлял сообщение вместо вставки подсказки.
  const [activeSuggestion, setActiveSuggestion] = useState(0);
  const [suggestDismissed, setSuggestDismissed] = useState(false);
  const feedRef = useRef<HTMLDivElement | null>(null);
  const inputRef = useRef<HTMLTextAreaElement | null>(null);
  // Диалог, созданный прямо этим сообщением. Его нельзя ни сбрасывать, ни
  // перезагружать с сервера: на сервере он ещё пуст, а сообщение уже показано.
  const justCreated = useRef<string | undefined>(undefined);

  const dialog = dialogs.find((item) => item.id === activeDialogId) ?? dialogs[0];
  const draftKey = dialog?.id ?? `session:${session.id}`;
  const stream = useAgentStream(dialog?.id);
  const agentName = agents.find((agent) => agent.id === dialog?.agent_id)?.name;
  const awaiting = awaitingSince !== undefined;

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
    // Ход завершён или ран запущен — карточки запусков и статусы диалога
    // обновляются сами, без перезахода в сессию.
    onActivity: onChanged,
  });

  // Ответ пришёл — ждать больше нечего. Смотрим на последнюю реплику агента
  // после отправки: пока её нет, чат показывает, что работа идёт.
  const lastAgentMessageAt = useMemo(() => {
    const agentMessages = messages.filter((message) => message.role === "agent");
    const last = agentMessages[agentMessages.length - 1];
    if (last === undefined) return undefined;
    const parsed = Date.parse(last.created_at);
    return Number.isNaN(parsed) ? undefined : parsed;
  }, [messages]);

  useEffect(() => {
    if (awaitingSince === undefined) return;
    if (lastAgentMessageAt !== undefined && lastAgentMessageAt >= awaitingSince - 1000) {
      setAwaitingSince(undefined);
    }
  }, [awaitingSince, lastAgentMessageAt]);

  // Живой поток закончился — ответ уже показан.
  useEffect(() => {
    if (stream !== undefined && (stream.phase === "done" || stream.phase === "error")) {
      setAwaitingSince(undefined);
    }
  }, [stream?.phase]);

  // Секунды ожидания: без счётчика непонятно, идёт работа или всё встало.
  useEffect(() => {
    if (awaitingSince === undefined) {
      setElapsed(0);
      return;
    }
    const tick = (): void => setElapsed(Math.max(0, Math.round((Date.now() - awaitingSince) / 1000)));
    tick();
    const timer = globalThis.setInterval(tick, 1000);
    return () => globalThis.clearInterval(timer);
  }, [awaitingSince]);

  // Другой диалог — ожидание прошлого к нему не относится. Рождение диалога
  // этим же сообщением сменой НЕ считаем: `onSelectDialog` в отправке меняет
  // `dialog?.id` с undefined на созданный, и этот эффект гасит только что
  // зажжённый индикатор «агент работает». В одном батче React эффект приходит
  // уже после `setAwaitingSince` и всё сбрасывает — первое сообщение в новом
  // разговоре оставалось бы без всякого признака работы. Гонка видна на тесте
  // chatProgress: один и тот же код то проходит, то падает.
  const previousDialogRef = useRef<string | undefined>(undefined);
  useEffect(() => {
    const previous = previousDialogRef.current;
    previousDialogRef.current = dialog?.id;
    if (previous === undefined || previous === dialog?.id) return;
    setAwaitingSince(undefined);
  }, [dialog?.id]);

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
  const suggestions = useComposerSuggestions(mention === null ? null : mention.query, folders);
  const suggestOpen = mention !== null && !suggestDismissed && suggestions.length > 0;

  // Новый набор вариантов — выбор начинается заново, с первого.
  useEffect(() => {
    setActiveSuggestion(0);
  }, [mention?.query, suggestDismissed, suggestions.length]);

  const pickMention = useCallback(
    (option: MentionOption) => {
      if (mention === null) return;
      const next = insertMention(text, mention, option);
      setText(next.text);
      setCaret(next.caret);
      setActiveSuggestion(0);
      setSuggestDismissed(false);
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
    setMessages((prev) => appendUnique(prev, optimistic));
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
      // Ответ добавляется, только если лента его ещё не получила. Лента
      // узнаёт о сообщениях и сама — из событий журнала и перечитыванием
      // истории, — и гонка между двумя путями давала человеку один и тот же
      // ответ дважды.
      if (reply !== null) setMessages((prev) => appendUnique(prev, reply));
      // Ответ пришёл сразу — ждать нечего. Иначе чат говорит, что агент
      // работает: сообщение не должно уходить в пустоту.
      if (reply === null || reply.role !== "agent") setAwaitingSince(Date.now());
      onChanged();
    } catch (err) {
      setAwaitingSince(undefined);
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setSending(false);
    }
  }, [text, sending, dialog, session, draftKey, onCreateDialog, onFolderMentioned, onChanged, t]);

  /**
   * Клавиши в поле ввода. Открытая подсказка забирает их себе: стрелки ходят
   * по вариантам, Enter и Tab вставляют выбранное, Escape закрывает список.
   * Отправка сообщения — только когда подсказки нет.
   */
  const onComposerKeyDown = useCallback(
    (event: React.KeyboardEvent<HTMLTextAreaElement>) => {
      if (suggestOpen) {
        const action = suggestKeyAction(event.key, {
          count: suggestions.length,
          active: activeSuggestion,
          shift: event.shiftKey,
        });
        if (action.type === "move") {
          event.preventDefault();
          setActiveSuggestion(action.index);
          return;
        }
        if (action.type === "pick") {
          event.preventDefault();
          const option = suggestions[action.index];
          if (option !== undefined) pickMention(option);
          return;
        }
        if (action.type === "dismiss") {
          event.preventDefault();
          setSuggestDismissed(true);
          return;
        }
      }
      if (event.key === "Enter" && !event.shiftKey) {
        event.preventDefault();
        void send();
      }
    },
    [suggestOpen, suggestions, activeSuggestion, pickMention, send],
  );


  // Правка сообщения и перезапуск разговора с этого шага.
  //
  // «Я не могу исправить сообщение в чате, чтобы перезапустить цикл разговора
  // с этого шага, как это сделано сейчас во всех харнесах.»
  const startEdit = useCallback((message: DialogMessage) => {
    setEditingId(message.id);
    setEditingText(message.content);
    setError(undefined);
  }, []);

  const cancelEdit = useCallback(() => {
    setEditingId(undefined);
    setEditingText("");
  }, []);

  const saveEdit = useCallback(async () => {
    const value = editingText.trim();
    if (editingId === undefined || value === "" || savingEdit) return;
    // Диалог ещё не создан — править нечего, но и падать не на чем.
    if (dialog === undefined) {
      cancelEdit();
      return;
    }
    setSavingEdit(true);
    setError(undefined);
    try {
      await editMessage({ agent_task_id: dialog.id, message_id: editingId, text: value, restart: true });
      // Разговор пошёл заново с этого шага: всё, что было после исправленного
      // сообщения, сервер убрал из активной ветки. Лента перечитывается, а не
      // чинится на месте — источник истины здесь сервер.
      const fresh = await loadDialog(dialog.id);
      setMessages(fresh);
      setEditingId(undefined);
      setEditingText("");
      // Ход уже идёт: без этого правка молчала до самого ответа — тот же
      // симптом, что у отправки до появления индикатора ожидания.
      setAwaitingSince(Date.now());
      onChanged();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setSavingEdit(false);
    }
  }, [editingId, editingText, savingEdit, dialog, cancelEdit, onChanged]);

  if (loading) {
    return (
      <aside className="chat chat--loading">
        <p className="muted">{t("chat.loading")}</p>
      </aside>
    );
  }

  const running = awaiting || (dialog !== undefined && (dialog.status === "running" || dialog.status === "waiting"));
  // Запуски этого диалога: по связи из переписки и по task_id самого запуска.
  // Раньше сравнивался только task_id с id диалога, а в живых данных это
  // «bgtask-…» против «dialog-…» — не совпадало никогда, и блок прогресса
  // оставался без единого шага.
  const dialogRuns = runs.filter((run) =>
    dialog === undefined
      ? false
      : run.task_id === dialog.id || runOwners?.[run.run_id] === dialog.id,
  );
  // У десктопного диалога собственный статус остаётся «idle», пока его
  // фоновый ран ждёт подтверждения локального инструмента — в шапке и ленте
  // важно честно показать блокировку и её причину.
  const blockedRun = dialogRuns.find((item) => item.status === "blocked");
  const blockedReason = blockedRun?.error ?? dialog?.blocked_reason;
  const chatStatus = running
    ? "running"
    : blockedRun !== undefined || dialog?.status === "blocked"
      ? "blocked"
      : dialog?.status;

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
            <span
              className={cx("chat__status", chatStatus !== undefined && `chat__status--${chatStatus}`)}
              title={chatStatus === "blocked" && blockedReason !== undefined && blockedReason !== "" ? blockedReason : undefined}
            >
              <span className="chat__status-dot" aria-hidden="true" />
              {running
                ? t("chat.workingNow")
                : blockedRun !== undefined
                  ? t("agentStatus.awaiting_approval")
                  : t(`agentStatus.${dialog.status}` as never)}
            </span>
          )}
        </div>
        {/* Диалог ведёт окно сессии (§3.2 ТЗ multi-window): раскрыть его на всю
            высоту отдельным окном можно прямо из шапки чата. */}
        <button
          type="button"
          className="chat__open-window"
          title={t("windows.openInNewWindow")}
          aria-label={t("windows.openInNewWindow")}
          onClick={() =>
            void openInWindow({ kind: "session", entityId: session.id, tab: "dialog", dialogId: dialog?.id })
          }
        >
          <Icon name="openWindow" size={15} />
        </button>
      </header>

      <div className="chat__feed" ref={feedRef}>
        {messages.length === 0 && dialog === undefined && (
          <div className="chat__empty">
            <p className="chat__empty-title">{t("chat.emptyTitle")}</p>
            <p className="muted">{t("chat.emptyHint")}</p>
          </div>
        )}
        {dedupeById(messages).map((message) => (
          <article key={message.id} className={cx("msg", message.role === "user" ? "msg--user" : "msg--agent", editingId === message.id && "msg--editing")}>
            {message.role !== "user" && (
              <header className="msg__head">
                <span className="msg__avatar" aria-hidden="true">
                  <Icon name="sparkle" size={14} />
                </span>
                <strong>{agentName ?? t("chat.agent")}</strong>
                <time className="muted">{formatClock(message.created_at)}</time>
              </header>
            )}
            {editingId === message.id ? (
              // Правка на месте, а не в отдельном окне: человек видит, что
              // именно он исправляет, и что разговор пойдёт с этого шага.
              <div className="msg__edit">
                <textarea
                  className="msg__edit-input"
                  value={editingText}
                  rows={3}
                  autoFocus
                  aria-label={t("chat.editLabel")}
                  onChange={(event) => setEditingText(event.target.value)}
                  onKeyDown={(event) => {
                    if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
                      event.preventDefault();
                      void saveEdit();
                    }
                    if (event.key === "Escape") cancelEdit();
                  }}
                />
                <p className="msg__edit-hint muted">{t("chat.editHint")}</p>
                <div className="msg__edit-actions">
                  <Button variant="ghost" size="sm" onClick={cancelEdit}>
                    {t("common.cancel")}
                  </Button>
                  <Button
                    variant="primary"
                    size="sm"
                    disabled={savingEdit || editingText.trim() === ""}
                    onClick={() => void saveEdit()}
                  >
                    {t("chat.editSave")}
                  </Button>
                </div>
              </div>
            ) : (
              <>
                <div className="msg__body">
                  {/* Ответ агента приходит разметкой — заголовки, списки, код,
                      таблицы. Раньше она показывалась как есть, и «**Что
                      произошло**» было видно вместе со звёздочками. Свои
                      сообщения человека показываем как набраны: в них бывают
                      `*.ts`, `--флаг` и `путь_с_подчёркиванием`, и markdown
                      превратил бы их в курсив. */}
                  {message.role === "user" ? (
                    message.content
                  ) : (
                    <Markdown
                      content={linkFragmentsInMarkdown(message.content)}
                      className="msg__markdown"
                      onFragmentRef={onOpenFragment}
                      onStorageRef={(ref) => void openStorageWindow(ref, session.project_id)}
                    />
                  )}
                </div>
                {(message.linked_task_ids?.length ?? 0) > 0 && (
                  // Связь «сообщение → запущенная работа» (§5): сервер приносит
                  // linked_task_ids по происхождению запуска. Без этих карточек
                  // фоновый ран, запущенный из чата, не виден в самой сессии —
                  // человек находил его только через «Работу агентов».
                  <div className="msg__runs">
                    {message.linked_task_ids.map((taskId) => {
                      const run = runs.find((item) => item.run_id === taskId || item.task_id === taskId);
                      const status = run?.status ?? "running";
                      const statusLabel =
                        status === "blocked"
                          ? t("agentStatus.awaiting_approval")
                          : t(`agentStatus.${status}` as never);
                      const reason = status === "blocked" && run?.error !== undefined && run.error !== "" ? run.error : undefined;
                      return (
                        <span
                          key={taskId}
                          className={cx("msg__run", `msg__run--${status}`)}
                          title={reason}
                        >
                          <Icon name={status === "completed" ? "check" : "sparkle"} size={12} aria-hidden="true" />
                          <span className="msg__run-title">
                            {run?.title !== undefined && run.title !== "" ? run.title : t("chat.backgroundRun")}
                          </span>
                          <span className="msg__run-status">{statusLabel}</span>
                          {reason !== undefined && <span className="msg__run-reason">{reason}</span>}
                        </span>
                      );
                    })}
                  </div>
                )}
                {message.role === "user" && (
                  <button
                    type="button"
                    className="msg__edit-start"
                    title={t("chat.edit")}
                    aria-label={t("chat.editMessage")}
                    onClick={() => startEdit(message)}
                  >
                    <Icon name="pencil" size={13} />
                  </button>
                )}
              </>
            )}
          </article>
        ))}
        {/* Подробный блок прогресса показывается, когда есть что показать:
            живой поток или шаги запуска. Пустой заголовок «Работает» без
            единого шага только занимал место. */}
        {dialog !== undefined && (stream !== undefined || dialogRuns.length > 0) && (
          <ProgressSteps stream={stream} runs={dialogRuns} status={dialog.status} />
        )}
        {/* Пока агент работает, чат говорит об этом прямо в ленте: без этого
            сообщение уходило в пустоту, а готовый ответ появлялся через
            минуту без единого признака работы. */}
        {awaiting && (
          <div className="chat__working" role="status" aria-live="polite">
            <span className="chat__working-spinner" aria-hidden="true" />
            <span className="chat__working-text">
              {agentName === undefined ? t("chat.working") : t("chat.workingNamed", { name: agentName })}
            </span>
            <span className="chat__working-time">{t("chat.workingSeconds", { count: elapsed })}</span>
          </div>
        )}
      </div>

      {error !== undefined && <div className="error-banner">{error}</div>}

      <div className="chat__composer">
        {suggestOpen && (
          <ComposerSuggest
            options={suggestions}
            activeIndex={activeSuggestion}
            listId="composer-suggest-list"
            onPick={pickMention}
            onHover={setActiveSuggestion}
          />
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
            // Набор заново открывает подсказку, закрытую по Escape.
            setSuggestDismissed(false);
            saveDraft(draftKey, event.target.value);
          }}
          onKeyUp={(event) => setCaret(event.currentTarget.selectionStart ?? 0)}
          onClick={(event) => setCaret(event.currentTarget.selectionStart ?? 0)}
          onKeyDown={onComposerKeyDown}
          // Поле ввода знает, что открыт список и какой пункт выбран: так его
          // читают и скринридеры, и автодополнение браузера не подменяет
          // подсказку своей.
          role="combobox"
          aria-expanded={suggestOpen}
          aria-controls="composer-suggest-list"
          aria-autocomplete="list"
          aria-activedescendant={
            suggestOpen && suggestions[activeSuggestion] !== undefined
              ? `composer-suggest-list-${activeSuggestion}`
              : undefined
          }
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
            <Icon name="send" size={15} />
          </Button>
        </div>
      </div>
    </aside>
  );
}

/**
 * Добавляет сообщение в ленту, если такого в ней ещё нет.
 *
 * Лента пополняется из нескольких мест сразу: оптимистично при отправке,
 * ответом сервера и перечитыванием истории. Без этой проверки одно и то же
 * сообщение попадало в список дважды, и человек видел свой вопрос и ответ
 * продублированными — об этом и была жалоба «вначале было дублирование моего
 * сообщения».
 *
 * Отдельно про оптимистичное сообщение. React откладывает вызов функции-
 * обновления состояния до сброса очереди, и к этому моменту сервер уже мог
 * прислать своё подтверждение того же сообщения. Поэтому: серверное
 * сообщение человека вытесняет оптимистичное с тем же текстом, а само
 * оптимистичное не добавляется, если сервер такое уже знает. Два одинаковых
 * сообщения, отправленных человеком подряд, при этом остаются оба — мы
 * сравниваем только оптимистичное с серверным, а не серверные между собой.
 */
function appendUnique(shown: DialogMessage[], message: DialogMessage): DialogMessage[] {
  if (shown.some((existing) => existing.id === message.id)) return shown;
  const optimistic = message.id.startsWith("local-");
  if (message.role === "user") {
    const text = message.content.trim();
    if (optimistic) {
      // Сервер уже знает такое сообщение — показывать второй раз нечего.
      const known = shown.some(
        (existing) => existing.role === "user" && !existing.id.startsWith("local-") && existing.content.trim() === text,
      );
      if (known) return shown;
    } else {
      // Сервер подтвердил сообщение — убираем его оптимистичный двойник.
      shown = shown.filter(
        (existing) => !(existing.role === "user" && existing.id.startsWith("local-") && existing.content.trim() === text),
      );
    }
  }
  return [...shown, message];
}

/**
 * Убирает из списка повторы по id, сохраняя первое вхождение.
 *
 * Последний рубеж: что бы ни пришло с сервера и в каком бы порядке ни
 * сложились обновления, человек не должен видеть одно сообщение дважды.
 */
function dedupeById(messages: DialogMessage[]): DialogMessage[] {
  const seen = new Set<string>();
  const out: DialogMessage[] = [];
  for (const message of messages) {
    if (seen.has(message.id)) continue;
    seen.add(message.id);
    out.push(message);
  }
  return out;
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
