/**
 * Kanban и Timeline представления (§5.3): движение задач к результатам.
 */

import type { Task } from "../../api/types";
import { Badge, Card, EmptyState, formatDayLabel, formatDue } from "../../design";
import { kanbanColumns, timelineBuckets } from "./selectors";
import { useLocale } from "../../i18n";
import { useEffect, useRef } from "react";

const PRIORITY_TONES: Record<Task["priority"], "neutral" | "info" | "warning" | "danger"> = {
  low: "neutral",
  normal: "neutral",
  high: "warning",
  critical: "danger",
};

export interface KanbanViewProps {
  tasks: Task[];
  /** Задача, к которой перешли извне (§6.5): подсветка и прокрутка к ней. */
  focusTaskId?: string;
}

export function KanbanView({ tasks, focusTaskId }: KanbanViewProps) {
  const { t } = useLocale();
  const columns = kanbanColumns(tasks);
  const boardRef = useRef<HTMLDivElement | null>(null);

  // Прокрутка к карточке, на которую указывает переход (jsdom не умеет
  // scrollIntoView — проверяем наличие метода).
  useEffect(() => {
    if (!focusTaskId) return;
    const card = boardRef.current?.querySelector("[data-focused='true']");
    if (card && typeof card.scrollIntoView === "function") {
      card.scrollIntoView({ block: "nearest", behavior: "smooth" });
    }
  }, [focusTaskId, tasks]);

  if (columns.length === 0) {
    return <EmptyState title={t("workspaces.noTasks")} description={t("workspaces.kanbanEmptyDesc")} />;
  }
  return (
    <div ref={boardRef} className="kanban">
      {columns.map((column) => (
        <section key={column.key} className="kanban__column">
          <header>
            {column.title} <span className="muted">({column.tasks.length})</span>
          </header>
          {column.tasks.map((task) => (
            <Card
              key={task.id}
              className="kanban__card"
              title={task.title}
              selected={task.id === focusTaskId}
              data-focused={task.id === focusTaskId ? "true" : undefined}
            >
              <div className="chip-row">
                <Badge tone={PRIORITY_TONES[task.priority]}>{t(`priority.${task.priority}`)}</Badge>
                {task.due_at && <Badge tone="neutral">{formatDue(task.due_at)}</Badge>}
                {task.delegated_agent_id && <Badge tone="info">{t("workspaces.agentLabel", { id: task.delegated_agent_id })}</Badge>}
              </div>
            </Card>
          ))}
        </section>
      ))}
    </div>
  );
}

export interface TimelineViewProps {
  tasks: Task[];
  days?: number;
}

export function TimelineView({ tasks, days = 14 }: TimelineViewProps) {
  const { t } = useLocale();
  const now = new Date();
  const from = new Date(now);
  from.setHours(0, 0, 0, 0);
  const to = new Date(from);
  to.setDate(to.getDate() + days);
  const buckets = timelineBuckets(tasks, from, to, "day");
  const planned = buckets.reduce((acc, bucket) => acc + bucket.tasks.length, 0);

  return (
    <div className="ws-timeline">
      <p className="muted">
        {t("workspaces.timelineSummary", { days, planned, total: tasks.length })}
      </p>
      {buckets.map((bucket) => (
        <div key={bucket.start.toISOString()} className="ws-timeline__row">
          <div className="ws-timeline__date">{formatDayLabel(bucket.start, now)}</div>
          <div className="ws-timeline__tasks">
            {bucket.tasks.length === 0 ? (
              <span className="muted">—</span>
            ) : (
              bucket.tasks.map((task) => (
                <span key={task.id} className="ws-timeline__task">
                  <strong>{task.title}</strong>
                  <span className="muted">
                    {t(`taskStatus.${task.status}`)}
                    {task.due_at ? ` · ${formatDue(task.due_at)}` : ""}
                  </span>
                </span>
              ))
            )}
          </div>
        </div>
      ))}
    </div>
  );
}
