/**
 * Quick Panel — компактная поверхность быстрых действий (§19.6):
 * быстрый ввод задачи обычным текстом, счётчики агентов/решений,
 * переходы по разделам. Открывается по Cmd/Ctrl+K (command palette).
 */

import { useEffect, useMemo, useRef, useState } from "react";
import type { KeyboardEvent as ReactKeyboardEvent } from "react";

import type {
  AgentTask,
  Artifact,
  Goal,
  Project,
  ProjectRepository,
  Task,
  WorkSession,
} from "../api/types";
import { getDesktopClient } from "../api/client";
import { useActiveProject } from "./activeProject";
import type { BadgeTone } from "../design";
import { Badge, Button, Input, Tooltip, cx, moveSelection } from "../design";
import { formatDue, formatMinutes } from "../design/format";
import { FolderSuggest, folderTokenAtEnd } from "../shared";
import { useLocale } from "../i18n";
import { buildCreateTaskCmd, parseQuickTask } from "../features/myday/quickInput";
import { listWorkSessions, archiveWorkSession, updateWorkSession } from "../features/sessions/api";
import { loadPinnedSessionIds, togglePinnedSession } from "../features/sessions/sessionsModel";
import { listProjectRepositories } from "../features/repos/api";
import { loadArtifacts } from "../features/agents/api";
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
  /** Открыть результат (§13 «открыть результат»). */
  onOpenArtifact?: (artifactId: string) => void;
  /** Открыть раздел репозиториев (§13 «найти репозиторий»). */
  onOpenRepos?: () => void;
  /** Перейти к диалогу (§13 «перейти к диалогу»). */
  onOpenDialog?: (dialogId: string) => void;
  /** Открыть work item (§13 «найти work item»). */
  onOpenTask?: (taskId: string) => void;
  /** Перейти к конкретному репозиторию (§13 «найти репозиторий»). */
  onOpenRepository?: (repositoryId: string) => void;
  /** Сессия, открытая сейчас, — над ней выполняются действия (§13). */
  activeSessionId?: string;
  /** Состояние сессии изменилось из палитры (переименование, архив). */
  onSessionChanged?: () => void;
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

