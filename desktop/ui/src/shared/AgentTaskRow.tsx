/**
 * Строка поручения агенту (задача агента) — общий блок экранов:
 * статус, агент, стадия, прогресс, причина блокировки.
 */

import type { Agent, AgentTask } from "../api/types";
import { Badge, formatPercent } from "../design";
import { useLocale } from "../i18n";
import { AGENT_STATUS_TONE } from "./tones";

export interface AgentTaskRowProps {
  task: AgentTask;
  agents?: Agent[];
}

export function AgentTaskRow({ task, agents = [] }: AgentTaskRowProps) {
  const { t } = useLocale();
  const agent = agents.find((a) => a.id === task.agent_id);
  return (
    <div className="agent-task-row">
      <div className="agent-task-main">
        <div className="task-title">{task.title}</div>
        <div className="task-meta">
          <Badge tone={AGENT_STATUS_TONE[task.status]}>{t(`agentStatus.${task.status}`)}</Badge>
          <Badge tone="neutral">{agent ? agent.name : task.agent_id}</Badge>
          {task.stage !== undefined && <Badge tone="neutral">{task.stage}</Badge>}
          {task.progress !== undefined && <Badge tone="accent">{formatPercent(task.progress)}</Badge>}
        </div>
        {task.blocked_reason !== undefined && (
          <div className="agent-task-blocked">{task.blocked_reason}</div>
        )}
      </div>
      {task.progress !== undefined && (
        <div className="progress" aria-hidden="true">
          <div className="progress-bar" style={{ width: `${Math.round(task.progress * 100)}%` }} />
        </div>
      )}
    </div>
  );
}
