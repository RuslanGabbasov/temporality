/**
 * Agent Activity (§6.3): активные агенты, над чем работают, этап, ожидаемый
 * результат, блокировки, запросы помощи, бюджет, прогресс и последние значимые
 * события. Технический шум фильтруется (по умолчанию скрыт).
 */

import { useState } from "react";

import type { AgentActivity, AgentTask } from "../../api/types";
import { Badge, Card, EmptyState, Toggle, cx, formatPercent, formatTime } from "../../design";
import {
  collectAttention,
  filterSignificant,
  latestSignificant,
} from "./activityFilter";
import { StatusBadge } from "./DialogWorkspace";
import { useLocale } from "../../i18n";
import type { MessageKey } from "../../i18n";

const ATTENTION_TITLES: Record<"blocked" | "help_requested" | "failed", MessageKey> = {
  blocked: "agents.attentionKind.blocked",
  help_requested: "agents.attentionKind.help_requested",
  failed: "agents.attentionKind.failed",
};

function BudgetChips({ budget }: { budget: Record<string, unknown> | undefined }) {
  if (!budget || Object.keys(budget).length === 0) return <span>—</span>;
  return (
    <span className="chip-row">
      {Object.entries(budget).map(([key, value]) => (
        <span key={key} className="chip">
          {key}: {String(value)}
        </span>
      ))}
    </span>
  );
}

export interface AgentActivityPanelProps {
  tasks: AgentTask[];
  activity: AgentActivity[];
}

export function AgentActivityPanel({ tasks, activity }: AgentActivityPanelProps) {
  const { t } = useLocale();
  const [showTechnical, setShowTechnical] = useState(false);
  const attention = collectAttention(tasks, activity);
  const events = showTechnical
    ? [...activity].sort((a, b) => b.occurred_at.localeCompare(a.occurred_at)).slice(0, 20)
    : latestSignificant(activity, 20);
  const active = tasks.filter((t) => t.status !== "completed");

  return (
    <div className="activity-panel">
      {attention.length > 0 && (
        <Card title={t("agents.attentionTitle")} subtitle={t("agents.attentionSubtitle")}>
          {attention.map((item, index) => (
            <div key={`${item.kind}-${index}`} className="attention-row">
              <Badge tone={item.kind === "failed" ? "danger" : "warning"}>
                {t(ATTENTION_TITLES[item.kind])}
              </Badge>
              <span>{item.summary}</span>
              <span className="muted">{formatTime(new Date(item.occurred_at))}</span>
            </div>
          ))}
        </Card>
      )}

      <Card
        title={t("agents.activeAgents")}
        subtitle={t("agents.activeAgentsSub")}
        actions={
          <Badge tone="accent" dot>
            {t("agents.activeBadge", { count: active.length })}
          </Badge>
        }
      >
        {tasks.length === 0 && <EmptyState compact title={t("agents.noTasks")} description={t("agents.noTasksDesc")} />}
        {tasks.map((task) => (
          <div key={task.id} className={cx("agent-task-card", task.status === "blocked" && "agent-task-card--blocked")}>
            <div className="agent-task-card__head">
              <strong>{task.title}</strong>
              <StatusBadge status={task.status} />
            </div>
            <dl className="kv">
              <dt>{t("agents.fieldAgent")}</dt>
              <dd>{task.agent_id}</dd>
              <dt>{t("agents.fieldStage")}</dt>
              <dd>{task.stage ?? "—"}</dd>
              <dt>{t("agents.fieldExpected")}</dt>
              <dd>{task.expected_result ?? "—"}</dd>
              <dt>{t("agents.fieldProgress")}</dt>
              <dd>
                <progress value={task.progress ?? 0} max={1} />
                <span>{formatPercent(task.progress ?? 0)}</span>
              </dd>
              <dt>{t("agents.fieldBudget")}</dt>
              <dd>
                <BudgetChips budget={task.budget_used} />
              </dd>
              {task.blocked_reason && (
                <>
                  <dt>{t("agents.fieldBlocked")}</dt>
                  <dd className="danger-text">{task.blocked_reason}</dd>
                </>
              )}
            </dl>
          </div>
        ))}
      </Card>

      <Card
        title={t("agents.recentEvents")}
        actions={
          <Toggle
            checked={showTechnical}
            onChange={setShowTechnical}
            label={t("agents.technicalToggle")}
            hint={t("agents.technicalHint")}
          />
        }
      >
        {events.length === 0 && (
          <EmptyState compact title={t("agents.noEvents")} description={t("agents.noEventsDesc")} />
        )}
        <ul className="event-list">
          {events.map((event, index) => (
            <li key={`${event.occurred_at}-${index}`}>
              <span className="event-list__time">{formatTime(new Date(event.occurred_at))}</span>
              <Badge tone={event.kind === "help_requested" || event.kind === "blocked" ? "warning" : "neutral"}>
                {event.kind}
              </Badge>
              <span>{event.summary}</span>
              {event.agent_task_id && <span className="muted">({event.agent_task_id})</span>}
            </li>
          ))}
        </ul>
        {!showTechnical && activity.length > filterSignificant(activity).length && (
          <p className="muted">
            {t("agents.hiddenTechnical", { count: activity.length - filterSignificant(activity).length })}
          </p>
        )}
      </Card>
    </div>
  );
}
