/**
 * Демо-данные Team OS для dev/mock-режима: формы соответствуют серверному
 * desktop-view (§4–§13) — прогресс в процентах, этапы planned|active|completed,
 * обсуждения open|closed, бюджеты и сводка затрат. В десктоп-приложении с
 * сервером фикстуры не используются (сервер — источник истины, §2.2).
 */

import type { ActivityEntry, AgentTask, Goal, Task } from "../../api/types";
import type { CostSummary, TeamBudget, WorkspaceBundle } from "./types";

const hoursAgo = (h: number): string => new Date(Date.now() - h * 3600_000).toISOString();
const hoursAhead = (h: number): string => new Date(Date.now() + h * 3600_000).toISOString();

export const CURRENT_USER_ID = "person-1";

/** Бюджеты-лимиты демо-workspace (§12.3). */
export function demoBudgets(): TeamBudget[] {
  return [
    {
      id: "budget-1",
      scope_kind: "workspace",
      scope_id: "ws-1",
      limit_usd: 500,
      period_kind: "total",
      warn_threshold_pct: 80,
      on_exceed: "warn",
    },
  ];
}

/** Сводка затрат демо-workspace (§12.4): журнал ещё не запечатан. */
export function demoCostSummary(): CostSummary {
  return {
    scope: "workspace",
    scope_id: "ws-1",
    workspace_id: "ws-1",
    complete: false,
    note: "журнал стоимости ещё не запечатан за период",
    spend: {
      total_cost_usd: 210,
      total_tokens: 740_000,
      prompt_tokens: 520_000,
      completion_tokens: 220_000,
      cached_tokens: 60_000,
      run_count: 12,
      model_calls: 48,
      elapsed_ms: 5_400_000,
      active_ms: 1_200_000,
      first_started_at: hoursAgo(24 * 10),
      last_ended_at: hoursAgo(2),
    },
    budgets: demoBudgets(),
  };
}

