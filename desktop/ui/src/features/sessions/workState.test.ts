import { describe, expect, it } from "vitest";

import type { AgentRun, Artifact, HITLRequestWithContext, Task, WorkSession } from "../../api/types";
import { buildSessionDigest, buildSessionWorkState, hasDigestContent, hasWorkStateDetails } from "./workState";

const session: WorkSession = {
  id: "wsess-sync",
  title: "Переработка архитектуры синхронизации",
  description: "очередь изменений и повторы",
  created_at: "2026-12-20T10:00:00Z",
  links: [
    { session_id: "wsess-sync", kind: "dialog", ref_id: "at-1", added_at: "2026-12-20T10:00:00Z" },
    { session_id: "wsess-sync", kind: "task", ref_id: "task-1", added_at: "2026-12-20T10:00:00Z" },
    { session_id: "wsess-sync", kind: "run", ref_id: "run-1", added_at: "2026-12-20T10:00:00Z" },
    { session_id: "wsess-sync", kind: "run", ref_id: "run-2", added_at: "2026-12-20T10:00:00Z" },
  ],
};

const runs: AgentRun[] = [
  { run_id: "run-1", title: "Починить очередь", status: "completed", completed_at: "2026-12-25T10:00:00Z" },
  { run_id: "run-2", title: "Переписать повторы", status: "running", started_at: "2026-12-26T09:00:00Z" },
  { run_id: "run-999", title: "Чужая работа", status: "completed", completed_at: "2026-12-25T10:00:00Z" },
] as AgentRun[];

const artifacts = [
  { id: "art-1", title: "Отчёт по очереди", review_state: "approved", agent_task_id: "at-1", created_at: "2026-12-24T10:00:00Z" },
  { id: "art-2", title: "План повторов", review_state: "pending", agent_task_id: "at-1", created_at: "2026-12-26T08:00:00Z" },
  { id: "art-999", title: "Чужой результат", review_state: "pending", agent_task_id: "at-999", created_at: "2026-12-26T08:00:00Z" },
] as Artifact[];

const hitl = [
  {
    state: "pending",
    request: { id: "hreq-1", reason: "Какую ветку использовать?", run_id: "run-1", created_at: "2026-12-26T07:00:00Z", requester: "a", effect_summary: "", affected_resources: [], risks: [], reviewer_summaries: [], risk: "R2", critical: false },
  },
  {
    state: "decided",
    request: { id: "hreq-2", reason: "Разрешить рестарт?", run_id: "run-2", created_at: "2026-12-25T07:00:00Z", requester: "a", effect_summary: "", affected_resources: [], risks: [], reviewer_summaries: [], risk: "R2", critical: false },
  },
  {
    state: "pending",
    request: { id: "hreq-999", reason: "Чужой вопрос", run_id: "run-999", created_at: "2026-12-26T07:00:00Z", requester: "a", effect_summary: "", affected_resources: [], risks: [], reviewer_summaries: [], risk: "R2", critical: false },
  },
] as HITLRequestWithContext[];

const tasks = [
  { id: "task-1", title: "Разобрать очередь", status: "in_progress", priority: "high", workspace_ids: [], created_at: "2026-12-20T10:00:00Z", updated_at: "2026-12-26T06:00:00Z" },
  { id: "task-2", title: "Чужая задача", status: "in_progress", priority: "low", workspace_ids: [], created_at: "2026-12-20T10:00:00Z", updated_at: "2026-12-26T06:00:00Z" },
] as Task[];

