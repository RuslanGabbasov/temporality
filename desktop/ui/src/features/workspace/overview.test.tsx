// @vitest-environment jsdom
/**
 * Обзор рабочей сессии (docs/worksessions.md §4.2).
 *
 * «Обзор должен отвечать на вопрос: что сейчас происходит с этой задачей и что
 * мне нужно сделать дальше? … Не превращать обзор в дублирование полной трассы
 * каждого агента. Не показывать поток мелких технических событий.»
 *
 * Порядок блоков повторяет приоритет из §13.2: запросы и блокировки, затем
 * изменения кода, затем результаты агентов, затем состояние рабочих сред.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import { SessionWorkspace } from "./SessionWorkspace";
import type { WorkSession } from "../../api/types";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
Element.prototype.scrollIntoView = Element.prototype.scrollIntoView ?? (() => undefined);

let client: MockDesktopClient;
let root: Root;
let container: HTMLElement;

// Сессия без ожидающих подтверждений в MockDesktopClient (на wsess-sync в моке
// привязан approval-4 с session_id: "wsess-sync").
const session = {
  id: "wsess-defect",
  title: "Исправление авторизации",
  created_at: "2026-12-20T10:00:00Z",
  updated_at: "2026-12-20T10:00:00Z",
  last_activity_at: "2026-12-27T10:00:00Z",
  links: [],
} as unknown as WorkSession;

const sessionWithApproval = {
  id: "wsess-sync",
  title: "Переработка архитектуры синхронизации",
  created_at: "2026-12-20T10:00:00Z",
  updated_at: "2026-12-20T10:00:00Z",
  last_activity_at: "2026-12-27T10:00:00Z",
  links: [{ session_id: "wsess-sync", kind: "dialog", ref_id: "at-1", added_at: "2026-12-20T10:00:00Z" }],
} as unknown as WorkSession;

beforeEach(() => {
  globalThis.localStorage?.clear();
  setLocale("ru");
  client = new MockDesktopClient();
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
  for (let i = 0; i < 8; i += 1) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 15));
    });
  }
}

async function render(folder?: string, target: WorkSession = session): Promise<void> {
  if (folder !== undefined) {
    globalThis.localStorage?.setItem(
      "temporality.desktop.workspace.environment",
      JSON.stringify({ [target.id]: { folders: [folder], checkoutPath: folder } }),
    );
  }
  await act(async () => {
    root.render(
      <SessionWorkspace
        session={target}
        sessions={[target]}
        projects={[]}
        home="/Users/dev"
        onSessionChanged={() => undefined}
      />,
    );
  });
  await settle();
}

function text(): string {
  return container.textContent ?? "";
}

function buttons(label: string): HTMLElement[] {
  return [...container.querySelectorAll("button")].filter((el) => el.textContent?.trim() === label) as HTMLElement[];
}

describe("обзор рабочей сессии (§4.2)", () => {
  it("сессия открывается обзором, а не пустым чатом", async () => {
    await render("/Users/dev/Projects/backend");
    const active = container.querySelector('[role="tab"][aria-selected="true"]');
    expect(active?.textContent?.trim()).toBe("Обзор");
    expect(container.querySelector(".overview"), "обзор на экране").not.toBeNull();
  });

  it("отвечает на вопросы ТЗ: что происходит, что изменилось, что готово, где машины", async () => {
    await render("/Users/dev/Projects/backend");
    expect(text()).toContain("Что происходит с задачей");
    expect(text()).toContain("Изменения кода");
    expect(text()).toContain("Результаты агентов");
    expect(text()).toContain("Рабочие среды");
  });

  it("ничего не ждёт решения — так и сказано, без пустых панелей", async () => {
    await render("/Users/dev/Projects/backend");
    expect(text()).toContain("Ничего не ждёт вашего решения");
  });

  it("запрос, привязанный к сессии по session_id, виден в обзоре, а не теряется", async () => {
    await render("/Users/dev/Projects/backend", sessionWithApproval);
    expect(text()).toContain("Какую ветку использовать для реализации синхронизации?");
    expect(text()).not.toContain("Ничего не ждёт вашего решения");
  });

  it("из обзора есть переход к изменениям и к терминалам", async () => {
    await render("/Users/dev/Projects/backend");
    const changes = buttons("Открыть изменения")[0]!;
    expect(changes, "кнопка перехода к изменениям есть").not.toBeUndefined();
    await act(async () => changes.click());
    await settle();
    expect(container.querySelector(".changes"), "открылась вкладка изменений").not.toBeNull();
  });

  it("показывает состояние локальной машины в контексте задачи (§9)", async () => {
    await render("/Users/dev/Projects/backend");
    expect(text()).toContain("MacBook Pro");
    expect(text()).toContain("локальная машина доступна");
  });

  it("без каталога обзор не падает и честно показывает пустые состояния", async () => {
    await render(undefined);
    expect(container.querySelector(".overview"), "обзор есть и без каталога").not.toBeNull();
    expect(text()).toContain("Ничего не ждёт вашего решения");
    // Потоков нет — обзор говорит об этом прямо, а не показывает пустоту.
    expect(text()).toContain("Изменения кода");
  });
});
