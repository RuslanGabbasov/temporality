import { beforeAll, describe, expect, it } from "vitest";

import type {
  AgentTask,
  CalendarEvent,
  HITLRequestWithContext,
  SupervisorProblemReport,
  SupervisorRecommendationReport,
  SupervisorReport,
  Task,
  TimeBlock,
} from "../../api/types";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import type { DesktopClient } from "../../api/client";

import {
  analyzeCommitments,
  cardFromSuggestion,
  cardsFromReport,
  dayLoad,
  delegationCandidates,
  deriveSupervisorCards,
  mergeCards,
  stalledTasks,
} from "./personal";
import type { PersonalInput } from "./personal";
import { suggestionFingerprint } from "./suggestions";

const now = new Date(2026, 0, 5, 9, 0);

function task(id: string, options: Partial<Task> = {}): Task {
  return {
    id,
    title: `Задача ${id}`,
    status: "planned",
    priority: "normal",
    workspace_ids: [],
    created_at: new Date(2026, 0, 1).toISOString(),
    updated_at: new Date(2026, 0, 5, 9, 0).toISOString(),
    ...options,
  };
}

function event(id: string, startHour: number, endHour: number, attendees: string[] = []): CalendarEvent {
  return {
    id,
    title: `Встреча ${id}`,
    start: new Date(2026, 0, 5, startHour, 0).toISOString(),
    end: new Date(2026, 0, 5, endHour, 0).toISOString(),
    all_day: false,
    calendar_id: "work",
    attendees,
    recurring: false,
  };
}

function block(id: string, startHour: number, endHour: number, taskId?: string): TimeBlock {
  return {
    id,
    title: `Блок ${id}`,
    start: new Date(2026, 0, 5, startHour, 0).toISOString(),
    end: new Date(2026, 0, 5, endHour, 0).toISOString(),
    focus: false,
    ...(taskId !== undefined ? { task_id: taskId } : {}),
  };
}

function agentTask(id: string, options: Partial<AgentTask> = {}): AgentTask {
  return {
    id,
    agent_id: "agent-1",
    title: `Задача агента ${id}`,
    status: "running",
    artifact_ids: [],
    created_at: new Date(2026, 0, 1).toISOString(),
    updated_at: new Date(2026, 0, 5).toISOString(),
    ...options,
  };
}

function approval(id: string, createdAt: string, state: HITLRequestWithContext["state"] = "pending"): HITLRequestWithContext {
  return {
    request: {
      id,
      requester: "agent",
      reason: "нужно решение",
      effect_summary: "изменение плана",
      affected_resources: [],
      risks: [],
      reviewer_summaries: [],
      risk: "R2",
      created_at: createdAt,
      critical: false,
    },
    state,
  };
}

function input(overrides: Partial<PersonalInput> = {}): PersonalInput {
  return { now, tasks: [], events: [], blocks: [], ...overrides };
}

beforeAll(() => setLocale("ru"));

describe("dayLoad: перегрузка дня", () => {
  it("считает события, блоки и непокрытые оценки задач", () => {
    const load = dayLoad(
      input({
        events: [event("e1", 9, 13)],
        blocks: [block("b1", 13, 17, "t-cover")],
        tasks: [
          task("t-cover", { estimate_minutes: 300 }),
          task("t-free", { estimate_minutes: 120, due_at: new Date(2026, 0, 5, 18).toISOString() }),
        ],
      }),
    );
    expect(load.loadMinutes).toBe(240 + 240 + 120);
    expect(load.overloaded).toBe(true);
  });

  it("не перегружено при бюджете", () => {
    const load = dayLoad(input({ events: [event("e1", 10, 11)] }));
    expect(load.overloaded).toBe(false);
    expect(load.budgetMinutes).toBe(480);
  });
});

