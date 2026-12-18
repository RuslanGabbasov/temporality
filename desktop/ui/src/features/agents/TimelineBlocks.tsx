/**
 * Блоки ленты чата — тонкие обёртки над унифицированным рендером
 * @temporality/ui-core (эталон — веб): строка инструмента, лента событий и
 * карточка вопроса живут в пакете; здесь — «кожа» HITL (§10): варианты
 * ответа, свободный ввод, формы, согласование/отклонение/отсрочка и решение,
 * остающееся в истории. Примитивы решений — кнопки приложения.
 */

import { useState } from "react";

import type { TimelineNode, TimelineQuestionItem } from "@temporality/ui-core";
import { ChatEventFeed, ChatQuestionCard, describeDecisionResponse } from "@temporality/ui-core";

import type { HITLDecision, HITLDecisionKind } from "../../api/types";
import { Button, cx, Markdown, Select } from "../../design";
import { useLocale, type MessageKey } from "../../i18n";
import { decideRequest, deferRequest } from "../hitl/api";

/**
 * Лента событий между сообщениями — «группа работы» (§5.1): ход действий
 * сворачивается в одну сводку (состояние, число шагов), подробности — по
 * раскрытию. Текущая/последняя работа развёрнута, остальные — свёрнуты.
 */
export function EventFeed({
  nodes,
  elapsed,
  onCancelTool,
  defaultOpen,
}: {
  nodes: TimelineNode[];
  /** Секунды с предыдущего шага ленты (длительность шага). */
  elapsed?: ReadonlyMap<string, number>;
  onCancelTool?: (requestId: string) => void;
  /** Развёрнута ли группа по умолчанию (последняя/текущая работа). */
  defaultOpen?: boolean;
}) {
  const { t } = useLocale();
  const [open, setOpen] = useState(defaultOpen ?? false);
  const tools = nodes.flatMap((node) => (node.type === "tool" ? [node.item] : []));
  const running = tools.some((tool) => tool.state === "running");
  const failedCount = tools.filter(
    (tool) => tool.state === "failed" || tool.state === "blocked",
  ).length;
  const steps = nodes.reduce(
    (count, node) => count + (node.type === "activity" ? node.items.length : 1),
    0,
  );
  return (
    <div className="work-group">
      <button
        type="button"
        className="work-group__head"
        aria-expanded={open}
        onClick={() => setOpen((value) => !value)}
      >
        <span className={cx("work-group__mark", failedCount > 0 && "work-group__mark--failed")}>
          {running ? <span className="chat-tool-spin" aria-hidden="true" /> : failedCount > 0 ? "✕" : "✓"}
        </span>
        <span className="work-group__title">{t("agents.workRun")}</span>
        <span className="work-group__steps">({steps})</span>
        {failedCount > 0 && <span className="work-group__failed">{failedCount}</span>}
        <span className="work-group__chevron" aria-hidden="true">
          {open ? "▾" : "▸"}
        </span>
      </button>
      {open && (
        <ChatEventFeed
          nodes={nodes}
          elapsed={elapsed}
          onCancelTool={onCancelTool}
          toolLabels={{
            argumentsLabel: t("agents.toolArguments"),
            resultLabel: t("agents.toolResult"),
            errorLabel: t("agents.toolError"),
            blockedLabel: t("agents.toolBlockedShort"),
            stopLabel: t("agents.stopGeneration"),
            localLabel: t("agents.toolLocal"),
          }}
        />
      )}
    </div>
  );
}

/** Сколько ленточных групп активности в узлах (ряды activity/tool/delegation). */
export function countWorkRuns(nodes: readonly TimelineNode[]): number {
  let runs = 0;
  let inRun = false;
  for (const node of nodes) {
    const inFeed = node.type === "activity" || node.type === "tool" || node.type === "delegation";
    if (inFeed && !inRun) runs += 1;
    inRun = inFeed;
  }
  return runs;
}

/** Поле формы вопроса (ask_human: schema — подмножество JSON Schema, §10). */
interface FormField {
  name: string;
  type: string;
  enumValues?: string[];
  title?: string;
  required: boolean;
}

function formFields(schema: Record<string, unknown> | undefined): FormField[] {
  const properties = schema?.["properties"];
  if (properties === null || typeof properties !== "object") return [];
  const required = Array.isArray(schema?.["required"])
    ? (schema?.["required"] as unknown[]).filter((value): value is string => typeof value === "string")
    : [];
  return Object.entries(properties as Record<string, unknown>).map(([name, raw]) => {
    const spec = (raw ?? {}) as Record<string, unknown>;
    const enumValues = Array.isArray(spec["enum"])
      ? (spec["enum"] as unknown[]).filter((value): value is string => typeof value === "string")
      : undefined;
    return {
      name,
      type: typeof spec["type"] === "string" ? spec["type"] : "string",
      enumValues: enumValues !== undefined && enumValues.length > 0 ? enumValues : undefined,
      title: typeof spec["title"] === "string" ? spec["title"] : undefined,
      required: required.includes(name),
    };
  });
}

/**
 * Карточка вопроса HITL в контексте диалога (§10): один тип карточки для
 * вопроса, вариантов, формы и согласования. После ответа карточка остаётся
 * в истории и показывает принятое решение.
 */
