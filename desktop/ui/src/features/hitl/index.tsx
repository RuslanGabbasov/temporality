/**
 * Waiting for Me (§6.5) — один из главных экранов: все действия, требующие
 * участия пользователя. Группировка по критичности/срокам, фильтры, решения
 * HITL (§8.3§8.5) встроены в рабочий поток.
 */

import { useState } from "react";

import type { HITLDecisionKind } from "../../api/types";
import { Badge, Button, Card, EmptyState, Spinner, Toggle, cx, formatDue } from "../../design";
import { groupWaiting, countNeedsAction, type WaitingItem } from "./aggregate";
import { HitlRequestCard } from "./HitlRequestCard";
import type { DecisionDraft } from "./logic";
import { usePendingDecisionsCount, useWaitingState, waitingStore } from "./store";
import "./hitl.css";

const KIND_BADGES: Record<WaitingItem["kind"], { label: string; tone: "accent" | "info" | "warning" | "neutral" }> = {
  hitl: { label: "Решение", tone: "accent" },
  artifact_review: { label: "Согласование", tone: "info" },
  obligation: { label: "Обязательство", tone: "warning" },
  notice: { label: "Уведомление", tone: "neutral" },
};

function QuickActions({
  item,
  onDecide,
}: {
  item: WaitingItem;
  onDecide: (kind: HITLDecisionKind, draft: DecisionDraft) => void;
}) {
  if (item.kind === "artifact_review") {
    return (
      <span className="chip-row">
        <Button size="sm" variant="primary" onClick={() => onDecide("approve", {})}>
          Согласовать
        </Button>
        <Button size="sm" variant="danger" onClick={() => onDecide("reject", {})}>
          Отклонить
        </Button>
        <Button size="sm" variant="secondary" onClick={() => onDecide("request_changes", {})}>
          На доработку
        </Button>
      </span>
    );
  }
  if (item.kind === "obligation") {
    return (
      <Button size="sm" variant="secondary" onClick={() => onDecide("approve", {})}>
        Отметить выполненным
      </Button>
    );
  }
  if (item.kind === "notice") {
    return (
      <Button size="sm" variant="ghost" onClick={() => onDecide("approve", {})}>
        Прочитано
      </Button>
    );
  }
  return null;
}

export function WaitingForMeScreen() {
  const { loading, items, error } = useWaitingState();
  const pendingCount = usePendingDecisionsCount();
  const [onlyCritical, setOnlyCritical] = useState(false);
  const [showResolved, setShowResolved] = useState(false);

  const now = new Date();
  const filtered = items.filter((item) => {
    if (!showResolved && item.resolved) return false;
    if (onlyCritical && !item.critical) return false;
    return true;
  });
  const groups = groupWaiting(filtered, now);

  return (
    <div className="screen waiting-screen">
      <h1>Waiting for Me</h1>
      <p className="muted">
        Согласования, решения, запросы полномочий, уточнения, спорные результаты,
        критические уведомления и обязательства без движения (§6.5).
      </p>

      <div className="waiting-summary">
        <Badge tone="accent">Ожидают участия: {pendingCount}</Badge>
        <Badge tone="warning">Всего в списке: {items.filter((i) => !i.resolved).length}</Badge>
        <Badge tone="danger">Критичных: {items.filter((i) => i.critical && !i.resolved).length}</Badge>
        <span className="waiting-filters">
          <Toggle checked={onlyCritical} onChange={setOnlyCritical} label="Только критичные" />
          <Toggle checked={showResolved} onChange={setShowResolved} label="Показывать решённые" />
        </span>
      </div>

      {error && <div className="error-banner">Ошибка загрузки: {error}</div>}
      {loading ? (
        <Spinner label="Загрузка Waiting for Me" />
      ) : filtered.length === 0 ? (
        <EmptyState
          title="Никаких действий не требуется"
          description="Все запросы обработаны. Новые появятся здесь, когда агенты или Supervisor будут ждать вашего решения."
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
                        <Badge tone={KIND_BADGES[item.kind].tone}>{KIND_BADGES[item.kind].label}</Badge>
                        {item.critical && <Badge tone="danger">критично</Badge>}
                        {item.deadline && (
                          <Badge tone="neutral">срок: {formatDue(item.deadline, now)}</Badge>
                        )}
                        {item.resolved && <Badge tone="success">выполнено</Badge>}
                      </span>
                    }
                    actions={
                      !item.resolved ? (
                        <QuickActions
                          item={item}
                          onDecide={(kind, draft) => void waitingStore.decide(item, kind, draft, "user")}
                        />
                      ) : undefined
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
          разрешает запрос автоматически (§8.5). Ожидают решения прямо сейчас:{" "}
          {countNeedsAction(items)}.
        </p>
      )}
    </div>
  );
}

export { usePendingDecisionsCount };
export type { WaitingItem };
