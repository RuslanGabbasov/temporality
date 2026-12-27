/**
 * Quick Panel — компактная поверхность быстрых действий (§19.6):
 * быстрый ввод задачи обычным текстом, счётчики агентов/решений,
 * переходы по разделам. Открывается по Cmd/Ctrl+K (command palette).
 */

import { useEffect, useMemo, useRef, useState } from "react";
import type { KeyboardEvent as ReactKeyboardEvent } from "react";

import type { Goal, Project, Task, WorkSession } from "../api/types";
import { getDesktopClient } from "../api/client";
import { useActiveProject } from "./activeProject";
import type { BadgeTone } from "../design";
import { Badge, Button, Input, Tooltip, cx, moveSelection } from "../design";
import { formatDue, formatMinutes } from "../design/format";
import { FolderSuggest, folderTokenAtEnd } from "../shared";
import { useLocale } from "../i18n";
import { buildCreateTaskCmd, parseQuickTask } from "../features/myday/quickInput";
import { listWorkSessions } from "../features/sessions/api";
import { useWaitingState } from "../features/hitl/store";
import type { RouteId } from "./routes";
import { ROUTES } from "./routes";

export interface QuickPanelCounters {
  activeAgents: number;
  pendingDecisions: number;
  unreadNotifications: number;
}

export interface QuickPanelProps {
  open: boolean;
  onClose: () => void;
  onNavigate: (route: RouteId) => void;
  counters: QuickPanelCounters;
  projects: Project[];
  onTaskCreated: (task: Task) => void;
  /** Открыть рабочую сессию (§13 «открыть сессию»). */
  onOpenSession?: (sessionId: string) => void;
  /** Начать новый диалог (§13). */
  onNewDialog?: () => void;
  /** Открыть запрос из очереди (§13 «открыть запрос из очереди»). */
  onOpenActivity?: () => void;
}

interface Command {
  id: string;
  title: string;
  hint?: string;
  run: () => void;
}

interface PreviewChip {
  key: string;
  label: string;
  tooltip: string;
  tone: BadgeTone;
}

