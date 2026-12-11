import { afterEach, beforeEach, describe, expect, it } from "vitest";

import type { ServerMessage, TimeBlock } from "../../api/types";
import type { DesktopClient } from "../../api/client";
import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";

import {
  baseBlockId,
  blockInputForTask,
  createTimeBlock,
  deleteTimeBlock,
  getCalendarSession,
  loadCalendarData,
  makeLocalBlock,
  markSuggestionApplied,
  mergeBlocks,
  moveTimeBlock,
  recurrenceFor,
  resetCalendarSession,
  subscribeCalendarSession,
} from "./store";

/** Тестовый клиент: команды времени работают по контракту. */
class FakeCalendarClient implements DesktopClient {
  blocks = new Map<string, TimeBlock>();
  moved: Array<{ id: string; start: string; end: string }> = [];
  deleted: string[] = [];
  /** Когда true — команды удаления падают (сбой Core). */
  failDelete = false;

  async invoke<T>(cmd: string, args: Record<string, unknown> = {}): Promise<T> {
    switch (cmd) {
      case "create_time_block": {
        const input = args.cmd as { title: string; start: string; end: string; task_id?: string };
        const block: TimeBlock = {
          id: `tb-${this.blocks.size + 1}`,
          title: input.title,
          start: input.start,
          end: input.end,
          focus: false,
        };
        if (input.task_id) block.task_id = input.task_id;
        this.blocks.set(block.id, block);
        return block as T;
      }
      case "move_time_block": {
        const id = String(args.block_id ?? args.blockId);
        const existing = this.blocks.get(id);
        const moved: TimeBlock = {
          id,
          title: existing?.title ?? "block",
          start: String(args.start),
          end: String(args.end),
          focus: existing?.focus ?? false,
        };
        this.blocks.set(id, moved);
        this.moved.push({ id, start: moved.start, end: moved.end });
        return moved as T;
      }
      case "delete_time_block": {
        const id = String(args.block_id ?? args.blockId);
        if (this.failDelete) throw new Error("delete failed");
        this.blocks.delete(id);
        this.deleted.push(id);
        return undefined as T;
      }
      case "list_calendar_events":
      case "list_calendar_conflicts":
      case "list_planning_suggestions":
        return [] as T;
      case "list_time_blocks":
        return [...this.blocks.values()] as T;
      case "list_tasks":
        return [] as T;
      default:
        throw new Error(`unexpected command: ${cmd}`);
    }
  }

  subscribe(_handler: (msg: ServerMessage) => void): () => void {
    return () => undefined;
  }

  send(): void {
    // не используется
  }
}

/** Тестовый клиент: команды времени НЕ реализованы (сбой Core). */
class BrokenCalendarClient implements DesktopClient {
  async invoke<T>(cmd: string): Promise<T> {
    throw new Error(`command failed: ${cmd}`);
  }

  subscribe(_handler: (msg: ServerMessage) => void): () => void {
    return () => undefined;
  }

  send(): void {
    // не используется
  }
}

const day = new Date(2026, 0, 5);