/** Совпадение по названию: пустой запрос означает «ничего не искали». */
function matchByTitle<T>(items: T[], needle: string, title: (item: T) => string): T[] {
  if (needle === "") return [];
  return items.filter((item) => title(item).toLowerCase().includes(needle));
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
  onOpenArtifact,
  onOpenRepos,
  onOpenDialog,
  onOpenTask,
  onOpenRepository,
  activeSessionId,
  onSessionChanged,
}: QuickPanelProps) {
  const [query, setQuery] = useState("");
  const [activeIndex, setActiveIndex] = useState(0);
  const [status, setStatus] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  // Сессии и очередь для команд палитры (§13): загружаются при открытии, а не
  // висят в памяти всё время работы приложения.
  const [sessions, setSessions] = useState<WorkSession[]>([]);
  // Остальное, что палитра умеет находить (§13): диалоги, work items,
  // репозитории и результаты агентов. Тот же принцип — читается при открытии.
  const [dialogs, setDialogs] = useState<AgentTask[]>([]);
  const [tasks, setTasks] = useState<Task[]>([]);
  const [repositories, setRepositories] = useState<ProjectRepository[]>([]);
  const [artifacts, setArtifacts] = useState<Artifact[]>([]);
  // Переименование сессии прямо в палитре (§13 «действия над сессией»):
  // включается командой, ввод становится новым названием.
  const [renaming, setRenaming] = useState<WorkSession | null>(null);
  const [pinnedIds, setPinnedIds] = useState<string[]>([]);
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

  // Открытие палитры всегда начинается с чистого листа — иначе в ней
  // остаётся прошлый поисковый запрос и режим переименования.
  useEffect(() => {
    if (!open) return;
    setQuery("");
    setActiveIndex(0);
    setStatus(null);
    setRenaming(null);
    setPinnedIds(loadPinnedSessionIds());
  }, [open]);

  // Всё, что палитра умеет находить (§13), читается при открытии и не
  // задерживает появление самой палитры: каждая часть независима и её
  // отсутствие не мешает остальным командам. Список проектов может
  // обновиться при открытой палитре — данные перечитаются, но ввод человека
  // это не трогает.
  useEffect(() => {
    if (!open) return;
    void listWorkSessions({ archived: false })
      .then((loaded) => setSessions(loaded))
      .catch(() => setSessions([]));
    void getDesktopClient()
      .invoke<Task[]>("list_tasks")
      .then((loaded) => setTasks(loaded ?? []))
      .catch(() => setTasks([]));
    void getDesktopClient()
      .invoke<AgentTask[]>("list_agent_tasks")
      .then((loaded) => setDialogs(loaded ?? []))
      .catch(() => setDialogs([]));
    void loadArtifacts()
      .then((loaded) => setArtifacts(loaded))
      .catch(() => setArtifacts([]));
    void Promise.all(
      projects.map((entry) => listProjectRepositories(entry.id).catch(() => [] as ProjectRepository[])),
    )
      .then((perProject) => setRepositories(perProject.flat()))
      .catch(() => setRepositories([]));
  }, [open, projects]);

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

  // --- Действия над текущей сессией (§13) ---------------------------------

  /** Перечитать список сессий после изменения из палитры. */
  const reloadSessions = async (): Promise<WorkSession[]> => {
    const loaded = await listWorkSessions({ archived: false }).catch(() => [] as WorkSession[]);
    setSessions(loaded);
    return loaded;
  };

  const renameSession = async (session: WorkSession, title: string) => {
    const next = title.trim();
    if (next === "" || busy) return;
    setBusy(true);
    try {
      await updateWorkSession({ id: session.id, title: next });
      setRenaming(null);
      setQuery("");
      setStatus(t("quick.sessionRenamed", { title: next }));
      await reloadSessions();
      onSessionChanged?.();
    } catch (err) {
      setStatus(err instanceof Error ? err.message : t("quick.sessionActionFailed"));
    } finally {
      setBusy(false);
    }
  };

  const togglePinSession = (session: WorkSession) => {
    const next = togglePinnedSession(session.id);
    setPinnedIds(next);
    setStatus(
      next.includes(session.id)
        ? t("quick.sessionPinned", { name: session.title })
        : t("quick.sessionUnpinned", { name: session.title }),
    );
  };

  const toggleArchiveSession = async (session: WorkSession) => {
    if (busy) return;
    const archived = session.archived_at === undefined;
    setBusy(true);
    try {
      await archiveWorkSession(session.id, archived);
      setStatus(
        archived
          ? t("quick.sessionArchived", { name: session.title })
          : t("quick.sessionUnarchived", { name: session.title }),
      );
      await reloadSessions();
      onSessionChanged?.();
    } catch (err) {
      setStatus(err instanceof Error ? err.message : t("quick.sessionActionFailed"));
    } finally {
      setBusy(false);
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
    const q = query.trim().toLowerCase();
    const needle = parsed.title.trim().toLowerCase();

    // Режим переименования (§13): в палитре остаётся ровно то, что сейчас
    // делает человек, — сохранить новое название или отменить.
    if (renaming !== null) {
      const title = query.trim();
      list.push({
        id: "rename-save",
        title: t("quick.saveSessionTitle", { title: title === "" ? renaming.title : title }),
        run: () => void renameSession(renaming, title),
      });
      list.push({
        id: "rename-cancel",
        title: t("common.cancel"),
        run: () => {
          setRenaming(null);
          setQuery("");
        },
      });
      return list;
    }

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

    // Поиск по работе (§13): диалоги, work items, репозитории и результаты
    // ищутся по названию. Пустой ввод не заливает палитру списками —
    // компактность важнее полноты (§12.5).
    if (q.length > 0) {
      if (onOpenDialog !== undefined) {
        for (const dialog of matchByTitle(dialogs, needle, (item) => item.title).slice(0, 5)) {
          list.push({
            id: `dialog-${dialog.id}`,
            title: t("quick.openDialog", { name: dialog.title }),
            run: () => {
              onOpenDialog(dialog.id);
              onClose();
            },
          });
        }
      }
      if (onOpenTask !== undefined) {
        for (const task of matchByTitle(tasks, needle, (item) => item.title).slice(0, 5)) {
          list.push({
            id: `task-${task.id}`,
            title: t("quick.openTask", { name: task.title }),
            hint: task.status,
            run: () => {
              onOpenTask(task.id);
              onClose();
            },
          });
        }
      }
      if (onOpenRepository !== undefined) {
        for (const repository of matchByTitle(repositories, needle, (item) => item.name).slice(0, 5)) {
          list.push({
            id: `repo-${repository.id}`,
            title: t("quick.openRepository", { name: repository.name }),
            hint: repository.default_branch,
            run: () => {
              onOpenRepository(repository.id);
              onClose();
            },
          });
        }
      }
      if (onOpenArtifact !== undefined) {
        for (const artifact of matchByTitle(artifacts, needle, (item) => item.title).slice(0, 5)) {
          list.push({
            id: `artifact-${artifact.id}`,
            title: t("quick.openArtifact", { name: artifact.title }),
            run: () => {
              onOpenArtifact(artifact.id);
              onClose();
            },
          });
        }
      }
    }

    // Действия над той сессией, в которой человек сейчас находится (§13):
    // переименовать, закрепить, архивировать — не уходя в отдельный экран.
    const current = sessions.find((session) => session.id === activeSessionId);
    if (current !== undefined) {
      const pinned = pinnedIds.includes(current.id);
      list.push({
        id: "session-rename",
        title: t("quick.renameSession", { name: current.title }),
        run: () => {
          setRenaming(current);
          setQuery(current.title);
          setActiveIndex(0);
        },
      });
      list.push({
        id: "session-pin",
        title: pinned
          ? t("quick.unpinSession", { name: current.title })
          : t("quick.pinSession", { name: current.title }),
        run: () => togglePinSession(current),
      });
      list.push({
        id: "session-archive",
        title:
          current.archived_at === undefined
            ? t("quick.archiveSession", { name: current.title })
            : t("quick.unarchiveSession", { name: current.title }),
        run: () => void toggleArchiveSession(current),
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
      for (const session of sessions.slice(0, 8)) {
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
    if (onOpenDialog !== undefined && q.length === 0) {
      for (const dialog of dialogs.slice(0, 4)) {
        list.push({
          id: `dialog-${dialog.id}`,
          title: t("quick.openDialog", { name: dialog.title }),
          run: () => {
            onOpenDialog(dialog.id);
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
    if (onOpenRepos !== undefined && q.length > 0) {
      list.push({
        id: "open-repos",
        title: t("quick.findRepository"),
        run: () => {
          onOpenRepos();
          onClose();
        },
      });
    }
    return list.filter((c) => c.id === "create-task" || q.length === 0 || c.title.toLowerCase().includes(q));
  }, [
    parsed,
    project,
    query,
    locale,
    sessions,
    dialogs,
    tasks,
    repositories,
    artifacts,
    waiting.items,
    counters.pendingDecisions,
    pinnedIds,
    renaming,
    activeSessionId,
    onNavigate,
    onClose,
    onNewDialog,
    onOpenActivity,
    onOpenSession,
    onOpenDialog,
    onOpenTask,
    onOpenRepository,
    onOpenArtifact,
    onOpenRepos,
  ]);

  if (!open) return null;

  const onKeyDown = (e: ReactKeyboardEvent) => {
    if (e.key === "Escape") {
      e.preventDefault();
      // Escape в режиме переименования возвращает к списку команд, а не
      // закрывает палитру целиком.
      if (renaming !== null) {
        setRenaming(null);
        setQuery("");
        return;
      }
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
            placeholder={
              renaming === null
                ? t("quick.placeholder")
                : t("quick.renamePlaceholder", { name: renaming.title })
            }
            aria-label={renaming === null ? t("quick.inputLabel") : t("quick.renameInputLabel")}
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

        {preview.length > 0 && renaming === null && (
          <div className="quick-panel-preview">
            {preview.map((chip) => (
              <Tooltip key={chip.key} label={chip.tooltip} placement="bottom">
                <Badge tone={chip.tone}>{chip.label}</Badge>
              </Tooltip>
            ))}
          </div>
        )}

        {renaming === null && (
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
        )}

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
