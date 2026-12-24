/**
 * Waiting for Me (§6.5) — один из главных экранов: все действия, требующие
 * участия пользователя. Группировка по критичности/срокам, фильтры, решения
 * HITL (§8.3§8.5) встроены в рабочий поток.
 */

import { useState } from "react";

import { Badge, Button, Card, EmptyState, Spinner, Toggle, cx, formatDue } from "../../design";
import { useReloadOnEvents, useReloadOnReconnect } from "../../app/useAsync";
import { groupWaiting, countNeedsAction, type WaitingItem } from "./aggregate";
import { HitlRequestCard } from "./HitlRequestCard";
import { QuickActions } from "./QuickActions";
import { usePendingDecisionsCount, useWaitingState, waitingStore, type DecisionNoticeKind } from "./store";
import { useLocale } from "../../i18n";
import type { MessageKey } from "../../i18n";
import "./hitl.css";

const NOTICE_TEXT: Record<DecisionNoticeKind, MessageKey> = {
  applied: "hitl.notice.applied",
  stale: "hitl.notice.stale",
  missing: "hitl.notice.missing",
  queued: "hitl.notice.queued",
  unavailable: "hitl.notice.failed",
  deferred: "hitl.notice.deferred",
  failed: "hitl.notice.failed",
};

const KIND_BADGES: Record<WaitingItem["kind"], { label: MessageKey; tone: "accent" | "info" | "warning" | "neutral" }> = {
  hitl: { label: "hitl.itemKind.hitl", tone: "accent" },
  artifact_review: { label: "hitl.itemKind.artifact_review", tone: "info" },
  obligation: { label: "hitl.itemKind.obligation", tone: "warning" },
  notice: { label: "hitl.itemKind.notice", tone: "neutral" },
};

export function WaitingForMeScreen() {
  const { t } = useLocale();
  const { loading, items, error, notice } = useWaitingState();
  const pendingCount = usePendingDecisionsCount();
  const [onlyCritical, setOnlyCritical] = useState(false);
  const [showResolved, setShowResolved] = useState(false);

  // H-09: после reconnect карточки сверяются с сервером до показа/решения.
  useReloadOnReconnect(() => void waitingStore.refresh());
  // События решений (H-07/H-10): ответ, отмена или истечение срока любого
  // запроса сразу перечитывается с сервера — без устаревших карточек.
  useReloadOnEvents(
    () => void waitingStore.refresh(),
    (type) => type.startsWith("human.") || type === "tool.denied",
  );

  const now = new Date();
  const filtered = items.filter((item) => {
    if (!showResolved && item.resolved) return false;
    if (onlyCritical && !item.critical) return false;
    return true;
  });
  const groups = groupWaiting(filtered, now);

  return (
    <div className="screen waiting-screen">
      <h1>{t("nav.waiting")}</h1>
      <p className="muted">
        {t("hitl.subtitle")}
      </p>

      <div className="waiting-summary">
        <Badge tone="accent">{t("hitl.awaitingBadge", { count: pendingCount })}</Badge>
        <Badge tone="warning">{t("hitl.totalBadge", { count: items.filter((i) => !i.resolved).length })}</Badge>
        <Badge tone="danger">{t("hitl.criticalBadge", { count: items.filter((i) => i.critical && !i.resolved).length })}</Badge>
        <span className="waiting-filters">
          <Toggle checked={onlyCritical} onChange={setOnlyCritical} label={t("hitl.onlyCritical")} />
          <Toggle checked={showResolved} onChange={setShowResolved} label={t("hitl.showResolved")} />
        </span>
      </div>

      {error && <div className="error-banner">Ошибка загрузки: {error}</div>}
      {notice !== null && (
        <div
          className={cx("info-banner", notice !== "applied" && notice !== "deferred" && "info-banner--danger")}
          role="status"
        >
          {t(NOTICE_TEXT[notice])}
          <Button size="sm" variant="ghost" onClick={() => waitingStore.clearNotice()}>
            {t("common.close")}
          </Button>
        </div>
      )}
      {loading ? (
        <Spinner label={t("hitl.loading")} />
      ) : filtered.length === 0 ? (
        <EmptyState
          title={t("hitl.empty")}
          description={t("hitl.emptyDesc")}
        />
      ) : (
        groups.map((group) => (
          <section key={group.key} className="waiting-group">
            <h2>
              {group.title} <span className="muted">({group.items.length})</span>
            </h2>
            {group.items.map((item) => (
              <div key={item.id} className={cx("waiting-item", item.resolved && "waiting-item--resolved")}>
                {item.kind === "hitl" && item.request ? (
                  <HitlRequestCard
                    item={item}
                    onDecide={(kind, draft) => void waitingStore.decide(item, kind, draft, "user")}
                    onDefer={(until) => void waitingStore.defer(item, until)}
                  />
                ) : (
                  <Card
                    title={item.title}
                    subtitle={
                      <span className="chip-row">
                        <Badge tone={KIND_BADGES[item.kind].tone}>{t(KIND_BADGES[item.kind].label)}</Badge>
                        {item.critical && <Badge tone="danger">{t("hitl.critical")}</Badge>}
                        {item.deadline && (
                          <Badge tone="neutral">{t("workspaces.dueLabel", { date: formatDue(item.deadline, now) })}</Badge>
                        )}
                        {item.resolved && <Badge tone="success">{t("hitl.done")}</Badge>}
                      </span>
                    }
                    actions={
                      <QuickActions
                        item={item}
                        onDecide={(kind, draft) => void waitingStore.decide(item, kind, draft, "user")}
                      />
                    }
                  >
                    {item.detail && <p className="muted">{item.detail}</p>}
                  </Card>
                )}
              </div>
            ))}
          </section>
        ))
      )}

      {!loading && filtered.length > 0 && (
        <p className="muted">
          Отложенные решения возвращаются в работу по сроку; его истечение не
 разрешает запрос автоматически. Ожидают решения прямо сейчас:{" "}
          {countNeedsAction(items)}.
        </p>
      )}
    </div>
  );
}

export { usePendingDecisionsCount };
export type { WaitingItem };
