/**
 * Переход «к задаче» (§6.5): карточка целевой задачи на канбане подсвечивается
 * (selected → card--selected + data-focused для прокрутки), остальные — нет.
 * Рендер SSR: эффект прокрутки не выполняется, проверяем разметку.
 */

import { describe, expect, it } from "vitest";
import { createElement } from "react";
import { renderToString } from "react-dom/server";

import type { Task } from "../../api/types";
import { KanbanView } from "./BoardViews";

function task(id: string, status: Task["status"]): Task {
  return {
    id,
    title: `Задача ${id}`,
    status,
    priority: "normal",
    workspace_ids: [],
    created_at: "2026-12-24T10:00:00Z",
    updated_at: "2026-12-24T10:00:00Z",
  };
}

function render(tasks: Task[], focusTaskId?: string): string {
  return renderToString(createElement(KanbanView, { tasks, focusTaskId }));
}

describe("KanbanView focus", () => {
  it("подсвечивает целевую карточку и помечает её для прокрутки", () => {
    const html = render([task("t-1", "planned"), task("t-2", "in_progress")], "t-2");
    expect(html).toContain("card--selected");
    expect(html).toContain("data-focused=\"true\"");
  });

  it("без перехода подсветки нет", () => {
    const html = render([task("t-1", "planned"), task("t-2", "in_progress")]);
    expect(html).not.toContain("card--selected");
    expect(html).not.toContain("data-focused");
  });

  it("подсветка только у целевой задачи", () => {
    const html = render([task("t-1", "planned"), task("t-2", "in_progress")], "t-1");
    // Ровно одна карточка подсвечена.
    expect(html.split("card--selected").length - 1).toBe(1);
  });
});