describe("deriveSupervisorCards: детекторы проблем", () => {
  it("перегрузка → replan_day / reduce_commitments", () => {
    const cards = deriveSupervisorCards(
      input({ events: [event("e1", 9, 17), event("e2", 17, 22)] }),
    );
    const overload = cards.find((c) => c.problem.kind === "overload");
    expect(overload).toBeDefined();
    expect(overload!.severity).toBe("critical");
    expect(overload!.recommendation.kind).toBe("reduce_commitments");
    expect(overload!.recommendation.rationale).toContain("Обязательств больше рабочего времени");
    expect(overload!.suggestion.id.startsWith("personal:")).toBe(true);
  });

  it("конфликт со встречей с участниками требует полномочий", () => {
    const cards = deriveSupervisorCards(
      input({ events: [event("e1", 10, 11, ["p2"])], blocks: [block("b1", 10, 12)] }),
    );
    const conflict = cards.find((c) => c.problem.kind === "schedule_conflict");
    expect(conflict).toBeDefined();
    expect(conflict!.recommendation.requires_authority).toBe(true);
    expect(conflict!.recommendation.kind).toBe("move_task");
    expect(conflict!.suggestion.requires_authority).toBe(true);
  });

  it("забытое обязательство → reserve_time", () => {
    const cards = deriveSupervisorCards(
      input({
        tasks: [task("t1", { updated_at: new Date(2025, 11, 10).toISOString() })],
      }),
    );
    const forgotten = cards.find((c) => c.problem.kind === "forgotten_obligation");
    expect(forgotten).toBeDefined();
    expect(forgotten!.recommendation.kind).toBe("reserve_time");
    expect(forgotten!.suggestion.target_ids).toEqual(["t1"]);
  });

  it("приближающийся срок и просрочка", () => {
    const cards = deriveSupervisorCards(
      input({
        tasks: [
          task("t-over", { due_at: new Date(2026, 0, 4).toISOString() }),
          task("t-soon", { due_at: new Date(2026, 0, 6).toISOString(), priority: "high" }),
        ],
      }),
    );
    const overdue = cards.find((c) => c.suggestion.target_ids.includes("t-over"));
    const soon = cards.find((c) => c.suggestion.target_ids.includes("t-soon"));
    expect(overdue!.severity).toBe("critical");
    expect(soon!.severity).toBe("high");
    expect(overdue!.problem.kind).toBe("approaching_deadline");
  });

  it("задача без движения: blocked → ask_colleague, иначе move_task", () => {
    const cards = deriveSupervisorCards(
      input({
        tasks: [
          task("t-blocked", {
            status: "blocked",
            updated_at: new Date(2025, 11, 20).toISOString(),
          }),
          task("t-progress", {
            status: "in_progress",
            updated_at: new Date(2025, 11, 20).toISOString(),
          }),
        ],
      }),
    );
    const blocked = cards.find(
      (c) => c.problem.kind === "stalled_task" && c.suggestion.target_ids.includes("t-blocked"),
    );
    const progress = cards.find(
      (c) => c.problem.kind === "stalled_task" && c.suggestion.target_ids.includes("t-progress"),
    );
    expect(blocked!.recommendation.kind).toBe("ask_colleague");
    expect(blocked!.recommendation.requires_authority).toBe(true);
    expect(progress!.recommendation.kind).toBe("move_task");
    expect(progress!.recommendation.requires_authority).toBe(false);
  });

  it("несоответствие приоритетов: чужая задача требует полномочий", () => {
    const cards = deriveSupervisorCards(
      input({
        tasks: [
          task("t-low", {
            priority: "low",
            due_at: new Date(2026, 0, 6).toISOString(),
            assignee: "p2",
          }),
        ],
      }),
    );
    const mismatch = cards.find((c) => c.problem.kind === "priority_mismatch");
    expect(mismatch).toBeDefined();
    expect(mismatch!.recommendation.kind).toBe("change_priority");
    expect(mismatch!.recommendation.requires_authority).toBe(true);
  });

  it("командные блокировки и согласования", () => {
    const cards = deriveSupervisorCards(
      input({
        tasks: [task("t-team", { status: "blocked", workspace_ids: ["ws-1"] })],
        agentTasks: [agentTask("at-1", { status: "blocked", blocked_reason: "нет доступа" })],
        approvals: [approval("ap-1", new Date(2026, 0, 3).toISOString())],
      }),
    );
    const team = cards.find((c) => c.suggestion.target_ids.includes("t-team"));
    const agent = cards.find((c) => c.suggestion.target_ids.includes("at-1"));
    const pending = cards.find((c) => c.suggestion.target_ids.includes("ap-1"));
    expect(team!.problem.kind).toBe("team_blocker");
    expect(team!.recommendation.requires_authority).toBe(true);
    expect(agent!.recommendation.kind).toBe("ask_colleague");
    expect(pending!.problem.summary).toContain("ждёт решения");
  });

  it("кандидат на делегирование → delegate_to_agent", () => {
    const cards = deriveSupervisorCards(
      input({ tasks: [task("t1", { estimate_minutes: 90, priority: "low" })] }),
    );
    const candidate = cards.find((c) => c.problem.kind === "delegation_candidate");
    expect(candidate).toBeDefined();
    expect(candidate!.recommendation.kind).toBe("delegate_to_agent");
    expect(candidate!.recommendation.requires_authority).toBe(false);
    expect(candidate!.suggestion.kind).toBe("delegate_to_agent");
  });

  it("ранжирование по значимости и ограничение числа карточек", () => {
    const cards = deriveSupervisorCards(
      input({
        tasks: [
          task("t-over", { due_at: new Date(2026, 0, 4).toISOString() }),
          ...Array.from({ length: 10 }, (_, i) =>
            task(`t-routine-${i}`, { estimate_minutes: 60, priority: "low" }),
          ),
        ],
      }),
    );
    expect(cards.length).toBeLessThanOrEqual(6);
    expect(cards[0].problem.kind).toBe("approaching_deadline");
    expect(cards[0].severity).toBe("critical");
    const fingerprints = cards.map((c) => suggestionFingerprint(c.suggestion));
    expect(new Set(fingerprints).size).toBe(fingerprints.length);
  });
});

