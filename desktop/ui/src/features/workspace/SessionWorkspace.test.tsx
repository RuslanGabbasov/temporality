// @vitest-environment jsdom
/**
 * Главный сценарий ТЗ next-ux-refactoring2 (§6): быстрое переключение рабочих
 * контекстов без смешивания и без остановки фоновой работы.
 *
 * «Переключение на сессию B… интерфейс не показывает случайное смешение
 * файлов, веток, диалогов и результатов двух сессий». Здесь проверяется именно
 * это, а не наличие компонентов.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import type { WorkSession } from "../../api/types";
import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import { SessionWorkspace } from "./SessionWorkspace";
import { attachCheckout, loadEnvironment, sessionWorkingFolder } from "./model";
import { consumeSessionJump } from "../session/navigation";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
Element.prototype.scrollIntoView = Element.prototype.scrollIntoView ?? (() => undefined);

const client = new MockDesktopClient();

let root: Root;
let container: HTMLElement;

const sessionA = {
  id: "wsess-sync",
  title: "Тикет #1842 · Исправление авторизации",
  description: "обновление сессии и тесты",
  created_at: "2026-12-20T10:00:00Z",
  updated_at: "2026-12-20T10:00:00Z",
  last_activity_at: "2026-12-27T10:00:00Z",
  links: [
    { session_id: "wsess-sync", kind: "dialog", ref_id: "at-1", added_at: "2026-12-20T10:00:00Z" },
    { session_id: "wsess-sync", kind: "checkout", ref_id: "repo-backend", added_at: "2026-12-20T10:00:00Z" },
  ],
} as unknown as WorkSession;

const sessionB = {
  id: "wsess-defect",
  title: "Тикет #1910 · Переработка интерфейса",
  description: "новая вёрстка рабочего места",
  created_at: "2026-12-21T10:00:00Z",
  updated_at: "2026-12-21T10:00:00Z",
  last_activity_at: "2026-12-26T10:00:00Z",
  links: [{ session_id: "wsess-defect", kind: "dialog", ref_id: "at-3", added_at: "2026-12-21T10:00:00Z" }],
} as unknown as WorkSession;

beforeEach(() => {
  setLocale("ru");
  setDesktopClient(client);
  globalThis.localStorage?.clear();
  consumeSessionJump();
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
});

async function settle(): Promise<void> {
  for (let i = 0; i < 8; i += 1) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 15));
    }
);
  }
}

/** Сессия открывается на «Обзоре» (§4.2 ТЗ) — диалог открываем вкладкой. */
async function openDialogTab(): Promise<void> {
  const tab = [...container.querySelectorAll('[role="tab"]')].find(
    (el) => el.textContent?.trim() === "Диалог",
  );
  if (tab !== undefined) {
    await act(async () => (tab as HTMLElement).click());
    await settle();
  }
}

let changed = 0;

async function render(session: WorkSession): Promise<void> {
  await act(async () => {
    root.render(
      <SessionWorkspace
        session={session}
        sessions={[sessionA, sessionB]}
        projects={[]}
        home="/Users/dev"
        onSessionChanged={() => {
          changed += 1;
        }}
      />,
    );
  });
  await settle();
}

function text(): string {
  return container.textContent ?? "";
}

function buttons(label: string): HTMLElement[] {
  return [...container.querySelectorAll("button")].filter(
    (el) => el.textContent?.includes(label) || el.getAttribute("aria-label") === label,
  ) as HTMLElement[];
}

