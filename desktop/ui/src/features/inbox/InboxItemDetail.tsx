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

const PRIORITY_OPTIONS: Array<{ value: Priority; label: string }> = [
  { value: "low", label: "Low" },
  { value: "normal", label: "Normal" },
  { value: "high", label: "High" },
  { value: "critical", label: "Critical" },
];

const MODE_TITLES: Record<DetailMode, string> = {
  task: "Create task from inbox item",
  project: "Link to project",
  delegate: "Delegate to agent",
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
      setError("Task title is required — a task cannot be created without grounds.");
      return;
    }
    if (mode === "project" && form.projectId === "") {
      setError("Select a project to link the item.");
      return;
    }
    if (mode === "delegate" && form.agentId === "") {
      setError("Select an agent to delegate the task.");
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
            <Badge tone={item.state === "new" ? "accent" : "neutral"}>{item.state}</Badge>
          </span>
        }
      >
        {item.body !== undefined && <p className="inbox-detail-body">{item.body}</p>}
        {item.source_url !== undefined && (
          <a className="inbox-detail-link" href={item.source_url} target="_blank" rel="noreferrer">
            Open source
          </a>
        )}
        {item.extracted_task_id !== undefined && (
          <div className="inbox-detail-extracted">
            <Badge tone="success">linked task</Badge>
            <code>{item.extracted_task_id}</code>
          </div>
        )}
      </Card>

      <Card title="Supervisor suggestions" subtitle="Proposals only — nothing is applied automatically.">
        {hintGroups.length === 0 ? (
          <p className="inbox-muted">No suggestions for this item. Manual triage is always available.</p>
        ) : (
          <div className="hint-groups">
            {hintGroups.map((group) => (
              <div key={group.kind} className="hint-group">
                <div className="hint-group-label">{hintLabel(group.kind)}</div>
                <div className="hint-group-items">
                  {group.hints.map((hint, index) => (
                    <Tooltip
                      key={`${group.kind}-${index}`}
                      label={`Confidence ${hint.confidence !== undefined ? Math.round(hint.confidence * 100) + "%" : "n/a"}`}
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
                    A similar item exists — check before creating a duplicate task.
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
              Create task…
            </Button>
            <Button onClick={() => openModal("project")} disabled={busy}>
              Link to project…
            </Button>
            <Button onClick={() => openModal("delegate")} disabled={busy}>
              Delegate…
            </Button>
            <Button variant="ghost" onClick={onProcess} disabled={busy}>
              Mark processed
            </Button>
            <Button variant="ghost" onClick={onDismiss} disabled={busy}>
              Dismiss
            </Button>
          </>
        )}
        {!actionable && (
          <Button variant="ghost" onClick={onReopen} disabled={busy}>
            Restore to inbox
          </Button>
        )}
      </div>

      <Modal
        open={mode !== null}
        title={mode !== null ? MODE_TITLES[mode] : ""}
        onClose={() => setMode(null)}
        footer={
          <>
            <Button variant="ghost" onClick={() => setMode(null)}>
              Cancel
            </Button>
            <Button variant="primary" onClick={() => void submit()} disabled={busy}>
              {mode === "delegate" ? "Create and delegate" : mode === "project" ? "Create linked task" : "Create task"}
            </Button>
          </>
        }
      >
        <div className="triage-form">
          <div className="grounds">
            <div className="grounds-title">Grounds</div>
            <ul className="grounds-list">
              <li>
                Title — from {grounds.titleSource === "hint" ? "“obligation” suggestion" : "the item itself"}
              </li>
              <li>
                Deadline — {grounds.dueAt ? `from suggestion (${formatDayLabel(new Date(grounds.dueAt))})` : "none recognised"}
              </li>
              <li>Project — {grounds.projectId ? "from suggestion" : "not recognised"}</li>
              <li>
                Enough grounds: {hasSufficientGrounds(grounds) ? "yes" : "no — enter a title manually"}
              </li>
            </ul>
          </div>

          <Input
            label="Task title"
            value={form.title}
            onValueChange={(title) => formDispatch({ type: "set_title", title })}
          />
          <Input
            label="Due"
            type="datetime-local"
            value={form.dueAt}
            onValueChange={(dueAt) => formDispatch({ type: "set_due", dueAt })}
            hint="Recognised deadline is prefilled — edit freely."
          />
          <div className="triage-form-row">
            <Select
              label="Priority"
              value={form.priority}
              options={PRIORITY_OPTIONS}
              onValueChange={(priority) =>
                formDispatch({ type: "set_priority", priority: priority as Priority })
              }
            />
            <Select
              label="Project"
              value={form.projectId}
              options={[{ value: "", label: "— none —" }, ...projects.map((p) => ({ value: p.id, label: p.name }))]}
              onValueChange={(projectId) => formDispatch({ type: "set_project", projectId })}
            />
            <Select
              label="Delegate to agent"
              value={form.agentId}
              options={[{ value: "", label: "— no delegation —" }, ...agents.map((a) => ({ value: a.id, label: a.name }))]}
              onValueChange={(agentId) => formDispatch({ type: "set_agent", agentId })}
            />
          </div>
          {error !== null && <div className="field-error">{error}</div>}
        </div>
      </Modal>
    </div>
  );
}