export function QuestionBlock({ item }: { item: TimelineQuestionItem }) {
  const { t } = useLocale();
  const [comment, setComment] = useState("");
  const [text, setText] = useState("");
  const [form, setForm] = useState<Record<string, string>>({});
  const [decided, setDecided] = useState(false);

  const fields = formFields(item.schema);
  const hasForm = fields.length > 0;
  const formFilled = fields.every((field) => !field.required || (form[field.name] ?? "").trim() !== "");

  const sendDecision = (decision: HITLDecision): void => {
    setDecided(true);
    // Сервер — источник истины: состояние карточки придёт событием журнала.
    void decideRequest(decision);
    setComment("");
    setText("");
  };

  const answer = (response: string, values?: Record<string, unknown>): void => {
    sendDecision({
      request_id: item.id,
      decision: "approve",
      decided_by: "user",
      decided_at: new Date().toISOString(),
      response: response || undefined,
      values,
      comment: comment.trim() || undefined,
    });
  };

  const decide = (kind: HITLDecisionKind): void => {
    sendDecision({
      request_id: item.id,
      decision: kind,
      decided_by: "user",
      decided_at: new Date().toISOString(),
      comment: comment.trim() || undefined,
    });
  };

  const submitForm = (): void => {
    const values: Record<string, unknown> = {};
    for (const field of fields) {
      const raw = form[field.name] ?? "";
      if (field.type === "boolean") {
        values[field.name] = raw === "true";
      } else if (field.type === "number" || field.type === "integer") {
        if (raw.trim() !== "") values[field.name] = Number(raw);
      } else {
        values[field.name] = raw;
      }
    }
    answer("", values);
  };

  return (
    <ChatQuestionCard
      question={{ question: item.question, context: item.context, state: item.state, response: item.answer }}
      title={`❓ ${t("agents.questionLabel")}`}
      stateLabel={(state) => t(`hitlState.${state}` as MessageKey)}
      renderText={(text) => <Markdown content={text} />}
      hint={
        item.policy !== undefined ? (
          <details className="question-details">
            <summary>{t("agents.questionDetails")}</summary>
            <p className="muted">{item.policy}</p>
          </details>
        ) : undefined
      }
      renderResolved={(question) => (
        <div className="chat-question chat-question-resolved">
          <div className="question-resolved__text">
            <Markdown content={question.question} />
          </div>
          <div className="question-resolved__decision">
            ✓ {t(`hitlState.${question.state}` as MessageKey)}
            {question.response !== undefined && (
              <span>
                {": " + describeDecisionResponse(question.response, (key, vars) => t(key as MessageKey, vars))}
              </span>
            )}
          </div>
        </div>
      )}
      actions={
        item.state === "pending" ? (
          <div className="dialog-question__actions">
            {hasForm ? (
              <div className="question-form">
                {fields.map((field) => (
                  <label key={field.name} className="question-form__field">
                    <span>
                      {field.title ?? field.name}
                      {field.required && <span className="question-form__required"> *</span>}
                    </span>
                    {field.enumValues !== undefined ? (
                      <Select
                        value={form[field.name] ?? ""}
                        options={field.enumValues.map((value) => ({ value, label: value }))}
                        onValueChange={(value) => setForm((prev) => ({ ...prev, [field.name]: value }))}
                      />
                    ) : field.type === "boolean" ? (
                      <Select
                        value={form[field.name] ?? ""}
                        options={[
                          { value: "true", label: t("common.yes") },
                          { value: "false", label: t("common.no") },
                        ]}
                        onValueChange={(value) => setForm((prev) => ({ ...prev, [field.name]: value }))}
                      />
                    ) : (
                      <input
                        type={field.type === "number" || field.type === "integer" ? "number" : "text"}
                        value={form[field.name] ?? ""}
                        disabled={decided}
                        onChange={(event) => setForm((prev) => ({ ...prev, [field.name]: event.target.value }))}
                      />
                    )}
                  </label>
                ))}
                <Button size="sm" variant="primary" disabled={decided || !formFilled} onClick={submitForm}>
                  {t("agents.send")}
                </Button>
              </div>
            ) : (
              <>
                {item.options !== undefined && (
                  <div className="chip-row question-options">
                    {item.options.map((option, index) => (
                      <Button
                        key={option}
                        size="sm"
                        variant={index === 0 ? "primary" : "secondary"}
                        disabled={decided}
                        onClick={() => answer(option)}
                      >
                        {option}
                      </Button>
                    ))}
                  </div>
                )}
                <div className="question-free">
                  <input
                    type="text"
                    placeholder={t("hitl.commentPlaceholder")}
                    value={text}
                    disabled={decided}
                    onChange={(event) => setText(event.target.value)}
                    onKeyDown={(event) => {
                      if (event.key === "Enter" && text.trim() !== "") {
                        event.preventDefault();
                        answer(text.trim());
                      }
                    }}
                  />
                  {text.trim() !== "" && (
                    <Button size="sm" variant="primary" disabled={decided} onClick={() => answer(text.trim())}>
                      {t("agents.send")}
                    </Button>
                  )}
                </div>
                <textarea
                  className="composer__input question-comment"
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
              </>
            )}
          </div>
        ) : undefined
      }
    />
  );
}
