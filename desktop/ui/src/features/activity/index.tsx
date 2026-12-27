/**
 * Центр активности (§3.2 переработки Desktop) — глобальная точка управления
 * работой всех агентов и сессий. Он не вложен в конкретную сессию и доступен
 * из любого места приложения.
 *
 * Главный экран по умолчанию сфокусирован на незавершённых обязательствах
 * человека: «Требует решения», «Требует внимания», «Готово к проверке».
 * «Последняя активность» — второстепенные события, раскрываются по запросу.
 *
 * Карточка запроса и быстрый ответ (§5.3) — те же, что в очереди «Ждут меня»:
 * отдельной реализации согласований здесь нет. Из запроса можно провалиться в
 * место его возникновения (§5.4) — в сессию и конкретный диалог — и вернуться
 * в очередь после разбора.
 */

import { useState } from "react";

import { Badge, Button, Card, EmptyState, Spinner, Toggle, cx, formatDue } from "../../design";
import { useReloadOnEvents, useReloadOnReconnect } from "../../app/useAsync";
import {
  activityGroupOf,
  groupByActivity,
  isPrimaryActivityGroup,
  sessionOfItem,
  type ActivityGroupKey,
  type WaitingItem,
} from "../hitl/aggregate";
import { HitlRequestCard } from "../hitl/HitlRequestCard";
import { QuickActions } from "../hitl/QuickActions";
import {
  classifyWaitingItem,
  sortByEventClass,
  type AgentEventClass,
} from "../hitl/eventClass";
import { useWaitingState, waitingStore, type DecisionNoticeKind } from "../hitl/store";
import type { DecisionDraft } from "../hitl/logic";
import type { HITLDecisionKind } from "../../api/types";
import { useLocale } from "../../i18n";
import type { MessageKey } from "../../i18n";
import "../hitl/hitl.css";
import "./activity.css";

const NOTICE_TEXT: Record<DecisionNoticeKind, MessageKey> = {
  applied: "hitl.notice.applied",
  stale: "hitl.notice.stale",
  missing: "hitl.notice.missing",
  queued: "hitl.notice.queued",
  unavailable: "hitl.notice.failed",
  deferred: "hitl.notice.deferred",
  failed: "hitl.notice.failed",
};

const GROUP_TONES: Record<ActivityGroupKey, "danger" | "warning" | "info" | "neutral"> = {
  decision: "danger",
  attention: "warning",
  review: "info",
  recent: "neutral",
};

/**
 * Класс события §9.4 человеческими словами: почему этот элемент вообще в
 * очереди (§9.1 «причина обращения»). Подтверждение опасного действия
 * выделяется отдельно — оно важнее обычного вопроса.
 */
const EVENT_CLASS_TITLES: Record<AgentEventClass, MessageKey> = {
  dangerous_action: "activity.event.dangerousAction",
  human_request: "activity.event.humanRequest",
  blocked: "activity.event.blocked",
  error: "activity.event.error",
  result: "activity.event.result",
  completion: "activity.event.completion",
  progress: "activity.event.progress",
};

const EVENT_CLASS_TONES: Record<AgentEventClass, "danger" | "warning" | "info" | "neutral"> = {
  dangerous_action: "danger",
  human_request: "warning",
  blocked: "warning",
  error: "danger",
  result: "info",
  completion: "neutral",
  progress: "neutral",
};

export interface ActivityCenterProps {
  /** Переход в сессию к месту возникновения запроса (§5.4). */
  onOpenSession?: (sessionId: string, dialogId?: string) => void;
  /** Открыть артефакт, ожидающий проверки. */
  onOpenArtifact?: (artifactId: string) => void;
}

