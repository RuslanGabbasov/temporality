/**
 * Mock-реализация DesktopClient: in-memory данные для разработки UI и тестов.
 * Поддерживает команды Tauri-командного слоя (задачи, inbox, календарь, агенты,
 * HITL, уведомления, виджеты Cockpit) и генерирует события протокола.
 *
 * Данные сеются относительно текущего дня, чтобы экран My Day был наполнен.
 * Команды, которых ещё нет в Rust-слое, реализованы здесь как mock-расширения
 * владельца файла (поведение согласовано с контрактами protocol::api).
 * `analyze_commitments` намеренно не замокан: UI падает на клиентское зеркало
 * Personal Supervisor, пока команда недоступна.
 */

import type {
  Agent,
  AgentRun,
  AgentTask,
  AppSettings,
  CalendarEvent,
  ClientMessage,
  DialogMessage,
  EventEnvelope,
  HITLRequestWithContext,
  InboxItem,
  Notification,
  NotificationSettings,
  PlanningSuggestion,
  Project,
  ProjectRepository,
  RepositoryCheckout,
  RepositoryProbe,
  SagaBrief,
  ServerMessage,
  SessionLink,
  SessionLinkKind,
  StartRunCommand,
  Task,
  TimeBlock,
  UserStateSnapshot,
  WidgetSpec,
  WidgetSuggestion,
  WorkSession,
} from "./types";
import { EVENT_ENVELOPE_VERSION } from "./types";
import type { DesktopClient, EventHandler } from "./client";

function now(): string {
  return new Date().toISOString();
}

function makeEvent(eventType: string, data: Record<string, unknown>): EventEnvelope {
  return {
    version: EVENT_ENVELOPE_VERSION,
    event_id: `evt-${Math.random().toString(36).slice(2, 10)}`,
    event_type: eventType,
    occurred_at: now(),
    source: { id: "mock" },
    context: {},
    data,
    evidence: [],
  };
}

/** Локальный момент сегодняшнего дня: h:m (и опциональный сдвиг в днях). */
function today(h: number, m = 0, dayOffset = 0): string {
  const d = new Date();
  d.setHours(h, m, 0, 0);
  d.setDate(d.getDate() + dayOffset);
  return d.toISOString();
}

/** Домашний каталог выдуманной машины мока — тот же, что отдаёт get_home_dir. */
const MOCK_HOME = "/Users/dev";

/**
 * Уникальный id сообщения мока.
 *
 * Раньше id собирался из Date.now(), и два сообщения, отправленные в одну
 * миллисекунду, получали один и тот же ключ: React честно предупреждал
 * «two children with the same key», а лента могла показать не то сообщение.
 * Счётчик снимает коллизию, не меняя вид id.
 */
let mockMessageSeq = 0;
function mockMessageId(): string {
  mockMessageSeq += 1;
  return `msg-${Date.now().toString(36)}-${mockMessageSeq.toString(36)}`;
}

/**
 * Путь, как его пишет человек, — в путь файловой системы: `~` и `$HOME`
 * раскрываются так же, как в оболочке. Повторяет localruntime::paths в
 * настоящем клиенте, чтобы dev-режим не расходился с приложением.
 */
function expandMockHome(raw: string): string {
  const trimmed = raw.trim();
  if (trimmed === "~" || trimmed === "$HOME") return MOCK_HOME;
  for (const prefix of ["~/", "$HOME/"]) {
    if (trimmed.startsWith(prefix)) return `${MOCK_HOME}/${trimmed.slice(prefix.length)}`;
  }
  return trimmed;
}

/**
 * Рабочий каталог сессии, которой принадлежит диалог, — для подписи в ответе
 * агента dev-режима. Диалог без каталога — работа на сервере, так и скажем.
 */
function folderFor(dialogId: string): string {
  if (dialogId === "") return "сервере";
  return "/Users/dev/Projects/backend";
}

/**
 * Ответы оболочки dev-режима на введённую строку.
 *
 * Настоящий PTY выполняет команду и печатает результат; здесь — короткие
 * предсказуемые ответы, чтобы в браузере без сервера терминал было видно
 * живым. Цвета настоящие: 256-цветный режим и truecolor, как у `ls --color`.
 */
function mockShellAnswer(command: string, cwd: string): string {
  if (command === "") return "";
  if (command === "ls") {
    return "\u001b[1;34mauth\u001b[0m  \u001b[1;34msrc\u001b[0m  README.md  \u001b[38;5;208mdeploy.sh\u001b[0m\r\n";
  }
  if (command === "git") {
    return "\u001b[32mизменено:   auth/session.ts\u001b[0m\r\n\u001b[31mудалено:    legacy/token.ts\u001b[0m\r\n\u001b[33mновый файл: auth/session.test.ts\u001b[0m\r\n";
  }
  if (command === "colors") {
    return "\u001b[31mкрасный\u001b[0m \u001b[32mзелёный\u001b[0m \u001b[33mжёлтый\u001b[0m \u001b[34mсиний\u001b[0m \u001b[35mпурпурный\u001b[0m \u001b[36mголубой\u001b[0m\r\n\u001b[1mжирный\u001b[0m \u001b[3mкурсив\u001b[0m \u001b[4mподчёркнутый\u001b[0m \u001b[7mинверсия\u001b[0m\r\n\u001b[38;5;196m256-цветный красный\u001b[0m \u001b[38;2;255;128;0mtruecolor оранжевый\u001b[0m\r\n";
  }
  if (command.startsWith("echo ")) return `${command.slice(5)}\r\n`;
  if (command === "pwd") return `${cwd}\r\n`;
  if (command === "help") return "Команды dev-оболочки: ls, git, colors, pwd, echo <текст>, clear\r\n";
  if (command === "clear") return "\u001b[2J\u001b[H";
  return `выполнено в ${cwd}: ${command}\r\n`;
}

export class MockDesktopClient implements DesktopClient {
  private handlers = new Set<EventHandler>();
  private snapshotHandlers = new Set<() => void>();
  private tasks: Task[] = [];
  private projects: Project[] = [];
  private repositories: ProjectRepository[] = [];
  private checkouts: RepositoryCheckout[] = [];
  private workSessions: WorkSession[] = [];
  private sagas: SagaBrief[] = [];
  /** Состояние offline-очереди в моке: его видно в индикаторе подключения. */
  private queuedMutations = 0;
  private rejectedMutations = 0;
  private agents: Agent[] = [];
  private inbox: InboxItem[] = [];
  private hitl: HITLRequestWithContext[] = [];
  private notifications: Notification[] = [];
  private notificationSettings: NotificationSettings = {
    do_not_disturb: false,
    min_native_class: "informational",
    per_origin: [["agent-1", true], ["email", false]],
  };
  private settings: AppSettings = {
    theme: "system",
    server_url: "http://localhost:8090",
    do_not_disturb: false,
    launch_at_login: true,
  };
  private widgets: WidgetSpec[] = [];
  private widgetSuggestions: WidgetSuggestion[] = [];
  private calendarEvents: CalendarEvent[] = [];
  private timeBlocks: TimeBlock[] = [];
  private planningSuggestions: PlanningSuggestion[] = [];
  private agentTasks: AgentTask[] = [];
  private agentRuns: AgentRun[] = [];
  private dialogs: Record<string, DialogMessage[]> = {};
  // Терминалы dev-режима: тот же контракт, что у настоящего PTY, но оболочка
  // имитируется — в браузере псевдотерминала не существует, и притворяться
  // настоящим он не должен.
  /** Что человек напечатал в терминалах — для тестов проводки клавиш. */
  private terminalInput: string[] = [];
  /** Незавершённая строка ввода каждого терминала: ввод копится до Enter. */
  private terminalLines: Record<string, string> = {};
  /** Размеры, до которых растянули терминалы: id → [cols, rows]. */
  private terminalSizes: Record<string, [number, number]> = {};
  private terminals: {
    id: string;
    session_id: string;
    cwd: string;
    shell: string;
    cols: number;
    rows: number;
    alive: boolean;
    scrollback: string;
  }[] = [];
  private terminalHandlers = new Set<(chunk: { terminal_id: string; chunk: string }) => void>();
  // Вход на сервер: dev-режим начинает без входа, чтобы форму входа можно было
  // пройти целиком, а не увидеть всегда «вы вошли».
  private auth: { auth_state: string; user_id?: string } = { auth_state: "unauthenticated" };
  private cursor = 0;

  constructor() {
    this.seed();
  }

