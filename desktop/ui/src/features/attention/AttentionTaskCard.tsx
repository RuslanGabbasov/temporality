/**
 * Задача в очереди внимания (§5.3 ТЗ next-ux-refactoring2).
 *
 * Канбан тикетов из рабочего места убран (§10 «самостоятельная CRM/таск-система»
 * не в приоритете), но сама задача из очереди обязана открываться: что это, к
 * какому проекту относится, когда срок и что с ней можно сделать. Иначе строка
 * в очереди — надпись, с которой ничего нельзя сделать.
 */

import { useEffect, useState } from "react";

import type { Project, Task, WorkSession } from "../../api/types";
import { Badge, formatDue } from "../../design";
import { useLocale } from "../../i18n";
import { getDesktopClient } from "../../api/client";
import { listWorkSessions } from "../session/api";
import { sessionTaskIds } from "../workspace/model";
import type { WaitingItem } from "./aggregate";

export interface AttentionTaskCardProps {
  item: WaitingItem;
  onOpenSession?: (sessionId: string) => void;
}

export function AttentionTaskCard({ item, onOpenSession }: AttentionTaskCardProps) {
  const { t } = useLocale();
  const [task, setTask] = useState<Task | null>(null);
  const [project, setProject] = useState<Project | undefined>();
  const [session, setSession] = useState<WorkSession | undefined>();
  const [error, setError] = useState<string | undefined>();

  const taskId = item.link?.task_id;

  useEffect(() => {
    if (taskId === undefined) return;
    let cancelled = false;
    void (async () => {
      try {
        const [tasks, projects, sessions] = await Promise.all([
          getDesktopClient().invoke<Task[]>("list_tasks").then((list) => list ?? []),
          getDesktopClient().invoke<Project[]>("list_projects").then((list) => list ?? []).catch(() => [] as Project[]),
          listWorkSessions({ archived: false }).catch(() => [] as WorkSession[]),
        ]);
        if (cancelled) return;
        const found = tasks.find((candidate) => candidate.id === taskId) ?? null;
        setTask(found);
        setProject(projects.find((candidate) => candidate.id === found?.project_id));
        // Задача может принадлежать рабочей сессии — тогда из очереди есть
        // прямой переход туда, где над ней работают.
        setSession(sessions.find((candidate) => sessionTaskIds(candidate).includes(taskId)));
      } catch (err) {
        if (!cancelled) setError(err instanceof Error ? err.message : String(err));
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [taskId]);

  if (taskId === undefined) return null;
  if (error !== undefined) return <p className="muted">{t("attention.taskError", { error })}</p>;
  if (task === null) return <p className="muted">{t("attention.taskLoading")}</p>;

  return (
    <div className="attention__task">
      <dl className="kv">
        <dt>{t("attention.taskStatus")}</dt>
        <dd>
          <Badge tone="neutral">{t(`taskStatus.${task.status}` as never)}</Badge>
        </dd>
        {project !== undefined && (
          <>
            <dt>{t("attention.taskProject")}</dt>
            <dd>{project.name}</dd>
          </>
        )}
        {task.due_at !== undefined && (
          <>
            <dt>{t("attention.taskDue")}</dt>
            <dd>{formatDue(task.due_at)}</dd>
          </>
        )}
        {task.assignee !== undefined && (
          <>
            <dt>{t("attention.taskAssignee")}</dt>
            <dd>{task.assignee}</dd>
          </>
        )}
        {task.estimate_minutes !== undefined && (
          <>
            <dt>{t("attention.taskEstimate")}</dt>
            <dd>{t("attention.minutes", { count: task.estimate_minutes })}</dd>
          </>
        )}
      </dl>
      {task.description !== undefined && task.description !== "" && (
        <p className="attention__task-description">{task.description}</p>
      )}
      {session !== undefined && onOpenSession !== undefined && (
        <button type="button" className="attention__task-session" onClick={() => onOpenSession(session.id)}>
          {t("attention.taskOpenSession", { name: session.title })}
        </button>
      )}
    </div>
  );
}