export function demoBundles(): WorkspaceBundle[] {
  return [
    {
      workspace: {
        id: "ws-1",
        name: "Q4 Planning",
        purpose: "Подготовить и согласовать план работ на квартал",
        expected_outcome: "Согласованный план с бюджетом и ответственными",
        owner_id: "person-1",
        status: "active",
        members: [
          { person_id: "person-1", role: "owner", display_name: "Руслан" },
          { person_id: "person-2", role: "member", display_name: "Анна" },
          { person_id: "agent-1", role: "agent" },
        ],
        goal_ids: ["goal-1", "goal-2"],
        task_ids: ["wtask-1", "wtask-2", "wtask-3"],
        project_ids: [],
        agent_ids: ["agent-1"],
        artifact_ids: ["art-1"],
        stage_ids: ["stage-1", "stage-2", "stage-3"],
        progress: 55,
        created_at: hoursAgo(24 * 12),
        updated_at: hoursAgo(3),
      },
      budget: { limit_usd: 500, used_usd: 210, limit_tokens: 2_000_000, used_tokens: 740_000 },
      budgets: demoBudgets(),
      cost: demoCostSummary(),
      stages: [
        { id: "stage-1", workspace_id: "ws-1", title: "Сбор входных данных", position: 0, status: "completed" },
        { id: "stage-2", workspace_id: "ws-1", title: "Черновик плана", position: 1, status: "active", ends_at: hoursAhead(24 * 3) },
        { id: "stage-3", workspace_id: "ws-1", title: "Согласование", position: 2, status: "planned", ends_at: hoursAhead(24 * 10) },
      ],
      decisions: [
        {
          id: "dec-1",
          decided_at: hoursAgo(24 * 5),
          actor: "person-1",
          decision: "approve",
          summary: "Согласован формат бюджета (по направлениям)",
        },
        {
          id: "dec-2",
          decided_at: hoursAgo(24 * 2),
          actor: "person-1",
          decision: "grant_scoped_permission",
          summary: "Выдано полномочие agent-1 на чтение финансовых сводок",
        },
      ],
      discussions: [
        {
          id: "disc-1",
          workspace_id: "ws-1",
          title: "Структура плана: направления и владельцы",
          state: "open",
          created_by: "person-2",
          message_count: 2,
          created_at: hoursAgo(20),
          updated_at: hoursAgo(18),
        },
        {
          id: "disc-2",
          workspace_id: "ws-1",
          title: "Формат бюджетной сводки",
          state: "closed",
          created_by: "person-1",
          message_count: 1,
          created_at: hoursAgo(24 * 5),
          updated_at: hoursAgo(24 * 4),
        },
      ],
      dependencies: [
        {
          id: "dep-1",
          from: "Черновик плана",
          to: "Бюджет Q4",
          kind: "blocked_by",
          note: "Черновик зависит от финальных цифр бюджета",
        },
        {
          id: "dep-2",
          from: "Согласование плана",
          to: "Desktop Launch",
          kind: "handoff",
          note: "План передаётся команде запуска",
        },
      ],
    },
    {
      workspace: {
        id: "ws-2",
        name: "Desktop Launch",
        purpose: "Подготовить запуск Temporality Desktop",
        expected_outcome: "Релиз-кандидат и план миграции",
        owner_id: "person-2",
        status: "active",
        members: [
          { person_id: "person-1", role: "member", display_name: "Руслан" },
          { person_id: "person-2", role: "owner", display_name: "Анна" },
        ],
        goal_ids: ["goal-3"],
        task_ids: ["wtask-4", "wtask-5"],
        project_ids: [],
        agent_ids: ["agent-1", "agent-2"],
        artifact_ids: ["art-2"],
        stage_ids: ["stage-4", "stage-5"],
        progress: 30,
        created_at: hoursAgo(24 * 30),
        updated_at: hoursAgo(12),
      },
      budget: { limit_usd: 300, used_usd: 290 },
      budgets: [
        {
          id: "budget-2",
          scope_kind: "workspace",
          scope_id: "ws-2",
          limit_usd: 300,
          period_kind: "total",
          warn_threshold_pct: 90,
          on_exceed: "pause",
        },
      ],
      cost: {
        scope: "workspace",
        scope_id: "ws-2",
        workspace_id: "ws-2",
        complete: true,
        spend: {
          total_cost_usd: 290,
          total_tokens: 910_000,
          run_count: 8,
          model_calls: 31,
          elapsed_ms: 3_100_000,
          active_ms: 900_000,
        },
        budgets: [],
      },
      stages: [
        { id: "stage-4", workspace_id: "ws-2", title: "Фичи", position: 0, status: "active", ends_at: hoursAhead(24 * 7) },
        { id: "stage-5", workspace_id: "ws-2", title: "Стабилизация", position: 1, status: "planned", ends_at: hoursAhead(24 * 21) },
      ],
      decisions: [
        {
          id: "dec-3",
          decided_at: hoursAgo(24),
          actor: "person-1",
          decision: "defer",
          summary: "Решение по иконкам отложено до релиз-кандидата",
        },
      ],
      discussions: [],
      dependencies: [
        {
          id: "dep-3",
          from: "Релиз-кандидат",
          to: "Внешняя система: CI",
          kind: "external",
          note: "Сборка выполняется во внешнем CI",
        },
      ],
    },
  ];
}

export function demoGoals(): Goal[] {
  return [
    {
      id: "goal-1",
      workspace_id: "ws-1",
      title: "План на квартал согласован до 20 декабря",
      description: "План утверждён всеми владельцами направлений",
      status: "active",
      owner_id: "person-1",
      priority: "high",
      progress_kind: "criteria",
      due_at: hoursAhead(24 * 6),
      progress: 60,
      criteria: [
        { id: "crit-1", kind: "checkbox", title: "Черновик собран", weight: 1, done: true },
        { id: "crit-2", kind: "percent", title: "Согласование", weight: 2, current: 50 },
      ],
      created_at: hoursAgo(24 * 10),
      updated_at: hoursAgo(10),
    },
    {
      id: "goal-2",
      workspace_id: "ws-1",
      title: "Бюджет утверждён финансовым блоком",
      status: "draft",
      owner_id: "person-1",
      priority: "critical",
      due_at: hoursAhead(24 * 12),
      progress: 40,
      created_at: hoursAgo(24 * 9),
      updated_at: hoursAgo(30),
    },
    {
      id: "goal-3",
      workspace_id: "ws-2",
      title: "Релиз-кандидат Desktop собран",
      status: "active",
      owner_id: "person-2",
      priority: "high",
      progress_kind: "tasks",
      due_at: hoursAhead(24 * 14),
      progress: 70,
      created_at: hoursAgo(24 * 20),
      updated_at: hoursAgo(20),
    },
    {
      id: "goal-4",
      workspace_id: "ws-2",
      title: "Документация миграции подготовлена",
      status: "missed",
      owner_id: "person-2",
      due_at: hoursAgo(24 * 2),
      // progress отсутствует — «не вычислим», UI показывает «—».
      created_at: hoursAgo(24 * 3),
      updated_at: hoursAgo(24 * 3),
    },
  ];
}

