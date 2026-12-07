/**
 * Редактор задачи: клик по строке задачи открывает форму (название, приоритет,
 * статус, оценка, срок, расписание). Отметка выполнения остаётся чекбоксом
 * строки; пустая дата очищает срок (clear_* в команде обновления).
 */

import { useEffect, useState } from "react";

import type { Task, UpdateTaskCommand } from "../../api/types";
import { Button, Input, Modal, Select } from "../../design";
import { useLocale } from "../../i18n";

const STATUS_OPTIONS: Task["status"][] = [
  "inbox",
  "planned",
  "in_progress",
  "blocked",
  "completed",
  "cancelled",
];

const PRIORITY_OPTIONS: Task["priority"][] = ["low", "normal", "high", "critical"];

function pad(value: number): string {
  return String(value).padStart(2, "0");
}

/** ISO → значение input datetime-local (локальное время). */
export function toLocalInput(iso?: string): string {
  if (!iso) return "";
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return "";
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`;
}

/** input datetime-local → ISO; пустое или некорректное — undefined. */
export function fromLocalInput(value: string): string | undefined {
  if (value.trim() === "") return undefined;
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? undefined : date.toISOString();
}

export interface TaskEditModalProps {
  task: Task | null;
  onClose: () => void;
  /** Отправка изменений: только различающиеся поля, даты можно очистить. */
  onSave: (cmd: UpdateTaskCommand) => void;
}

export function TaskEditModal({ task, onClose, onSave }: TaskEditModalProps) {
  const { t } = useLocale();
  const [title, setTitle] = useState("");
  const [priority, setPriority] = useState<Task["priority"]>("normal");
  const [status, setStatus] = useState<Task["status"]>("inbox");
  const [estimate, setEstimate] = useState("");
  const [due, setDue] = useState("");
  const [scheduled, setScheduled] = useState("");

  useEffect(() => {
    if (task === null) return;
    setTitle(task.title);
    setPriority(task.priority);
    setStatus(task.status);
    setEstimate(task.estimate_minutes !== undefined ? String(task.estimate_minutes) : "");
    setDue(toLocalInput(task.due_at));
    setScheduled(toLocalInput(task.scheduled_at));
  }, [task]);

  if (task === null) return null;

  const submit = () => {
    const cmd: UpdateTaskCommand = { task_id: task.id };
    const trimmed = title.trim();
    if (trimmed !== "" && trimmed !== task.title) cmd.title = trimmed;
    if (priority !== task.priority) cmd.priority = priority;
    if (status !== task.status) cmd.status = status;
    const estimateValue = Number.parseInt(estimate, 10);
    if (Number.isFinite(estimateValue) && estimateValue >= 0 && estimateValue !== task.estimate_minutes) {
      cmd.estimate_minutes = estimateValue;
    }
    if (due === "") {
      if (task.due_at !== undefined) cmd.clear_due_at = true;
    } else {
      const value = fromLocalInput(due);
      if (value !== undefined && value !== task.due_at) cmd.due_at = value;
    }
    if (scheduled === "") {
      if (task.scheduled_at !== undefined) cmd.clear_scheduled_at = true;
    } else {
      const value = fromLocalInput(scheduled);
      if (value !== undefined && value !== task.scheduled_at) cmd.scheduled_at = value;
    }
    onSave(cmd);
    onClose();
  };

  return (
    <Modal
      open
      title={t("myday.editTask")}
      onClose={onClose}
      footer={
        <>
          <Button variant="secondary" onClick={onClose}>
            {t("common.cancel")}
          </Button>
          <Button variant="primary" onClick={submit} disabled={title.trim() === ""}>
            {t("common.save")}
          </Button>
        </>
      }
    >
      <div className="task-edit">
        <Input label={t("common.title")} value={title} onValueChange={setTitle} />
        <div className="task-edit__row">
          <Select
            label={t("common.priority")}
            value={priority}
            options={PRIORITY_OPTIONS.map((value) => ({ value, label: t(`priority.${value}`) }))}
            onValueChange={(value) => setPriority(value as Task["priority"])}
          />
          <Select
            label={t("agents.statusLabel")}
            value={status}
            options={STATUS_OPTIONS.map((value) => ({ value, label: t(`taskStatus.${value}`) }))}
            onValueChange={(value) => setStatus(value as Task["status"])}
          />
        </div>
        <div className="task-edit__row">
          <Input
            label={t("myday.fieldEstimate")}
            type="number"
            min={0}
            value={estimate}
            onValueChange={setEstimate}
          />
          <Input
            label={t("myday.fieldDue")}
            type="datetime-local"
            value={due}
            onValueChange={setDue}
          />
          <Input
            label={t("myday.fieldScheduled")}
            type="datetime-local"
            value={scheduled}
            onValueChange={setScheduled}
          />
        </div>
      </div>
    </Modal>
  );
}