describe("store: временные блоки", () => {
  beforeEach(() => {
    resetCalendarSession();
  });

  afterEach(() => {
    setDesktopClient(null);
    resetCalendarSession();
  });

  it("makeLocalBlock создаёт блок-выделение времени, а не задачу", () => {
    const block = makeLocalBlock({
      title: "Фокус",
      start: new Date(2026, 0, 5, 9, 0),
      end: new Date(2026, 0, 5, 10, 0),
      focus: true,
    });
    expect(block.task_id).toBeUndefined();
    expect(block.focus).toBe(true);
    expect(block.id.startsWith("tb-local-")).toBe(true);
  });

  it("blockInputForTask связывает блок с существующей задачей", () => {
    const input = blockInputForTask(
      {
        id: "t1",
        title: "Задача",
        status: "planned",
        priority: "normal",
        workspace_ids: [],
        created_at: day.toISOString(),
        updated_at: day.toISOString(),
      },
      new Date(2026, 0, 5, 9, 0),
      new Date(2026, 0, 5, 10, 0),
    );
    expect(input.taskId).toBe("t1");
    expect(input.title).toBe("Задача");
  });

  it("createTimeBlock синхронизируется с Core и заменяет локальный id", async () => {
    setDesktopClient(new FakeCalendarClient());
    const result = await createTimeBlock({
      title: "Обзор",
      start: new Date(2026, 0, 5, 10, 0),
      end: new Date(2026, 0, 5, 11, 0),
    });
    expect(result.synced).toBe(true);
    expect(result.block.id).toBe("tb-1");
    expect(getCalendarSession().blocks.map((block) => block.id)).toEqual(["tb-1"]);
    expect(getCalendarSession().unsyncedIds).toEqual([]);
  });

  it("при сбое команды блок остаётся локальным черновиком", async () => {
    setDesktopClient(new BrokenCalendarClient());
    const result = await createTimeBlock({
      title: "Черновик",
      start: new Date(2026, 0, 5, 12, 0),
      end: new Date(2026, 0, 5, 13, 0),
    });
    expect(result.synced).toBe(false);
    expect(getCalendarSession().blocks).toHaveLength(1);
    expect(getCalendarSession().unsyncedIds).toEqual([result.block.id]);
  });

  it("moveTimeBlock обновляет блок и отправляет границы в Core", async () => {
    const client = new FakeCalendarClient();
    setDesktopClient(client);
    const created = await createTimeBlock({
      title: "Обзор",
      start: new Date(2026, 0, 5, 10, 0),
      end: new Date(2026, 0, 5, 11, 0),
    });
    const moved = await moveTimeBlock(
      created.block,
      new Date(2026, 0, 5, 14, 0),
      new Date(2026, 0, 5, 15, 30),
    );
    expect(moved.synced).toBe(true);
    expect(client.moved).toEqual([
      { id: "tb-1", start: new Date(2026, 0, 5, 14, 0).toISOString(), end: new Date(2026, 0, 5, 15, 30).toISOString() },
    ]);
    expect(new Date(getCalendarSession().blocks[0]!.start).getHours()).toBe(14);
  });

  it("baseBlockId отрезает номер вхождения серии", () => {
    expect(baseBlockId("tb-1~3")).toBe("tb-1");
    expect(baseBlockId("tb-1")).toBe("tb-1");
  });

  it("recurrenceFor строит правило серии", () => {
    expect(recurrenceFor("none", day)).toBeUndefined();
    expect(recurrenceFor("daily", day)?.frequency).toBe("daily");
    expect(recurrenceFor("weekly", day)?.by_weekday).toEqual(["MO"]);
  });

  it("сессия уведомляет подписчиков об изменениях", async () => {
    setDesktopClient(new FakeCalendarClient());
    let notified = 0;
    const unsubscribe = subscribeCalendarSession(() => {
      notified += 1;
    });
    markSuggestionApplied("s1");
    expect(notified).toBe(1);
    expect(getCalendarSession().appliedSuggestionIds).toEqual(["s1"]);
    unsubscribe();
    markSuggestionApplied("s2");
    expect(notified).toBe(1);
  });

  it("loadCalendarData собирает события, задачи, конфликты и предложения", async () => {
    setDesktopClient(new MockDesktopClient());
    // Широкий диапазон: сидированные события мока могут быть на «сейчас».
    const snapshot = await loadCalendarData(
      { from: new Date(2000, 0, 1), to: new Date(2100, 0, 1) },
      day,
    );
    expect(Array.isArray(snapshot.events)).toBe(true);
    expect(snapshot.events.length).toBeGreaterThan(0);
    expect(snapshot.tasks.length).toBeGreaterThan(0);
    expect(Array.isArray(snapshot.apiConflicts)).toBe(true);
    expect(Array.isArray(snapshot.apiSuggestions)).toBe(true);
  });

  it("loadCalendarData возвращает серверные блоки через list_time_blocks", async () => {
    const client = new FakeCalendarClient();
    client.blocks.set("tb-srv", {
      id: "tb-srv",
      title: "Серверный блок",
      start: new Date(2026, 0, 5, 9, 0).toISOString(),
      end: new Date(2026, 0, 5, 10, 0).toISOString(),
      focus: false,
    });
    setDesktopClient(client);

    const snapshot = await loadCalendarData(
      { from: new Date(2000, 0, 1), to: new Date(2100, 0, 1) },
      day,
    );
    expect(snapshot.serverBlocks.map((block) => block.id)).toEqual(["tb-srv"]);
  });

  it("deleteTimeBlock убирает блок из сессии и подтверждается Core", async () => {
    const client = new FakeCalendarClient();
    setDesktopClient(client);
    const created = await createTimeBlock({
      title: "Обзор",
      start: new Date(2026, 0, 5, 10, 0),
      end: new Date(2026, 0, 5, 11, 0),
    });
    const ok = await deleteTimeBlock(created.block);
    expect(ok).toBe(true);
    expect(client.deleted).toEqual(["tb-1"]);
    expect(getCalendarSession().blocks).toHaveLength(0);
    expect(getCalendarSession().deletedIds).toEqual(["tb-1"]);
  });

  it("deleteTimeBlock при сбое Core откатывает удаление", async () => {
    const client = new FakeCalendarClient();
    client.failDelete = true;
    setDesktopClient(client);
    const created = await createTimeBlock({
      title: "Обзор",
      start: new Date(2026, 0, 5, 10, 0),
      end: new Date(2026, 0, 5, 11, 0),
    });
    const ok = await deleteTimeBlock(created.block);
    expect(ok).toBe(false);
    expect(client.deleted).toEqual([]);
    // Блок вернулся, пометка удаления снята.
    expect(getCalendarSession().blocks.map((block) => block.id)).toEqual(["tb-1"]);
    expect(getCalendarSession().deletedIds).toEqual([]);
  });

  it("mergeBlocks скрывает локального близнеца серверного блока", () => {
    const content = {
      title: "Офлайн-блок",
      start: new Date(2026, 0, 5, 10, 0).toISOString(),
      end: new Date(2026, 0, 5, 11, 0).toISOString(),
    };
    const serverBlock: TimeBlock = { id: "tb-srv", ...content, focus: false };
    const twin: TimeBlock = { id: "tb-local-1", ...content, focus: false };
    const other: TimeBlock = {
      id: "tb-local-2",
      title: "Другой блок",
      start: new Date(2026, 0, 5, 16, 0).toISOString(),
      end: new Date(2026, 0, 5, 17, 0).toISOString(),
      focus: false,
    };

    const merged = mergeBlocks([serverBlock], [twin, other]);
    expect(merged.map((block) => block.id)).toEqual(["tb-srv", "tb-local-2"]);
  });

  it("mergeBlocks: сессия приоритетнее сервера по id, сервер добавляет недостающие", () => {
    const serverBlock: TimeBlock = {
      id: "tb-1",
      title: "Старая позиция",
      start: new Date(2026, 0, 5, 10, 0).toISOString(),
      end: new Date(2026, 0, 5, 11, 0).toISOString(),
      focus: false,
    };
    const sessionBlock: TimeBlock = {
      id: "tb-1",
      title: "Перенесён",
      start: new Date(2026, 0, 5, 14, 0).toISOString(),
      end: new Date(2026, 0, 5, 15, 0).toISOString(),
      focus: false,
    };
    const draft: TimeBlock = {
      id: "tb-local-1",
      title: "Черновик",
      start: new Date(2026, 0, 5, 16, 0).toISOString(),
      end: new Date(2026, 0, 5, 17, 0).toISOString(),
      focus: false,
    };

    const merged = mergeBlocks([serverBlock], [sessionBlock, draft]);
    expect(merged.map((block) => block.id)).toEqual(["tb-1", "tb-local-1"]);
    expect(merged[0]!.start).toBe(sessionBlock.start);
    expect(merged[0]!.title).toBe("Перенесён");
  });
});
