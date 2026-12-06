/**
 * Быстрый создание задачи обычным текстом (§3.2).
 * Оптимистичное обновление: задача появляется в списке немедленно,
 * серверное подтверждение заменяет временную копию.
 */

import { useMemo, useRef, useState } from "react";

import type { Project, Task } from "../../api/types";
import { getDesktopClient } from "../../api/client";
import { Input } from "../../design";
import { buildCreateTaskCmd, parseQuickTask } from "./quickInput";
import { ParsedChips } from "./ParsedChips";

export interface QuickAddProps {
  projects: Project[];
  /** Вызывается синхронно при отправке — мгновенная вставка в список. */
  onCreateStart: (task: Task) => void;
  onCreateSuccess: (tempId: string, task: Task) => void;
  onCreateError: (tempId: string) => void;
  autoFocus?: boolean;
}

function tempId(): string {
  return `tmp-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 6)}`;
}

export function QuickAdd({
  projects,
  onCreateStart,
  onCreateSuccess,
  onCreateError,
  autoFocus,
}: QuickAddProps) {
  const [value, setValue] = useState("");
  const [status, setStatus] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const statusTimer = useRef<number | undefined>(undefined);

  const parsed = useMemo(() => parseQuickTask(value), [value]);
  const project = parsed.projectTag
    ? projects.find((p) => p.name.toLowerCase() === parsed.projectTag)
    : undefined;

  const flash = (message: string) => {
    setStatus(message);
    globalThis.clearTimeout?.(statusTimer.current);
    statusTimer.current = globalThis.setTimeout?.(() => setStatus(null), 2500);
  };

  const submit = async () => {
    const title = parsed.title.trim();
    if (title.length === 0 || busy) return;

    const id = tempId();
    const at = new Date().toISOString();
    const optimistic: Task = {
      id,
      title,
      status: "inbox",
      priority: parsed.priority ?? "normal",
      due_at: parsed.dueAt,
      estimate_minutes: parsed.estimateMinutes,
      project_id: project?.id,
      workspace_ids: [],
      created_at: at,
      updated_at: at,
    };
    onCreateStart(optimistic);
    setValue("");
    setBusy(true);

    try {
      const cmd = buildCreateTaskCmd(parsed, project?.id);
      const task = await getDesktopClient().invoke<Task>("create_task", { cmd });
      onCreateSuccess(id, task);
      flash(`Created: ${task.title}`);
    } catch (err) {
      onCreateError(id);
      flash(err instanceof Error ? err.message : "Failed to create task");
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="quick-add">
      <Input
        autoFocus={autoFocus}
        value={value}
        onValueChange={setValue}
        placeholder="Add a task — “Send report tomorrow 15:00 #project !! ~30m”"
        aria-label="Quick task input"
        onKeyDown={(e) => {
          if (e.key === "Enter") {
            e.preventDefault();
            void submit();
          }
        }}
        hint={status ?? "Enter — create. Dates, #project, priority (!!), ~estimates are recognised."}
      />
      {parsed.tokens.length > 0 && <ParsedChips parsed={parsed} projects={projects} />}
    </div>
  );
}