  private seed(): void {
    const t = now();

    this.projects = [
      {
        id: "proj-reporting",
        name: "Reporting",
        description: "Quarterly and weekly reporting",
        task_ids: [],
        members: [],
        workspace_ids: [],
        agent_ids: ["agent-1"],
        artifact_ids: [],
        created_at: t,
        updated_at: t,
      },
      {
        id: "proj-relaunch",
        name: "Relaunch",
        outcome: "Ship the product relaunch",
        task_ids: [],
        members: [],
        workspace_ids: [],
        agent_ids: [],
        artifact_ids: [],
        created_at: t,
        updated_at: t,
      },
      {
        id: "proj-onboarding",
        name: "Onboarding",
        task_ids: [],
        members: [],
        workspace_ids: [],
        agent_ids: ["agent-2"],
        artifact_ids: [],
        created_at: t,
        updated_at: t,
      },
    ];

    this.agents = [
      { id: "agent-1", name: "Summarizer", description: "Meeting notes and digests", status: "idle" },
      { id: "agent-2", name: "Researcher", description: "Web research and comparisons", status: "running" },
      { id: "agent-3", name: "Scheduler", description: "Calendar hygiene", status: "idle" },
    ];

    // Репозитории проекта (§20): общие записи команды + локальные копии на
    // этой машине. У проекта их несколько — и это не один проект на репозиторий.
    this.repositories = [
      {
        id: "repo-backend",
        project_id: "proj-reporting",
        name: "backend",
        remote_url: "git@github.com:me/backend",
        default_branch: "main",
        created_by: "dev",
        created_at: t,
      },
      {
        id: "repo-frontend",
        project_id: "proj-reporting",
        name: "frontend",
        remote_url: "git@github.com:me/frontend.git",
        default_branch: "main",
        created_by: "dev",
        created_at: t,
      },
      {
        id: "repo-infra",
        project_id: "proj-onboarding",
        name: "infra",
        remote_url: "git@github.com:me/infra",
        default_branch: "main",
        created_by: "dev",
        created_at: t,
      },
    ];
    this.checkouts = [
      {
        repository_id: "repo-backend",
        path: "/Users/dev/Projects/backend",
        branch: "main",
        under_home: true,
        added_at: t,
      },
    ];
    this.sagas = [
      { saga_id: "saga-migration", title: "Миграция отчётности", goal: "Уйти от ручных сводок", running: 1 },
      { saga_id: "saga-digest", title: "Дайджесты по расписанию" },
    ];

    // Рабочие сессии (§12 этап 1): долговременные рабочие контексты.
    this.workSessions = [
      {
        id: "wsess-sync",
        title: "Переработка архитектуры синхронизации",
        description: "очередь изменений, повтор отправки, конфликты версий",
        project_id: "proj-reporting",
        saga_id: "saga-migration",
        last_change_summary: "Агент подготовил реализацию, ожидает проверки.",
        created_by: "dev",
        created_at: t,
        updated_at: t,
        last_activity_at: t,
        links: [
          { session_id: "wsess-sync", kind: "dialog", ref_id: "at-1", added_at: t },
          { session_id: "wsess-sync", kind: "dialog", ref_id: "at-2", added_at: t },
          { session_id: "wsess-sync", kind: "task", ref_id: "task-1", added_at: t },
          // Рабочая копия в сессии: её состояние Git проверяется при открытии (§4.2).
          { session_id: "wsess-sync", kind: "checkout", ref_id: "repo-backend", added_at: t },
        ],
      },
      {
        id: "wsess-defect",
        title: "Сложный дефект: падает сборка на стенде",
        description: "воспроизвести, найти причину, починить",
        created_by: "dev",
        created_at: t,
        updated_at: t,
        last_activity_at: t,
        links: [{ session_id: "wsess-defect", kind: "dialog", ref_id: "at-3", added_at: t }],
      },
      {
        // Сессия без диалогов: рабочее пространство предлагает начать (§3.3).
        id: "wsess-notes",
        title: "Разбор заметок по архитектуре",
        created_by: "dev",
        created_at: t,
        updated_at: t,
        last_activity_at: t,
        links: [],
      },
    ];

    this.tasks = [
      {
        id: "task-1",
        title: "Review Q4 planning draft",
        status: "planned",
        priority: "high",
        due_at: today(18),
        estimate_minutes: 45,
        project_id: "proj-reporting",
        workspace_ids: [],
        created_at: t,
        updated_at: t,
      },
      {
        id: "task-2",
        title: "Prepare meeting notes summary",
        status: "delegated",
        priority: "normal",
        workspace_ids: [],
        delegated_agent_id: "agent-1",
        delegated_agent_task_id: "at-1",
        created_at: t,
        updated_at: t,
      },
      {
        id: "task-3",
        title: "Pay hosting invoice",
        status: "planned",
        priority: "critical",
        due_at: today(12, 0, -1),
        estimate_minutes: 15,
        workspace_ids: [],
        created_at: t,
        updated_at: t,
      },
      {
        id: "task-4",
        title: "Draft launch announcement",
        status: "planned",
        priority: "normal",
        scheduled_at: today(15),
        estimate_minutes: 60,
        project_id: "proj-relaunch",
        workspace_ids: [],
        created_at: t,
        updated_at: t,
      },
      {
        id: "task-5",
        title: "Book dentist appointment",
        status: "inbox",
        priority: "low",
        workspace_ids: [],
        created_at: t,
        updated_at: t,
      },
      {
        id: "task-6",
        title: "Refine onboarding copy",
        status: "planned",
        priority: "normal",
        due_at: today(18, 0, 3),
        estimate_minutes: 30,
        project_id: "proj-onboarding",
        workspace_ids: [],
        created_at: t,
        updated_at: t,
      },
      {
        id: "task-7",
        title: "Update dependencies",
        status: "completed",
        priority: "normal",
        completed_at: today(11),
        workspace_ids: [],
        created_at: t,
        updated_at: today(11),
      },
      {
        id: "task-8",
        title: "Send weekly report",
        status: "completed",
        priority: "normal",
        completed_at: today(17, 0, -1),
        project_id: "proj-reporting",
        workspace_ids: [],
        created_at: t,
        updated_at: today(17, 0, -1),
      },
    ];

    this.calendarEvents = [
      {
        id: "ce-1",
        title: "Team sync",
        start: today(10),
        end: today(10, 30),
        all_day: false,
        calendar_id: "work",
        attendees: ["p-anna", "p-boris"],
        meeting_url: "https://meet.example.com/sync",
        recurring: true,
      },
      {
        id: "ce-2",
        title: "Design review",
        start: today(13, 30),
        end: today(14, 30),
        all_day: false,
        calendar_id: "work",
        attendees: ["p-anna"],
        location: "Room 2",
        recurring: false,
      },
      {
        id: "ce-3",
        title: "1:1 with Anna",
        start: today(17),
        end: today(17, 45),
        all_day: false,
        calendar_id: "work",
        attendees: ["p-anna"],
        recurring: false,
      },
    ];

    this.timeBlocks = [
      {
        id: "tb-1",
        title: "Deep work: Q4 draft",
        start: today(9),
        end: today(10, 30),
        task_id: "task-1",
        focus: true,
      },
      {
        id: "tb-2",
        title: "Email triage",
        start: today(15),
        end: today(16),
        focus: false,
      },
    ];

    this.inbox = [
      {
        id: "inbox-1",
        source: { kind: "email" },
        title: "Request: budget review before Friday",
        body: "Please take a look at the budget file before the Friday review.\n\nThanks,\nAnna",
        received_at: today(9, 15),
        state: "new",
        triage_hints: [
          { kind: "type", value: "request", confidence: 0.9 },
          { kind: "obligation", value: "Review budget file", confidence: 0.8 },
          { kind: "deadline", value: "Friday", confidence: 0.8, due_at: today(18, 0, 4) },
          { kind: "person", value: "Anna", confidence: 0.7, person_id: "p-anna" },
          { kind: "project", value: "Reporting", confidence: 0.6, project_id: "proj-reporting" },
        ],
      },
      {
        id: "inbox-2",
        source: { kind: "meeting" },
        title: "Meeting notes: launch sync",
        body: "Action items: finalize pricing page, share the timeline with the team.",
        received_at: today(11, 30),
        state: "new",
        triage_hints: [
          { kind: "type", value: "meeting outcome", confidence: 0.9 },
          { kind: "obligation", value: "Share launch timeline with the team", confidence: 0.7 },
          { kind: "delegation", value: "Researcher can draft the summary", confidence: 0.5 },
          { kind: "person", value: "Boris", confidence: 0.6, person_id: "p-boris" },
        ],
      },
      {
        id: "inbox-3",
        source: { kind: "note" },
        title: "Idea: onboarding revamp",
        body: "Shorten the first-run checklist to three steps.",
        received_at: today(8, 5),
        state: "new",
        triage_hints: [
          { kind: "type", value: "idea", confidence: 0.8 },
          { kind: "project", value: "Onboarding", confidence: 0.7, project_id: "proj-onboarding" },
        ],
      },
      {
        id: "inbox-4",
        source: { kind: "email" },
        title: "Budget review follow-up",
        body: "Following up on the budget file review.",
        received_at: today(10, 10),
        state: "new",
        triage_hints: [
          { kind: "duplicate", value: "Looks like inbox-1", confidence: 0.8, duplicate_of_item_id: "inbox-1" },
        ],
      },
      {
        id: "inbox-5",
        source: { kind: "manual" },
        title: "Call the printer about stickers",
        received_at: today(12, 0),
        state: "new",
        triage_hints: [],
      },
      {
        id: "inbox-6",
        source: { kind: "agent_dialog", agent_id: "agent-1" },
        title: "Agent output: weekly digest",
        received_at: today(7, 30),
        state: "processed",
        extracted_task_id: "task-8",
        triage_hints: [{ kind: "type", value: "agent result", confidence: 0.9 }],
      },
    ];

    this.hitl = [
      {
        request: {
          id: "approval-1",
          requester: "agent-1",
          reason: "Deploy staging configuration update",
          effect_summary: "Restarts the staging API container with new env vars",
          affected_resources: ["staging/api"],
          risks: ["service restart during active session"],
          reviewer_summaries: ["intent: aligned with task", "risk: low, staging only"],
          risk: "R2",
          created_at: today(9, 0),
          critical: false,
        },
        state: "pending",
      },
      {
        request: {
          id: "approval-2",
          requester: "agent-2",
          reason: "Publish pricing comparison to the shared workspace",
          effect_summary: "Makes research artifact visible to all workspace members",
          affected_resources: ["workspace/reporting", "artifact/pricing-doc"],
          risks: ["contains unverified external data"],
          reviewer_summaries: ["evidence: partial", "risk: reputation, external claims"],
          risk: "R3",
          created_at: today(10, 45),
          deadline: today(18),
          critical: true,
        },
        state: "pending",
      },
      {
        request: {
          id: "approval-4",
          requester: "agent-1",
          reason: "Какую ветку использовать для реализации синхронизации?",
          effect_summary: "Агент создаст ветку и запустит сборку в сессии",
          affected_resources: ["repo/backend"],
          risks: ["сборка займёт рабочую копию"],
          reviewer_summaries: ["intent: aligned with session", "risk: low"],
          risk: "R2",
          created_at: today(11, 0),
          critical: false,
          // Запрос привязан к рабочей сессии (§5.2): карточка сессии помечается
          // «Требуется участие» по этому полю, без отдельного опроса в UI.
          session_id: "wsess-sync",
          session_title: "Переработка архитектуры синхронизации",
          task_id: "at-1",
        },
        state: "pending",
      },
    ];

    this.notifications = [
      {
        id: "notif-1",
        class: "attention",
        priority: "high",
        title: "Decision required: staging deploy",
        body: "approval-1 is waiting for your response.",
        created_at: today(9, 1),
        // Единственный экран очереди — центр активности; маршрута «waiting»
        // больше нет.
        action_route: "activity",
        read: false,
        origin: "agent-1",
      },
      {
        id: "notif-2",
        class: "critical",
        priority: "urgent",
        title: "Local tool failed",
        body: "Shell executor exited with code 137.",
        created_at: today(10, 0),
        read: false,
        origin: "runtime",
      },
      {
        id: "notif-3",
        class: "success",
        priority: "normal",
        title: "Weekly digest ready",
        created_at: today(7, 31),
        read: true,
        origin: "agent-1",
      },
    ];

    this.agentTasks = [
      {
        id: "at-1",
        agent_id: "agent-1",
        source_task_id: "task-2",
        title: "Summarize meeting notes",
        status: "running",
        stage: "extracting action items",
        progress: 0.4,
        artifact_ids: [],
        created_at: today(9, 40),
        updated_at: t,
      },
      {
        id: "at-2",
        agent_id: "agent-2",
        title: "Research competitor pricing",
        status: "blocked",
        stage: "gathering sources",
        blocked_reason: "Waiting for web access mandate",
        progress: 0.2,
        artifact_ids: [],
        created_at: today(10, 30),
        updated_at: t,
      },
      {
        id: "at-3",
        agent_id: "agent-1",
        source_task_id: "task-8",
        title: "Generate weekly digest",
        status: "completed",
        progress: 1,
        artifact_ids: [],
        created_at: today(7, 0),
        updated_at: today(7, 30),
        completed_at: today(7, 30),
      },
    ];

    this.planningSuggestions = [
      {
        id: "sug-1",
        kind: "change_priority",
        summary: "Raise priority of “Pay hosting invoice”",
        rationale: "It is overdue and blocks month close.",
        target_ids: ["task-3"],
        requires_authority: false,
      },
      {
        id: "sug-2",
        kind: "delegate",
        summary: "Delegate “Refine onboarding copy” to Researcher",
        rationale: "Low-risk text work; agent capacity is free.",
        target_ids: ["task-6"],
        requires_authority: true,
      },
      {
        id: "sug-3",
        kind: "replan_day",
        summary: "Protect 09:00–10:30 for focused work",
        rationale: "Team sync overlaps your focus block.",
        target_ids: ["tb-1", "ce-1"],
        requires_authority: false,
      },
    ];

    this.dialogs = {
      // Диалог сессии A: разговор про авторизацию.
      "at-1": [
        {
          id: "msg-1",
          role: "user",
          content: "Проверь обновление сессии и добавь тесты на истечение токена.",
          created_at: today(9, 39),
          done: true,
          attachment_ids: [],
          linked_task_ids: ["task-2"],
        },
        {
          id: "msg-2",
          role: "agent",
          content:
            "Посмотрел auth/session.ts. Время истечения сравнивалось в секундах, а возвращалось как есть — из-за этого срок сессии съезжал в 1000 раз. Исправил сравнение и добавил SessionExpiredError, чтобы истечение отличалось от прочих ошибок разбора. Теперь дописываю тесты.",
          created_at: today(9, 42),
          done: true,
          attachment_ids: [],
          linked_task_ids: ["task-2"],
        },
      ],
      // Диалог сессии B: другая работа, другая переписка.
      "at-3": [
        {
          id: "msg-3",
          role: "user",
          content: "Собери дайджест за неделю и отметь, что осталось незакрытым.",
          created_at: today(7, 5),
          done: true,
          attachment_ids: [],
          linked_task_ids: ["task-8"],
        },
        {
          id: "msg-4",
          role: "agent",
          content:
            "Дайджест готов: закрыто четыре задачи, две перенесены. Незакрытым остался пересчёт кэша справочников — он ждёт ревью.",
          created_at: today(7, 30),
          done: true,
          attachment_ids: [],
          linked_task_ids: ["task-8"],
        },
      ],
    };

    // Запуски агентов: рабочее место показывает, что именно делает агент
    // сейчас, а не просто «работа идёт».
    this.agentRuns = [
      {
        run_id: "run-auth-1",
        task_id: "at-1",
        project: "proj-reporting",
        title: "Обновление сессии и тесты",
        status: "running",
        started_at: today(9, 41),
      },
    ];

    this.widgetSuggestions = [
      {
        id: "wsug-1",
        widget_kind: "calendar_overload",
        title: "Перегрузка календаря",
        rationale: "Плотность встреч растёт — добавьте виджет перегрузки дня.",
      },
    ];

    this.widgets = [];
  }

