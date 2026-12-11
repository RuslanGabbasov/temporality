/**
 * Карточка задачи (§3.2): создание и редактирование в одной раскладке —
 * hero-заголовок, описание, плитки полей с «продуманным вводом» (оценка
 * длительностью «1ч 30м», дата словами «завтра»), workflow-кнопки статуса
 * (мгновенный PATCH) и свёрнутый блок «Дополнительно».
 */

import { lazy, Suspense, useEffect, useRef, useState } from "react";

import type {
  Agent,
  Person,
  RecurrenceRule,
  Task,
  UpdateTaskCommand,
} from "../../api/types";
import { Badge, Button, Modal, Select } from "../../design";
import { ConfirmDialog } from "../../shared";
import { useLocale, type MessageKey } from "../../i18n";
import { DateField, EstimateInput } from "./inputs";

/** Тяжёлый бандл markdown-редактора — только при открытии карточки. */
const DescriptionEditor = lazy(() =>
  import("./DescriptionEditor").then((module) => ({ default: module.DescriptionEditor })),
);

const PRIORITY_OPTIONS: Array<Task["priority"]> = ["low", "normal", "high", "critical"];
const STATUS_OPTIONS: Array<Task["status"]> = [
  "inbox",
  "planned",
  "in_progress",
  "blocked",
  "delegated",
  "completed",
  "cancelled",
];
const FREQUENCY_KEYS: Record<string, MessageKey> = {
  daily: "myday.freqDaily",
  weekly: "myday.freqWeekly",
  monthly: "myday.freqMonthly",
};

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
   * серию, правило устанавливает/обновляет. Быстрые действия статуса тоже
   * идут через onSave немедленным PATCH.
   */
  onSave: (cmd: UpdateTaskCommand | null, recurrence: RecurrenceRule | null | undefined) => void;
  /** Удаление задачи (§3.2): вызывается после подтверждения. */
  onDelete?: (taskId: string) => void;
  /** Делегирование агенту с ожидаемым результатом (§3.2). */
  onDelegate: (taskId: string, agentId: string, instructions: string) => void;
  /** Отмена делегирования: задача возвращается владельцу. */
  onUndelegate: (taskId: string) => void;
}

