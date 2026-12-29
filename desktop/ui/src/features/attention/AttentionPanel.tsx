/**
 * Очередь внимания (§5.3 ТЗ next-ux-refactoring2).
 *
 * «Глобальный центр активности должен показывать только то, что действительно
 * требует внимания разработчика… Из любого элемента очереди должно быть
 * возможно вернуться непосредственно к месту возникновения события: нужной
 * сессии; диалогу; агентскому запуску; конкретному запросу; изменению кода. Не
 * заставляй пользователя искать источник события вручную».
 *
 * Очередь открывается поверх рабочего места и закрывается обратно в работу, а
 * не живёт отдельным разделом приложения.
 */

import { useEffect, useState } from "react";

import type { HITLDecisionKind } from "../../api/types";
import { Badge, Button, EmptyState, cx, formatDue } from "../../design";
import type { MessageKey } from "../../i18n";
import { useLocale } from "../../i18n";
import { classifyWaitingItem, sortByEventClass, type AgentEventClass } from "./eventClass";
import type { WaitingItem } from "./aggregate";
import { requestSessionJump } from "../session/navigation";
import { AttentionCard } from "./AttentionCard";
import { ArtifactReviewCard } from "./ArtifactReviewCard";
import { AttentionTaskCard } from "./AttentionTaskCard";
import { useAttentionState, waitingStore } from "./store";
import "./attention.css";

const CLASS_TITLES: Record<AgentEventClass, string> = {
  dangerous_action: "attention.class.dangerous",
  human_request: "attention.class.question",
  blocked: "attention.class.blocked",
  error: "attention.class.error",
  result: "attention.class.result",
  completion: "attention.class.done",
  progress: "attention.class.progress",
};

/**
 * Что показать человеку в бейдже. Класс события §9.4 говорит, насколько это
 * важно, но не всегда точно называет причину: просроченная задача и
 * заблокированный агент — разные вещи, и путать их в очереди нельзя.
 */
function titleOf(item: WaitingItem, eventClass: AgentEventClass): MessageKey {
  if (item.kind === "obligation") return "attention.class.obligation";
  if (item.kind === "artifact_review") return "attention.class.result";
  if (item.kind === "notice" && eventClass === "blocked") return "attention.class.error";
  return CLASS_TITLES[eventClass] as MessageKey;
}

export interface AttentionPanelProps {
  onClose: () => void;
  onOpenSession: (sessionId: string) => void;
}