  private emit(msg: ServerMessage): void {
    for (const h of this.handlers) h(msg);
  }

  private emitEvent(event: EventEnvelope): void {
    this.cursor += 1;
    this.emit({ type: "events", payload: { cursor: String(this.cursor), events: [event], gap: false } });
  }

  async invoke<T>(cmd: string, args: Record<string, unknown> = {}): Promise<T> {
    switch (cmd) {
      case "get_connection_status": {
        const cachedEntities =
          this.tasks.length +
          this.inbox.length +
          this.agentTasks.length +
          this.calendarEvents.length +
          this.notifications.length;
        return {
          connection_state: "connected",
          last_event_at: now(),
          queued_mutations: this.queuedMutations,
          reconnect_attempts: 0,
          protocol_version: "temporality.desktop/1",
          auth_state: "authenticated",
          rejected_mutations: this.rejectedMutations,
          cached_entities: cachedEntities,
        } as T;
      }
      case "sync_now": {
        this.queuedMutations = 0;
        this.rejectedMutations = 0;
        return {
          connection_state: "connected",
          last_event_at: now(),
          queued_mutations: 0,
          reconnect_attempts: 0,
          protocol_version: "temporality.desktop/1",
          auth_state: this.auth.auth_state,
          rejected_mutations: 0,
        } as T;
      }
      case "ping_server":
        return {
          protocol_version: "temporality.desktop/1",
          server_time: now(),
        } as T;
      case "login_server": {
        const login = String(args.login ?? "").trim();
        const password = String(args.password ?? "");
        // Настоящий сервер отвечает 401 на неверные данные — dev-режим ведёт
        // себя так же, иначе ветку ошибки входа нельзя проверить.
        if (login === "" || password === "" || password === "wrong") {
          throw new Error("401: unauthorized");
        }
        this.auth = { auth_state: "authenticated", user_id: login };
        return {
          token: `mock-token-${Math.random().toString(36).slice(2, 8)}`,
          user_id: login,
          subject: login,
        } as T;
      }
      case "set_server_token": {
        const token = String(args.token ?? "").trim();
        if (token === "") throw new Error("токен не может быть пустым");
        this.auth = { auth_state: "authenticated", user_id: "token-user" };
        return {
          base_url: this.settings.server_url ?? "http://localhost:8090",
          auth_state: this.auth.auth_state,
          user_id: this.auth.user_id,
        } as T;
      }
      case "get_server_auth":
        return {
          base_url: this.settings.server_url ?? "http://localhost:8090",
          auth_state: this.auth.auth_state,
          user_id: this.auth.user_id,
        } as T;
      case "sync_state":
        return this.snapshot() as T;
      case "get_settings":
        return this.settings as T;
      case "update_settings": {
        this.settings = args.settings as AppSettings;
        this.notificationSettings = {
          ...this.notificationSettings,
          do_not_disturb: this.settings.do_not_disturb,
        };
        return this.settings as T;
      }
      case "get_notification_settings":
        return this.notificationSettings as T;
      case "update_notification_settings": {
        this.notificationSettings = args.settings as NotificationSettings;
        return this.notificationSettings as T;
      }
      case "list_tasks":
        return this.tasks as T;
      case "create_task": {
        const cmdArgs = args.cmd as {
          text: string;
          title?: string;
          description?: string;
          project_id?: string;
          due_at?: string;
          scheduled_at?: string;
          priority?: string;
          estimate_minutes?: number;
          source_inbox_item_id?: string;
        };
        const task: Task = {
          id: `task-${Math.random().toString(36).slice(2, 8)}`,
          title: cmdArgs.title ?? cmdArgs.text,
          description: cmdArgs.description,
          status: "inbox",
          priority: (cmdArgs.priority as Task["priority"]) ?? "normal",
          project_id: cmdArgs.project_id,
          due_at: cmdArgs.due_at,
          scheduled_at: cmdArgs.scheduled_at,
          estimate_minutes: cmdArgs.estimate_minutes,
          workspace_ids: [],
          created_at: now(),
          updated_at: now(),
        };
        this.tasks = [task, ...this.tasks];
        if (cmdArgs.source_inbox_item_id) {
          this.inbox = this.inbox.map((item) =>
            item.id === cmdArgs.source_inbox_item_id
              ? { ...item, extracted_task_id: task.id }
              : item,
          );
        }
        this.emitEvent(makeEvent("task.created", { task_id: task.id, title: task.title }));
        return task as T;
      }
      case "update_task": {
        const cmdArgs = args.cmd as {
          task_id: string;
          title?: string;
          status?: string;
          priority?: string;
          due_at?: string;
          scheduled_at?: string;
          estimate_minutes?: number;
          clear_due_at?: boolean;
          clear_scheduled_at?: boolean;
        };
        this.tasks = this.tasks.map((t) =>
          t.id === cmdArgs.task_id
            ? {
                ...t,
                title: cmdArgs.title ?? t.title,
                status: (cmdArgs.status as Task["status"]) ?? t.status,
                priority: (cmdArgs.priority as Task["priority"]) ?? t.priority,
                due_at: cmdArgs.clear_due_at ? undefined : (cmdArgs.due_at ?? t.due_at),
                scheduled_at: cmdArgs.clear_scheduled_at
                  ? undefined
                  : (cmdArgs.scheduled_at ?? t.scheduled_at),
                estimate_minutes: cmdArgs.estimate_minutes ?? t.estimate_minutes,
                completed_at:
                  cmdArgs.status === "completed" ? now() : cmdArgs.status ? undefined : t.completed_at,
                updated_at: now(),
              }
            : t,
        );
        const updated = this.tasks.find((t) => t.id === cmdArgs.task_id);
        if (updated) this.emitEvent(makeEvent("task.updated", { task_id: updated.id }));
        return updated as T;
      }
      case "delegate_task": {
        const cmdArgs = args.cmd as { task_id: string; agent_id: string; instructions?: string };
        const agentTask: AgentTask = {
          id: `at-${Math.random().toString(36).slice(2, 8)}`,
          agent_id: cmdArgs.agent_id,
          source_task_id: cmdArgs.task_id,
          title:
            this.tasks.find((t) => t.id === cmdArgs.task_id)?.title ??
            (cmdArgs.instructions ?? "Delegated task"),
          status: "running",
          progress: 0,
          artifact_ids: [],
          created_at: now(),
          updated_at: now(),
        };
        this.agentTasks = [agentTask, ...this.agentTasks];
        this.tasks = this.tasks.map((t) =>
          t.id === cmdArgs.task_id
            ? {
                ...t,
                status: "delegated",
                delegated_agent_id: cmdArgs.agent_id,
                delegated_agent_task_id: agentTask.id,
                updated_at: now(),
              }
            : t,
        );
        this.emitEvent(makeEvent("agent_task.created", { agent_task_id: agentTask.id }));
        return agentTask as T;
      }
      case "list_inbox":
        return this.inbox as T;
      case "create_inbox_item": {
        const item: InboxItem = {
          id: `inbox-${Math.random().toString(36).slice(2, 8)}`,
          source: { kind: "manual" },
          title: args.text as string,
          received_at: now(),
          state: "new",
          triage_hints: [],
        };
        this.inbox = [item, ...this.inbox];
        return item as T;
      }
      case "triage_inbox_item": {
        const itemId = args.item_id as string;
        const action = args.action as string;
        const taskId = args.task_id as string | undefined;
        this.inbox = this.inbox.map((item) => {
          if (item.id !== itemId) return item;
          const state: InboxItem["state"] =
            action === "dismiss" ? "dismissed" : action === "reopen" ? "new" : "processed";
          return {
            ...item,
            state,
            extracted_task_id: taskId ?? item.extracted_task_id,
          };
        });
        this.emitEvent(makeEvent("inbox.triaged", { item_id: itemId, action }));
        return undefined as unknown as T;
      }
      case "list_hitl_requests":
        return this.hitl as T;
      case "decide_hitl": {
        const cmdArgs = args.cmd as { decision: { request_id: string } };
        this.hitl = this.hitl.map((r) =>
          r.request.id === cmdArgs.decision.request_id ? { ...r, state: "decided" } : r,
        );
        return undefined as unknown as T;
      }
      case "defer_hitl": {
        const requestId = args.request_id as string;
        this.hitl = this.hitl.map((r) =>
          r.request.id === requestId ? { ...r, state: "deferred" } : r,
        );
        return undefined as unknown as T;
      }
      case "list_agent_tasks":
        return this.agentTasks as T;
      case "list_agents":
        return this.agents as T;
      case "list_dialog": {
        const dialogId = String(args.agent_task_id ?? args.agentTaskId ?? "");
        return (this.dialogs[dialogId] ?? []) as T;
      }
      case "send_message": {
        // Отправка сообщения агенту в dev-режиме: диалог пополняется, ответ
        // приходит сразу — так рабочее место ведёт себя как подключённое.
        const cmd = (args.cmd ?? {}) as { agent_task_id?: string; text?: string };
        const dialogId = String(cmd.agent_task_id ?? "");
        const text = String(cmd.text ?? "").trim();
        if (dialogId === "" || text === "") throw new Error("send_message requires dialog and text");
        const list = this.dialogs[dialogId] ?? (this.dialogs[dialogId] = []);
        const at = now();
        const question: DialogMessage = {
          id: mockMessageId(),
          role: "user",
          content: text,
          created_at: at,
          done: true,
          attachment_ids: [],
          linked_task_ids: [],
        } as DialogMessage;
        list.push(question);
        const answer: DialogMessage = {
          id: mockMessageId(),
          role: "agent",
          // Ответ агента приходит разметкой — так же, как от настоящего агента.
          // Раньше мок отвечал плоским текстом, и то, что чат её теперь
          // рисует, в dev-режиме было не видно.
          content: [
            `Принял: **${text}**. Работаю в каталоге этой сессии.`,
            "",
            "Что сделано:",
            "",
            `- Проверил каталог \`${folderFor(dialogId)}\`.`,
            "- Посмотрел auth/session.ts — время истечения сравнивалось в секундах, а возвращалось как есть.",
            "- Исправил сравнение в src/sync.rs:42 и добавил тест в auth/session.test.ts.",
            "- Прочитал `git status` — есть незакоммиченные правки.",
            "",
            "```sh",
            "git status --short",
            "```",
          ].join("\n"),
          created_at: now(),
          done: true,
          attachment_ids: [],
          linked_task_ids: [],
        } as DialogMessage;
        list.push(answer);
        return answer as T;
      }
      case "cancel_agent_task":
        // Демо-режим: генерация визуальная — остановка всегда успешна.
        return true as T;
      case "edit_message": {
        // Правка сообщения и перезапуск разговора с этого шага — так же, как
        // на сервере: текст переписывается, всё после него уходит из ленты, и
        // ответ агента появляется заново. Иначе dev-режим врал бы про поведение
        // приложения.
        const cmd = (args.cmd ?? {}) as { agent_task_id?: string; message_id?: string; text?: string };
        const dialogId = String(cmd.agent_task_id ?? "");
        const messageId = String(cmd.message_id ?? "");
        const text = String(cmd.text ?? "").trim();
        if (dialogId === "" || messageId === "" || text === "") {
          throw new Error("edit_message requires dialog, message and text");
        }
        const list = this.dialogs[dialogId] ?? (this.dialogs[dialogId] = []);
        const index = list.findIndex((message) => message.id === messageId);
        if (index === -1) throw new Error(`сообщение не найдено: ${messageId}`);
        if (list[index]!.role !== "user") throw new Error("править можно только своё сообщение");
        const edited = { ...list[index]!, content: text } as DialogMessage;
        // Всё после исправленного сообщения уходит из активной ветки.
        const kept = list.slice(0, index);
        kept.push(edited);
        this.dialogs[dialogId] = kept;
        const answer: DialogMessage = {
          id: mockMessageId(),
          role: "agent",
          content: `Принял исправленное: «${text}». Разговор пошёл заново с этого шага.`,
          created_at: now(),
          done: true,
          attachment_ids: [],
          linked_task_ids: [],
        } as DialogMessage;
        this.dialogs[dialogId] = [...kept, answer];
        return edited as T;
      }
      case "delete_dialog": {
        // Демо-режим: поток диалога исчезает из списка задач агента.
        const taskId = String(args.thread_id ?? args.threadId ?? args.agent_task_id ?? args.agentTaskId ?? "");
        this.agentTasks = this.agentTasks.filter((task) => task.id !== taskId);
        return { deleted: true, archived: false } as T;
      }
      // --- Операции жизненного цикла Run (§5.2, C-04/R-04..R-06) -----------
      case "add_run_instruction": {
        const runId = String(args.run_id ?? args.runId ?? "");
        const known = this.agentRuns.find((run) => run.run_id === runId);
        if (known && known.status !== "running") {
          return { status: "stale", run_id: runId, detail: "run is not active" } as T;
        }
        return { status: "accepted", run_id: runId } as T;
      }
      case "continue_run": {
        const runId = String(args.run_id ?? args.runId ?? "");
        const known = this.agentRuns.find((run) => run.run_id === runId);
        if (known && known.status !== "running") {
          return { status: "stale", run_id: runId, detail: "run is not active" } as T;
        }
        return { status: "accepted", run_id: runId } as T;
      }
      case "start_run": {
        const cmd = (args.cmd ?? {}) as StartRunCommand;
        const runId = `run-${Date.now().toString(36)}`;
        const started = {
          run_id: runId,
          task_id: cmd.task_id ?? `task-${Date.now().toString(36)}`,
          project: cmd.project_id ?? "demo",
          status: "started",
        };
        this.agentRuns = [
          {
            run_id: started.run_id,
            task_id: started.task_id,
            project: started.project,
            title: cmd.title ?? cmd.prompt ?? started.run_id,
            status: "running",
            started_at: now(),
          },
          ...this.agentRuns,
        ];
        return started as T;
      }
      case "stop_run": {
        const runId = String(args.run_id ?? args.runId ?? "");
        this.agentRuns = this.agentRuns.map((run) =>
          run.run_id === runId ? { ...run, status: "cancelled" as const } : run,
        );
        return { status: "cancel_requested", run_id: runId } as T;
      }
      case "cancel_turn":
        return { status: "cancelled" } as T;
      case "list_agent_runs":
        return this.agentRuns as T;
      case "get_agent_run": {
        const runId = String(args.run_id ?? args.runId ?? "");
        const run = this.agentRuns.find((candidate) => candidate.run_id === runId);
        return (run ? { ...run, trace: [] } : null) as T;
      }
      case "get_agent_run_activity":
        return null as T;
      case "respond_to_hitl": {
        const cmd = args.cmd as { decision: { request_id: string; decision: string } };
        const requestId = cmd.decision.request_id;
        const found = this.hitl.find((item) => item.request.id === requestId);
        if (found === undefined) {
          return { status: "missing", request_id: requestId, detail: "unknown request" } as T;
        }
        if (found.state === "decided" || found.state === "cancelled") {
          return {
            status: "stale",
            request_id: requestId,
            state: found.state,
            detail: `the request is already ${found.state}`,
            reason: found.state === "decided" ? "already_decided" : "cancelled",
            // §9.5: отказ называет участника, который уже разобрал запрос.
            answered_by: found.request.answered_by ?? "carol",
            answered_at: found.request.answered_at ?? now(),
          } as T;
        }
        this.hitl = this.hitl.map((item) =>
          item.request.id === requestId
            ? {
                ...item,
                state: "decided" as const,
                request: { ...item.request, answered_by: "dev", answered_at: now() },
              }
            : item,
        );
        return { status: "applied", request_id: requestId, answered_by: "dev" } as T;
      }
      case "list_artifact_annotations":
        return [] as T;
      case "add_artifact_annotation": {
        const now = new Date().toISOString();
        return {
          id: `ann-${Date.now()}`,
          version: args.version ?? 1,
          kind: args.kind ?? "comment",
          quote: args.quote ?? "",
          start_offset: args.start_offset ?? 0,
          end_offset: args.end_offset ?? 0,
          replacement: args.replacement,
          comment: args.comment,
          created_by: "demo",
          created_at: now,
          resolved: false,
        } as T;
      }
      case "delete_artifact_annotation":
        return undefined as T;
      case "list_notifications":
        return this.notifications as T;
      case "mark_notification_read": {
        const notificationId = args.notification_id as string;
        this.notifications = this.notifications.map((n) =>
          n.id === notificationId ? { ...n, read: true } : n,
        );
        return undefined as unknown as T;
      }
      case "list_widgets":
        return this.widgets as T;
      case "save_widget": {
        const spec = args.spec as WidgetSpec;
        const approved =
          (args.approved_capabilities as string[] | undefined) ??
          (args.approvedCapabilities as string[] | undefined) ??
          [];
        if (spec.id.trim() === "") throw new Error("widget id must not be empty");
        if (spec.kind.trim() === "") throw new Error("widget kind must not be empty");
        // Виджет не может сам себе выдать полномочия (§11.4): только явное согласие.
        const existing = this.widgets.find((w) => w.id === spec.id);
        for (const capability of spec.granted_capabilities ?? []) {
          const already = existing?.granted_capabilities.includes(capability) ?? false;
          if (!already && !approved.includes(capability)) {
            throw new Error(`widget '${spec.id}' cannot grant itself capability '${capability}'`);
          }
        }
        this.widgetSuggestions = this.widgetSuggestions.filter((s) => s.widget_kind !== spec.kind);
        this.widgets = existing
          ? this.widgets.map((w) => (w.id === spec.id ? spec : w))
          : [...this.widgets, spec];
        return spec as T;
      }
      case "remove_widget": {
        const id = (args.widget_id as string | undefined) ?? (args.widgetId as string);
        const widgetsBefore = this.widgets.length;
        this.widgets = this.widgets.filter((w) => w.id !== id);
        if (this.widgets.length !== widgetsBefore) return undefined as unknown as T;
        const suggestionsBefore = this.widgetSuggestions.length;
        this.widgetSuggestions = this.widgetSuggestions.filter((s) => s.id !== id);
        if (this.widgetSuggestions.length !== suggestionsBefore) return undefined as unknown as T;
        throw new Error(`widget not found: ${id}`);
      }
      case "list_widget_suggestions":
        return this.widgetSuggestions as T;
      case "list_projects":
        return this.projects as T;
      // -- repositories (§20) -------------------------------------------------
      case "list_project_repositories": {
        const projectId = String(args.project_id ?? "");
        return this.repositories.filter((repo) => repo.project_id === projectId) as T;
      }
      case "create_project_repository": {
        const projectId = String(args.project_id ?? "");
        const remote = String(args.remote_url ?? "").trim();
        const repository: ProjectRepository = {
          id: `repo-${Math.random().toString(36).slice(2, 8)}`,
          project_id: projectId,
          name: String(args.name ?? "").trim() || remote.split(/[/:]/).pop()?.replace(/\.git$/, "") || "repo",
          remote_url: remote.replace(/\/+$/, "").replace(/\.git$/, ""),
          default_branch: String(args.default_branch ?? "").trim() || "main",
          description: String(args.description ?? "").trim() || undefined,
          created_by: "dev",
          created_at: now(),
        };
        this.repositories = [...this.repositories, repository];
        return repository as T;
      }
      case "update_project_repository": {
        const id = String(args.id ?? "");
        let updated: ProjectRepository | undefined;
        this.repositories = this.repositories.map((repo) => {
          if (repo.id !== id) return repo;
          updated = {
            ...repo,
            name: String(args.name ?? "").trim() || repo.name,
            remote_url: String(args.remote_url ?? "").trim() || repo.remote_url,
            default_branch: String(args.default_branch ?? "").trim() || repo.default_branch,
            description: String(args.description ?? "").trim() || repo.description,
          };
          return updated;
        });
        if (updated === undefined) throw new Error(`репозиторий не найден: ${id}`);
        return updated as T;
      }
      case "delete_project_repository": {
        const id = String(args.id ?? "");
        this.repositories = this.repositories.filter((repo) => repo.id !== id);
        // Локальная копия остаётся на диске: она про машину разработчика.
        return undefined as T;
      }
      case "list_checkouts":
        return this.checkouts as T;
      case "set_checkout": {
        const repositoryId = String(args.repository_id ?? "");
        const path = String(args.path ?? "").trim().replace(/\/+$/, "");
        const checkout: RepositoryCheckout = {
          repository_id: repositoryId,
          path,
          branch: "main",
          under_home: path.startsWith("/Users/dev") || path.startsWith("~"),
          added_at: now(),
        };
        const existing = this.checkouts.some((item) => item.repository_id === repositoryId);
        this.checkouts = existing
          ? this.checkouts.map((item) => (item.repository_id === repositoryId ? checkout : item))
          : [...this.checkouts, checkout];
        return checkout as T;
      }
      case "remove_checkout": {
        const repositoryId = String(args.repository_id ?? "");
        this.checkouts = this.checkouts.filter((item) => item.repository_id !== repositoryId);
        return undefined as T;
      }
      case "get_home_dir":
        return "/Users/dev" as T;
      case "probe_folder": {
        const path = String(args.path ?? "").trim().replace(/\/+$/, "");
        const isGit = path.includes("git") || path.includes("backend") || path.includes("frontend");
        const probe: RepositoryProbe = {
          path,
          exists: path !== "" && !path.includes("missing"),
          is_dir: !path.includes("file"),
          is_git: isGit,
          name: path.split("/").filter(Boolean).pop() ?? "",
          branch: isGit ? "main" : undefined,
          remote: isGit ? "git@github.com:me/backend.git" : undefined,
          under_home: path.startsWith("/Users/dev") || path.startsWith("~"),
        };
        return probe as T;
      }
      case "inspect_environment": {
        const path = String(args.path ?? "").trim();
        if (path.includes("missing")) {
          return { path, services: [], env_vars: [], is_git: false, error: "папка не найдена" } as T;
        }
        return {
          path,
          compose_file: `${path}/docker-compose.yml`,
          services: [
            { name: "api", state: "running", ports: ["8080->80"], health: "healthy" },
            { name: "db", state: "running", ports: ["5432->5432"], health: "" },
          ],
          env_vars: ["DATABASE_URL", "API_KEY"],
          is_git: true,
        } as T;
      }
      case "env_run_command": {
        const command = String(args.command ?? "");
        return { output: `выполнено: ${command}\n`, exit_code: 0 } as T;
      }
      case "env_compose_action": {
        const action = String(args.action ?? "");
        return { output: `docker compose ${action}\n`, exit_code: 0 } as T;
      }
      case "open_terminal":
      case "open_in_ide":
        return undefined as T;
      case "list_work_session_members": {
        const id = String(args.id ?? "");
        if (!this.workSessions.some((session) => session.id === id)) {
          throw new Error(`сессия не найдена: ${id}`);
        }
        return [
          { session_id: id, user_id: "dev", role: "owner", added_by: "dev", added_at: now(), name: "Вы" },
          { session_id: id, user_id: "maria", role: "member", added_by: "dev", added_at: now(), name: "Мария" },
        ] as T;
      }
      case "add_work_session_member":
      case "remove_work_session_member":
        return undefined as T;
      case "session_member_changes": {
        return [
          {
            event_id: "ev-1",
            occurred_at: now(),
            actor: "Мария",
            actor_id: "maria",
            type: "task.updated",
            text: "изменил задачу",
            ref: "task-1",
          },
        ] as T;
      }
      case "summarize_work_session": {
        const id = String(args.id ?? "");
        // Мок повторяет правила §8.1: вывод модели отделён от фактов,
        // предположения отдельным списком, ссылки на источники сохранены.
        return {
          session_id: id,
          summary: "Агент довёл работу над очередью синхронизации до конца, результат ждёт проверки [run-1].",
          assumptions: ["Тесты проходили локально на машине агента"],
          next_step: "проверить результат и применить его в рабочую копию",
          significant: [{ text: "агент завершил работу над очередью", ref: "run-1" }],
          problems: [{ text: "в ветке остались конфликты слияния", ref: "run-2" }],
          next_steps: [{ text: "применить результат в рабочую копию", ref: "run-1" }],
          classification: [
            { ref: "run-1", text: "запуск завершён", class: "significant" },
            { ref: "run-2", text: "конфликт слияния", class: "problem" },
          ],
          facts: [
            { kind: "session", text: "Работа над сессией: Переработка архитектуры синхронизации", ref: id },
            { kind: "run", text: "Запуск завершён: Починить очередь синхронизации", ref: "run-1" },
          ],
          model: "mock-model",
          generated_at: now(),
        } as T;
      }
      case "session_git_activity": {
        const id = String(args.id ?? "");
        // Мок повторяет сервер: фактические git-операции агентов этой сессии.
        if (!this.workSessions.some((session) => session.id === id)) {
          throw new Error(`сессия не найдена: ${id}`);
        }
        return {
          session_id: id,
          events: [
            {
              event_id: "git-1",
              occurred_at: now(),
              run_id: "run-1",
              operation: "commit",
              result: "success",
              repository: "/Users/dev/Projects/backend",
              branch: "feature/sync",
              commit_sha: "9f1c2ab",
              author: "agent-1",
              files: ["src/sync.rs"],
            },
          ],
          commits: [
            {
              sha: "9f1c2ab",
              branch: "feature/sync",
              author: "agent-1",
              run_id: "run-1",
              repository: "/Users/dev/Projects/backend",
              at: now(),
            },
          ],
          branches: ["feature/sync"],
          repositories: ["/Users/dev/Projects/backend"],
          files: ["src/sync.rs"],
          conflicts: [],
        } as T;
      }
      case "list_sagas":
        return this.sagas as T;
      case "check_apply_patch": {
        const path = String(args.path ?? "").trim();
        const patch = String(args.patch ?? "");
        const files = [...patch.matchAll(/^\+\+\+ b\/(.+)$/gm)].map((match) => match[1]!);
        if (path.includes("missing")) {
          return { path, clean: false, reason: "не git-репозиторий", files } as T;
        }
        if (patch.includes("КОНФЛИКТ")) {
          return { path, clean: false, reason: "patch does not apply", files } as T;
        }
        return { path, clean: true, files } as T;
      }
      case "apply_patch": {
        const path = String(args.path ?? "").trim();
        const patch = String(args.patch ?? "");
        const files = [...patch.matchAll(/^\+\+\+ b\/(.+)$/gm)].map((match) => match[1]!);
        if (patch.includes("КОНФЛИКТ") || path.includes("missing")) {
          return { path, applied: false, files, reason: "patch does not apply" } as T;
        }
        return { path, applied: true, files } as T;
      }
      case "list_repo_worktrees": {
        const path = String(args.path ?? "").trim();
        if (path === "" || path.includes("missing")) return [] as T;
        return [
          { path, branch: "main", commit: "9f1c2ab", detached: false, main: true, prunable: false },
          {
            path: `${path}-wt-feature`,
            branch: "feature/x",
            commit: "1234567",
            detached: false,
            main: false,
            prunable: false,
          },
        ] as T;
      }
      case "checkout_diff": {
        const path = String(args.path ?? "").trim();
        const staged = args.staged === true;
        const file = args.file === null || args.file === undefined ? undefined : String(args.file);
        if (path === "" || path.includes("missing")) {
          return { path, staged, file, diff: "", truncated: false, files: [], error: "не git-репозиторий" } as T;
        }
        const changedFiles = ["auth/session.ts", "auth/session.test.ts", "src/sync.rs"];
        const selected = file ?? changedFiles[0]!;
        const body =
          selected === "auth/session.ts"
            ? [
                "diff --git a/auth/session.ts b/auth/session.ts",
                "--- a/auth/session.ts",
                "+++ b/auth/session.ts",
                "@@ -42,10 +42,13 @@ export async function refreshSession(token: string) {",
                "   const payload = await decodeToken(token);",
                "-  if (payload.exp < Date.now() / 1000) {",
                "-    return null;",
                "-  }",
                "+  const isExpired = payload.exp < Date.now() / 1000;",
                "+  if (isExpired) {",
                "+    throw new SessionExpiredError(payload.sub);",
                "+  }",
                "   return {",
                "     userId: payload.sub,",
                "-    expiresAt: payload.exp,",
                "+    expiresAt: payload.exp * 1000,",
                "   };",
                " }",
              ].join("\n")
            : [
                `diff --git a/${selected} b/${selected}`,
                `--- a/${selected}`,
                `+++ b/${selected}`,
                "@@ -1,3 +1,5 @@",
                " use crate::queue::Queue;",
                "+",
                "+/// Разбирает очередь до конца, включая хвост после отмены.",
                "+pub fn drain_queue(queue: &mut Queue) -> usize {",
                "+    queue.drain_all()",
                "+}",
              ].join("\n");
        return {
          path,
          staged,
          file: selected,
          diff: body,
          truncated: false,
          files: changedFiles,
        } as T;
      }
      case "inspect_checkout": {
        // Мок повторяет Rust: git-состояние читается, ничего не меняется.
        const path = String(args.path ?? "").trim().replace(/\/+$/, "");
        const missing = path === "" || path.includes("missing");
        if (missing) {
          return {
            path,
            detached: false,
            ahead: 0,
            behind: 0,
            upstream_gone: false,
            no_commits: false,
            staged: [],
            unstaged: [],
            untracked: [],
            conflicted: [],
            changed_count: 0,
            clean: false,
            error: "папка не найдена",
            checked_at: now(),
          } as T;
        }
        // Каталог без git: так выглядит обычная папка на диске. Раньше мок
        // всегда отвечал «это репозиторий», и случай «каталог указан, а git в
        // нём нет» в dev-режиме было не воспроизвести.
        if (path.includes("nogit") || path.includes("workspace")) {
          return {
            path,
            detached: false,
            ahead: 0,
            behind: 0,
            upstream_gone: false,
            no_commits: false,
            staged: [],
            unstaged: [],
            untracked: [],
            conflicted: [],
            changed_count: 0,
            clean: true,
            error: "не git-репозиторий",
            checked_at: now(),
          } as T;
        }
        // Рабочая копия с реальной работой: dev-режим показывает изменения,
        // конфликт и отставание от удалённой ветки так же, как настоящий git.
        const unstaged = ["auth/session.ts", "src/sync.rs"];
        const untracked = ["auth/session.test.ts"];
        return {
          path,
          branch: "main",
          commit: "9f1c2ab",
          detached: false,
          upstream: "origin/main",
          ahead: 1,
          behind: 0,
          upstream_gone: false,
          no_commits: false,
          staged: [],
          unstaged,
          untracked,
          conflicted: [],
          changed_count: unstaged.length + untracked.length,
          clean: false,
          checked_at: now(),
        } as T;
      }
      // -- work sessions (§12 этап 1) ---------------------------------------
      case "list_work_sessions": {
        const query = String(args.query ?? "").trim().toLowerCase();
        const archived = args.archived === true;
        const projectId = String(args.project_id ?? "").trim();
        const sessions = this.workSessions
          .filter((session) => (session.archived_at !== undefined) === archived)
          .filter((session) => projectId === "" || session.project_id === projectId)
          .filter(
            (session) =>
              query === "" ||
              `${session.title} ${session.description ?? ""}`.toLowerCase().includes(query),
          );
        return sessions as T;
      }
      case "create_work_session": {
        const title = String(args.title ?? "").trim();
        if (title === "") throw new Error("title is required");
        const session: WorkSession = {
          id: `wsess-${Math.random().toString(36).slice(2, 8)}`,
          title,
          description: String(args.description ?? "").trim() || undefined,
          project_id: String(args.project_id ?? "").trim() || undefined,
          saga_id: String(args.saga_id ?? "").trim() || undefined,
          created_by: "dev",
          created_at: now(),
          updated_at: now(),
          last_activity_at: now(),
          links: [],
        };
        this.workSessions = [session, ...this.workSessions];
        return session as T;
      }
      case "get_work_session": {
        const id = String(args.id ?? "");
        const session = this.workSessions.find((item) => item.id === id);
        if (session === undefined) throw new Error(`сессия не найдена: ${id}`);
        return session as T;
      }
      case "update_work_session": {
        const id = String(args.id ?? "");
        let updated: WorkSession | undefined;
        this.workSessions = this.workSessions.map((session) => {
          if (session.id !== id) return session;
          updated = {
            ...session,
            title: String(args.title ?? "").trim() || session.title,
            description: String(args.description ?? "").trim() || session.description,
            project_id: String(args.project_id ?? "").trim() || session.project_id,
            saga_id: String(args.saga_id ?? "").trim() || session.saga_id,
            last_change_summary: String(args.last_change_summary ?? "").trim() || session.last_change_summary,
            updated_at: now(),
            last_activity_at: now(),
          };
          return updated;
        });
        if (updated === undefined) throw new Error(`сессия не найдена: ${id}`);
        return updated as T;
      }
      case "archive_work_session": {
        const id = String(args.id ?? "");
        const archived = args.archived === true;
        let updated: WorkSession | undefined;
        this.workSessions = this.workSessions.map((session) => {
          if (session.id !== id) return session;
          updated = { ...session, archived_at: archived ? now() : undefined, updated_at: now() };
          return updated;
        });
        if (updated === undefined) throw new Error(`сессия не найдена: ${id}`);
        return updated as T;
      }
      case "delete_work_session": {
        const id = String(args.id ?? "");
        this.workSessions = this.workSessions.filter((session) => session.id !== id);
        return undefined as T;
      }
      case "add_work_session_link": {
        const id = String(args.id ?? "");
        const kind = String(args.kind ?? "") as SessionLinkKind;
        const refId = String(args.ref_id ?? "");
        this.workSessions = this.workSessions.map((session) => {
          if (session.id !== id) return session;
          const links = session.links ?? [];
          if (links.some((link) => link.kind === kind && link.ref_id === refId)) return session;
          const link: SessionLink = { session_id: id, kind, ref_id: refId, added_at: now() };
          return { ...session, links: [...links, link], last_activity_at: now() };
        });
        return undefined as T;
      }
      case "remove_work_session_link": {
        const id = String(args.id ?? "");
        const kind = String(args.kind ?? "") as SessionLinkKind;
        const refId = String(args.ref_id ?? "");
        this.workSessions = this.workSessions.map((session) =>
          session.id === id
            ? { ...session, links: (session.links ?? []).filter((link) => !(link.kind === kind && link.ref_id === refId)) }
            : session,
        );
        return undefined as T;
      }
      case "complete_folder": {
        // Мок повторяет поведение Rust: домашний каталог сразу, дальше — по
        // набранному. Фикстура домашнего каталога одинакова в тестах.
        const prefix = String(args.prefix ?? "").trim();
        const home = "/Users/dev";
        const known = [
            "Projects",
            "Projects/backend",
            "Projects/frontend",
            "Projects/temporality",
            "Projects/infra",
            "Projects/notes",
            "Documents",
          ];
        const normalized =
          prefix === "" || prefix === "~"
            ? ""
            : prefix.startsWith("~/")
              ? prefix.slice(2)
              : prefix.startsWith("/")
                ? prefix.slice(home.length + 1)
                : prefix;
        const listingSelf = prefix === "" || prefix.endsWith("/") || prefix === "~";
        const normalizedClean = normalized.replace(/\/+$/, "");
        const base = listingSelf ? normalizedClean : normalizedClean.split("/").slice(0, -1).join("/");
        const partial = listingSelf ? "" : normalizedClean.split("/").pop() ?? "";
        const basePath = base === "" ? home : `${home}/${base}`;
        void basePath;
        const displayBase = base === "" ? "~" : `~/${base}`;
        const candidates = known
          .filter((dir) => {
            const parent = dir.split("/").slice(0, -1).join("/");
            if (parent !== base) return false;
            const name = dir.split("/").pop() ?? dir;
            return partial === "" || name.toLowerCase().includes(partial.toLowerCase());
          })
          .map((dir) => ({
            path: `${home}/${dir}`,
            display: `~/${dir}`,
            name: dir.split("/").pop() ?? dir,
            is_git: dir === "Projects/temporality" || dir === "Projects/backend" || dir === "Projects/frontend",
          }));
        // Завершающий слеш — это тот же каталог: «~/Projects/frontend/» и
        // «~/Projects/frontend» обязаны опознаваться одинаково.
        const typedPath = normalizedClean === "" ? home : `${home}/${normalizedClean}`;
        const typedExists = normalizedClean === "" || known.includes(normalizedClean);
        return {
          base: displayBase,
          current: typedExists
            ? {
                path: typedPath,
                display: normalized === "" ? "~" : `~/${normalized}`,
                name: normalized === "" ? "dev" : normalized.split("/").pop() ?? normalized,
                is_git: ["Projects/temporality", "Projects/backend", "Projects/frontend"].includes(normalized),
              }
            : null,
          candidates,
        } as T;
      }
      case "list_calendar_events": {
        const from = args.from as string | undefined;
        const to = args.to as string | undefined;
        const lo = from ? new Date(from).getTime() : Number.NEGATIVE_INFINITY;
        const hi = to ? new Date(to).getTime() : Number.POSITIVE_INFINITY;
        // Вырожденный/пустой диапазон — без фильтра (совместимо с mock-клиентами).
        if (!(hi > lo)) return this.calendarEvents as T;
        return this.calendarEvents.filter((e) => {
          const start = new Date(e.start).getTime();
          const end = new Date(e.end).getTime();
          return start < hi && end > lo;
        }) as T;
      }
      case "list_time_blocks": {
        const day = args.day as string | undefined;
        if (day === undefined) return this.timeBlocks as T;
        const lo = Date.parse(`${day}T00:00:00Z`);
        const hi = lo + 24 * 60 * 60 * 1000;
        return this.timeBlocks.filter((block) => {
          const start = new Date(block.start).getTime();
          const end = new Date(block.end).getTime();
          return start < hi && end > lo;
        }) as T;
      }
      case "list_planning_suggestions":
        return this.planningSuggestions as T;
      case "resolve_planning_suggestion": {
        const id = args.id as string;
        this.planningSuggestions = this.planningSuggestions.filter((s) => s.id !== id);
        return undefined as unknown as T;
      }
      case "list_workspaces":
      case "list_goals":
        return [] as T;
      case "create_goal": {
        const cmd = args.cmd as { title: string; description?: string; workspace_id: string };
        return {
          id: `goal-local-${Math.random().toString(36).slice(2, 8)}`,
          workspace_id: cmd.workspace_id,
          title: cmd.title,
          description: cmd.description,
          status: "active",
          updated_at: new Date().toISOString(),
        } as T;
      }
      case "upload_chat_attachment": {
        const name = (args.name ?? "file.txt") as string;
        return {
          id: `art-local-${Math.random().toString(36).slice(2, 8)}`,
          kind: "document",
          title: name,
          mime_type: "text/plain",
          created_at: new Date().toISOString(),
          current_version: "v1",
          versions: [{ id: "v1", version: 1, created_at: new Date().toISOString() }],
          review_state: "pending",
        } as unknown as T;
      }
      case "set_task_recurrence": {
        const cmd = args.cmd as { task_id: string; frequency: string; interval?: number; by_weekday?: string[] };
        this.tasks = this.tasks.map((t) =>
          t.id === cmd.task_id
            ? {
                ...t,
                recurrence: {
                  frequency: cmd.frequency,
                  interval: cmd.interval ?? 1,
                  by_weekday: cmd.by_weekday ?? [],
                },
                updated_at: now(),
              }
            : t,
        );
        return undefined as unknown as T;
      }
      case "clear_task_recurrence": {
        const taskId = (args.task_id ?? args.taskId) as string;
        this.tasks = this.tasks.map((t) =>
          t.id === taskId ? { ...t, recurrence: undefined, updated_at: now() } : t,
        );
        return undefined as unknown as T;
      }
      case "list_users":
        return [
          {
            id: "alice",
            display_name: "Алиса",
            email: "alice@example.com",
            availability: "unknown",
          },
          {
            id: "bob",
            display_name: "Борис",
            email: "bob@example.com",
            availability: "unknown",
          },
        ] as T;
      case "undelegate_task": {
        const taskId = (args.task_id ?? args.taskId) as string;
        this.tasks = this.tasks.map((t) =>
          t.id === taskId
            ? {
                ...t,
                delegated_agent_id: undefined,
                delegated_agent_task_id: undefined,
                status: "planned" as const,
                updated_at: now(),
              }
            : t,
        );
        return this.tasks.find((t) => t.id === taskId) as T;
      }
      case "save_artifact_file": {
        return `/mock/${(args.name ?? "file") as string}` as T;
      }
      case "probe_folder": {
        const path = String(args.path ?? "").trim().replace(/\/+$/, "");
        const isGit = path.includes("git") || path.includes("backend") || path.includes("frontend");
        const probe: RepositoryProbe = {
          path,
          exists: path !== "" && !path.includes("missing"),
          is_dir: !path.includes("file"),
          is_git: isGit,
          name: path.split("/").filter(Boolean).pop() ?? "",
          branch: isGit ? "main" : undefined,
          remote: isGit ? "git@github.com:me/backend.git" : undefined,
          under_home: path.startsWith("/Users/dev") || path.startsWith("~"),
        };
        return probe as T;
      }
      case "inspect_environment": {
        const path = String(args.path ?? "").trim();
        if (path.includes("missing")) {
          return { path, services: [], env_vars: [], is_git: false, error: "папка не найдена" } as T;
        }
        return {
          path,
          compose_file: `${path}/docker-compose.yml`,
          services: [
            { name: "api", state: "running", ports: ["8080->80"], health: "healthy" },
            { name: "db", state: "running", ports: ["5432->5432"], health: "" },
          ],
          env_vars: ["DATABASE_URL", "API_KEY"],
          is_git: true,
        } as T;
      }
      case "env_run_command": {
        const command = String(args.command ?? "");
        return { output: `выполнено: ${command}\n`, exit_code: 0 } as T;
      }
      case "env_compose_action": {
        const action = String(args.action ?? "");
        return { output: `docker compose ${action}\n`, exit_code: 0 } as T;
      }
      case "open_terminal":
      case "open_in_ide":
        return undefined as T;
      case "list_work_session_members": {
        const id = String(args.id ?? "");
        if (!this.workSessions.some((session) => session.id === id)) {
          throw new Error(`сессия не найдена: ${id}`);
        }
        return [
          { session_id: id, user_id: "dev", role: "owner", added_by: "dev", added_at: now(), name: "Вы" },
          { session_id: id, user_id: "maria", role: "member", added_by: "dev", added_at: now(), name: "Мария" },
        ] as T;
      }
      case "add_work_session_member":
      case "remove_work_session_member":
        return undefined as T;
      case "session_member_changes": {
        return [
          {
            event_id: "ev-1",
            occurred_at: now(),
            actor: "Мария",
            actor_id: "maria",
            type: "task.updated",
            text: "изменил задачу",
            ref: "task-1",
          },
        ] as T;
      }
      case "summarize_work_session": {
        const id = String(args.id ?? "");
        // Мок повторяет правила §8.1: вывод модели отделён от фактов,
        // предположения отдельным списком, ссылки на источники сохранены.
        return {
          session_id: id,
          summary: "Агент довёл работу над очередью синхронизации до конца, результат ждёт проверки [run-1].",
          assumptions: ["Тесты проходили локально на машине агента"],
          next_step: "проверить результат и применить его в рабочую копию",
          significant: [{ text: "агент завершил работу над очередью", ref: "run-1" }],
          problems: [{ text: "в ветке остались конфликты слияния", ref: "run-2" }],
          next_steps: [{ text: "применить результат в рабочую копию", ref: "run-1" }],
          classification: [
            { ref: "run-1", text: "запуск завершён", class: "significant" },
            { ref: "run-2", text: "конфликт слияния", class: "problem" },
          ],
          facts: [
            { kind: "session", text: "Работа над сессией: Переработка архитектуры синхронизации", ref: id },
            { kind: "run", text: "Запуск завершён: Починить очередь синхронизации", ref: "run-1" },
          ],
          model: "mock-model",
          generated_at: now(),
        } as T;
      }
      case "session_git_activity": {
        const id = String(args.id ?? "");
        // Мок повторяет сервер: фактические git-операции агентов этой сессии.
        if (!this.workSessions.some((session) => session.id === id)) {
          throw new Error(`сессия не найдена: ${id}`);
        }
        return {
          session_id: id,
          events: [
            {
              event_id: "git-1",
              occurred_at: now(),
              run_id: "run-1",
              operation: "commit",
              result: "success",
              repository: "/Users/dev/Projects/backend",
              branch: "feature/sync",
              commit_sha: "9f1c2ab",
              author: "agent-1",
              files: ["src/sync.rs"],
            },
          ],
          commits: [
            {
              sha: "9f1c2ab",
              branch: "feature/sync",
              author: "agent-1",
              run_id: "run-1",
              repository: "/Users/dev/Projects/backend",
              at: now(),
            },
          ],
          branches: ["feature/sync"],
          repositories: ["/Users/dev/Projects/backend"],
          files: ["src/sync.rs"],
          conflicts: [],
        } as T;
      }
      case "list_sagas":
        return this.sagas as T;
      case "check_apply_patch": {
        const path = String(args.path ?? "").trim();
        const patch = String(args.patch ?? "");
        const files = [...patch.matchAll(/^\+\+\+ b\/(.+)$/gm)].map((match) => match[1]!);
        if (path.includes("missing")) {
          return { path, clean: false, reason: "не git-репозиторий", files } as T;
        }
        if (patch.includes("КОНФЛИКТ")) {
          return { path, clean: false, reason: "patch does not apply", files } as T;
        }
        return { path, clean: true, files } as T;
      }
      case "apply_patch": {
        const path = String(args.path ?? "").trim();
        const patch = String(args.patch ?? "");
        const files = [...patch.matchAll(/^\+\+\+ b\/(.+)$/gm)].map((match) => match[1]!);
        if (patch.includes("КОНФЛИКТ") || path.includes("missing")) {
          return { path, applied: false, files, reason: "patch does not apply" } as T;
        }
        return { path, applied: true, files } as T;
      }
      case "list_repo_worktrees": {
        const path = String(args.path ?? "").trim();
        if (path === "" || path.includes("missing")) return [] as T;
        return [
          { path, branch: "main", commit: "9f1c2ab", detached: false, main: true, prunable: false },
          {
            path: `${path}-wt-feature`,
            branch: "feature/x",
            commit: "1234567",
            detached: false,
            main: false,
            prunable: false,
          },
        ] as T;
      }
      case "checkout_diff": {
        const path = String(args.path ?? "").trim();
        const staged = args.staged === true;
        const file = args.file === null || args.file === undefined ? undefined : String(args.file);
        if (path === "" || path.includes("missing")) {
          return { path, staged, file, diff: "", truncated: false, files: [], error: "не git-репозиторий" } as T;
        }
        const changedFiles = ["auth/session.ts", "auth/session.test.ts", "src/sync.rs"];
        const selected = file ?? changedFiles[0]!;
        const body =
          selected === "auth/session.ts"
            ? [
                "diff --git a/auth/session.ts b/auth/session.ts",
                "--- a/auth/session.ts",
                "+++ b/auth/session.ts",
                "@@ -42,10 +42,13 @@ export async function refreshSession(token: string) {",
                "   const payload = await decodeToken(token);",
                "-  if (payload.exp < Date.now() / 1000) {",
                "-    return null;",
                "-  }",
                "+  const isExpired = payload.exp < Date.now() / 1000;",
                "+  if (isExpired) {",
                "+    throw new SessionExpiredError(payload.sub);",
                "+  }",
                "   return {",
                "     userId: payload.sub,",
                "-    expiresAt: payload.exp,",
                "+    expiresAt: payload.exp * 1000,",
                "   };",
                " }",
              ].join("\n")
            : [
                `diff --git a/${selected} b/${selected}`,
                `--- a/${selected}`,
                `+++ b/${selected}`,
                "@@ -1,3 +1,5 @@",
                " use crate::queue::Queue;",
                "+",
                "+/// Разбирает очередь до конца, включая хвост после отмены.",
                "+pub fn drain_queue(queue: &mut Queue) -> usize {",
                "+    queue.drain_all()",
                "+}",
              ].join("\n");
        return {
          path,
          staged,
          file: selected,
          diff: body,
          truncated: false,
          files: changedFiles,
        } as T;
      }
      case "inspect_checkout": {
        // Мок повторяет Rust: git-состояние читается, ничего не меняется.
        const path = String(args.path ?? "").trim().replace(/\/+$/, "");
        const missing = path === "" || path.includes("missing");
        if (missing) {
          return {
            path,
            detached: false,
            ahead: 0,
            behind: 0,
            upstream_gone: false,
            no_commits: false,
            staged: [],
            unstaged: [],
            untracked: [],
            conflicted: [],
            changed_count: 0,
            clean: false,
            error: "папка не найдена",
            checked_at: now(),
          } as T;
        }
        // Каталог без git: так выглядит обычная папка на диске. Раньше мок
        // всегда отвечал «это репозиторий», и случай «каталог указан, а git в
        // нём нет» в dev-режиме было не воспроизвести.
        if (path.includes("nogit") || path.includes("workspace")) {
          return {
            path,
            detached: false,
            ahead: 0,
            behind: 0,
            upstream_gone: false,
            no_commits: false,
            staged: [],
            unstaged: [],
            untracked: [],
            conflicted: [],
            changed_count: 0,
            clean: true,
            error: "не git-репозиторий",
            checked_at: now(),
          } as T;
        }
        // Рабочая копия с реальной работой: dev-режим показывает изменения,
        // конфликт и отставание от удалённой ветки так же, как настоящий git.
        const unstaged = ["auth/session.ts", "src/sync.rs"];
        const untracked = ["auth/session.test.ts"];
        return {
          path,
          branch: "main",
          commit: "9f1c2ab",
          detached: false,
          upstream: "origin/main",
          ahead: 1,
          behind: 0,
          upstream_gone: false,
          no_commits: false,
          staged: [],
          unstaged,
          untracked,
          conflicted: [],
          changed_count: unstaged.length + untracked.length,
          clean: false,
          checked_at: now(),
        } as T;
      }
      // -- work sessions (§12 этап 1) ---------------------------------------
      case "list_work_sessions": {
        const query = String(args.query ?? "").trim().toLowerCase();
        const archived = args.archived === true;
        const projectId = String(args.project_id ?? "").trim();
        const sessions = this.workSessions
          .filter((session) => (session.archived_at !== undefined) === archived)
          .filter((session) => projectId === "" || session.project_id === projectId)
          .filter(
            (session) =>
              query === "" ||
              `${session.title} ${session.description ?? ""}`.toLowerCase().includes(query),
          );
        return sessions as T;
      }
      case "create_work_session": {
        const title = String(args.title ?? "").trim();
        if (title === "") throw new Error("title is required");
        const session: WorkSession = {
          id: `wsess-${Math.random().toString(36).slice(2, 8)}`,
          title,
          description: String(args.description ?? "").trim() || undefined,
          project_id: String(args.project_id ?? "").trim() || undefined,
          saga_id: String(args.saga_id ?? "").trim() || undefined,
          created_by: "dev",
          created_at: now(),
          updated_at: now(),
          last_activity_at: now(),
          links: [],
        };
        this.workSessions = [session, ...this.workSessions];
        return session as T;
      }
      case "get_work_session": {
        const id = String(args.id ?? "");
        const session = this.workSessions.find((item) => item.id === id);
        if (session === undefined) throw new Error(`сессия не найдена: ${id}`);
        return session as T;
      }
      case "update_work_session": {
        const id = String(args.id ?? "");
        let updated: WorkSession | undefined;
        this.workSessions = this.workSessions.map((session) => {
          if (session.id !== id) return session;
          updated = {
            ...session,
            title: String(args.title ?? "").trim() || session.title,
            description: String(args.description ?? "").trim() || session.description,
            project_id: String(args.project_id ?? "").trim() || session.project_id,
            saga_id: String(args.saga_id ?? "").trim() || session.saga_id,
            last_change_summary: String(args.last_change_summary ?? "").trim() || session.last_change_summary,
            updated_at: now(),
            last_activity_at: now(),
          };
          return updated;
        });
        if (updated === undefined) throw new Error(`сессия не найдена: ${id}`);
        return updated as T;
      }
      case "archive_work_session": {
        const id = String(args.id ?? "");
        const archived = args.archived === true;
        let updated: WorkSession | undefined;
        this.workSessions = this.workSessions.map((session) => {
          if (session.id !== id) return session;
          updated = { ...session, archived_at: archived ? now() : undefined, updated_at: now() };
          return updated;
        });
        if (updated === undefined) throw new Error(`сессия не найдена: ${id}`);
        return updated as T;
      }
      case "add_work_session_link": {
        const id = String(args.id ?? "");
        const kind = String(args.kind ?? "") as SessionLinkKind;
        const refId = String(args.ref_id ?? "");
        this.workSessions = this.workSessions.map((session) => {
          if (session.id !== id) return session;
          const links = session.links ?? [];
          if (links.some((link) => link.kind === kind && link.ref_id === refId)) return session;
          const link: SessionLink = { session_id: id, kind, ref_id: refId, added_at: now() };
          return { ...session, links: [...links, link], last_activity_at: now() };
        });
        return undefined as T;
      }
      case "remove_work_session_link": {
        const id = String(args.id ?? "");
        const kind = String(args.kind ?? "") as SessionLinkKind;
        const refId = String(args.ref_id ?? "");
        this.workSessions = this.workSessions.map((session) =>
          session.id === id
            ? { ...session, links: (session.links ?? []).filter((link) => !(link.kind === kind && link.ref_id === refId)) }
            : session,
        );
        return undefined as T;
      }
      case "complete_folder": {
        // Мок повторяет поведение Rust: домашний каталог сразу, дальше — по
        // набранному. Фикстура домашнего каталога одинакова в тестах.
        const prefix = String(args.prefix ?? "").trim();
        const home = "/Users/dev";
        const known = [
            "Projects",
            "Projects/backend",
            "Projects/frontend",
            "Projects/temporality",
            "Projects/infra",
            "Projects/notes",
            "Documents",
          ];
        const normalized =
          prefix === "" || prefix === "~"
            ? ""
            : prefix.startsWith("~/")
              ? prefix.slice(2)
              : prefix.startsWith("/")
                ? prefix.slice(home.length + 1)
                : prefix;
        const listingSelf = prefix === "" || prefix.endsWith("/") || prefix === "~";
        const normalizedClean = normalized.replace(/\/+$/, "");
        const base = listingSelf ? normalizedClean : normalizedClean.split("/").slice(0, -1).join("/");
        const partial = listingSelf ? "" : normalizedClean.split("/").pop() ?? "";
        const basePath = base === "" ? home : `${home}/${base}`;
        void basePath;
        const displayBase = base === "" ? "~" : `~/${base}`;
        const candidates = known
          .filter((dir) => {
            const parent = dir.split("/").slice(0, -1).join("/");
            if (parent !== base) return false;
            const name = dir.split("/").pop() ?? dir;
            return partial === "" || name.toLowerCase().includes(partial.toLowerCase());
          })
          .map((dir) => ({
            path: `${home}/${dir}`,
            display: `~/${dir}`,
            name: dir.split("/").pop() ?? dir,
            is_git: dir === "Projects/temporality" || dir === "Projects/backend" || dir === "Projects/frontend",
          }));
        // Завершающий слеш — это тот же каталог: «~/Projects/frontend/» и
        // «~/Projects/frontend» обязаны опознаваться одинаково.
        const typedPath = normalizedClean === "" ? home : `${home}/${normalizedClean}`;
        const typedExists = normalizedClean === "" || known.includes(normalizedClean);
        return {
          base: displayBase,
          current: typedExists
            ? {
                path: typedPath,
                display: normalized === "" ? "~" : `~/${normalized}`,
                name: normalized === "" ? "dev" : normalized.split("/").pop() ?? normalized,
                is_git: ["Projects/temporality", "Projects/backend", "Projects/frontend"].includes(normalized),
              }
            : null,
          candidates,
        } as T;
      }
      case "list_calendar_events": {
        const from = args.from as string | undefined;
        const to = args.to as string | undefined;
        const lo = from ? new Date(from).getTime() : Number.NEGATIVE_INFINITY;
        const hi = to ? new Date(to).getTime() : Number.POSITIVE_INFINITY;
        // Вырожденный/пустой диапазон — без фильтра (совместимо с mock-клиентами).
        if (!(hi > lo)) return this.calendarEvents as T;
        return this.calendarEvents.filter((e) => {
          const start = new Date(e.start).getTime();
          const end = new Date(e.end).getTime();
          return start < hi && end > lo;
        }) as T;
      }
      case "list_time_blocks": {
        const day = args.day as string | undefined;
        if (day === undefined) return this.timeBlocks as T;
        const lo = Date.parse(`${day}T00:00:00Z`);
        const hi = lo + 24 * 60 * 60 * 1000;
        return this.timeBlocks.filter((block) => {
          const start = new Date(block.start).getTime();
          const end = new Date(block.end).getTime();
          return start < hi && end > lo;
        }) as T;
      }
      case "list_planning_suggestions":
        return this.planningSuggestions as T;
      case "resolve_planning_suggestion": {
        const id = args.id as string;
        this.planningSuggestions = this.planningSuggestions.filter((s) => s.id !== id);
        return undefined as unknown as T;
      }
      case "list_workspaces":
      case "list_goals":
        return [] as T;
      case "create_goal": {
        const cmd = args.cmd as { title: string; description?: string; workspace_id: string };
        return {
          id: `goal-local-${Math.random().toString(36).slice(2, 8)}`,
          workspace_id: cmd.workspace_id,
          title: cmd.title,
          description: cmd.description,
          status: "active",
          updated_at: new Date().toISOString(),
        } as T;
      }
      case "upload_chat_attachment": {
        const name = (args.name ?? "file.txt") as string;
        return {
          id: `art-local-${Math.random().toString(36).slice(2, 8)}`,
          kind: "document",
          title: name,
          mime_type: "text/plain",
          created_at: new Date().toISOString(),
          current_version: "v1",
          versions: [{ id: "v1", version: 1, created_at: new Date().toISOString() }],
          review_state: "pending",
        } as unknown as T;
      }
      case "set_task_recurrence": {
        const cmd = args.cmd as { task_id: string; frequency: string; interval?: number; by_weekday?: string[] };
        this.tasks = this.tasks.map((t) =>
          t.id === cmd.task_id
            ? {
                ...t,
                recurrence: {
                  frequency: cmd.frequency,
                  interval: cmd.interval ?? 1,
                  by_weekday: cmd.by_weekday ?? [],
                },
                updated_at: now(),
              }
            : t,
        );
        return undefined as unknown as T;
      }
      case "clear_task_recurrence": {
        const taskId = (args.task_id ?? args.taskId) as string;
        this.tasks = this.tasks.map((t) =>
          t.id === taskId ? { ...t, recurrence: undefined, updated_at: now() } : t,
        );
        return undefined as unknown as T;
      }
      case "list_users":
        return [
          {
            id: "alice",
            display_name: "Алиса",
            email: "alice@example.com",
            availability: "unknown",
          },
          {
            id: "bob",
            display_name: "Борис",
            email: "bob@example.com",
            availability: "unknown",
          },
        ] as T;
      case "undelegate_task": {
        const taskId = (args.task_id ?? args.taskId) as string;
        this.tasks = this.tasks.map((t) =>
          t.id === taskId
            ? {
                ...t,
                delegated_agent_id: undefined,
                delegated_agent_task_id: undefined,
                status: "planned" as const,
                updated_at: now(),
              }
            : t,
        );
        return this.tasks.find((t) => t.id === taskId) as T;
      }
      case "save_artifact_file": {
        return `/mock/${(args.name ?? "file") as string}` as T;
      }
      case "complete_folder": {
        // Дополнение каталогов: dev-режим отвечает так же, как настоящая
        // машина, — домашний каталог при пустом вводе и его подкаталоги.
        const prefix = String(args.prefix ?? "").trim();
        const home = "/Users/dev";
        if (prefix === "" || prefix === "~") {
          return {
            base: home,
            current: { path: home, display: "~", name: "dev", is_git: false },
            candidates: [
              { path: `${home}/Projects`, display: "~/Projects", name: "Projects", is_git: false },
              { path: `${home}/Documents`, display: "~/Documents", name: "Documents", is_git: false },
              { path: `${home}/tmp`, display: "~/tmp", name: "tmp", is_git: false },
            ],
          } as T;
        }
        const normalized = prefix.replace(/\/$/, "");
        const known: Record<string, { name: string; is_git: boolean }[]> = {
          "/Users/dev/Projects": [
            { name: "backend", is_git: true },
            { name: "frontend", is_git: true },
            { name: "temporality", is_git: true },
            { name: "notes", is_git: false },
          ],
        };
        const children = known[normalized] ?? [];
        return {
          base: normalized,
          current: { path: normalized, display: normalized.replace(home, "~"), name: normalized.split("/").pop() ?? normalized, is_git: children.length > 0 },
          candidates: children
            .filter((child) => child.name.toLowerCase().startsWith(normalized.split("/").pop() === "" ? "" : "") || true)
            .map((child) => ({
              path: `${normalized}/${child.name}`,
              display: `${normalized.replace(home, "~")}/${child.name}`,
              name: child.name,
              is_git: child.is_git,
            })),
        } as T;
      }
      case "probe_folder": {
        const path = String(args.path ?? "").trim().replace(/\/$/, "");
        const isGit = path.includes("backend") || path.includes("frontend") || path.includes("temporality");
        return {
          path,
          exists: !path.includes("missing"),
          is_dir: !path.includes("missing"),
          is_git: isGit,
          name: path.split("/").pop() ?? path,
          branch: isGit ? "main" : undefined,
          under_home: path.startsWith("/Users/dev"),
        } as T;
      }
      case "terminal_open": {
        const sessionId = String(args.session_id ?? "");
        const typed = String(args.path ?? "");
        if (typed === "") throw new Error("рабочий каталог не указан");
        // Настоящий клиент раскрывает `~` и `$HOME` так же, как оболочка
        // (localruntime::paths::expand_user_path). Мок обязан делать то же
        // самое, иначе он скрывает ровно ту ошибку, ради которой написан этот
        // комментарий: раньше мок принимал `~/Projects/workspace`, а
        // настоящий терминал отвечал «неверный рабочий каталог», и в dev-режиме
        // баг было не поймать.
        const cwd = expandMockHome(typed);
        if (cwd.includes("missing")) throw new Error(`папка не найдена: ${typed} (искали: ${cwd})`);
        const info = {
          id: `term-${sessionId}-${this.terminals.length + 1}`,
          session_id: sessionId,
          cwd,
          // Начальное приглашение: настоящая оболочка сразу показывает строку
          // ввода, а не пустой экран.
          scrollback: `dev-оболочка, каталог ${cwd}\r\n$ `,
          shell: "/bin/zsh",
          cols: Number(args.cols ?? 100),
          rows: Number(args.rows ?? 28),
          alive: true,
        };
        this.terminals.push(info);
        return info as T;
      }
      case "terminal_list": {
        const sessionId = String(args.session_id ?? "");
        return this.terminals.filter((item) => item.session_id === sessionId) as T;
      }
      case "terminal_write": {
        const terminalId = String(args.terminal_id ?? "");
        const data = String(args.data ?? "");
        const terminal = this.terminals.find((item) => item.id === terminalId);
        if (terminal === undefined) throw new Error(`терминал не найден: ${terminalId}`);
        // Нажатия клавиш запоминаются как пришли — так тест может проверить,
        // что Tab, стрелки и Ctrl+C доходят до оболочки без искажений.
        this.terminalInput.push(data);
        // Оболочка dev-режима ведёт себя как настоящий PTY: сама эхоит ввод, а
        // выполняет строку только по Enter. Раньше каждая нажатая буква
        // считалась целой командой, и в терминале появлялось «выполнено: л».
        const line = (this.terminalLines[terminalId] ?? "") + data;
        let out: string;
        if (data.includes("\r") || data.includes("\n")) {
          const command = line.replace(/[\r\n]+$/, "").trim();
          this.terminalLines[terminalId] = "";
          out = `${command}\r\n${mockShellAnswer(command, terminal.cwd)}$ `;
        } else {
          this.terminalLines[terminalId] = line;
          // Эхо набранного — так же, как это делает настоящий терминал.
          out = data === "\t" ? "" : data;
        }
        terminal.scrollback += out;
        if (out !== "") {
          for (const handler of this.terminalHandlers) {
            handler({ terminal_id: terminalId, chunk: out });
          }
        }
        return undefined as T;
      }
      case "terminal_resize": {
        const terminalId = String(args.terminal_id ?? "");
        const cols = Number(args.cols ?? 0);
        const rows = Number(args.rows ?? 0);
        this.terminalSizes[terminalId] = [cols, rows];
        return undefined as T;
      }
      // Отладочные поверхности для тестов: что напечатано и до какого размера
      // растянули. В приложении их нет — это швы мока.
      case "terminal_debug_input":
        return [...this.terminalInput] as T;
      case "terminal_debug_sizes":
        return { ...this.terminalSizes } as T;
      case "terminal_debug_output": {
        const terminalId = String(args.terminal_id ?? "");
        const chunk = String(args.chunk ?? "");
        const terminal = this.terminals.find((item) => item.id === terminalId);
        if (terminal === undefined) throw new Error(`терминал не найден: ${terminalId}`);
        terminal.scrollback += chunk;
        for (const handler of this.terminalHandlers) {
          handler({ terminal_id: terminalId, chunk });
        }
        return undefined as T;
      }
      case "terminal_close": {
        const terminalId = String(args.terminal_id ?? "");
        this.terminals = this.terminals.filter((item) => item.id !== terminalId);
        return undefined as T;
      }
      case "list_artifacts":
      case "list_execution_sessions":
      case "list_calendar_conflicts":
      case "list_agent_activity":
        return [] as T;
      // Локальный исполнитель этой машины: dev-режим показывает то же, что и
      // подключённый Desktop, — узел в сети и доступные инструменты.
      case "list_execution_nodes":
        return [
          {
            id: "node-1",
            // owner в реестре сервера — это учётная запись, поэтому имя
            // машины живёт в name, а пользователь машины — в host_user.
            owner: "user-dev",
            host_user: "dev",
            os: "macOS",
            client_version: "0.1.0",
            available_tools: ["shell", "docker", "files"],
            connection_state: "connected",
            security_status: "ok",
            last_seen_at: now(),
            name: "MacBook Pro",
            home: "/Users/dev",
          },
        ] as T;
      // Среды исполнения (§7.3 переработки Desktop): в моке есть одна
      // workstation-среда, чтобы dev-режим и тесты шли по реальному пути
      // показа среды в сессии, а не по пустому списку.
      case "list_execution_targets":
        return [
          {
            id: "ws-node-1",
            owner_id: "dev",
            name: "MacBook Pro",
            type: "workstation",
            adapter: "connector",
            trust_level: "standard",
            enabled: true,
            capabilities: ["shell.exec"],
            node_id: "node-1",
            registered_at: now(),
            updated_at: now(),
            connection_state: "online",
            workspaces_count: 1,
          },
        ] as T;
      case "ecp_list_sessions":
        return [
          {
            id: "sess-1",
            target_id: "ws-node-1",
            run_id: "run-1",
            state: "connected",
            opened_at: now(),
            last_active: now(),
            closed: false,
            working_directory: "/Users/dev/Projects/backend",
          },
        ] as T;
      case "ecp_run_operations":
        return {
          run_id: String(args.run_id ?? "run-1"),
          generated_at: now(),
          summary: { total: 1, completed: 1, failed: 0, running: 0, cancelled: 0, timed_out: 0, unknown: 0 },
          operations: [
            {
              kind: "process",
              operation_id: "op-1",
              name: "shell.exec",
              title: "cargo test",
              status: "completed",
              actor: { id: "agent-1", type: "agent" },
              target_id: "ws-node-1",
            },
          ],
        } as T;
      case "ecp_console_tail":
        return {
          operation_id: String(args.operation_id ?? "op-1"),
          stdout_tail: "running 3 tests\ntest result: ok",
          stderr_tail: "",
        } as T;
      case "ecp_console_stream_start":
      case "ecp_console_stream_stop":
        return undefined as T;
      // Execution Control Plane (§8–§11): без сервера — честные пустые данные
      // («нет данных»), управляющие действия без ядра не исполняются.
      case "ecp_control_room":
        return {
          runs: [],
          attention_counts: { normal: 0, attention: 0, critical: 0, unknown: 0 },
          generated_at: now(),
        } as T;
      case "ecp_list_interventions":
        return [] as T;
      case "ecp_execution_events":
        return { events: [], next_cursor: "" } as T;
      case "ecp_run_operations":
        return {
          run_id: String(args.run_id ?? ""),
          summary: { total: 0, by_status: {}, unfinished: 0, denied: 0 },
          operations: [],
        } as T;
      case "ecp_run_intent_map":
        // §2.5: план не зафиксирован — пустые списки без имитации.
        return {
          run_id: String(args.run_id ?? ""),
          goal: { source: "unknown", known: false },
          current_stage: { kind: "unknown", label: "", run_status: "unknown" },
          plan: { recorded: false },
          declared_actions: [],
          actual_actions: [],
          deviations: [],
          unfinished_operations: [],
          risks: [],
          observability: { events_total: 0 },
        } as T;
      case "ecp_run_deviations":
        return {
          run_id: String(args.run_id ?? ""),
          plan_recorded: false,
          findings: [],
        } as T;
      case "ecp_list_alerts":
        return [] as T;
      case "ecp_list_watches":
        return [] as T;
      case "ecp_console_tail":
        return null as T;
      default:
        throw new Error(`MockDesktopClient: command not implemented: ${cmd}`);
    }
  }