export function ActivityCenter({ onOpenSession, onOpenArtifact }: ActivityCenterProps) {
  const { t } = useLocale();
  const { loading, items, error, notice } = useWaitingState();
  const [showRecent, setShowRecent] = useState(false);
  const [showResolved, setShowResolved] = useState(false);
  const [expandedId, setExpandedId] = useState<string | undefined>();

  // H-09: после переподключения карточки сверяются с сервером до показа и
  // решения. События решений (H-07/H-10) сразу перечитывают очередь: если
  // запрос уже разрешили из другого клиента, список обновляется без
  // повторного действия (§5.5).
  useReloadOnReconnect(() => void waitingStore.refresh());
  useReloadOnEvents(
    () => void waitingStore.refresh(),
    (type) => type.startsWith("human.") || type === "tool.denied" || type.startsWith("run."),
  );

  const visible = items.filter((item) => showResolved || !item.resolved);
  const groups = groupByActivity(visible);
  const primary = groups.filter((group) => isPrimaryActivityGroup(group.key));
  const recent = groups.filter((group) => !isPrimaryActivityGroup(group.key));
  const unresolvedCount = visible.filter((item) => !item.resolved).length;

  const openOrigin = (item: WaitingItem): void => {
    const session = sessionOfItem(item);
    if (session === undefined) return;
    // Полное погружение (§5.4): сессия и конкретный диалог, где возник
    // вопрос. Возврат в очередь — обычной навигацией.
    const dialogId = item.request?.run_id ?? item.request?.task_id;
    onOpenSession?.(session.id, dialogId);
  };

  if (loading) {
    return (
      <div className="screen activity-screen">
        <Spinner label={t("activity.loading")} />
      </div>
    );
  }

  return (
    <div className="screen activity-screen">
      <h1>{t("nav.activity")}</h1>
      <p className="muted">{t("activity.subtitle")}</p>

      <div className="activity-summary">
        <Badge tone="accent">{t("activity.openBadge", { count: unresolvedCount })}</Badge>
        <Toggle checked={showResolved} onChange={setShowResolved} label={t("activity.showResolved")} />
        <Toggle checked={showRecent} onChange={setShowRecent} label={t("activity.showRecent")} />
      </div>

      {notice !== null && <p className="info-banner" role="status">{t(NOTICE_TEXT[notice])}</p>}
      {error && <div className="error-banner">{t("activity.loadError", { error })}</div>}

      {visible.length === 0 ? (
        <EmptyState title={t("activity.emptyTitle")} description={t("activity.emptyHint")} />
      ) : (
        <div className="activity-groups">
          {primary.map((group) => (
            <section key={group.key} className="activity-group">
              <header className="activity-group__head">
                <Badge tone={GROUP_TONES[group.key]}>{group.title}</Badge>
                <span className="muted">{t("activity.groupCount", { count: group.items.length })}</span>
              </header>
              {/* §9.4: внутри группы впереди то, что действительно требует
                  внимания, — подтверждение опасного действия важнее обычного
                  вопроса, ошибка важнее результата на проверке. */}
              {sortByEventClass(group.items).map((item) => (
                <ActivityRow
                  key={item.id}
                  item={item}
                  expanded={expandedId === item.id}
                  onToggle={() => setExpandedId((prev) => (prev === item.id ? undefined : item.id))}
                  onOpenOrigin={openOrigin}
                  onOpenArtifact={onOpenArtifact}
                />
              ))}
            </section>
          ))}

          {showRecent && recent.length > 0 && (
            <section className="activity-group activity-group--recent">
              <header className="activity-group__head">
                <Badge tone="neutral">{t("activity.group.recent")}</Badge>
                <span className="muted">
                  {t("activity.groupCount", { count: recent.reduce((sum, group) => sum + group.items.length, 0) })}
                </span>
              </header>
              {recent.flatMap((group) =>
                group.items.map((item) => (
                  <ActivityRow
                    key={item.id}
                    item={item}
                    expanded={expandedId === item.id}
                    onToggle={() => setExpandedId((prev) => (prev === item.id ? undefined : item.id))}
                    onOpenOrigin={openOrigin}
                    onOpenArtifact={onOpenArtifact}
                  />
                )),
              )}
            </section>
          )}
        </div>
      )}
    </div>
  );
}

interface ActivityRowProps {
  item: WaitingItem;
  expanded: boolean;
  onToggle: () => void;
  onOpenOrigin: (item: WaitingItem) => void;
  onOpenArtifact?: (artifactId: string) => void;
}

