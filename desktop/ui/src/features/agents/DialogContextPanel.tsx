/**
 * Контекстная панель диалога (§3.2 плана UX): текущая задача, связанные
 * артефакты, ожидающие решения HITL, агенты-собеседники, инструменты и
 * связанные задачи. Показывает только блоки с содержимым — контекст текущей
 * работы, а не все возможные данные.
 */

import type { Agent, AgentTask } from "../../api/types";
import { Badge } from "../../design";
import { useLocale } from "../../i18n";
import { squashQuestion } from "@temporality/ui-core";
import type { ContextModel } from "./contextModel";
import { DELEGATION_STATE_KEYS, DELEGATION_TONES } from "./TimelineBlocks";
import { StatusBadge } from "./StatusBadge";

export interface DialogContextPanelProps {
  thread: AgentTask;
  model: ContextModel;
  agents: Agent[];
  onOpenArtifact: (id: string) => void;
}

export function DialogContextPanel({ thread, model, agents, onOpenArtifact }: DialogContextPanelProps) {
  const { t } = useLocale();
  const agentName = (peer: string): string => agents.find((agent) => agent.id === peer)?.name ?? peer;
  return (
    <aside className="context-panel" aria-label={t("agents.contextPanel")}>
      <section className="context-block">
        <h3 className="context-block__title">{t("agents.taskCard")}</h3>
        <p className="context-block__text">{thread.title}</p>
        <div className="chip-row">
          <StatusBadge status={thread.status} />
          {thread.stage !== undefined && thread.stage !== "" && (
            <Badge tone="info">{t("workspaces.stageLabel", { value: thread.stage })}</Badge>
          )}
          {thread.source_task_id !== undefined && thread.source_task_id !== "" && (
            <Badge tone="neutral">{t("agents.taskLabel", { id: thread.source_task_id })}</Badge>
          )}
          {thread.workspace_id !== undefined && thread.workspace_id !== "" && (
            <Badge tone="neutral">{t("agents.workspaceLabel", { id: thread.workspace_id })}</Badge>
          )}
        </div>
        {thread.expected_result !== undefined && thread.expected_result !== "" && (
          <p className="muted">
            <strong>{t("agents.fieldExpected")}:</strong> {thread.expected_result}
          </p>
        )}
        {thread.blocked_reason !== undefined && thread.blocked_reason !== "" && (
          <p className="danger-text">{thread.blocked_reason}</p>
        )}
      </section>

      {model.artifacts.length > 0 && (
        <section className="context-block">
          <h3 className="context-block__title">{t("agents.artifacts")}</h3>
          <div className="chip-row">
            {model.artifacts.map((artifact) => (
              <button
                key={artifact.id}
                type="button"
                className="chip chip--link"
                onClick={() => onOpenArtifact(artifact.id)}
              >
                {artifact.title}
              </button>
            ))}
          </div>
        </section>
      )}

      {model.pendingQuestions.length > 0 && (
        <section className="context-block">
          <h3 className="context-block__title">{t("agents.contextHitl")}</h3>
          <div className="chip-row">
            <Badge tone="warning">{t("hitl.awaitingBadge", { count: model.pendingQuestions.length })}</Badge>
          </div>
          <ul className="context-block__list">
            {model.pendingQuestions.map((question) => (
              <li key={question.id}>{squashQuestion(question.question)}</li>
            ))}
          </ul>
        </section>
      )}

      {model.delegations.length > 0 && (
        <section className="context-block">
          <h3 className="context-block__title">{t("agents.contextAgents")}</h3>
          <div className="chip-row">
            {model.delegations.map((delegation) => (
              <Badge key={delegation.peer} tone={DELEGATION_TONES[delegation.state] ?? "neutral"}>
                {agentName(delegation.peer)} · {t(DELEGATION_STATE_KEYS[delegation.state] ?? "agentStatus.waiting")}
              </Badge>
            ))}
          </div>
        </section>
      )}

      {model.tools.length > 0 && (
        <section className="context-block">
          <h3 className="context-block__title">{t("agents.contextTools")}</h3>
          <div className="chip-row">
            {model.tools.map((tool) => (
              <span key={tool} className="chip">
                {tool}
              </span>
            ))}
          </div>
        </section>
      )}

      {model.relatedTaskIds.length > 0 && (
        <section className="context-block">
          <h3 className="context-block__title">{t("agents.relatedTasks")}</h3>
          <div className="chip-row">
            {model.relatedTaskIds.map((id) => (
              <span key={id} className="chip">
                {t("agents.taskLabel", { id })}
              </span>
            ))}
          </div>
        </section>
      )}
    </aside>
  );
}
