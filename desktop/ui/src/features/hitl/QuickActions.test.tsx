/**
 * Действия карточек Waiting for Me (§6.5): навигационные кнопки «Открыть …»
 * доступны и для решённых элементов (посмотреть, к чему относилось решение),
 * а кнопки решений — только для нерешённых. Локаль фиксирована (ru) —
 * ассерты по текстам кнопок.
 */

import { beforeAll, describe, expect, it } from "vitest";
import { createElement } from "react";
import { renderToString } from "react-dom/server";

import { setLocale } from "../../i18n";
import type { WaitingItem } from "./aggregate";
import { QuickActions } from "./QuickActions";

function item(overrides: Partial<WaitingItem> = {}): WaitingItem {
  return {
    id: "artifact:art-1",
    kind: "artifact_review",
    title: "Согласование артефакта",
    created_at: "2026-12-24T10:00:00Z",
    critical: false,
    resolved: false,
    link: { artifact_id: "art-1" },
    ...overrides,
  };
}

function render(candidate: WaitingItem): string {
  return renderToString(
    createElement(QuickActions, { item: candidate, onDecide: () => {} }),
  );
}

beforeAll(() => setLocale("ru"));

describe("QuickActions: artifact_review", () => {
  it("показывает «Открыть артефакт» рядом с решениями", () => {
    const html = render(item());
    expect(html).toContain("Открыть артефакт");
    expect(html).toContain("Согласовать");
    expect(html).toContain("Отклонить");
  });

  it("решённый артефакт: навигация есть, решений нет", () => {
    const html = render(item({ resolved: true }));
    expect(html).toContain("Открыть артефакт");
    expect(html).not.toContain("Согласовать");
    expect(html).not.toContain("Отклонить");
  });

  it("без связи с артефактом кнопки перехода нет", () => {
    const html = render(item({ link: {} }));
    expect(html).not.toContain("Открыть артефакт");
    expect(html).toContain("Согласовать");
  });
});

describe("QuickActions: obligation", () => {
  it("показывает «Открыть задачу» рядом с «выполнено»", () => {
    const html = render(
      item({ id: "task:t-1", kind: "obligation", link: { task_id: "t-1" } }),
    );
    expect(html).toContain("Открыть задачу");
    expect(html).toContain("Отметить выполненным");
  });

  it("решённая задача: навигация есть, «выполнено» нет", () => {
    const html = render(
      item({ id: "task:t-1", kind: "obligation", resolved: true, link: { task_id: "t-1" } }),
    );
    expect(html).toContain("Открыть задачу");
    expect(html).not.toContain("Отметить выполненным");
  });

  it("без связи с задачей кнопки перехода нет", () => {
    const html = render(item({ id: "task:t-1", kind: "obligation", link: {} }));
    expect(html).not.toContain("Открыть задачу");
  });
});

describe("QuickActions: notice", () => {
  it("навигабельное уведомление: переход к контексту", () => {
    const html = render(
      item({
        id: "notice:n-1",
        kind: "notice",
        link: { notification_id: "n-1" },
        action_route: "task://task-9#hreq-9",
      }),
    );
    expect(html).toContain("Открыть диалог");
    expect(html).toContain("Прочитано");
  });
});