export function AttentionPanel({ onClose, onOpenSession }: AttentionPanelProps) {
  const { t } = useLocale();
  const { loading, items, error, notice } = useAttentionState();
  const [expandedId, setExpandedId] = useState<string | undefined>();

  const pending = sortByEventClass(items.filter((item) => !item.resolved));

  useEffect(() => {
    // Открытие очереди перечитывает её с сервера: состояние запросов общее для
    // команды и могло измениться, пока человек работал (§5.3).
    void waitingStore.refresh();
  }, []);

  const openOrigin = (item: WaitingItem): void => {
    const sessionId = item.request?.session_id;
    const dialogId = item.request?.task_id ?? item.request?.run_id;
    if (sessionId === undefined || sessionId === "") return;
    requestSessionJump({ sessionId, dialogId });
    onOpenSession(sessionId);
  };

  const toggle = (id: string): void => {
    setExpandedId((prev) => (prev === id ? undefined : id));
  };

  const decide = (item: WaitingItem, kind: HITLDecisionKind, response?: string): void => {
    void waitingStore.decide(item, kind, response === undefined ? {} : { response }, "user");
  };

  // Артефакт и задача решаются тем же стором, что и запрос к человеку:
  // второй механизм согласования завёл бы два разных состояния одного и того же.
  const review = (item: WaitingItem, action: HITLDecisionKind): void => {
    void waitingStore.decide(item, action, {}, "user");
  };

  return (
    <section className="attention">
      <header className="attention__head">
        <div>
          <h1>{t("attention.title")}</h1>
          <p className="muted">{t("attention.subtitle")}</p>
        </div>
        <Button variant="ghost" onClick={onClose}>
          {t("attention.backToWork")}
        </Button>
      </header>

      {notice !== null && <p className="info-banner" role="status">{t(`attention.notice.${notice}`)}</p>}
      {error !== undefined && <div className="error-banner">{error}</div>}

      {loading ? (
        <p className="muted">{t("attention.loading")}</p>
      ) : pending.length === 0 ? (
        <EmptyState title={t("attention.emptyTitle")} description={t("attention.emptyHint")} />
      ) : (
        <ul className="attention__list">
          {pending.map((item) => {
            const eventClass = classifyWaitingItem(item);
            const expanded = expandedId === item.id;
            return (
              <li key={item.id} className={cx("attention__row", `attention__row--${eventClass}`)}>
                <button
                  type="button"
                  className="attention__row-main"
                  aria-expanded={expanded}
                  onClick={() => setExpandedId((prev) => (prev === item.id ? undefined : item.id))}
                >
                  <Badge tone={eventClass === "dangerous_action" || eventClass === "error" ? "danger" : "warning"}>
                    {t(titleOf(item, eventClass))}
                  </Badge>
                  <span className="attention__row-text">
                    <strong>{item.title}</strong>
                    {item.detail !== undefined && <span className="muted">{item.detail}</span>}
                    <span className="muted attention__row-meta">
                      {item.request?.session_title !== undefined && <span>{item.request.session_title}</span>}
                      {item.request?.answered_by !== undefined && (
                        <span>{t("attention.answeredBy", { name: item.request.answered_by })}</span>
                      )}
                      {item.deadline !== undefined && <span>{formatDue(item.deadline)}</span>}
                    </span>
                  </span>
                </button>
                {/* Вопрос агента: варианты ответа видны сразу, без раскрытия
                    строки. Отвечать на вопрос — основное действие карточки, и
                    прятать варианты под спойлер значило заставлять человека
                    делать лишний клик каждый раз. Нажатие отправляет агенту
                    выбранный вариант. */}
                {item.kind === "hitl" && item.request !== undefined && (item.request.affected_resources ?? []).length > 0 && (
                  <div className="attention__quick-options" role="group" aria-label={t("attention.options")}>
                    <span className="attention__quick-label">{t("attention.options")}</span>
                    {(item.request.affected_resources ?? []).map((option) => (
                      <button
                        key={option}
                        type="button"
                        className="attention__option"
                        disabled={item.submitting === true}
                        onClick={() => decide(item, "approve", option)}
                      >
                        {option}
                      </button>
                    ))}
                  </div>
                )}
                <div className="attention__row-actions">
                  {/* §5.3: быстрый ответ прямо из очереди, без открытия сессии. */}
                  {item.kind === "hitl" && item.request !== undefined && (
                    <>
                      <Button size="sm" variant="primary" onClick={() => decide(item, "approve")}>
                        {t("attention.approve")}
                      </Button>
                      <Button size="sm" variant="danger" onClick={() => decide(item, "reject")}>
                        {t("attention.reject")}
                      </Button>
                    </>
                  )}

                  {/* Артефакт на согласование: посмотреть и решить, не уходя из
                      очереди. Отдельного раздела артефактов больше нет. */}
                  {item.kind === "artifact_review" && (
                    <>
                      <Button size="sm" variant="secondary" onClick={() => toggle(item.id)}>
                        {expanded ? t("attention.hideArtifact") : t("attention.showArtifact")}
                      </Button>
                      <Button size="sm" variant="primary" onClick={() => review(item, "approve")}>
                        {t("attention.approve")}
                      </Button>
                      <Button size="sm" variant="danger" onClick={() => review(item, "reject")}>
                        {t("attention.reject")}
                      </Button>
                      <Button size="sm" variant="secondary" onClick={() => review(item, "request_changes")}>
                        {t("attention.requestChanges")}
                      </Button>
                    </>
                  )}

                  {/* Задача: посмотреть и закрыть, не разыскивая её по доскам. */}
                  {item.kind === "obligation" && (
                    <>
                      <Button size="sm" variant="secondary" onClick={() => toggle(item.id)}>
                        {expanded ? t("attention.hideTask") : t("attention.showTask")}
                      </Button>
                      <Button size="sm" variant="primary" onClick={() => review(item, "approve")}>
                        {t("attention.completeTask")}
                      </Button>
                    </>
                  )}

                  {item.request?.session_id !== undefined && (
                    <Button size="sm" variant="ghost" onClick={() => openOrigin(item)}>
                      {t("attention.openOrigin")}
                    </Button>
                  )}
                </div>
                {expanded && item.request !== undefined && (
                  <AttentionCard item={item} onDecide={(kind) => decide(item, kind)} />
                )}
                {expanded && item.kind === "artifact_review" && <ArtifactReviewCard item={item} />}
                {expanded && item.kind === "obligation" && (
                  <AttentionTaskCard item={item} onOpenSession={onOpenSession} />
                )}
              </li>
            );
          })}
        </ul>
      )}
    </section>
  );
}
