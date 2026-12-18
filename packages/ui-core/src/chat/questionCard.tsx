/**
 * Карточка вопроса HITL — унифицированный рендер (эталон — ChatQuestionCard
 * веба, Workspace.tsx): текст вопроса показывается ВСЕГДА (жалоба «ни какой
 * вопрос был»), под ним контекст/подсказка, решения — actions-слот платформы
 * (варианты ответа, свободный ввод, кнопки согласования — своя «кожа» у
 * каждого клиента). Решённый вопрос сворачивается в строку исхода.
 */

import type { ReactNode } from "react";
import type { QuestionState } from "./timeline";

export interface ChatQuestionData {
  question: string;
  context?: string;
  state: QuestionState;
  /** Ответ/решение — показывается в строке исхода решённого вопроса. */
  response?: string;
  /** Субъект решения (H-10 «история решений»): кто ответил. */
  actor?: string;
  /** Время решения (H-10) — ISO-время события human.answered. */
  answeredAt?: string;
}

export interface ChatQuestionCardProps {
  question: ChatQuestionData;
  /** Заголовок карточки (web: «❓ Agent asks») — chrome платформы. */
  title: ReactNode;
  /** Локализованная метка решённого состояния (web: `chat.question.${state}`). */
  stateLabel: (state: QuestionState) => string;
  /** Рендер текста вопроса/контекста (markdown-стек платформы). Без него —
   *  plain-text фолбэк: текст вопроса виден всегда. */
  renderText?: (text: string) => ReactNode;
  /** Дополнительные строки под контекстом (политика и т.п.) — chrome. */
  hint?: ReactNode;
  /** Панель действий (варианты ответа, ввод, решения) — chrome платформы. */
  actions?: ReactNode;
  /** Ошибка ответа — chrome платформы (web: строка под карточкой). */
  error?: ReactNode;
  /** Мета решённого вопроса (H-10: субъект и время решения) — chrome
   *  платформы; показывается рядом со строкой исхода. */
  resolvedMeta?: ReactNode;
  /** Форматтер ответа в строке исхода (web: describeDecisionResponse):
   *  JSON решения полномочий превращается в человекочитаемый текст. Без него
   *  ответ показывается как есть. */
  formatResponse?: (response: string) => string;
  /** Полный рендер решённого вопроса (§10: карточка остаётся в истории с
   *  принятым решением). Без него — компактная строка исхода (веб). */
  renderResolved?: (question: ChatQuestionData) => ReactNode;
}

export function ChatQuestionCard({
  question,
  title,
  stateLabel,
  renderText,
  hint,
  actions,
  error,
  resolvedMeta,
  formatResponse,
  renderResolved,
}: ChatQuestionCardProps): ReactNode {
  if (question.state !== "pending") {
    if (renderResolved !== undefined) return renderResolved(question);
    const outcome = stateLabel(question.state);
    const format = formatResponse ?? ((response: string) => response);
    const response = question.response ? format(question.response).slice(0, 120) : "";
    return (
      <div className="chat-question chat-question-resolved">
        <span style={{ fontSize: "0.72rem", color: "var(--tm-muted)" }}>
          {outcome}
          {response ? `: ${response}` : ""}
          {resolvedMeta ? <> · {resolvedMeta}</> : null}
        </span>
      </div>
    );
  }
  return (
    <div className="chat-question">
      <div style={{ fontSize: "0.72rem", fontWeight: 600, color: "var(--tm-amber)", marginBottom: "0.25rem" }}>
        {title}
      </div>
      <div className="chat-question-body" style={{ fontSize: "0.85rem" }}>
        {renderText ? renderText(question.question) : <span style={{ whiteSpace: "pre-wrap" }}>{question.question}</span>}
      </div>
      {question.context ? (
        <div className="chat-question-context" style={{ fontSize: "0.78rem", color: "var(--tm-text-2)", marginTop: "0.25rem" }}>
          {renderText ? renderText(question.context) : <span style={{ whiteSpace: "pre-wrap" }}>{question.context}</span>}
        </div>
      ) : null}
      {hint}
      {actions}
      {error}
    </div>
  );
}