export function QuickPanel({
  open,
  onClose,
  onNavigate,
  counters,
  projects,
  onTaskCreated,
  onOpenSession,
  onNewDialog,
  onOpenActivity,
}: QuickPanelProps) {
  const [query, setQuery] = useState("");
  const [activeIndex, setActiveIndex] = useState(0);
  const [status, setStatus] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  // Сессии и очередь для команд палитры (§13): загружаются при открытии, а не
  // висят в памяти всё время работы приложения.
  const [sessions, setSessions] = useState<WorkSession[]>([]);
  const waiting = useWaitingState();
  const lastCreate = useRef<{ title: string; at: number } | null>(null);
  const { locale, t } = useLocale();
  const { projectId: activeProjectId } = useActiveProject();

  const parsed = useMemo(() => parseQuickTask(query), [query]);
  const projectTag = parsed.projectTag;
  const project = useMemo(
    () => projects.find((p) => p.name.toLowerCase() === projectTag),
    [projects, projectTag],
  );

  useEffect(() => {
    if (!open) return;
    setQuery("");
    setActiveIndex(0);
    setStatus(null);
    // Список сессий для команд «открыть сессию» (§13): читаем при открытии.
    void listWorkSessions({ archived: false })
      .then((loaded) => setSessions(loaded))
      .catch(() => setSessions([]));
  }, [open]);

  const createTask = async () => {
    const title = parsed.title.trim();
    if (title.length === 0 || busy) return;
    // Повторный Enter с тем же текстом — не плодим дубликаты (§3.2): без
    // связи каждый повтор уходил в offline-очередь отдельной задачей.
    const now = Date.now();
    if (
      lastCreate.current !== null &&
      lastCreate.current.title === title &&
      now - lastCreate.current.at < 10_000
    ) {
      setStatus(t("quick.duplicate"));
      return;
    }
    lastCreate.current = { title, at: now };
    setBusy(true);
    const cmd = buildCreateTaskCmd(parsed, project?.id ?? activeProjectId);
    try {
      const task = await getDesktopClient().invoke<Task>("create_task", { cmd });
      if (parsed.priority !== undefined && parsed.priority !== "normal") {
        await getDesktopClient().invoke("update_task", {
          cmd: { task_id: task.id, priority: parsed.priority },
        });
      }
      onTaskCreated(task);
      setQuery("");
      setStatus(t("quick.created", { title: task.title }));
    } catch (err) {
      setStatus(err instanceof Error ? err.message : t("quick.createFailed"));
    } finally {
      setBusy(false);
    }
  };

  // Цель — сага проекта (Goal ↔ Saga): нужен проект, #тег выбирает его.
  const createGoal = async () => {
    const title = parsed.title.trim();
    if (title.length === 0) return;
    if (project === undefined) {
      setStatus(t("quick.goalNeedsProject"));
      return;
    }
    try {
      const goal = await getDesktopClient().invoke<Goal>("create_goal", {
        cmd: { title, workspace_id: project.id },
      });
      setQuery("");
      setStatus(t("quick.goalCreated", { title: goal.title }));
    } catch (err) {
      setStatus(err instanceof Error ? err.message : t("quick.createFailed"));
    }
  };

  const preview: PreviewChip[] = useMemo(() => {
    const chips: PreviewChip[] = [];
    if (parsed.dueAt !== undefined) {
      chips.push({ key: "due", label: formatDue(parsed.dueAt), tooltip: t("quick.chipDeadline"), tone: "accent" });
    }
    if (project) {
      chips.push({ key: "project", label: `#${project.name}`, tooltip: t("quick.chipProject"), tone: "info" });
    } else if (projectTag !== undefined) {
      chips.push({
        key: "project",
        label: `#${projectTag}?`,
        tooltip: t("quick.chipUnknownProject"),
        tone: "warning",
      });
    }
    if (parsed.priority !== undefined) {
      chips.push({ key: "priority", label: parsed.priority, tooltip: t("quick.chipPriority"), tone: "neutral" });
    }
    if (parsed.estimateMinutes !== undefined) {
      chips.push({
        key: "estimate",
        label: formatMinutes(parsed.estimateMinutes),
        tooltip: t("quick.chipEstimate"),
        tone: "neutral",
      });
    }
    if (parsed.folder !== undefined) {
      chips.push({
        key: "folder",
        label: `@folder:${parsed.folder}`,
        tooltip: t("quick.chipFolder"),
        tone: "info",
      });
    }
    return chips;
  }, [parsed, project, projectTag, locale]);

  const commands: Command[] = useMemo(() => {
    const list: Command[] = [];
    if (parsed.title.trim().length > 0) {
      list.push({
        id: "create-task",
        title: t("quick.createTask", { title: parsed.title.trim() }),
        hint:
          [parsed.dueAt ? formatDue(parsed.dueAt) : "", project ? `#${project.name}` : ""]
            .filter(Boolean)
            .join(" · ") || undefined,
        run: () => void createTask(),
      });
      list.push({
        id: "create-goal",
        title: t("quick.createGoal", { title: parsed.title.trim() }),
        hint: project ? `#${project.name}` : t("quick.goalNeedsProject"),
        run: () => void createGoal(),
      });
    }
    for (const route of ROUTES) {
      list.push({
        id: `go-${route.id}`,
        title: t("quick.goTo", { name: t(route.titleKey) }),
        hint: route.shortcut,
        run: () => {
          onNavigate(route.id);
          onClose();
        },
      });
    }
    // Команды §13: новый диалог, открытие запроса из очереди и открытие сессии
    // по названию — палитра должна уметь довести до работы, а не только до
    // раздела.
    if (onNewDialog !== undefined) {
      list.push({
        id: "new-dialog",
        title: t("quick.newDialog"),
        run: () => {
          onNewDialog();
          onClose();
        },
      });
    }
    if (onOpenActivity !== undefined) {
      list.push({
        id: "open-activity",
        title: t("quick.openActivity"),
        hint: counters.pendingDecisions > 0 ? String(counters.pendingDecisions) : undefined,
        run: () => {
          onOpenActivity();
          onClose();
        },
      });
    }
    if (onOpenSession !== undefined) {
      for (const session of sessions) {
        list.push({
          id: `session-${session.id}`,
          title: t("quick.openSession", { name: session.title }),
          run: () => {
            onOpenSession(session.id);
            onClose();
          },
        });
      }
    }
    if (onOpenActivity !== undefined) {
      for (const item of waiting.items.filter((entry) => !entry.resolved).slice(0, 5)) {
        list.push({
          id: `request-${item.id}`,
          title: t("quick.openRequest", { title: item.title }),
          run: () => {
            onOpenActivity();
            onClose();
          },
        });
      }
    }
    const q = query.trim().toLowerCase();
    return list.filter((c) => c.id === "create-task" || q.length === 0 || c.title.toLowerCase().includes(q));
  }, [parsed, project, query, onNavigate, onClose, locale, sessions, waiting.items, counters.pendingDecisions, onNewDialog, onOpenActivity, onOpenSession]);

  if (!open) return null;

  const onKeyDown = (e: ReactKeyboardEvent) => {
    if (e.key === "Escape") {
      e.preventDefault();
      onClose();
      return;
    }
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      setActiveIndex((current) =>
        moveSelection(current, commands.length, e.key === "ArrowDown" ? "down" : "up", true),
      );
      return;
    }
    if (e.key === "Enter") {
      e.preventDefault();
      const command = commands[Math.min(activeIndex, commands.length - 1)];
      if (command) command.run();
    }
  };

  return (
    <div
      className="modal-overlay quick-panel-overlay"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div
        className="quick-panel"
        role="dialog"
        aria-modal="true"
        aria-label={t("quick.panelName")}
        onKeyDown={onKeyDown}
      >
        <div className="quick-panel-input">
          <Input
            autoFocus
            value={query}
            onValueChange={(value) => {
              setQuery(value);
              setActiveIndex(0);
            }}
            placeholder={t("quick.placeholder")}
            aria-label={t("quick.inputLabel")}
          />
          {/* Подсказка пути `@folder:` (§20): каталоги домашней папки сразу,
              как в редакторе. */}
          <FolderSuggest
            text={query}
            onPick={(suggestion) => {
              const token = folderTokenAtEnd(query);
              if (token === null) return;
              setQuery(query.slice(0, token.start) + suggestion.insert);
              setActiveIndex(0);
            }}
          />
        </div>

        {preview.length > 0 && (
          <div className="quick-panel-preview">
            {preview.map((chip) => (
              <Tooltip key={chip.key} label={chip.tooltip} placement="bottom">
                <Badge tone={chip.tone}>{chip.label}</Badge>
              </Tooltip>
            ))}
          </div>
        )}

        <div className="quick-panel-counters">
          <button
            type="button"
            className="counter"
            onClick={() => {
              onNavigate("agents");
              onClose();
            }}
          >
            <span className="counter-value">{counters.activeAgents}</span>
            <span className="counter-label">{t("quick.activeAgents")}</span>
          </button>
          <button
            type="button"
            className="counter"
            onClick={() => {
              onNavigate("activity");
              onClose();
            }}
          >
            <span className="counter-value">{counters.pendingDecisions}</span>
            <span className="counter-label">{t("quick.decisionsWaiting")}</span>
          </button>
          <button
            type="button"
            className="counter"
            onClick={() => {
              onNavigate("inbox");
              onClose();
            }}
          >
            <span className="counter-value">{counters.unreadNotifications}</span>
            <span className="counter-label">{t("quick.unreadNotifications")}</span>
          </button>
        </div>

        <div className="quick-panel-commands" role="listbox" aria-label={t("quick.commands")}>
          {commands.map((command, index) => (
            <div
              key={command.id}
              role="option"
              aria-selected={index === activeIndex}
              className={cx("quick-command", index === activeIndex && "quick-command--active")}
              onMouseEnter={() => setActiveIndex(index)}
              onClick={() => command.run()}
            >
              <span className="quick-command-title">{command.title}</span>
              {command.hint !== undefined && <span className="quick-command-hint">{command.hint}</span>}
            </div>
          ))}
          {commands.length === 0 && <div className="quick-command-empty">{t("quick.noCommands")}</div>}
        </div>

        <div className="quick-panel-footer">
          {status !== null && <span className="quick-panel-status">{status}</span>}
          <span className="quick-panel-keys">
            <kbd>↑</kbd> <kbd>↓</kbd> {t("quick.keysNavigate")} · <kbd>Enter</kbd> {t("quick.keysRun")} · <kbd>Esc</kbd> {t("quick.keysClose")}
          </span>
          <Button size="sm" variant="ghost" onClick={onClose}>
            {t("common.close")}
          </Button>
        </div>
      </div>
    </div>
  );
}