/** Одна строка центра активности: суть, контекст и действие. */
function ActivityRow({ item, expanded, onToggle, onOpenOrigin, onOpenArtifact }: ActivityRowProps) {
  const { t } = useLocale();
  const session = sessionOfItem(item);
  const group = activityGroupOf(item);
  // §9.4: событие классифицируется системой, а не человеком — «подтверждение
  // опасного действия» отличается от обычного вопроса, ошибка от результата.
  const eventClass = classifyWaitingItem(item);
  // §9.1: контекст запроса — диалог и agent run, из которых он пришёл.
  const runId = item.request?.run_id;
  const dialogId = item.request?.task_id;
  const decide = (kind: HITLDecisionKind, draft: DecisionDraft): void => {
    void waitingStore.decide(item, kind, draft, "user");
  };
  return (
    <Card
      className={cx("activity-card", `activity-card--${group}`, `activity-card--${eventClass}`)}
      title={item.title}
    >
      <div className="activity-card__meta">
        {/* §9.1 «причина обращения» и §9.4 «класс события»: человек сразу
            видит, почему система его беспокоит. */}
        <Badge tone={EVENT_CLASS_TONES[eventClass]}>{t(EVENT_CLASS_TITLES[eventClass])}</Badge>
        {session !== undefined && <Badge tone="info">{session.title ?? session.id}</Badge>}
        {/* §9.1: запрос должен содержать сессию, диалог и agent run — иначе
            человек не понимает, откуда пришёл вопрос и к чему он относится. */}
        {runId !== undefined && (
          <span className="muted activity-card__run" title={t("activity.runHint")}>
            {t("activity.run", { id: runId.slice(-6) })}
          </span>
        )}
        {dialogId !== undefined && (
          <span className="muted activity-card__dialog" title={t("activity.dialogHint")}>
            {t("activity.dialog", { id: dialogId.slice(-6) })}
          </span>
        )}
        {item.deadline !== undefined && (
          <span className="muted">{t("activity.deadline", { time: formatDue(item.deadline) })}</span>
        )}
        {item.critical && eventClass !== "dangerous_action" && (
          <Badge tone="warning">{t("activity.critical")}</Badge>
        )}
        {/* §9.5 «совместная обработка»: запрос команды разбирают несколько
            участников, и человек должен видеть, что вопрос уже закрыл
            коллега, а не гадать, почему его собственный ответ не принят. */}
        {item.resolved && item.resolved_by !== undefined && item.resolved_by !== "" && (
          <Badge tone="neutral">{t("activity.resolvedBy", { name: item.resolved_by })}</Badge>
        )}
        {item.submitting === true && <span className="muted">{t("activity.submitting")}</span>}
      </div>
      {/* Ответ не принят, потому что запрос уже разобрал другой участник
          (§9.5): говорим это прямо, а не показываем общее «устарело». */}
      {item.status_notice === "stale" && (
        <p className="activity-card__stale" role="status">
          {item.resolved_by !== undefined && item.resolved_by !== ""
            ? t("activity.staleByOther", { name: item.resolved_by })
            : t("activity.staleGeneric")}
        </p>
      )}
      {item.detail !== undefined && <p className="activity-card__detail">{item.detail}</p>}

      <div className="activity-card__actions">
        {/* Быстрый ответ без открытия сессии (§5.3): тот же механизм, что в очереди. */}
        {item.kind === "hitl" && item.request !== undefined && !item.resolved && (
          <QuickActions item={item} onDecide={decide} />
        )}
        {item.kind === "artifact_review" && item.link?.artifact_id !== undefined && (
          <Button variant="secondary" size="sm" onClick={() => onOpenArtifact?.(item.link!.artifact_id!)}>
            {t("activity.openArtifact")}
          </Button>
        )}
        {session !== undefined && (
          <Button variant="ghost" size="sm" onClick={() => onOpenOrigin(item)}>
            {t("activity.openInSession")}
          </Button>
        )}
        {item.kind === "hitl" && (
          <Button variant="ghost" size="sm" onClick={onToggle} aria-expanded={expanded}>
            {expanded ? t("activity.hideContext") : t("activity.showContext")}
          </Button>
        )}
      </div>

      {expanded && item.request !== undefined && (
        <HitlRequestCard
          item={item}
          onDecide={decide}
          onDefer={(until: Date) => void waitingStore.defer(item, until)}
        />
      )}
    </Card>
  );
}
