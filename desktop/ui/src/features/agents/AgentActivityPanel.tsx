/**
 * Доска «Что происходит» (§6.3): компактный обзор работы агентов — требуют
 * внимания, сейчас работают, недавние. Строка ведёт в диалог: подробности
 * живут в ленте работы, а не в дублирующих карточках с пустыми полями (§19).
 */

import { useMemo, type ReactNode } from "react";

import type { AgentActivity, AgentTask } from "../../api/types";
import { Badge, EmptyState, cx } from "../../design";
import { collectAttention } from "./activityFilter";
import { requestDialogJump } from "./navigation";
import { useLocale, type MessageKey } from "../../i18n";

const ATTENTION_TITLES: Record<"blocked" | "help_requested" | "failed", MessageKey> = {
  blocked: "agents.attentionKind.blocked",
  help_requested: "agents.attentionKind.help_requested",
  failed: "agents.attentionKind.failed",
};

interface ActivityRow {
  key: string;
  taskId?: string;
  kind: "blocked" | "help_requested" | "failed" | "working" | "other";
  title: string;
  detail: string;
  at: string;
}

export interface AgentActivityPanelProps {
  tasks: AgentTask[];
  activity: AgentActivity[];
}

export function AgentActivityPanel({ tasks, activity }: AgentActivityPanelProps) {
  const { t, locale } = useLocale();

  // Технические значения причин блокировки показываем по-человечески (§3.3).
  const humanReason = (reason: string | undefined): string => {
    if (reason === undefined || reason === "") return "";
    if (reason === "cancelled") return t("agents.reasonCancelled");
    if (reason === "failed") return t("agents.reasonFailed");
    return reason;
  };

  const rows = useMemo(() => {
    const attentionRows: ActivityRow[] = collectAttention(tasks, activity).map((item, index) => {
      const task = tasks.find((candidate) => candidate.id === item.agent_task_id);
      return {
        key: `attention-${index}`,
        taskId: item.agent_task_id,
        kind: item.kind,
        title: task?.title ?? item.summary,
        detail: item.kind === "blocked" ? humanReason(task?.blocked_reason) : "",
        at: item.occurred_at,
      };
    });
    const workingRows: ActivityRow[] = tasks
      .filter((task) => task.status === "running" || task.status === "waiting")
      .map((task) => ({
        key: `working-${task.id}`,
        taskId: task.id,
        kind: "working",
        title: task.title,
        detail: task.stage ?? "",
        at: task.updated_at,
      }));
    const recentRows: ActivityRow[] = tasks
      .filter((task) => task.status !== "running" && task.status !== "waiting" && task.status !== "blocked" && task.status !== "failed")
      .sort((a, b) => b.updated_at.localeCompare(a.updated_at))
      .slice(0, 5)
      .map((task) => ({
        key: `recent-${task.id}`,
        taskId: task.id,
        kind: "other",
        title: task.title,
        detail: "",
        at: task.updated_at,
      }));
    return { attentionRows, workingRows, recentRows };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [tasks, activity, locale]);

  const openDialog = (row: ActivityRow): void => {
    if (row.taskId === undefined) return;
    requestDialogJump({ taskId: row.taskId });
  };

  const renderRow = (row: ActivityRow): ReactNode => (
    <button
      key={row.key}
      type="button"
      className={cx("activity-row", row.taskId === undefined && "activity-row--static")}
      disabled={row.taskId === undefined}
      onClick={() => openDialog(row)}
    >
      {row.kind === "working" && <span className="stream-dot" aria-label={t("agents.generating")} />}
      {row.kind !== "working" && row.kind !== "other" && (
        <Badge tone={row.kind === "failed" ? "danger" : "warning"}>
          {t(ATTENTION_TITLES[row.kind])}
        </Badge>
      )}
      <span className="activity-row__title">{row.title}</span>
      {row.detail !== "" && <span className="activity-row__detail">{row.detail}</span>}
      <span className="activity-row__time">
        {new Date(row.at).toLocaleString(locale, { hour: "2-digit", minute: "2-digit", day: "numeric", month: "short" })}
      </span>
    </button>
  );

  return (
    <div className="activity-board">
      {rows.attentionRows.length > 0 && (
        <section className="activity-section">
          <h3>{t("agents.attentionTitle")}</h3>
          {rows.attentionRows.map(renderRow)}
        </section>
      )}

      <section className="activity-section">
        <h3>
          {t("agents.activeAgents")} ({rows.workingRows.length})
        </h3>
        {rows.workingRows.length === 0 ? (
          <p className="muted activity-section__empty">{t("agents.nothingRunning")}</p>
        ) : (
          rows.workingRows.map(renderRow)
        )}
      </section>

      {rows.recentRows.length > 0 && (
        <section className="activity-section">
          <h3>{t("agents.recentlyUpdated")}</h3>
          {rows.recentRows.map(renderRow)}
        </section>
      )}

      {tasks.length === 0 && <EmptyState compact title={t("agents.noTasks")} description={t("agents.noTasksDesc")} />}
    </div>
  );
}