/** Авто-рост заголовка по содержимому (hero-поле веб-карточки). */
function autoGrow(el: HTMLTextAreaElement): void {
  el.style.height = "auto";
  el.style.height = `${el.scrollHeight}px`;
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
  const [moreOpen, setMoreOpen] = useState(false);
  const [title, setTitle] = useState("");
  const [description, setDescription] = useState("");
  const [priority, setPriority] = useState<Task["priority"]>("normal");
  const [status, setStatus] = useState<Task["status"]>("inbox");
  const [estimateMinutes, setEstimateMinutes] = useState<number | undefined>(undefined);
  const [dueAt, setDueAt] = useState<string | undefined>(undefined);
  const [scheduledAt, setScheduledAt] = useState<string | undefined>(undefined);
  const [frequency, setFrequency] = useState("");
  const [interval, setInterval] = useState("1");
  const [delegateAgent, setDelegateAgent] = useState("");
  const [instructions, setInstructions] = useState("");
  const [handOffUser, setHandOffUser] = useState("");
  const titleRef = useRef<HTMLTextAreaElement | null>(null);

  // Синхронизация по смене задачи: правки пользователя не перетираются
  // внешними обновлениями task (та же философия, что у DateInput веба).
  useEffect(() => {
    if (task === null) return;
    setTitle(task.title);
    setDescription(task.description ?? "");
    setPriority(task.priority);
    setStatus(task.status);
    setEstimateMinutes(task.estimate_minutes);
    setDueAt(task.due_at);
    setScheduledAt(task.scheduled_at);
    setFrequency(task.recurrence?.frequency ?? "");
    setInterval(String(task.recurrence?.interval ?? 1));
    setDelegateAgent(agents[0]?.id ?? "");
    setInstructions("");
    setHandOffUser(users[0]?.id ?? "");
    if (titleRef.current !== null) autoGrow(titleRef.current);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [task?.id]);

  if (task === null) return null;

  const submit = () => {
    const cmd: UpdateTaskCommand = { task_id: task.id };
    const trimmed = title.trim();
    if (trimmed !== "" && trimmed !== task.title) cmd.title = trimmed;
    if (description.trim() !== (task.description ?? "")) cmd.description = description.trim();
    if (priority !== task.priority) cmd.priority = priority;
    if (status !== task.status) cmd.status = status;
    if (estimateMinutes !== task.estimate_minutes && estimateMinutes !== undefined) {
      cmd.estimate_minutes = estimateMinutes;
    }
    if (dueAt !== task.due_at) {
      if (dueAt !== undefined) cmd.due_at = dueAt;
      else cmd.clear_due_at = true;
    }
    if (scheduledAt !== task.scheduled_at) {
      if (scheduledAt !== undefined) cmd.scheduled_at = scheduledAt;
      else cmd.clear_scheduled_at = true;
    }
    const nextRule = buildRecurrenceRule(frequency, interval);
    const recurrenceChanged =
      (nextRule?.frequency ?? "") !== (task.recurrence?.frequency ?? "") ||
      (nextRule?.interval ?? 1) !== (task.recurrence?.interval ?? 1);
    onSave(Object.keys(cmd).length > 1 ? cmd : null, recurrenceChanged ? nextRule : undefined);
    onClose();
  };

  // Workflow-кнопки статуса (§3.2): мгновенный PATCH, как в веб-карточке.
  const quickStatus = (next: Task["status"]): void => {
    if (next === status) return;
    setStatus(next);
    onSave({ task_id: task.id, status: next }, undefined);
  };
  const workflow: Array<{ key: MessageKey; status: Task["status"]; primary?: boolean }> = [];
  if (task.status === "inbox" || task.status === "planned" || task.status === "blocked") {
    workflow.push({
      key: task.status === "blocked" ? "myday.resumeWork" : "myday.startWork",
      status: "in_progress",
      primary: true,
    });
  } else if (task.status === "in_progress") {
    workflow.push({ key: "myday.pauseWork", status: "planned" });
    workflow.push({ key: "myday.blockWork", status: "blocked" });
    workflow.push({ key: "myday.finishWork", status: "completed", primary: true });
  }

  return (
    <>
    <Modal
      open
      size="lg"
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
          {workflow.map((action) => (
            <Button
              key={action.key}
              variant="secondary"
              onClick={() => quickStatus(action.status)}
            >
              {t(action.key)}
            </Button>
          ))}
          <Button
            variant="secondary"
            onClick={() => {
              setMoreOpen(true);
            }}
          >
            {t("myday.delegate")}
          </Button>
          <Button variant="primary" onClick={submit} disabled={title.trim() === ""}>
            {t("common.save")}
          </Button>
        </>
      }
    >
      <div className="task-edit">
        <div className="task-edit__hero">
          <textarea
            ref={titleRef}
            className="task-edit__title"
            rows={1}
            value={title}
            placeholder={t("myday.titlePh")}
            onChange={(event) => {
              setTitle(event.target.value);
              autoGrow(event.target);
            }}
            onKeyDown={(event) => {
              if (event.key === "Enter") {
                event.preventDefault();
                submit();
              }
            }}
          />
          <Suspense fallback={null}>
            <DescriptionEditor
              key={task.id}
              markdown={description}
              onChange={setDescription}
              placeholder={t("myday.descriptionPh")}
            />
          </Suspense>
        </div>

        <div className="task-edit__tiles">
          <div className="task-edit__tile">
            <span className="task-edit__tile-title">{t("myday.tileDeadline")}</span>
            <DateField label={t("myday.fieldDue")} value={dueAt} onCommit={setDueAt} />
            <div className="task-edit__inline">
              <EstimateInput value={estimateMinutes} onCommit={setEstimateMinutes} />
              <Select
                label={t("common.priority")}
                value={priority}
                options={PRIORITY_OPTIONS.map((value) => ({ value, label: t(`priority.${value}`) }))}
                onValueChange={(value) => setPriority(value as Task["priority"])}
              />
            </div>
          </div>
          <div className="task-edit__tile">
            <span className="task-edit__tile-title">{t("myday.tileStatus")}</span>
            <Select
              label={t("agents.statusLabel")}
              value={status}
              options={STATUS_OPTIONS.map((value) => ({ value, label: t(`taskStatus.${value}`) }))}
              onValueChange={(value) => setStatus(value as Task["status"])}
            />
            <div className="task-edit__inline">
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
                <Select
                  label={t("myday.recurrenceInterval")}
                  value={interval}
                  options={["1", "2", "3", "4"].map((value) => ({ value, label: value }))}
                  onValueChange={setInterval}
                />
              )}
            </div>
          </div>
        </div>

        <details
          className="task-edit__more"
          open={moreOpen}
          onToggle={(event) => setMoreOpen(event.currentTarget.open)}
        >
          <summary>
            {t("myday.moreDetails")} <span className="muted">{t("myday.moreHint")}</span>
          </summary>

          <div className="task-edit__tiles">
            <div className="task-edit__tile">
              <span className="task-edit__tile-title">{t("myday.fieldScheduled")}</span>
              <DateField label={t("myday.fieldScheduled")} value={scheduledAt} onCommit={setScheduledAt} />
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
                <label className="field-tile">
                  <span className="field-tile__label">{t("myday.expectedResult")}</span>
                  <div className="field-tile__control">
                    <input
                      value={instructions}
                      onChange={(event) => setInstructions(event.target.value)}
                    />
                  </div>
                </label>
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
        </details>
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