describe("вспомогательные секции My Day", () => {
  it("stalledTasks отбирает задачи без движения", () => {
    const tasks = [
      task("t1", { status: "in_progress", updated_at: new Date(2025, 11, 10).toISOString() }),
      task("t2", { status: "planned", updated_at: new Date(2025, 11, 10).toISOString() }),
    ];
    expect(stalledTasks(tasks, now).map((t) => t.id)).toEqual(["t1"]);
  });

  it("delegationCandidates отбирает рутину от часа", () => {
    const tasks = [
      task("t1", { estimate_minutes: 60 }),
      task("t2", { estimate_minutes: 30 }),
      task("t3", { estimate_minutes: 120, priority: "high" }),
      task("t4", { estimate_minutes: 120, delegated_agent_id: "agent-1" }),
    ];
    expect(delegationCandidates(tasks).map((t) => t.id)).toEqual(["t1"]);
  });
});

describe("mergeCards: предложения API приоритетнее", () => {
  it("API-предложения идут первыми, дубли по отпечатку убираются", () => {
    const api = [
      {
        id: "api-1",
        kind: "move_task",
        summary: "Перенести задачу",
        target_ids: ["t1"],
        requires_authority: false,
      },
    ];
    const personal = deriveSupervisorCards(
      input({ tasks: [task("t1", { estimate_minutes: 90, priority: "low" })] }),
    );
    const merged = mergeCards(api, personal);
    expect(merged[0].suggestion.id).toBe("api-1");
    expect(merged.some((c) => c.problem.kind === "delegation_candidate")).toBe(true);
    const fingerprints = merged.map((c) => suggestionFingerprint(c.suggestion));
    expect(new Set(fingerprints).size).toBe(fingerprints.length);
  });

  it("cardFromSuggestion сохраняет контракт", () => {
    const card = cardFromSuggestion({
      id: "api-2",
      kind: "rebalance",
      summary: "Перераспределить время",
      rationale: "причина",
      target_ids: ["t9"],
      requires_authority: true,
    });
    expect(card.suggestion.id).toBe("api-2");
    expect(card.recommendation.requires_authority).toBe(true);
    expect(card.problem.detail).toBe("причина");
  });
});

describe("analyzeCommitments: сквозной вызов Personal Supervisor", () => {
  const problem: SupervisorProblemReport = {
    kind: "approaching_deadline",
    severity: "high",
    summary: "Срок задачи наступает",
    detail: "Срок близко",
    target_ids: ["t-1"],
    due_at: "2026-01-06T00:00:00Z",
  };
  const recommendation: SupervisorRecommendationReport = {
    kind: "reserve_time",
    summary: "Выделить время",
    rationale: "Срок близко",
    target_ids: ["t-1"],
    requires_authority: false,
    problem_kind: "approaching_deadline",
    due_at: "2026-01-06T00:00:00Z",
  };

  it("строит карточки из отчёта Core", async () => {
    const report: SupervisorReport = {
      problems: [problem],
      recommendations: [recommendation],
      suggestions: [
        {
          id: "personal:approaching_deadline:t-1",
          kind: "reserve_time",
          summary: "Выделить время",
          rationale: "Срок близко",
          target_ids: ["t-1"],
          requires_authority: false,
        },
      ],
    };
    const client: DesktopClient = {
      invoke: async () => report as never,
      subscribe: () => () => undefined,
      send: () => undefined,
    };
    setDesktopClient(client);
    try {
      const cards = await analyzeCommitments(input());
      expect(cards).toHaveLength(1);
      expect(cards[0].suggestion.id).toBe("personal:approaching_deadline:t-1");
      expect(cards[0].problem.kind).toBe("approaching_deadline");
      expect(cards[0].recommendation.kind).toBe("reserve_time");
      expect(cards[0].severity).toBe("high");
    } finally {
      setDesktopClient(null);
    }
  });

  it("cardsFromReport дедуплицирует по отпечатку и без предложений строит их сам", () => {
    const stalled: SupervisorProblemReport = {
      kind: "stalled_task",
      severity: "medium",
      summary: "Задача без движения",
      detail: "нет обновлений",
      target_ids: ["t-1"],
    };
    const move: SupervisorRecommendationReport = {
      kind: "move_task",
      summary: "Перепланировать задачу",
      rationale: "нет обновлений",
      target_ids: ["t-1"],
      requires_authority: false,
      problem_kind: "stalled_task",
    };
    const cards = cardsFromReport({
      problems: [stalled, stalled],
      recommendations: [move, move],
      suggestions: [],
    });
    expect(cards).toHaveLength(1);
    expect(cards[0].suggestion.id.startsWith("personal:")).toBe(true);
  });

  it("падает на клиентское зеркало, когда команда недоступна (mock)", async () => {
    setDesktopClient(null);
    const localInput = () =>
      input({ tasks: [task("t1", { estimate_minutes: 90, priority: "low" })] });
    const local = deriveSupervisorCards(localInput());
    const cards = await analyzeCommitments(localInput());
    expect(cards.map((c) => c.suggestion.id)).toEqual(local.map((c) => c.suggestion.id));
  });
});