  subscribe(handler: EventHandler): () => void {
    this.handlers.add(handler);
    // Вывод терминала приходит тем же каналом, что и события протокола, —
    // так компоненту не нужно знать, настоящий перед ним PTY или dev-режим.
    const terminalHandler = (chunk: { terminal_id: string; chunk: string }): void => {
      handler({ type: "terminal_data", payload: chunk } as unknown as ServerMessage);
    };
    this.terminalHandlers.add(terminalHandler);
    return () => {
      this.handlers.delete(handler);
      this.terminalHandlers.delete(terminalHandler);
    };
  }

  subscribeStateSnapshot(handler: () => void): () => void {
    this.snapshotHandlers.add(handler);
    return () => this.snapshotHandlers.delete(handler);
  }

  /** Тесты: применение снимка состояния (§16.3) — списки перечитываются. */
  notifyStateSnapshot(): void {
    for (const handler of [...this.snapshotHandlers]) handler();
  }

  send(_msg: ClientMessage): void {
    // mock: подтверждения не требуются
  }

  /** Тестовый снимок состояния. */
  snapshot(): UserStateSnapshot {
    return {
      taken_at: now(),
      tasks: this.tasks,
      projects: this.projects,
      workspaces: [],
      goals: [],
      calendar_events: this.calendarEvents,
      time_blocks: this.timeBlocks,
      inbox: this.inbox,
      agent_tasks: this.agentTasks,
      agents: this.agents,
      artifacts: [],
      hitl_requests: this.hitl,
      mandates: [],
      execution_nodes: [],
      execution_sessions: [],
      notifications: this.notifications,
    };
  }
}
