// @vitest-environment jsdom
/**
 * Выбор рабочего каталога с автодополнением (§4.2, §7.3 ТЗ next-ux-refactoring2).
 *
 * Претензия, которую это закрывает: «почему я должен указывать папку прямо
 * строкой без возможности выбора автодополнением хотя бы». Набирать
 * `/Users/dev/Projects/backend` руками никто не станет — путь подсказывает
 * сама машина, как в оболочке.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import { FolderPicker } from "./FolderPicker";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let client: MockDesktopClient;
let root: Root;
let container: HTMLElement;

beforeEach(() => {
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
});

async function settle(): Promise<void> {
  for (let i = 0; i < 8; i += 1) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 15));
    });
  }
}

let picked: string[] = [];

async function render(value?: string): Promise<void> {
  await act(async () => {
    root.render(
      <FolderPicker
        value={value}
        autoFocus
        onPick={(path) => {
          picked.push(path);
        }}
      />,
    );
  });
  await settle();
}

function text(): string {
  return container.textContent ?? "";
}

function rows(): string[] {
  return [...container.querySelectorAll(".folderpicker__row")].map((el) => el.textContent ?? "");
}

function field(): HTMLInputElement {
  return container.querySelector(".folderpicker__input") as HTMLInputElement;
}

async function type(value: string): Promise<void> {
  const input = field();
  await act(async () => {
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set;
    setter?.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await settle();
}

async function clickRow(label: string): Promise<void> {
  const row = [...container.querySelectorAll(".folderpicker__row")].find((el) =>
    (el.textContent ?? "").includes(label),
  ) as HTMLElement | undefined;
  if (row === undefined) throw new Error(`строка не найдена: ${label}`);
  await act(async () => {
    row.click();
  });
  await settle();
}

beforeEach(() => {
  picked = [];
});

describe("выбор рабочего каталога", () => {
  it("пустое поле сразу показывает домашний каталог", async () => {
    await render();
    // Путь не нужно помнить наизусть: подсказки приходят от машины.
    expect(rows().some((row) => row.includes("Projects"))).toBe(true);
    expect(text()).toContain("Каталог:");
  });

  it("вход в каталог открывает его содержимое, а не выбирает его", async () => {
    await render();
    await clickRow("Projects/");
    expect(field().value, "путь дополняется, как в оболочке").toContain("Projects/");
    expect(rows().some((row) => row.includes("backend"))).toBe(true);
    expect(picked, "вход в каталог ещё не выбор").toEqual([]);
  });

  it("git-репозитории помечены, обычные папки — нет", async () => {
    await render();
    await clickRow("Projects/");
    const backend = rows().find((row) => row.includes("backend")) ?? "";
    const notes = rows().find((row) => row.includes("notes")) ?? "";
    expect(backend).toContain("git");
    expect(notes).not.toContain("git-репозиторий");
  });

  it("выбранный каталог возвращается наружу", async () => {
    await render();
    await clickRow("Projects/");
    await clickRow("backend/");
    await act(async () => {
      (container.querySelector(".folderpicker__use") as HTMLElement).click();
    });
    await settle();
    expect(picked.length).toBe(1);
    expect(picked[0]).toContain("backend");
  });

  it("подсказок нет — введённый путь всё равно можно выбрать", async () => {
    await render();
    await type("/no/such/thing");
    expect(rows().some((row) => row.includes("Использовать"))).toBe(true);
    await clickRow("Использовать");
    expect(picked[0]).toBe("/no/such/thing");
  });

  it("уже выбранный путь показан сразу, его можно принять одним действием", async () => {
    await render("/Users/dev/Projects/backend");
    expect(field().value).toBe("/Users/dev/Projects/backend");
    expect(rows().some((row) => row.includes("Выбрать каталог"))).toBe(true);
  });
});