describe("актуальная картина работы (§8)", () => {
  it("собирает цель, результаты, вопросы, решения и незавершённую работу", () => {
    const state = buildSessionWorkState({
      session,
      runs,
      artifacts,
      hitl,
      tasks,
      projectName: "Omni",
      sagaTitle: "Синхронизация",
    });

    expect(state.goal).toEqual({
      title: "Переработка архитектуры синхронизации",
      subject: "очередь изменений и повторы",
      project: "Omni",
      saga: "Синхронизация",
    });
    // Достигнутые: завершённый запуск и принятый результат.
    expect(state.results.map((item) => item.title)).toEqual(["Починить очередь", "Отчёт по очереди"]);
    // Открытые вопросы и принятые решения разделены.
    expect(state.openQuestions.map((item) => item.title)).toEqual(["Какую ветку использовать?"]);
    expect(state.decisions.map((item) => item.title)).toEqual(["Разрешить рестарт?"]);
    expect(state.unfinishedWork.map((item) => item.title)).toEqual(["Разобрать очередь"]);
    expect(state.activeRuns.map((item) => item.title)).toEqual(["Переписать повторы"]);
    expect(state.awaitingReview.map((item) => item.title)).toEqual(["План повторов"]);
  });

  it("каждый пункт ссылается на свой источник (§8.1)", () => {
    const state = buildSessionWorkState({ session, runs, artifacts, hitl, tasks });
    expect(state.results[0]!.ref).toEqual({ kind: "run", id: "run-1" });
    expect(state.awaitingReview[0]!.ref).toEqual({ kind: "artifact", id: "art-2" });
    expect(state.openQuestions[0]!.ref).toEqual({ kind: "request", id: "hreq-1" });
    expect(state.unfinishedWork[0]!.ref).toEqual({ kind: "task", id: "task-1" });
  });

  it("чужие сущности проекта в картину работы не попадают", () => {
    const state = buildSessionWorkState({ session, runs, artifacts, hitl, tasks });
    const titles = [...state.results, ...state.openQuestions, ...state.decisions, ...state.unfinishedWork, ...state.activeRuns, ...state.awaitingReview].map((item) => item.title);
    expect(titles).not.toContain("Чужая работа");
    expect(titles).not.toContain("Чужой результат");
    expect(titles).not.toContain("Чужой вопрос");
    expect(titles).not.toContain("Чужая задача");
  });

  it("пустая сессия не дорисовывается", () => {
    const empty: WorkSession = { id: "wsess-empty", title: "Пустая сессия", created_at: "2026-12-26T10:00:00Z", links: [] };
    const state = buildSessionWorkState({ session: empty });
    expect(state.goal.title).toBe("Пустая сессия");
    expect(state.results).toEqual([]);
    expect(state.openQuestions).toEqual([]);
    expect(hasWorkStateDetails(state)).toBe(false);
  });
});

describe("компактная сводка сессии (§7.3)", () => {
  const state = buildSessionWorkState({ session, runs, artifacts, hitl, tasks });

  it("отделяет то, что идёт само, от того, что требует участия", () => {
    const digest = buildSessionDigest({
      state,
      dialogs: [
        { id: "at-1", status: "running" },
        { id: "at-2", status: "blocked" },
      ],
    });
    // Выполняется (диалог at-1), готово (run-1 и принятый артефакт).
    expect(digest.progress).toEqual([
      { kind: "running", count: 1 },
      { kind: "done", count: 2 },
    ]);
    // Проблема важнее вопроса и результата на проверке (§9.4).
    expect(digest.attention).toEqual([
      { kind: "blocked", count: 1 },
      { kind: "questions", count: 1 },
      { kind: "review", count: 1 },
    ]);
    expect(hasDigestContent(digest)).toBe(true);
  });

  it("не считает дважды работу, которая идёт и в диалоге, и в его запуске", () => {
    const digest = buildSessionDigest({
      state,
      dialogs: [{ id: "at-1", status: "running" }],
      runs: [
        // Тот же диалог at-1 — это одна работа, а не две.
        { run_id: "run-1", task_id: "at-1", status: "running" },
        // Запуск без своего диалога считается отдельно.
        { run_id: "run-2", status: "running" },
      ],
    });
    expect(digest.progress.find((part) => part.kind === "running")?.count).toBe(2);
  });

  it("пустая сессия не показывает сводку вовсе", () => {
    const digest = buildSessionDigest({ dialogs: [] });
    expect(digest).toEqual({ progress: [], attention: [] });
    expect(hasDigestContent(digest)).toBe(false);
  });
});
