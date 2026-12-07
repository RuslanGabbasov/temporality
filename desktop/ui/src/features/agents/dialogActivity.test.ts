/**
 * Лента активности: ходы агента не пузырятся в таймлайне — они становятся
 * компактными строками прогресса; сбои ходов остаются видимыми сообщениями.
 */

import { describe, expect, it } from "vitest";

import type { DialogMessage } from "../../api/types";
import { splitDialog } from "./dialogActivity";

function message(overrides: Partial<DialogMessage> & { id: string }): DialogMessage {
  return {
    role: "agent",
    content: "текст",
    created_at: "2026-12-07T12:00:00.000Z",
    done: true,
    attachment_ids: [],
    linked_task_ids: [],
    ...overrides,
  };
}

describe("splitDialog", () => {
  it("moves turn progress into the activity feed", () => {
    const { bubbles, activity } = splitDialog([
      message({ id: "u", role: "user", content: "вопрос" }),
      message({ id: "t1", role: "system", kind: "turn", content: "Ход 53 завершён" }),
      message({ id: "t2", role: "system", kind: "turn", content: "Ход 54 завершён" }),
      message({ id: "a", content: "ответ" }),
    ]);
    expect(bubbles.map((item) => item.id)).toEqual(["u", "a"]);
    expect(activity.map((item) => item.text)).toEqual(["Ход 53 завершён", "Ход 54 завершён"]);
  });

  it("keeps turn failures visible as messages", () => {
    const { bubbles, activity } = splitDialog([
      message({ id: "f", role: "system", kind: "turn_failed", content: "Ход 3: сбой" }),
    ]);
    expect(bubbles.map((item) => item.id)).toEqual(["f"]);
    expect(activity).toEqual([]);
  });

  it("treats legacy system messages (old server, no kind) as activity lines", () => {
    const { bubbles, activity } = splitDialog([
      message({ id: "old", role: "system", content: "Ход 2 завершён" }),
    ]);
    expect(bubbles).toEqual([]);
    expect(activity.map((item) => item.id)).toEqual(["old"]);
  });
});
