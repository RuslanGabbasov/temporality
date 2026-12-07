/**
 * Строка задачи — общий блок экранов (My Day, Workspaces, виджеты):
 * чекбокс выполнения, заголовок, мета-бейджи. Клик по строке открывает
 * карточку задачи; чекбокс только переключает выполнение.
 */

import type { ReactNode } from "react";

import type { Project, Task } from "../api/types";
import { Badge, formatDue, formatMinutes, isOverdue } from "../design";
import { useLocale } from "../i18n";
import { PRIORITY_TONE, TASK_STATUS_TONE, TASK_STATUS_LABEL } from "./tones";

export interface TaskRowProps {
  task: Task;
  projects?: Project[];
  /** Чекбокс слева: только переключение выполнения (не открытие карточки). */
  onToggle?: (task: Task) => void;
  /** Клик по строке — открыть карточку задачи. */
  onOpen?: (task: Task) => void;
  /** Показывать бейдж статуса (для списков без группировки по статусу). */
  showStatus?: boolean;
  /** Дополнительные бейджи в мета-строке. */
  extra?: ReactNode;
  /** Правый слот (кнопки действий). */
  actions?: ReactNode;
}

export function TaskRow({ task, projects = [], onToggle, onOpen, showStatus, extra, actions }: TaskRowProps) {
  const { t } = useLocale();
  const project = projects.find((p) => p.id === task.project_id);
  const completed = task.status === "completed";
  return (
    <div className="task-row">
      {onToggle !== undefined && (
        <button
          type="button"
          className={`task-check${completed ? " task-check--on" : ""}`}
          aria-label={completed ? t("myday.markActive") : t("myday.markComplete")}
          onClick={(event) => {
            event.stopPropagation();
            onToggle(task);
          }}
        >
          {completed ? "✓" : ""}
        </button>
      )}
      <div
        className="task-main"
        role={onOpen !== undefined ? "button" : undefined}
        tabIndex={onOpen !== undefined ? 0 : undefined}
        onClick={onOpen !== undefined ? () => onOpen(task) : undefined}
        onKeyDown={
          onOpen !== undefined
            ? (event) => {
                if (event.key === "Enter" || event.key === " ") {
                  event.preventDefault();
                  onOpen(task);
                }
              }
            : undefined
        }
      >
        <div className={`task-title${completed ? " task-title--done" : ""}`} title={task.title}>
          {task.title}
        </div>
        <div className="task-meta">
          {showStatus && (
            <Badge tone={TASK_STATUS_TONE[task.status]}>{t(TASK_STATUS_LABEL[task.status])}</Badge>
          )}
          {!showStatus && task.status === "inbox" && (
            <Badge tone="neutral">{t("taskStatus.inbox")}</Badge>
          )}
          {!showStatus && task.status === "delegated" && (
            <Badge tone="info">{t("taskStatus.delegated")}</Badge>
          )}
          {task.priority !== "normal" && <Badge tone={PRIORITY_TONE[task.priority]}>{t(`priority.${task.priority}`)}</Badge>}
          {task.due_at !== undefined && (
            <Badge tone={isOverdue(task.due_at) && !completed ? "danger" : "neutral"}>
              {formatDue(task.due_at)}
            </Badge>
          )}
          {task.estimate_minutes !== undefined && (
            <Badge tone="neutral">{formatMinutes(task.estimate_minutes)}</Badge>
          )}
          {project !== undefined && <Badge tone="info">{project.name}</Badge>}
          {extra}
        </div>
      </div>
      {actions}
    </div>
  );
}
