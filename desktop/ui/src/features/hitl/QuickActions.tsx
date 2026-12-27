/**
 * Действия карточек Waiting for Me (§6.5): решения встроены в поток, а
 * навигационные кнопки «Открыть …» ведут к согласуемому элементу — артефакту
 * (раздел «Артефакты»), задаче (канбан рабочих пространств) или контексту
 * в диалоге/Run для уведомлений. Навигация доступна и для уже решённых
 * элементов: посмотреть, к чему относилось решение, можно и после него.
 */

import type { HITLDecisionKind } from "../../api/types";
import { Button } from "../../design";
import {
  openNotificationTarget,
  parseNotificationRunTarget,
  parseNotificationTarget,
} from "../../app/notificationTarget";
import { requestArtifactJump } from "../artifacts/navigation";
import { requestTaskJump } from "../workspaces/navigation";
import type { WaitingItem } from "./aggregate";
import { canDecide, type DecisionDraft } from "./logic";
import { useLocale } from "../../i18n";

export function QuickActions({
  item,
  onDecide,
}: {
  item: WaitingItem;
  onDecide: (kind: HITLDecisionKind, draft: DecisionDraft) => void;
}) {
  const { t } = useLocale();
  // §9.2 «Быстрое рассмотрение»: «Если контекста достаточно, пользователь может
  // ответить прямо из очереди. Не нужно открывать сессию ради простого
  // подтверждения или уточнения». Раньше для запроса к человеку компонент
  // возвращал null, и чтобы ответить, приходилось раскрывать подробности.
  if (item.kind === "hitl" && item.request !== undefined) {
    const state = item.hitl_state ?? "pending";
    const decidable = canDecide(state) && !item.resolved && !item.submitting;
    if (!decidable) return null;
    return (
      <span className="chip-row quick-actions">
        <Button size="sm" variant="primary" onClick={() => onDecide("approve", {})}>
          {t("hitl.approve")}
        </Button>
        <Button size="sm" variant="danger" onClick={() => onDecide("reject", {})}>
          {t("hitl.reject")}
        </Button>
        <Button size="sm" variant="secondary" onClick={() => onDecide("ask_agent", {})}>
          {t("hitl.askAgent")}
        </Button>
      </span>
    );
  }
  if (item.kind === "artifact_review") {
    const artifactId = item.link?.artifact_id;
    return (
      <span className="chip-row">
        {artifactId && (
          <Button size="sm" variant="secondary" onClick={() => requestArtifactJump({ artifactId })}>
            {t("hitl.openArtifact")}
          </Button>
        )}
        {!item.resolved && !item.submitting && (
          <>
            <Button size="sm" variant="primary" onClick={() => onDecide("approve", {})}>
              {t("hitl.approve")}
            </Button>
            <Button size="sm" variant="danger" onClick={() => onDecide("reject", {})}>
              {t("hitl.reject")}
            </Button>
            <Button size="sm" variant="secondary" onClick={() => onDecide("request_changes", {})}>
              {t("hitl.requestChanges")}
            </Button>
          </>
        )}
      </span>
    );
  }
  if (item.kind === "obligation") {
    const taskId = item.link?.task_id;
    return (
      <span className="chip-row">
        {taskId && (
          <Button size="sm" variant="secondary" onClick={() => requestTaskJump({ taskId })}>
            {t("hitl.openTask")}
          </Button>
        )}
        {!item.resolved && !item.submitting && (
          <Button size="sm" variant="secondary" onClick={() => onDecide("approve", {})}>
            {t("hitl.markDone")}
          </Button>
        )}
      </span>
    );
  }
  if (item.kind === "notice") {
    // Навигабельное уведомление (§13, N-06): переход к контексту в диалоге
    // или к карточке Run; решение (если оно нужно) принимается в чате.
    const navigable =
      item.action_route !== undefined &&
      (parseNotificationTarget(item.action_route) !== null ||
        parseNotificationRunTarget(item.action_route) !== null);
    return (
      <span className="chip-row">
        {navigable && (
          <Button size="sm" variant="secondary" onClick={() => openNotificationTarget(item.action_route!)}>
            {t("hitl.openDialog")}
          </Button>
        )}
        {!item.resolved && !item.submitting && (
          <Button size="sm" variant="ghost" onClick={() => onDecide("approve", {})}>
            {t("hitl.markRead")}
          </Button>
        )}
      </span>
    );
  }
  return null;
}
