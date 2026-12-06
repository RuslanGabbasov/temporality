/**
 * Модель dev-сервера протокола: минимальное состояние для снимков, журнал событий
 * с растущим курсором и обработчики команд protocol::api.
 *
 * Это инструмент разработки/интеграции: модель данных серверной платформы не дублируется,
 * состояние in-memory и служит только для проверки транспорта Desktop ↔ Server.
 */

import { randomUUID } from "node:crypto";

export const PROTOCOL_VERSION = "temporality.desktop/1";
export const EVENT_ENVELOPE_VERSION = "temporality.event/1";

const TOPICS_BY_FAMILY = {
  task: ["personal"],
  calendar: ["calendar"],
  agent: ["agents"],
  human: ["hitl"],
  tool: ["execution"],
  execution: ["execution"],
  result: ["execution"],
  mandate: ["agents", "workspaces"],
  supervisor: ["hitl", "agents"],
};

export function topicsFor(eventType) {
  const family = eventType.split(".")[0];
  return TOPICS_BY_FAMILY[family] ?? ["personal"];
}

function now() {
  return new Date().toISOString();
}

function ok(value = {}) {
  return { status: 200, value: { ok: true, ...value } };
}

function apiError(status, code, message, extra = {}) {
  return { status, value: { ok: false, code, message, ...extra } };
}

export class MockServerModel {
  constructor() {
    this.seq = 0;
    this.journal = [];
    this.pendingGap = false;
    this.listeners = new Set();
    this.taskSeq = 0;
    this.tasks = new Map();
    this.timeBlocks = new Map();
    this.agentTasks = new Map();
    this.hitl = new Map();
    this.artifacts = new Map();
    this.mandates = new Map();
    this.nodes = new Map();
    this.notifications = new Map();
    this.seed();
  }

  seed() {
    const at = now();
    this.planningSuggestions = new Map([
      [
        "suggestion-1",
        {
          id: "suggestion-1",
          kind: "time_block",
          summary: "Запланировать фокус-сессию",
          target_ids: ["task-1"],
          requires_authority: false,
        },
      ],
    ]);
    this.person = {
      id: "person-1",
      display_name: "Demo User",
      email: "demo@temporality.local",
      availability: "available",
    };
    this.projects = [
      {
        id: "project-1",
        name: "Desktop Foundation",
        outcome: "Рабочий dev-стенд",
        task_ids: [],
        members: ["person-1"],
        workspace_ids: [],
        agent_ids: [],
        artifact_ids: [],
        created_at: at,
        updated_at: at,
      },
    ];
    this.workspaces = [
      {
        id: "workspace-1",
        name: "Temporality",
        purpose: "Совместная работа",
        owner_id: "person-1",
        members: [{ person_id: "person-1", role: "owner" }],
        goal_ids: ["goal-1"],
        task_ids: [],
        project_ids: ["project-1"],
        agent_ids: ["agent-1"],
        artifact_ids: [],
        created_at: at,
        updated_at: at,
      },
    ];
    this.goals = [
      {
        id: "goal-1",
        workspace_id: "workspace-1",
        title: "Запустить desktop-клиент",
        status: "active",
        progress: 0.4,
        updated_at: at,
      },
    ];
    this.calendarEvents = new Map([
      [
        "cal-1",
        {
          id: "cal-1",
          title: "Daily standup",
          start: new Date(Date.now() + 3600_000).toISOString(),
          end: new Date(Date.now() + 5400_000).toISOString(),
          all_day: false,
          calendar_id: "work",
          attendees: ["person-1"],
          recurring: true,
        },
      ],
    ]);
    this.agents = new Map([
      ["agent-1", { id: "agent-1", name: "Research Agent", description: "Демо-агент", status: "idle" }],
    ]);
    this.agentTasks.set("agent-task-1", {
      id: "agent-task-1",
      agent_id: "agent-1",
      title: "Собрать материалы",
      status: "idle",
      stage: null,
      progress: 0,
      artifact_ids: [],
      created_at: at,
      updated_at: at,
    });
    this.createTask(
      { text: "Проверить подключение к mock-серверу" },
      { silent: true },
    );
    this.createTask(
      { text: "Прочитать ТЗ §16", due_at: new Date(Date.now() + 86400_000).toISOString() },
      { silent: true },
    );
    this.hitl.set("hitl-1", {
      request: {
        id: "hitl-1",
        requester: "agent-1",
        reason: "Отправить письмо клиенту",
        effect_summary: "Отправка внешнего email",
        affected_resources: ["mail:client@example.com"],
        risks: ["внешнее воздействие"],
        risk: "R2",
        created_at: at,
        critical: false,
      },
      state: "pending",
    });
    this.nodes.set("node-1", {
      id: "node-1",
      owner: "demo",
      os: "macos",
      client_version: "0.1.0",
      available_tools: ["shell", "files", "http"],
      connection_state: "connected",
      security_status: "ok",
      last_seen_at: at,
    });
    this.notifications.set("notif-1", {
      id: "notif-1",
      class: "informational",
      priority: "normal",
      title: "Mock-сервер готов",
      created_at: at,
      read: false,
    });
    this.notificationSettings = {
      do_not_disturb: false,
      min_native_class: "attention",
      per_origin: [],
    };
  }