export function demoTasks(): Task[] {
  return [
    {
      id: "wtask-1",
      title: "Свести черновик плана Q4",
      status: "in_progress",
      priority: "high",
      due_at: hoursAhead(20),
      workspace_ids: ["ws-1"],
      delegated_agent_id: "agent-1",
      delegated_agent_task_id: "at-1",
      created_at: hoursAgo(24 * 4),
      updated_at: hoursAgo(2),
    },
    {
      id: "wtask-2",
      title: "Согласовать бюджет с финансами",
      status: "blocked",
      priority: "critical",
      due_at: hoursAgo(6),
      workspace_ids: ["ws-1"],
      created_at: hoursAgo(24 * 6),
      updated_at: hoursAgo(24 * 4),
    },
    {
      id: "wtask-3",
      title: "Подготовить презентацию плана",
      status: "planned",
      priority: "normal",
      due_at: hoursAhead(24 * 4),
      workspace_ids: ["ws-1"],
      created_at: hoursAgo(24 * 3),
      updated_at: hoursAgo(24),
    },
    {
      id: "wtask-4",
      title: "Обновить иконки приложения",
      status: "delegated",
      priority: "normal",
      due_at: hoursAhead(24 * 8),
      workspace_ids: ["ws-2"],
      delegated_agent_id: "agent-2",
      delegated_agent_task_id: "at-2",
      created_at: hoursAgo(24 * 5),
      updated_at: hoursAgo(5),
    },
    {
      id: "wtask-5",
      title: "Проверить сценарий обновления",
      status: "completed",
      priority: "high",
      workspace_ids: ["ws-2"],
      created_at: hoursAgo(24 * 8),
      updated_at: hoursAgo(24 * 2),
      completed_at: hoursAgo(24 * 2),
    },
  ];
}

export function demoAgentTasks(): AgentTask[] {
  return [
    {
      id: "at-1",
      agent_id: "agent-1",
      source_task_id: "wtask-1",
      workspace_id: "ws-1",
      title: "Сводка встречи по бюджету",
      status: "running",
      stage: "сопоставление статей",
      expected_result: "Сводка с пунктами действий",
      progress: 0.55,
      budget_used: { tokens: 42_000, cost_usd: 1.2 },
      artifact_ids: ["art-1"],
      created_at: hoursAgo(3),
      updated_at: hoursAgo(1),
    },
    {
      id: "at-2",
      agent_id: "agent-2",
      source_task_id: "wtask-4",
      workspace_id: "ws-2",
      title: "Подбор иконок для Desktop",
      status: "blocked",
      stage: "поиск вариантов",
      blocked_reason: "нет доступа к бренд-материалам",
      expected_result: "Набор иконок в трёх стилях",
      progress: 0.2,
      artifact_ids: ["art-2"],
      created_at: hoursAgo(8),
      updated_at: hoursAgo(4),
    },
  ];
}

export function demoActivity(): ActivityEntry[] {
  return [
    {
      id: "act-1",
      workspace_id: "ws-1",
      occurred_at: hoursAgo(1),
      actor: "agent-1",
      event_type: "artifact_created",
      summary: "Агент подготовил черновик сводки по бюджету",
      correlation_id: "at-1",
    },
    {
      id: "act-2",
      workspace_id: "ws-1",
      occurred_at: hoursAgo(5),
      actor: "person-2",
      event_type: "comment",
      summary: "Анна прокомментировала структуру плана",
    },
    {
      id: "act-3",
      workspace_id: "ws-1",
      occurred_at: hoursAgo(24 * 2),
      actor: "person-1",
      event_type: "decision",
      summary: "Согласован формат бюджета",
    },
    {
      id: "act-4",
      workspace_id: "ws-2",
      occurred_at: hoursAgo(12),
      actor: "agent-2",
      event_type: "blocked",
      summary: "Задача «Подбор иконок» заблокирована: нет доступа к бренд-материалам",
    },
    {
      id: "act-5",
      workspace_id: "ws-2",
      occurred_at: hoursAgo(24),
      actor: "person-1",
      event_type: "decision",
      summary: "Решение по иконкам отложено до релиз-кандидата",
    },
  ];
}
