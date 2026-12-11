/**
 * Редактор задачи: клик по строке задачи открывает форму (название, приоритет,
 * статус, оценка, срок, расписание), правило повторяющейся задачи (§3.5) и
 * делегирование агенту (§3.2). Отметка выполнения остаётся чекбоксом строки;
 * пустая дата очищает срок (clear_* в команде обновления).
 */

import { useEffect, useState } from "react";

import type {
  Agent,
  Person,
  RecurrenceRule,
  Task,
  UpdateTaskCommand,
} from "../../api/types";
import { Badge, Button, Input, Modal, Select } from "../../design";
import { ConfirmDialog } from "../../shared";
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

const FREQUENCY_KEYS: Record<string, "myday.recurrenceDaily" | "myday.recurrenceWeekly" | "myday.recurrenceMonthly"> = {
  daily: "myday.recurrenceDaily",
  weekly: "myday.recurrenceWeekly",
  monthly: "myday.recurrenceMonthly",
};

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

/**
 * Правило повтора из формы: пустая частота — повтора нет; интервал меньше 1
 * нормализуется до 1 (как сервер).
 */
export function buildRecurrenceRule(frequency: string, interval: string): RecurrenceRule | null {
  if (frequency === "") return null;
  const parsed = Number.parseInt(interval, 10);
  return {
    frequency,
    interval: Number.isFinite(parsed) && parsed >= 1 ? parsed : 1,
    by_weekday: [],
  };
}

export interface TaskEditModalProps {
  task: Task | null;
  /** Каталог агентов: выбор исполнителя при делегировании. */
  agents: Agent[];
  /** Каталог людей: передача задачи человеку (§3.2). */
  users: Person[];
  onClose: () => void;
  /**
   * Сохранение: cmd — только различающиеся поля (null — полей нет);
   * recurrence — правило повтора: undefined не трогает, null останавливает
   * серию, правило устанавливает/обновляет.
   */
  onSave: (cmd: UpdateTaskCommand | null, recurrence: RecurrenceRule | null | undefined) => void;
  /** Удаление задачи (§3.2): вызывается после подтверждения. */
  onDelete?: (taskId: string) => void;
  /** Делегирование агенту с ожидаемым результатом (§3.2). */
  onDelegate: (taskId: string, agentId: string, instructions: string) => void;
  /** Отмена делегирования: задача возвращается владельцу. */
  onUndelegate: (taskId: string) => void;
}

export function TaskEditModal({
  task,
  agents,
  users,
  onClose,
  onSave,
  onDelete,
  onDelegate,
  onUndelegate,
}: TaskEditModalProps) {
  const { t } = useLocale();
  const [deleteOpen, setDeleteOpen] = useState(false);
  const [title, setTitle] = useState("");
  const [priority, setPriority] = useState<Task["priority"]>("normal");
  const [status, setStatus] = useState<Task["status"]>("inbox");
  const [estimate, setEstimate] = useState("");
  const [due, setDue] = useState("");
  const [scheduled, setScheduled] = useState("");
  const [frequency, setFrequency] = useState("");
  const [interval, setInterval] = useState("1");
  const [delegateAgent, setDelegateAgent] = useState("");
  const [instructions, setInstructions] = useState("");
  const [handOffUser, setHandOffUser] = useState("");

  useEffect(() => {
    if (task === null) return;
    setTitle(task.title);
    setPriority(task.priority);
    setStatus(task.status);
    setEstimate(task.estimate_minutes !== undefined ? String(task.estimate_minutes) : "");
    setDue(toLocalInput(task.due_at));
    setScheduled(toLocalInput(task.scheduled_at));
    setFrequency(task.recurrence?.frequency ?? "");
    setInterval(String(task.recurrence?.interval ?? 1));
    setDelegateAgent(agents[0]?.id ?? "");
    setInstructions("");
    setHandOffUser(users[0]?.id ?? "");
  }, [task, agents, users]);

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
    const nextRule = buildRecurrenceRule(frequency, interval);
    const recurrenceChanged =
      (nextRule?.frequency ?? "") !== (task.recurrence?.frequency ?? "") ||
      (nextRule?.interval ?? 1) !== (task.recurrence?.interval ?? 1);
    onSave(Object.keys(cmd).length > 1 ? cmd : null, recurrenceChanged ? nextRule : undefined);
    onClose();
  };

  return (
    <>
    <Modal
      open
      title={t("myday.editTask")}
      onClose={onClose}
      footer={
        <>
          {onDelete !== undefined && (
            <Button variant="danger" onClick={() => setDeleteOpen(true)}>
              {t("myday.deleteTask")}
            </Button>
          )}
          <span className="task-edit-modal__spacer" />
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

        <div className="task-edit__section">
          <div className="task-edit__row">
            <Select
              label={t("myday.recurrence")}
              value={frequency}
              options={[
                { value: "", label: t("myday.recurrenceNone") },
                ...Object.entries(FREQUENCY_KEYS).map(([value, key]) => ({ value, label: t(key) })),
              ]}
              onValueChange={setFrequency}
            />
            {frequency !== "" && (
              <Input
                label={t("myday.recurrenceInterval")}
                type="number"
                min={1}
                value={interval}
                onValueChange={setInterval}
              />
            )}
          </div>
        </div>

        <div className="task-edit__section">
          <span className="task-edit__title">{t("myday.delegation")}</span>
          {task.delegated_agent_id !== undefined ? (
            <>
              <p className="muted">
                <Badge tone="info">{t("taskStatus.delegated")}</Badge>{" "}
                {t("myday.delegatedTo", {
                  name: agents.find((agent) => agent.id === task.delegated_agent_id)?.name ?? task.delegated_agent_id,
                })}
              </p>
              <div>
                <Button
                  size="sm"
                  variant="secondary"
                  onClick={() => {
                    onUndelegate(task.id);
                    onClose();
                  }}
                >
                  {t("myday.undelegate")}
                </Button>
              </div>
            </>
          ) : (
            <div className="task-edit__row">
              <Select
                label={t("agents.dialogAgent")}
                value={delegateAgent}
                options={agents.map((agent) => ({ value: agent.id, label: agent.name }))}
                onValueChange={setDelegateAgent}
                disabled={agents.length === 0}
              />
              <Input
                label={t("myday.expectedResult")}
                value={instructions}
                onValueChange={setInstructions}
              />
              <Button
                size="sm"
                variant="secondary"
                disabled={delegateAgent === ""}
                onClick={() => {
                  onDelegate(task.id, delegateAgent, instructions.trim());
                  onClose();
                }}
              >
                {t("myday.delegate")}
              </Button>
            </div>
          )}
          <div className="task-edit__row">
            <Select
              label={t("myday.assigneeLabel")}
              value={handOffUser}
              options={users.map((user) => ({ value: user.id, label: user.display_name }))}
              onValueChange={setHandOffUser}
              disabled={users.length === 0}
            />
            <Button
              size="sm"
              variant="secondary"
              disabled={handOffUser === "" || handOffUser === task.assignee}
              onClick={() => {
                onSave({ task_id: task.id, assignee: handOffUser }, undefined);
                onClose();
              }}
            >
              {t("myday.handOff")}
            </Button>
          </div>
        </div>
      </div>
    </Modal>
      <ConfirmDialog
        open={deleteOpen}
        title={t("myday.deleteTask")}
        description={t("myday.deleteTaskConfirm")}
        onConfirm={() => {
          onDelete?.(task.id);
          onClose();
        }}
        onClose={() => setDeleteOpen(false)}
      />
    </>
  );
}