  onEvent(listener) {
    this.listeners.add(listener);
    return () => this.listeners.delete(listener);
  }

  /** Включает сценарий gap: следующая пачка несёт gap=true и пропуск курсора. */
  armGap() {
    this.pendingGap = true;
    return this.seq;
  }

  appendEvent(eventType, data, { source = { id: "mock-server", kind: "dev" }, context = {} } = {}) {
    const gap = this.pendingGap;
    if (gap) {
      this.seq += 2;
      this.pendingGap = false;
    }
    this.seq += 1;
    const event = {
      version: EVENT_ENVELOPE_VERSION,
      event_id: randomUUID(),
      event_type: eventType,
      occurred_at: now(),
      source,
      context,
      data,
      evidence: [],
    };
    const entry = { cursor: String(this.seq), event, topics: topicsFor(eventType), gap };
    this.journal.push(entry);
    for (const listener of this.listeners) listener(entry);
    return entry;
  }

  snapshot() {
    return {
      taken_at: now(),
      person: this.person,
      tasks: [...this.tasks.values()].map((t) => t.task),
      projects: this.projects,
      workspaces: this.workspaces,
      goals: this.goals,
      calendar_events: [...this.calendarEvents.values()],
      time_blocks: [...this.timeBlocks.values()],
      inbox: [],
      agent_tasks: [...this.agentTasks.values()],
      agents: [...this.agents.values()],
      artifacts: [...this.artifacts.values()],
      hitl_requests: [...this.hitl.values()],
      mandates: [...this.mandates.values()],
      execution_nodes: [...this.nodes.values()],
      execution_sessions: [],
      notifications: [...this.notifications.values()],
      event_cursor: String(this.seq),
    };
  }

  createTask(command, { silent = false } = {}) {
    this.taskSeq += 1;
    const at = now();
    const id = `task-${this.taskSeq}`;
    const task = {
      id,
      title: command.title ?? command.text ?? "Без названия",
      status: "planned",
      priority: command.priority ?? "normal",
      due_at: command.due_at ?? null,
      scheduled_at: command.scheduled_at ?? null,
      estimate_minutes: command.estimate_minutes ?? null,
      project_id: command.project_id ?? null,
      source: command.source_inbox_item_id
        ? { system: "inbox", external_id: command.source_inbox_item_id }
        : null,
      workspace_ids: [],
      created_at: at,
      updated_at: at,
    };
    this.tasks.set(id, { task, version: 1 });
    if (!silent) this.appendEvent("task.created", { task, version: 1 });
    return task;
  }

