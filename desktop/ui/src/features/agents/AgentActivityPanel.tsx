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

const ATTENTION_TITLES = {
  blocked: "Блокировка",
  help_requested: "Запрос помощи",
  failed: "Сбой",
} as const;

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
  const [showTechnical, setShowTechnical] = useState(false);
  const attention = collectAttention(tasks, activity);
  const events = showTechnical
    ? [...activity].sort((a, b) => b.occurred_at.localeCompare(a.occurred_at)).slice(0, 20)
    : latestSignificant(activity, 20);
  const active = tasks.filter((t) => t.status !== "completed");

  return (
    <div className="activity-panel">
      {attention.length > 0 && (
        <Card title="Требуют внимания" subtitle="Блокировки и запросы помощи">
          {attention.map((item, index) => (
            <div key={`${item.kind}-${index}`} className="attention-row">
              <Badge tone={item.kind === "failed" ? "danger" : "warning"}>
                {ATTENTION_TITLES[item.kind]}
              </Badge>
              <span>{item.summary}</span>
              <span className="muted">{formatTime(new Date(item.occurred_at))}</span>
            </div>
          ))}
        </Card>
      )}

      <Card
        title="Активные агенты"
        subtitle="Над чем работают сейчас"
        actions={
          <Badge tone="accent" dot>
            {active.length} активных
          </Badge>
        }
      >
        {tasks.length === 0 && <EmptyState compact title="Нет задач агентов" description="Запустите задачу из диалога." />}
        {tasks.map((task) => (
          <div key={task.id} className={cx("agent-task-card", task.status === "blocked" && "agent-task-card--blocked")}>
            <div className="agent-task-card__head">
              <strong>{task.title}</strong>
              <StatusBadge status={task.status} />
            </div>
            <dl className="kv">
              <dt>Агент</dt>
              <dd>{task.agent_id}</dd>
              <dt>Текущий этап</dt>
              <dd>{task.stage ?? "—"}</dd>
              <dt>Ожидаемый результат</dt>
              <dd>{task.expected_result ?? "—"}</dd>
              <dt>Прогресс</dt>
              <dd>
                <progress value={task.progress ?? 0} max={1} />
                <span>{formatPercent(task.progress ?? 0)}</span>
              </dd>
              <dt>Бюджет</dt>
              <dd>
                <BudgetChips budget={task.budget_used} />
              </dd>
              {task.blocked_reason && (
                <>
                  <dt>Блокировка</dt>
                  <dd className="danger-text">{task.blocked_reason}</dd>
                </>
              )}
            </dl>
          </div>
        ))}
      </Card>

      <Card
        title="Последние значимые события"
        actions={
          <Toggle
            checked={showTechnical}
            onChange={setShowTechnical}
            label="Технические события"
            hint="Внутренние события скрыты по умолчанию (§6.3)"
          />
        }
      >
        {events.length === 0 && (
          <EmptyState compact title="Событий пока нет" description="Значимые события появятся по мере работы агентов." />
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
            Скрыто технических событий: {activity.length - filterSignificant(activity).length}
          </p>
        )}
      </Card>
    </div>
  );
}