describe("рабочее место разработчика (§5, §8)", () => {
  it("диалог занимает всю ширину, а не делит экран с изменениями", async () => {
    await render(sessionA);
    await openDialogTab();
    // Держать в одном окне и разговор, и дифф смысла нет: они разной природы
    // и мешают друг другу. Диалог — единственное содержимое первой вкладки.
    expect(container.querySelector(".chat"), "диалог с агентом на экране").not.toBeNull();
    expect(container.querySelector(".changes"), "изменения не висят рядом с чатом").toBeNull();
    expect(container.querySelector(".ws__resizer"), "делить нечего — границы нет").toBeNull();
    expect(text()).toContain("Исправление авторизации");
  });

  it("diff открывается во вкладке «Изменения», а не рядом с разговором (§8.3)", async () => {
    await render(sessionA);
    await openDialogTab();
    await act(async () => {
      buttons("Изменения")[0]!.click();
    });
    await settle();
    expect(text()).toContain("auth/session.ts");
    // Подсветка добавленного и удалённого — diff читается как в редакторе.
    expect(container.querySelector(".gitdiff__line--add")).not.toBeNull();
    expect(container.querySelector(".gitdiff__line--del")).not.toBeNull();
  });

  it("не смешивает контексты двух сессий (§6)", async () => {
    await render(sessionA);
    await openDialogTab();
    expect(text()).toContain("Исправление авторизации");
    const dialogA = container.querySelector(".chat__dialog-title")?.textContent ?? container.querySelector(".chat__dialog-select")?.textContent;

    await render(sessionB);
    await openDialogTab();
    expect(text()).toContain("Переработка интерфейса");
    // Работа сессии A не подмешивается в сессию B.
    expect(text()).not.toContain("Исправление авторизации");
    const selectB = container.querySelector(".chat__dialog-select")?.textContent ?? "";
    expect(selectB).not.toContain("Summarize meeting notes");
    expect(dialogA).not.toBe(selectB);
  });

  it("рабочая копия принадлежит сессии, а не открытому экрану (§7.1)", () => {
    attachCheckout("wsess-sync", "/Users/dev/Projects/backend");
    attachCheckout("wsess-defect", "/Users/dev/Projects/frontend");
    // Каталог определяется по id сессии: агент фоновой сессии не получит
    // каталог той, что открыта на экране.
    expect(sessionWorkingFolder("wsess-sync")).toBe("/Users/dev/Projects/backend");
    expect(sessionWorkingFolder("wsess-defect")).toBe("/Users/dev/Projects/frontend");
    expect(loadEnvironment("wsess-defect").checkoutPath).toBe("/Users/dev/Projects/frontend");
  });

  it("отправка сообщения уходит агенту и появляется в ленте (§8.1)", async () => {
    await render(sessionA);
    await openDialogTab();
    const input = container.querySelector(".chat__input") as HTMLTextAreaElement;
    expect(input, "поле ввода агенту есть на экране").not.toBeNull();
    const before = container.querySelectorAll(".msg").length;

    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set;
      setter?.call(input, "Добавь тест на истёкший токен");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await settle();
    await act(async () => {
      buttons("Отправить")[0]!.click();
    });
    await settle();

    const messages = container.querySelectorAll(".msg");
    expect(messages.length).toBeGreaterThan(before);
    expect(text()).toContain("Добавь тест на истёкший токен");
    expect(changed, "рабочее место сообщает, что состояние изменилось").toBeGreaterThan(0);
  });

  it("черновик сообщения переживает переключение сессий (§4.4)", async () => {
    await render(sessionA);
    await openDialogTab();
    const input = container.querySelector(".chat__input") as HTMLTextAreaElement;
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set;
      setter?.call(input, "недописанная мысль");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await settle();

    await render(sessionB);
    await openDialogTab();
    await render(sessionA);
    const restored = container.querySelector(".chat__input") as HTMLTextAreaElement;
    expect(restored.value).toBe("недописанная мысль");
  });

  it("вкладки переключают представление, не теряя сессию", async () => {
    await render(sessionA);
    await openDialogTab();
    await act(async () => {
      buttons("Терминалы")[0]!.click();
    });
    await settle();
    expect(container.querySelector(".terminals"), "терминалы открываются вкладкой").not.toBeNull();
    expect(text()).toContain("Рабочее окружение");

    await act(async () => {
      buttons("Диалог")[0]!.click();
    });
    await settle();
    expect(container.querySelector(".chat")).not.toBeNull();
  });

  // «Я хочу, чтобы вся работа шла на сервере… Чат должен быть доступен сразу».
  it("в сессии без диалогов можно писать агенту сразу, первое сообщение создаёт диалог", async () => {
    // Сессия без единого диалога: именно здесь раньше чат был недоступен.
    const emptySession = {
      id: "wsess-notes",
      title: "Разбор заметок по архитектуре",
      created_at: "2026-12-22T10:00:00Z",
      updated_at: "2026-12-22T10:00:00Z",
      links: [],
    } as unknown as WorkSession;
    await render(emptySession);
    await openDialogTab();
    const input = container.querySelector(".chat__input") as HTMLTextAreaElement;
    expect(input, "поле ввода есть и без диалогов").not.toBeNull();

    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set;
      setter?.call(input, "Разбери падение сборки на стенде");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await settle();
    await act(async () => {
      buttons("Отправить")[0]!.click();
    });
    await settle();

    // Сообщение осталось в ленте, а диалог создался и назван по словам человека.
    expect(text()).toContain("Разбери падение сборки на стенде");
    expect(container.querySelector(".chat__dialog-title")?.textContent).toContain("Разбери падение сборки");
  });

  it("каталог, названный в чате, появляется в папках сессии", async () => {
    await render(sessionB);
    await openDialogTab();
    const input = container.querySelector(".chat__input") as HTMLTextAreaElement;
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set;
      setter?.call(input, "Посмотри код в @folder:~/Projects/frontend");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await settle();
    await act(async () => {
      buttons("Отправить")[0]!.click();
    });
    await settle();

    expect(container.querySelector(".envmenu__current")?.textContent).toContain("~/Projects/frontend");
  });

  it("имя сессии задаётся кликом по заголовку (§5.1)", async () => {
    await render(sessionA);
    await openDialogTab();
    expect(container.querySelector(".ws__rename")).not.toBeNull();

    await act(async () => {
      (container.querySelector(".ws__rename") as HTMLElement).click();
    });
    await settle();
    const input = container.querySelector(".ws__rename-input") as HTMLInputElement;
    expect(input, "заголовок превращается в поле").not.toBeNull();
    expect(input.value).toContain("Тикет #1842");

    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set;
      setter?.call(input, "Починить истечение токена");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await settle();
    await act(async () => {
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await settle();

    // Имя применяется сразу и сообщается наверх, чтобы рейка обновилась.
    expect(container.querySelector(".ws__title h1")?.textContent).toBe("Починить истечение токена");
    expect(changed).toBeGreaterThan(0);
  });

  it("Escape в переименовании возвращает прежнее имя", async () => {
    await render(sessionA);
    await openDialogTab();
    const before = container.querySelector(".ws__title h1")?.textContent;
    await act(async () => {
      (container.querySelector(".ws__rename") as HTMLElement).click();
    });
    await settle();
    const input = container.querySelector(".ws__rename-input") as HTMLInputElement;
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set;
      setter?.call(input, "совсем другое имя");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await settle();
    await act(async () => {
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await settle();
    expect(container.querySelector(".ws__title h1")?.textContent).toBe(before);
  });

  // «К сессии может быть привязано несколько каталогов, а может вовсе не быть
  // ни одного, потому что я хочу, чтобы вся работа шла на сервере. А сейчас это
  // блокирующий путь интерфейса».
  it("без каталога работа не блокируется — чат занимает всё место", async () => {
    await render(sessionB);
    await openDialogTab();
    // Ни заглушки на пол-экрана, ни требования сначала указать папку.
    expect(text()).not.toContain("Рабочая копия не выбрана");
    expect(container.querySelector(".ws__dialog"), "диалог занимает всю ширину").not.toBeNull();
    expect(container.querySelector(".chat__input"), "написать агенту можно сразу").not.toBeNull();
  });
});
