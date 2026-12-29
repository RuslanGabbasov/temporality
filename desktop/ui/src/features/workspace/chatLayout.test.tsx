// @vitest-environment jsdom
/**
 * Диалог с агентом и переход от разговора к коду.
 *
 * «Не имеет смысла держать на одном окне и чат и изменения. В самом чате
 * подсветил небольшой фрагмент, над которым работал агент, и по клику
 * открываешь соседнюю вкладку в нужном месте.»
 *
 * Отсюда два правила, которые здесь закреплены:
 * 1. Диалог занимает всю ширину своей вкладки. Изменения — отдельная вкладка.
 * 2. Упоминания файлов в ответе агента становятся небольшими подсвеченными
 *    фрагментами, и клик по ним открывает вкладку «Изменения» на нужном файле
 *    и строке.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import { SessionWorkspace } from "./SessionWorkspace";
import type { WorkSession } from "../../api/types";
import {
  fragmentHref,
  linkFragmentsInMarkdown,
  parseFragmentRef,
  splitFragments,
} from "./fragments";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
Element.prototype.scrollIntoView = Element.prototype.scrollIntoView ?? (() => undefined);

let client: MockDesktopClient;
let root: Root;
let container: HTMLElement;

const session = {
  id: "wsess-sync",
  title: "Тикет #1842",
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

async function render(folder?: string): Promise<void> {
  if (folder !== undefined) {
    globalThis.localStorage?.setItem(
      "temporality.desktop.workspace.environment",
      JSON.stringify({ "wsess-sync": { folders: [folder], checkoutPath: folder } }),
    );
  }
  await act(async () => {
    root.render(
      <SessionWorkspace
        session={session}
        sessions={[session]}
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
  return [...container.querySelectorAll("button")].filter(
    (el) => el.textContent?.includes(label) || el.getAttribute("aria-label") === label,
  ) as HTMLElement[];
}

async function send(value: string): Promise<void> {
  const input = container.querySelector(".chat__input") as HTMLTextAreaElement;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set?.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await settle();
  await act(async () => {
    (container.querySelector(".chat__send") as HTMLElement).click();
  });
  await settle();
}

describe("диалог занимает всю ширину", () => {
  it("чат — единственное содержимое первой вкладки, рядом ничего нет", async () => {
    await render("/Users/dev/Projects/backend");
    await openDialogTab();
    expect(container.querySelector(".ws__dialog"), "диалог на всю ширину").not.toBeNull();
    expect(container.querySelector(".chat")).not.toBeNull();
    expect(container.querySelector(".changes"), "изменения не висят рядом с разговором").toBeNull();
    expect(container.querySelector(".ws__resizer"), "делить нечего").toBeNull();
  });

  it("изменения открываются своей вкладкой", async () => {
    await render("/Users/dev/Projects/backend");
    await openDialogTab();
    expect(container.querySelector(".gitdiff"), "diff не показан в диалоге").toBeNull();
    await act(async () => {
      buttons("Изменения")[0]!.click();
    });
    await settle();
    expect(container.querySelector(".changes"), "изменения в своей вкладке").not.toBeNull();
    expect(text()).toContain("auth/session.ts");
  });
});

describe("фрагменты кода в ответе агента", () => {
  it("упоминания файлов подсвечены прямо в тексте ответа", async () => {
    await render("/Users/dev/Projects/backend");
    await openDialogTab();
    await send("что изменилось");
    const fragments = [...container.querySelectorAll(".fragment-link")];
    expect(fragments.length, "агент назвал файлы — они подсвечены").toBeGreaterThan(0);
    expect(fragments.some((node) => node.textContent?.includes("auth/session.ts"))).toBe(true);
  });

  it("клик по фрагменту открывает вкладку изменений на этом файле", async () => {
    await render("/Users/dev/Projects/backend");
    await openDialogTab();
    await send("что изменилось");
    const fragment = [...container.querySelectorAll(".fragment-link")].find((node) =>
      node.textContent?.includes("auth/session.ts"),
    ) as HTMLElement;
    expect(fragment, "фрагмент найден в ответе агента").not.toBeUndefined();

    await act(async () => {
      fragment.click();
    });
    await settle();

    // Открылась соседняя вкладка, и в ней именно этот файл.
    expect(container.querySelector(".changes"), "открылась вкладка изменений").not.toBeNull();
    const active = container.querySelector(".changes__file-item--active");
    expect(active?.textContent ?? text()).toContain("auth/session.ts");
  });

  it("фрагмент со строкой ведёт и к строке", async () => {
    expect(parseFragmentRef(fragmentHref({ path: "src/sync.rs", line: 42 }))).toEqual({
      path: "src/sync.rs",
      line: 42,
    });
    expect(parseFragmentRef(fragmentHref({ path: "auth/session.ts" }))).toEqual({ path: "auth/session.ts" });
    expect(parseFragmentRef("https://example.com"), "чужие ссылки не наши").toBeNull();
    expect(parseFragmentRef(undefined)).toBeNull();
  });

  it("разбор находит файлы и строки, но не путает их с командами", () => {
    const segments = splitFragments("Посмотрел auth/session.ts и src/sync.rs:42, потом запустил git status");
    const fragments = segments.filter((s) => s.kind === "fragment");
    expect(fragments.map((s) => (s.kind === "fragment" ? s.ref.path : ""))).toEqual(["auth/session.ts", "src/sync.rs"]);
    expect(fragments[1]!.kind === "fragment" ? fragments[1]!.ref.line : null).toBe(42);
  });

  it("имя с двумя точками не обрезается до середины расширения", () => {
    // «auth/session.test.ts» раньше разбиралось как «auth/session.test»:
    // расширением считалось «.test», начинающееся с буквы.
    const fragments = splitFragments("добавил тест в auth/session.test.ts и tools/build.sh").filter((s) => s.kind === "fragment");
    expect(fragments.map((s) => (s.kind === "fragment" ? s.ref.path : ""))).toEqual([
      "auth/session.test.ts",
      "tools/build.sh",
    ]);
  });

  it("версии и числа с точками не считаются файлами", () => {
    const fragments = splitFragments("версия 1.2.3 и порт 127.0.0.1, а вот main.go — файл").filter((s) => s.kind === "fragment");
    expect(fragments.map((s) => (s.kind === "fragment" ? s.ref.path : ""))).toEqual(["main.go"]);
  });

  it("код в кавычках не превращается в ссылки", () => {
    const out = linkFragmentsInMarkdown("Запусти `src/sync.rs` и посмотри auth/session.ts");
    expect(out, "внутри кавычек путь остаётся кодом").toContain("`src/sync.rs`");
    expect(out).toContain("[auth/session.ts](fragment:");
  });

  it("блоки кода не трогаются", () => {
    const out = linkFragmentsInMarkdown("```ts\nimport x from 'src/sync.rs'\n```\nГотово в auth/session.ts");
    expect(out, "внутри блока кода ссылок нет").toContain("import x from 'src/sync.rs'");
    expect(out).toContain("[auth/session.ts](fragment:");
  });
});
