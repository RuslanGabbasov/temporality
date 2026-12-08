/**
 * Модель контекстной панели (§3.2): блоки строятся только из контекста
 * текущего потока — без фиктивных данных и дублей.
 */

import { describe, expect, it } from "vitest";

import type { TimelineItem, TimelineMessageLike } from "@temporality/ui-core";
import { buildTimeline } from "@temporality/ui-core";
import type { Artifact } from "../../api/types";
import { buildContextModel } from "./contextModel";

const t = (key: string): string => key;

function msg(overrides: Partial<TimelineMessageLike> & { id: string }): TimelineMessageLike {
  return {
    role: "system",
    content: "",
    created_at: "2026-12-08T10:00:00.000Z",
    ...overrides,
  };
}

function artifact(overrides: Partial<Artifact> & { id: string }): Artifact {
  return {
    kind: "document",
    title: overrides.id,
    created_at: "2026-12-08T09:00:00.000Z",
    current_version: "v1",
    versions: [],
    review_state: "pending",
    ...overrides,
  };
}

describe("buildContextModel", () => {
  it("артефакты собираются из задачи, вложений и связи с задачей — без дублей", () => {
    const model = buildContextModel(
      { id: "at-1", artifact_ids: ["art-1"] },
      [{ attachment_ids: ["art-2", "art-1"], linked_task_ids: [] }],
      [],
      [
        artifact({ id: "art-1", agent_task_id: "at-1" }),
        artifact({ id: "art-2" }),
        artifact({ id: "art-3", agent_task_id: "at-2" }),
      ],
    );
    expect(model.artifacts.map((item) => item.id)).toEqual(["art-1", "art-2"]);
  });

  it("вопросы HITL — только ожидающие решения", () => {
    const timeline: TimelineItem[] = buildTimeline(
      [
        msg({ id: "q-1", kind: "hitl", event: "human.requested", data: { operation_id: "h-1", question: "Утвердить?" } }),
        msg({ id: "q-2", kind: "hitl", event: "human.requested", data: { operation_id: "h-2", question: "Деплой?" } }),
        msg({ id: "q-3", kind: "hitl", event: "human.answered", data: { operation_id: "h-2", response: "да" } }),
      ],
      t,
      "ru",
    );
    const model = buildContextModel(undefined, [], timeline, []);
    expect(model.pendingQuestions.map((question) => question.id)).toEqual(["h-1"]);
  });

  it("делегирования и инструменты группируются и не дублируются", () => {
    const timeline: TimelineItem[] = buildTimeline(
      [
        msg({ id: "d-1", kind: "event", event: "agent.asked", data: { to_agent: "researcher" } }),
        msg({ id: "d-2", kind: "event", event: "agent.answer.received", data: { from_agent: "researcher" } }),
        msg({ id: "t-1", kind: "tool", event: "tool.started", data: { operation_id: "op-1", tool: "run_command" } }),
        msg({ id: "t-2", kind: "tool", event: "tool.started", data: { operation_id: "op-2", tool: "run_command" } }),
        msg({ id: "t-3", kind: "tool", event: "tool.started", data: { operation_id: "op-3", tool: "read_file" } }),
      ],
      t,
      "ru",
    );
    const model = buildContextModel(undefined, [], timeline, []);
    expect(model.delegations).toEqual([{ peer: "researcher", state: "answered" }]);
    expect(model.tools).toEqual(["run_command", "read_file"]);
  });

  it("связанные задачи собираются из сообщений без дублей", () => {
    const model = buildContextModel(
      undefined,
      [
        { attachment_ids: [], linked_task_ids: ["task-1"] },
        { attachment_ids: [], linked_task_ids: ["task-1", "task-2"] },
      ],
      [],
      [],
    );
    expect(model.relatedTaskIds).toEqual(["task-1", "task-2"]);
  });

  it("пустой контекст — пустая модель", () => {
    const model = buildContextModel(undefined, [], [], []);
    expect(model).toEqual({
      artifacts: [],
      pendingQuestions: [],
      delegations: [],
      tools: [],
      relatedTaskIds: [],
    });
  });
});
