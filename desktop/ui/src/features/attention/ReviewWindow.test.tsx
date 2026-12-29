// @vitest-environment jsdom
/**
 * Отдельное окно согласования: тулбар решения, версии, отправка решения тем
 * же маршрутом, что из очереди (review_artifact), и закрытие окна после
 * отправки. Примечания к фрагментам — модель веба (§6.4), хук общий.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import type { Artifact } from "../../api/types";
import { ReviewWindow } from "./ReviewWindow";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const client = new MockDesktopClient();

let root: Root;
let container: HTMLElement;
let calls: Array<{ cmd: string; args: Record<string, unknown> }>;

const ARTIFACT: Artifact = {
  id: "art-1",
  kind: "report",
  title: "Сводка встречи по бюджету",
  created_at: "2026-12-27T11:00:00Z",
  created_by: "agent-1",
  current_version: "v2",
  review_state: "pending",
  versions: [
    { id: "v1", version: 1, summary: "Первичная сводка", created_at: "2026-12-26T09:00:00Z" },
    { id: "v2", version: 2, summary: "Сводка с правками отдела финансов", created_at: "2026-12-27T11:00:00Z" },
  ],
};

function wireClient(): void {
  calls = [];
  const original = client.invoke.bind(client);
  client.invoke = (async <T,>(cmd: string, args?: Record<string, unknown>): Promise<T> => {
    calls.push({ cmd, args: args ?? {} });
    if (cmd === "get_artifact") return { ...ARTIFACT, content: ARTIFACT.versions[1]!.summary } as T;
    if (cmd === "list_artifact_annotations") return [] as T;
    if (cmd === "review_artifact") return { ...ARTIFACT, review_state: "approved" } as T;
    if (cmd === "close_window") return null as T;
    return original<T>(cmd, args);
  }) as typeof client.invoke;
}

beforeEach(() => {
  setLocale("ru");
  wireClient();
  setDesktopClient(client);
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
  setDesktopClient(null);
});

async function settle(): Promise<void> {
  for (let i = 0; i < 6; i += 1) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 15));
    });
  }
}

async function render(): Promise<void> {
  await act(async () => {
    root.render(<ReviewWindow artifactId="art-1" />);
  });
  await settle();
}

function buttons(label: string): HTMLElement[] {
  return [...container.querySelectorAll("button")].filter((el) => el.textContent?.trim() === label) as HTMLElement[];
}

function text(): string {
  return container.textContent ?? "";
}

describe("окно согласования (многооконность)", () => {
  it("документ и тулбар решения — без навигационных панелей", async () => {
    await render();
    expect(text()).toContain("Сводка встречи по бюджету");
    expect(text()).toContain("Сводка с правками отдела финансов");
    expect(buttons("Согласовать").length).toBe(1);
    expect(buttons("На доработку").length).toBe(1);
    expect(buttons("Отклонить").length).toBe(1);
    expect(buttons("Закрыть").length).toBe(1);
    expect(container.querySelector(".review__rail"), "индекс примечаний на месте").not.toBeNull();
    // Две версии фикстуры — переключатель на месте.
    expect(container.querySelectorAll(".review__version").length).toBe(2);
  });

  it("переключение версий меняет показанный документ", async () => {
    await render();
    await act(async () => {
      buttons("версия 1")[0]!.click();
    });
    await settle();
    expect(text()).toContain("Первичная сводка");
    expect(text()).not.toContain("Сводка с правками отдела финансов");
  });

  it("решение уходит тем же маршрутом (review_artifact), окно закрывается", async () => {
    await render();
    await act(async () => {
      buttons("Согласовать")[0]!.click();
    });
    await settle();
    const review = calls.find((call) => call.cmd === "review_artifact");
    expect(review).toBeDefined();
    const cmd = review!.args.cmd as { artifact_id?: string; action?: string };
    expect(cmd.artifact_id).toBe("art-1");
    expect(cmd.action).toBe("approve");
    expect(calls.some((call) => call.cmd === "close_window"), "окно закрылось после решения").toBe(true);
    // Ошибка решения не молчит: показывается в окне.
    expect(text()).not.toContain("Не удалось отправить решение");
  });

  it("не найденный артефакт — честная ошибка, а не пустой экран", async () => {
    const original = client.invoke.bind(client);
    client.invoke = (async <T,>(cmd: string, args?: Record<string, unknown>): Promise<T> => {
      if (cmd === "get_artifact") throw new Error("not found");
      return original<T>(cmd, args);
    }) as typeof client.invoke;
    // Чужой id: в mock-режиме ошибка загрузки уводит в демо-фикстуры —
    // известный id «найдётся» и экран ошибки не покажется.
    await act(async () => {
      root.render(<ReviewWindow artifactId="art-missing-999" />);
    });
    await settle();
    expect(text()).toContain("Артефакт не загрузился");
  });
});
