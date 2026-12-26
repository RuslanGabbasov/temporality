/**
 * Быстрый создание задачи обычным текстом (§3.2).
 * Оптимистичное обновление: задача появляется в списке немедленно,
 * серверное подтверждение заменяет временную копию.
 */

import { useMemo, useRef, useState } from "react";

import type { Project, Task } from "../../api/types";
import { getDesktopClient } from "../../api/client";
import { useActiveProject } from "../../app/activeProject";
import { Input } from "../../design";
import { FolderSuggest, folderTokenAtEnd } from "../../shared";
import { buildCreateTaskCmd, parseQuickTask } from "./quickInput";
import { ParsedChips } from "./ParsedChips";
import { useLocale } from "../../i18n";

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
  const { t } = useLocale();
  const { projectId: activeProjectId } = useActiveProject();
  const [value, setValue] = useState("");
  const [status, setStatus] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const lastSubmit = useRef<{ title: string; at: number } | null>(null);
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
    // Повторный Enter с тем же текстом — не плодим дубликаты при потере связи.
    const now = Date.now();
    if (
      lastSubmit.current !== null &&
      lastSubmit.current.title === title &&
      now - lastSubmit.current.at < 10_000
    ) {
      flash(t("quick.duplicate"));
      return;
    }
    lastSubmit.current = { title, at: now };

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
      const cmd = buildCreateTaskCmd(parsed, project?.id ?? activeProjectId);
      const task = await getDesktopClient().invoke<Task>("create_task", { cmd });
      onCreateSuccess(id, task);
      flash(t("quick.created", { title: task.title }));
    } catch (err) {
      onCreateError(id);
      flash(err instanceof Error ? err.message : t("quick.createFailed"));
    } finally {
      setBusy(false);
    }
  };

  // Подсказка пути `@folder:` (§20): без неё рабочую папку в быстром вводе
  // никто не задаст — путь пришлось бы набирать целиком руками.
  const applyFolderSuggestion = (insert: string) => {
    const token = folderTokenAtEnd(value);
    if (token === null) return;
    setValue(value.slice(0, token.start) + insert);
  };

  return (
    <div className="quick-add">
      <div className="quick-add__field">
        <Input
          autoFocus={autoFocus}
          value={value}
          onValueChange={setValue}
          placeholder={t("quick.placeholder")}
          aria-label={t("quick.inputLabel")}
          onKeyDown={(e) => {
            if (e.key === "Enter") {
              e.preventDefault();
              void submit();
            }
          }}
          hint={status ?? t("quick.hint")}
        />
        <FolderSuggest text={value} onPick={(suggestion) => applyFolderSuggestion(suggestion.insert)} />
      </div>
      {parsed.tokens.length > 0 && <ParsedChips parsed={parsed} projects={projects} />}
    </div>
  );
}
