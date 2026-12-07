/**
 * Карточка элемента Inbox: подсказки Supervisor (только предложения),
 * ручной разбор без LLM и действия с явным подтверждением оснований (§3.4).
 */

import { useMemo, useReducer, useState } from "react";

import type { Agent, InboxItem, Priority, Project } from "../../api/types";
import {
  Badge,
  Button,
  Card,
  Input,
  Modal,
  Select,
  Tooltip,
  formatDayLabel,
  formatTime,
} from "../../design";
import type { TriageForm } from "./triage";
import {
  deriveTaskGrounds,
  emptyTriageForm,
  formFromGrounds,
  groupHints,
  hasSufficientGrounds,
  hintLabel,
  sourceLabel,
  triageFormReducer,
} from "./triage";
import { useLocale } from "../../i18n";
import type { MessageKey } from "../../i18n";
import "./inbox.css";

export type DetailMode = "task" | "project" | "delegate";

export interface InboxItemDetailProps {
  item: InboxItem;
  projects: Project[];
  agents: Agent[];
  busy?: boolean;
  /** Создать задачу из формы (и опционально делегировать), затем обработать элемент. */
  onCreateTask: (form: TriageForm, mode: DetailMode) => Promise<void>;
  onProcess: () => void;
  onDismiss: () => void;
  onReopen: () => void;
}

const PRIORITY_VALUES: Priority[] = ["low", "normal", "high", "critical"];

const MODE_TITLES: Record<DetailMode, MessageKey> = {
  task: "inbox.createTaskTitle",
  project: "inbox.linkToProject",
  delegate: "inbox.delegateToAgent",
};

