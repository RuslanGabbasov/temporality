import { describe, expect, it } from "vitest";

import type { TimeBlock, WidgetSpec } from "./types";

import { MockDesktopClient } from "./mock";

describe("MockDesktopClient", () => {
  it("creates tasks and emits protocol events", async () => {
    const client = new MockDesktopClient();
    const received: unknown[] = [];
    client.subscribe((msg) => received.push(msg));

    const task = await client.invoke<{ id: string; title: string }>("create_task", {
      cmd: { text: "New obligation" },
    });

    expect(task.title).toBe("New obligation");
    const tasks = await client.invoke<{ id: string }[]>("list_tasks");
    expect(tasks.some((t) => t.id === task.id)).toBe(true);
    expect(received.length).toBe(1);
  });

  it("creates tasks with parsed title, priority, estimate and inbox source", async () => {
    const client = new MockDesktopClient();
    const task = await client.invoke<{
      title: string;
      priority: string;
      estimate_minutes?: number;
    }>("create_task", {
      cmd: {
        text: "Исходный текст",
        title: "Разобранный заголовок",
        priority: "high",
        estimate_minutes: 45,
        source_inbox_item_id: "inbox-1",
      },
    });

    expect(task.title).toBe("Разобранный заголовок");
    expect(task.priority).toBe("high");
    expect(task.estimate_minutes).toBe(45);
  });

  it("serves read commands for projects, agents, time blocks and notification settings", async () => {
    const client = new MockDesktopClient();

    expect((await client.invoke<unknown[]>("list_projects")).length).toBeGreaterThan(0);
    expect((await client.invoke<unknown[]>("list_agents")).length).toBeGreaterThan(0);
    expect(await client.invoke<unknown[]>("list_time_blocks", { day: "2026-12-06" })).toBeInstanceOf(Array);
    expect(await client.invoke<{ do_not_disturb: boolean }>("get_notification_settings")).toBeDefined();
  });

  it("filters time blocks by day", async () => {
    const client = new MockDesktopClient();
    const all = await client.invoke<TimeBlock[]>("list_time_blocks");
    expect(all.length).toBeGreaterThan(0);

    const day = all[0].start.slice(0, 10);
    const filtered = await client.invoke<TimeBlock[]>("list_time_blocks", { day });
    expect(filtered.some((block) => block.id === all[0].id)).toBe(true);

    const empty = await client.invoke<TimeBlock[]>("list_time_blocks", { day: "2099-01-01" });
    expect(empty).toEqual([]);
  });

  it("saves and removes cockpit widgets with capability consent", async () => {
    const client = new MockDesktopClient();
    const spec: WidgetSpec = {
      id: "widget-1",
      kind: "today_tasks",
      category: "personal",
      title: "Задачи на сегодня",
      refresh_seconds: 60,
      config: {},
      granted_capabilities: ["metrics:compute"],
    };

    await expect(
      client.invoke("save_widget", { spec, approved_capabilities: [] }),
    ).rejects.toThrow(/cannot grant itself/);

    const saved = await client.invoke<WidgetSpec>("save_widget", {
      spec,
      approved_capabilities: ["metrics:compute"],
    });
    expect(saved.id).toBe("widget-1");
    expect((await client.invoke<WidgetSpec[]>("list_widgets")).map((w) => w.id)).toEqual([
      "widget-1",
    ]);

    await client.invoke("remove_widget", { widget_id: "widget-1" });
    expect((await client.invoke<WidgetSpec[]>("list_widgets")).length).toBe(0);
    await expect(client.invoke("remove_widget", { widget_id: "widget-1" })).rejects.toThrow(
      /not found/,
    );
  });

  it("lists widget suggestions and drops them on accept or decline", async () => {
    const client = new MockDesktopClient();
    const suggestions = await client.invoke<{ id: string; widget_kind: string }[]>(
      "list_widget_suggestions",
    );
    expect(suggestions.length).toBeGreaterThan(0);

    // Установка виджета снимает предложение того же вида (§12.4).
    await client.invoke("save_widget", {
      spec: {
        id: "widget-overload",
        kind: suggestions[0].widget_kind,
        category: "personal",
        title: "Перегрузка календаря",
        refresh_seconds: 60,
        config: {},
        granted_capabilities: [],
      },
      approved_capabilities: [],
    });
    const afterSave = await client.invoke<{ id: string }[]>("list_widget_suggestions");
    expect(afterSave.some((s) => s.id === suggestions[0].id)).toBe(false);

    // Отклонение предложения — remove_widget с его идентификатором.
    const fresh = new MockDesktopClient();
    const declined = (await fresh.invoke<{ id: string }[]>("list_widget_suggestions"))[0];
    await fresh.invoke("remove_widget", { widgetId: declined.id });
    const afterDecline = await fresh.invoke<{ id: string }[]>("list_widget_suggestions");
    expect(afterDecline.some((s) => s.id === declined.id)).toBe(false);
  });

  it("leaves analyze_commitments to the personal-supervisor fallback", async () => {
    const client = new MockDesktopClient();
    await expect(client.invoke("analyze_commitments")).rejects.toThrow(/not implemented/);
  });
});
