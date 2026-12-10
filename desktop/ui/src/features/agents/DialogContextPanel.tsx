/**
 * Контекстная панель диалога (§9): обзор работы, плана, результатов и
 * ожидающих решений. Панель — навигация и обзор, а не вторая копия
 * переписки: пустые секции не показываются, переходы ведут к нужному месту
 * диалога или к рабочей поверхности артефакта (§11).
 */

import type { AgentTask, Artifact } from "../../api/types";
import { Badge, Button, cx } from "../../design";
import { KIND_TITLES, REVIEW_TITLES, REVIEW_TONES } from "../../shared";
import { useLocale } from "../../i18n";
import type { PlanTaskView, PlanView } from "./planView";
import { StatusBadge } from "./StatusBadge";

export interface PendingQuestionRef {
  /** id HITL-запроса = id карточки вопроса в ленте. */
  id: string;
  text: string;
}

export interface DialogContextPanelProps {
  task: AgentTask;
  artifacts: Artifact[];
  plan: PlanView | null;
  pendingQuestions: PendingQuestionRef[];
  onOpenArtifact: (id: string) => void;
  onJumpToQuestion: (id: string) => void;
  onClose: () => void;
  className?: string;
}

/** Строки работы показываются только при наличии данных (§9). */
function ContextRow({ label, value }: { label: string; value: string }) {
  return (
    <div className="context-row">
      <span className="context-row__key">{label}</span>
      <span className="context-row__value">{value}</span>
    </div>
  );
}

const PLAN_MARK: Record<PlanTaskView["state"], string> = {
  pending: "○",
  running: "⟳",
  done: "✓",
  failed: "✕",
  rework: "↺",
  skipped: "⊘",
};

export function DialogContextPanel({
  task,
  artifacts,
  plan,
  pendingQuestions,
  onOpenArtifact,
  onJumpToQuestion,
  onClose,
  className,
}: DialogContextPanelProps) {
  const { t } = useLocale();
  const artifactIds = task.artifact_ids ?? [];
  const artifactTitle = (id: string): string => artifacts.find((item) => item.id === id)?.title ?? id;
  const taskArtifacts = artifactIds.map((id) => artifacts.find((item) => item.id === id));
  const awaitingReview = taskArtifacts.filter(
    (artifact): artifact is Artifact => artifact !== undefined && artifact.review_state === "pending",
  );
  const progress =
    task.progress === undefined
      ? undefined
      : `${Math.round(task.progress <= 1 ? task.progress * 100 : task.progress)}%`;

  return (
    <aside className={cx("dialog-context", className)}>
      <div className="dialog-context__header">
        <span className="dialog-context__title">{t("agents.contextPanel")}</span>
        <Button size="sm" variant="ghost" onClick={onClose}>
          {t("common.close")}
        </Button>
      </div>

      <section className="context-section">
        <h3>{t("agents.contextWork")}</h3>
        <div className="context-row">
          <span className="context-row__key">{t("agents.fieldStatus")}</span>
          <span className="context-row__value">
            <StatusBadge status={task.status} />
          </span>
        </div>
        {task.stage && <ContextRow label={t("agents.fieldStage")} value={task.stage} />}
        {task.expected_result && (
          <ContextRow label={t("agents.fieldExpected")} value={task.expected_result} />
        )}
        {progress !== undefined && <ContextRow label={t("agents.fieldProgress")} value={progress} />}
        {task.blocked_reason && (
          <ContextRow label={t("agents.fieldBlocked")} value={task.blocked_reason} />
        )}
      </section>

      {plan !== null && (
        <section className="context-section">
          <h3>{t("agents.contextPlan")}</h3>
          {plan.goal !== "" && <div className="context-plan__goal">{plan.goal}</div>}
          {plan.tasks.map((item) => (
            <div key={item.id} className={cx("plan-item", `plan-item--${item.state}`)}>
              <span className="plan-item__mark">{PLAN_MARK[item.state]}</span>
              <span className="plan-item__text">
                {item.id}
                {item.agentId !== undefined && <span className="plan-item__agent"> · {item.agentId}</span>}
              </span>
            </div>
          ))}
          <div className="plan-bar">
            <i style={{ width: plan.total > 0 ? `${(plan.done / plan.total) * 100}%` : "0%" }} />
          </div>
          <div className="context-empty">{t("agents.planProgress", { done: plan.done, total: plan.total })}</div>
        </section>
      )}

      {artifactIds.length > 0 && (
        <section className="context-section">
          <h3>{t("agents.contextResults")}</h3>
          {taskArtifacts.map((artifact, index) => {
            const id = artifactIds[index]!;
            return (
              <button
                key={id}
                type="button"
                className="context-artifact"
                onClick={() => onOpenArtifact(id)}
              >
                <span className="context-artifact__title">{artifact?.title ?? artifactTitle(id)}</span>
                {artifact !== undefined && (
                  <span className="context-artifact__state">
                    {t(KIND_TITLES[artifact.kind])} ·{" "}
                    <Badge tone={REVIEW_TONES[artifact.review_state]}>
                      {t(REVIEW_TITLES[artifact.review_state])}
                    </Badge>
                  </span>
                )}
              </button>
            );
          })}
        </section>
      )}

      {(pendingQuestions.length > 0 || awaitingReview.length > 0) && (
        <section className="context-section">
          <h3>{t("agents.contextAwaiting")}</h3>
          {pendingQuestions.map((question) => (
            <button
              key={question.id}
              type="button"
              className="context-card ctx-wait"
              onClick={() => onJumpToQuestion(question.id)}
            >
              <span className="t">{question.text}</span>
            </button>
          ))}
          {awaitingReview.map((artifact) => (
            <button
              key={artifact.id}
              type="button"
              className="context-card"
              onClick={() => onOpenArtifact(artifact.id)}
            >
              <span className="t">{artifact.title}</span>
              <span className="s">{t("agents.contextReviewRequested")}</span>
            </button>
          ))}
        </section>
      )}
    </aside>
  );
}