export function InboxItemDetail({
  item,
  projects,
  agents,
  busy,
  onCreateTask,
  onProcess,
  onDismiss,
  onReopen,
}: InboxItemDetailProps) {
  const { t } = useLocale();
  const [mode, setMode] = useState<DetailMode | null>(null);
  const [error, setError] = useState<string | null>(null);

  const grounds = useMemo(() => deriveTaskGrounds(item), [item]);
  const hintGroups = useMemo(() => groupHints(item.triage_hints), [item.triage_hints]);

  const [form, formDispatch] = useReducer(
    triageFormReducer,
    emptyTriageForm,
  );

  const openModal = (nextMode: DetailMode) => {
    const initial: TriageForm = formFromGrounds(grounds);
    formDispatch({ type: "reset", form: initial });
    setError(null);
    setMode(nextMode);
  };

  const submit = async () => {
    if (mode === null) return;
    if (form.title.trim().length === 0) {
      setError(t("inbox.errTitleRequired"));
      return;
    }
    if (mode === "project" && form.projectId === "") {
      setError(t("inbox.errSelectProject"));
      return;
    }
    if (mode === "delegate" && form.agentId === "") {
      setError(t("inbox.errSelectAgent"));
      return;
    }
    setError(null);
    await onCreateTask(form, mode);
    setMode(null);
  };

  const received = new Date(item.received_at);
  const actionable = item.state === "new" || item.state === "triaging";

  return (
    <div className="inbox-detail">
      <Card
        title={item.title}
        subtitle={
          <span className="inbox-detail-source">
            <Badge tone="neutral">{sourceLabel(item.source)}</Badge>
            <span>
              {formatDayLabel(received)} · {formatTime(received)}
            </span>
            <Badge tone={item.state === "new" ? "accent" : "neutral"}>{t(`inboxState.${item.state}`)}</Badge>
          </span>
        }
      >
        {item.body !== undefined && <p className="inbox-detail-body">{item.body}</p>}
        {item.source_url !== undefined && (
          <a className="inbox-detail-link" href={item.source_url} target="_blank" rel="noreferrer">
            {t("inbox.openSource")}
          </a>
        )}
        {item.extracted_task_id !== undefined && (
          <div className="inbox-detail-extracted">
            <Badge tone="success">{t("inbox.linkedTask")}</Badge>
            <code>{item.extracted_task_id}</code>
          </div>
        )}
      </Card>

      <Card title={t("inbox.supervisorSuggestions")} subtitle={t("inbox.proposalsOnly")}>
        {hintGroups.length === 0 ? (
          <p className="inbox-muted">{t("inbox.noSuggestions")}</p>
        ) : (
          <div className="hint-groups">
            {hintGroups.map((group) => (
              <div key={group.kind} className="hint-group">
                <div className="hint-group-label">{hintLabel(group.kind)}</div>
                <div className="hint-group-items">
                  {group.hints.map((hint, index) => (
                    <Tooltip
                      key={`${group.kind}-${index}`}
                      label={t("inbox.confidence", { value: hint.confidence !== undefined ? Math.round(hint.confidence * 100) + "%" : t("inbox.confidenceNA") })}
                    >
                      <Badge
                        tone={
                          group.kind === "duplicate"
                            ? "warning"
                            : group.kind === "obligation" || group.kind === "deadline"
                              ? "accent"
                              : "neutral"
                        }
                      >
                        {hint.value}
                      </Badge>
                    </Tooltip>
                  ))}
                </div>
                {group.kind === "duplicate" && (
                  <div className="inbox-muted">
                    {t("inbox.duplicateWarning")}
                  </div>
                )}
              </div>
            ))}
          </div>
        )}
      </Card>

      <div className="inbox-actions">
        {actionable && (
          <>
            <Button variant="primary" onClick={() => openModal("task")} disabled={busy}>
              {t("inbox.createTask")}
            </Button>
            <Button onClick={() => openModal("project")} disabled={busy}>
              {t("inbox.linkToProjectShort")}
            </Button>
            <Button onClick={() => openModal("delegate")} disabled={busy}>
              {t("inbox.delegateShort")}
            </Button>
            <Button variant="ghost" onClick={onProcess} disabled={busy}>
              {t("inbox.markProcessed")}
            </Button>
            <Button variant="ghost" onClick={onDismiss} disabled={busy}>
              {t("inbox.dismiss")}
            </Button>
          </>
        )}
        {!actionable && (
          <Button variant="ghost" onClick={onReopen} disabled={busy}>
            {t("inbox.restore")}
          </Button>
        )}
      </div>

      <Modal
        open={mode !== null}
        title={mode !== null ? t(MODE_TITLES[mode]) : ""}
        onClose={() => setMode(null)}
        footer={
          <>
            <Button variant="ghost" onClick={() => setMode(null)}>
              {t("common.cancel")}
            </Button>
            <Button variant="primary" onClick={() => void submit()} disabled={busy}>
              {mode === "delegate" ? t("inbox.createAndDelegate") : mode === "project" ? t("inbox.createLinked") : t("inbox.createTaskConfirm")}
            </Button>
          </>
        }
      >
        <div className="triage-form">
          <div className="grounds">
            <div className="grounds-title">{t("inbox.grounds")}</div>
            <ul className="grounds-list">
              <li>
                {t("inbox.groundsTitle", { source: grounds.titleSource === "hint" ? t("inbox.groundsFromHint") : t("inbox.groundsFromItem") })}
              </li>
              <li>
                {t("inbox.groundsDeadline", { source: grounds.dueAt ? t("inbox.groundsDueFromSuggestion", { date: formatDayLabel(new Date(grounds.dueAt)) }) : t("inbox.groundsDueNone") })}
              </li>
              <li>{t("inbox.groundsProjectLine", { source: grounds.projectId ? t("inbox.groundsFromSuggestion") : t("inbox.groundsNotRecognised") })}</li>
              <li>
                {t("inbox.groundsEnough", { value: hasSufficientGrounds(grounds) ? t("inbox.yes") : t("inbox.groundsNo") })}
              </li>
            </ul>
          </div>

          <Input
            label={t("inbox.taskTitle")}
            value={form.title}
            onValueChange={(title) => formDispatch({ type: "set_title", title })}
          />
          <Input
            label={t("inbox.due")}
            type="datetime-local"
            value={form.dueAt}
            onValueChange={(dueAt) => formDispatch({ type: "set_due", dueAt })}
            hint={t("inbox.dueHint")}
          />
          <div className="triage-form-row">
            <Select
              label={t("common.priority")}
              value={form.priority}
              options={PRIORITY_VALUES.map((value) => ({ value, label: t(`priority.${value}`) }))}
              onValueChange={(priority) =>
                formDispatch({ type: "set_priority", priority: priority as Priority })
              }
            />
            <Select
              label={t("common.project")}
              value={form.projectId}
              options={[{ value: "", label: t("common.noneOption") }, ...projects.map((p) => ({ value: p.id, label: p.name }))]}
              onValueChange={(projectId) => formDispatch({ type: "set_project", projectId })}
            />
            <Select
              label={t("inbox.delegateToAgent")}
              value={form.agentId}
              options={[{ value: "", label: t("inbox.noDelegation") }, ...agents.map((a) => ({ value: a.id, label: a.name }))]}
              onValueChange={(agentId) => formDispatch({ type: "set_agent", agentId })}
            />
          </div>
          {error !== null && <div className="field-error">{error}</div>}
        </div>
      </Modal>
    </div>
  );
}
