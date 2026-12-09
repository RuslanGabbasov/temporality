/**
 * Блоки ленты чата — тонкие обёртки над унифицированным рендером
 * @temporality/ui-core (эталон — веб): строка инструмента, лента событий и
 * карточка вопроса живут в пакете; здесь — локализация и «кожа» решений HITL
 * (кнопки Согласовать/Отклонить/Отложить и комментарий — примитивы приложения).
 */

import { useState } from "react";

import type { TimelineNode, TimelineQuestionItem } from "@temporality/ui-core";
import { ChatEventFeed, ChatQuestionCard } from "@temporality/ui-core";

import type { HITLDecisionKind } from "../../api/types";
import { Button, Markdown } from "../../design";
import { useLocale, type MessageKey } from "../../i18n";
import { decideRequest, deferRequest } from "../hitl/api";

/**
 * Лента событий между сообщениями: тихие строки активности и содержательные
 * строки инструментов — общий ChatEventFeed (семантика — веб), подписи и
 * остановка локальных вызовов — приложение.
 */
export function EventFeed({
  nodes,
  elapsed,
  onCancelTool,
}: {
  nodes: TimelineNode[];
  /** Секунды с предыдущего шага ленты (длительность шага). */
  elapsed?: ReadonlyMap<string, number>;
  onCancelTool?: (requestId: string) => void;
}) {
  const { t } = useLocale();
  return (
    <ChatEventFeed
      nodes={nodes}
      elapsed={elapsed}
      onCancelTool={onCancelTool}
      toolLabels={{
        argumentsLabel: t("agents.toolArguments"),
        blockedLabel: t("agents.toolBlockedShort"),
        stopLabel: t("agents.stopGeneration"),
      }}
    />
  );
}

/** Карточка вопроса HITL в контексте диалога (§4.5): текст вопроса и контекст
 *  — общий рендер, ответ и решения — на месте (chrome приложения). */
export function QuestionBlock({ item }: { item: TimelineQuestionItem }) {
  const { t } = useLocale();
  const [comment, setComment] = useState("");
  const [decided, setDecided] = useState(false);

  const decide = (kind: HITLDecisionKind): void => {
    setDecided(true);
    // Сервер — источник истины: состояние карточки придёт событием журнала.
    void decideRequest({
      request_id: item.id,
      decision: kind,
      decided_by: "user",
      decided_at: new Date().toISOString(),
      comment: comment.trim() || undefined,
    });
    setComment("");
  };

  return (
    <ChatQuestionCard
      question={{ question: item.question, context: item.context, state: item.state, response: item.answer }}
      title={`❓ ${t("agents.questionLabel")}`}
      stateLabel={(state) => t(`hitlState.${state}` as MessageKey)}
      renderText={(text) => <Markdown content={text} />}
      hint={item.policy !== undefined ? <p className="muted">{item.policy}</p> : undefined}
      actions={
        item.state === "pending" ? (
          <div className="dialog-question__actions">
            <textarea
              className="composer__input"
              placeholder={t("hitl.commentPlaceholder")}
              value={comment}
              disabled={decided}
              onChange={(event) => setComment(event.target.value)}
            />
            <div className="chip-row">
              <Button size="sm" variant="primary" disabled={decided} onClick={() => decide("approve")}>
                {t("hitl.approve")}
              </Button>
              <Button size="sm" variant="danger" disabled={decided} onClick={() => decide("reject")}>
                {t("hitl.reject")}
              </Button>
              <Button
                size="sm"
                variant="ghost"
                disabled={decided}
                onClick={() => {
                  setDecided(true);
                  void deferRequest(item.id);
                }}
              >
                {t("hitl.deferAction")}
              </Button>
            </div>
          </div>
        ) : undefined
      }
    />
  );
}