  /** Обработка команды offline-очереди и API; operation — последний сегмент пути. */
  handleCommand(operation, body) {
    switch (operation) {
      case "auth.login":
        return ok({
          access_token: `mock-access-${randomUUID()}`,
          refresh_token: `mock-refresh-${randomUUID()}`,
          expires_at: new Date(Date.now() + 3600_000).toISOString(),
        });

      case "tasks.create": {
        const task = this.createTask(body ?? {});
        return ok({ task, server_version: 1 });
      }

      case "tasks.update": {
        const record = this.tasks.get(body?.task_id);
        if (!record) return apiError(404, "not_found", `task ${body?.task_id} not found`);
        if (body?.expected_version != null && body.expected_version !== record.version) {
          return apiError(409, "version_conflict", "version conflict", {
            conflict: true,
            server_version: record.version,
          });
        }
        const at = now();
        for (const field of ["title", "status", "priority", "due_at", "scheduled_at"]) {
          if (body[field] !== undefined && body[field] !== null) record.task[field] = body[field];
        }
        record.task.updated_at = at;
        record.version += 1;
        this.appendEvent("task.updated", { task: record.task, version: record.version });
        return ok({ task: record.task, server_version: record.version });
      }

      case "tasks.delegate": {
        const record = this.tasks.get(body?.task_id);
        if (!record) return apiError(404, "not_found", `task ${body?.task_id} not found`);
        record.task.delegated_agent_id = body.agent_id;
        record.task.status = "delegated";
        record.task.updated_at = now();
        record.version += 1;
        this.appendEvent("task.updated", { task: record.task, version: record.version });
        return ok({ task: record.task, server_version: record.version });
      }

      case "timeblocks.create": {
        const id = `tb-${randomUUID().slice(0, 8)}`;
        const block = {
          id,
          title: body?.title ?? "Time block",
          start: body?.start ?? now(),
          end: body?.end ?? now(),
          task_id: body?.task_id ?? null,
          recurrence: body?.recurrence ?? null,
          focus: body?.focus ?? false,
        };
        this.timeBlocks.set(id, block);
        return ok({ time_block: block });
      }

      case "timeblocks.list": {
        const blocks = [...this.timeBlocks.values()];
        const day = body?.day;
        if (!day) return ok({ time_blocks: blocks });
        const lo = Date.parse(`${day}T00:00:00Z`);
        const hi = lo + 24 * 3600_000;
        return ok({
          time_blocks: blocks.filter(
            (b) => Date.parse(b.start) < hi && Date.parse(b.end) > lo,
          ),
        });
      }

      case "projects.list":
        return ok({ projects: this.projects });

      case "agents.list":
        return ok({ agents: [...this.agents.values()] });

      case "notifications.settings.get":
        return ok({ settings: this.notificationSettings });

      case "notifications.settings.update": {
        const settings = body?.settings;
        if (!settings) return apiError(400, "bad_request", "settings is required");
        this.notificationSettings = { ...this.notificationSettings, ...settings };
        return ok({ settings: this.notificationSettings });
      }

      case "planning.resolve": {
        const { id, action } = body ?? {};
        if (action !== "accept" && action !== "dismiss") {
          return apiError(400, "bad_request", `invalid action: ${action}`);
        }
        if (!this.planningSuggestions.has(id)) {
          return apiError(404, "not_found", `suggestion ${id} not found`);
        }
        this.planningSuggestions.delete(id);
        return ok({ id, action });
      }

      case "messages.send":
        this.appendEvent("agent.message", {
          agent_id: body?.agent_id ?? null,
          agent_task_id: body?.agent_task_id ?? null,
          text: body?.text ?? "",
        });
        return ok();

      case "artifacts.review": {
        const artifact = this.artifacts.get(body?.artifact_id);
        if (!artifact) return apiError(404, "not_found", `artifact ${body?.artifact_id} not found`);
        artifact.review_state =
          body?.action === "approve" ? "approved" : body?.action === "reject" ? "rejected" : "changes_requested";
        return ok({ artifact });
      }

      case "hitl.decide": {
        const decision = body?.decision ?? {};
        const entry = this.hitl.get(decision.request_id);
        if (!entry) return apiError(404, "not_found", `hitl ${decision.request_id} not found`);
        entry.state = "decided";
        const granted = decision.decision === "approve";
        this.appendEvent(granted ? "human.approval_granted" : "human.approval_rejected", {
          request_id: decision.request_id,
        });
        return ok({ state: entry.state });
      }

      case "nodes.register": {
        const node = body?.node;
        if (!node?.id) return apiError(400, "bad_request", "node.id is required");
        this.nodes.set(node.id, { ...node, last_seen_at: now() });
        return ok({ node_id: node.id });
      }

      case "results.submit":
        this.appendEvent("result.inspected", { result: body?.result ?? null });
        return ok();

      case "mandates.change": {
        const mandate = body?.mandate;
        if (!mandate?.id) return apiError(400, "bad_request", "mandate.id is required");
        if (body?.action === "revoke") this.mandates.delete(mandate.id);
        else this.mandates.set(mandate.id, mandate);
        this.appendEvent("mandate.changed", { mandate, action: body?.action ?? "grant" });
        return ok({ mandate_id: mandate.id });
      }

      default:
        return apiError(404, "unknown_operation", `unknown operation: ${operation}`);
    }
  }

  /** Пачка событий после курсора с фильтром по topics (для resume). */
  batchAfter(fromCursor, topics) {
    const from = Number.parseInt(fromCursor ?? "0", 10) || 0;
    const entries = this.journal.filter(
      (e) => Number.parseInt(e.cursor, 10) > from && e.topics.some((t) => topics.includes(t)),
    );
    return {
      cursor: entries.length ? entries[entries.length - 1].cursor : String(this.seq),
      events: entries.map((e) => e.event),
      gap: false,
    };
  }
}
