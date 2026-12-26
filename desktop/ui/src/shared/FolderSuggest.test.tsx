// @vitest-environment jsdom
/**
 * Подсказка пути `@folder:` в быстром вводе задачи (§20): набрал `@folder:` —
 * сразу видишь каталоги домашней папки. Без этого рабочей папкой в быстром
 * вводе никто не пользуется: путь пришлось бы набирать целиком руками.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../api/mock";
import { setDesktopClient } from "../api/client";
import { setLocale } from "../i18n";
import { FolderSuggest, folderTokenAtEnd } from "./FolderSuggest";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let container: HTMLElement;
let picked: string[];

beforeEach(() => {
  setLocale("ru");
  setDesktopClient(new MockDesktopClient());
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  picked = [];
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
});

async function settle(): Promise<void> {
  for (let i = 0; i < 3; i++) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 120));
    });
  }
}

async function render(text: string): Promise<void> {
  await act(async () => {
    root.render(
      <FolderSuggest
        text={text}
        onPick={(suggestion) => {
          picked.push(suggestion.insert);
        }}
      />,
    );
  });
  await settle();
}

function labels(): string[] {
  return [...container.querySelectorAll(".folder-suggest__label")].map((el) => el.textContent ?? "");
}

describe("folderTokenAtEnd", () => {
  it("находит токен @folder: в конце текста", () => {
    expect(folderTokenAtEnd("Отчёт @folder:~/Pro")).toEqual({ start: 6, query: "folder:~/Pro" });
    expect(folderTokenAtEnd("@folder:")).toEqual({ start: 0, query: "folder:" });
    expect(folderTokenAtEnd("обычный текст")).toBeNull();
    expect(folderTokenAtEnd("@folder:~/Projects/foo дальше")).toBeNull();
  });
});

describe("FolderSuggest", () => {
  it("после @folder: показывает каталоги домашней папки", async () => {
    await render("Поправить тесты @folder:");
    expect(labels()).toContain("Projects");
    expect(labels()).toContain("Documents");
  });

  it("набранное сужает список", async () => {
    await render("@folder:Projects/in");
    expect(labels()).toContain("infra");
    expect(labels()).not.toContain("notes");
  });

  it("выбор каталога отдаёт путь со слэшем — дополнение продолжается", async () => {
    await render("@folder:~/Projects/");
    const option = [...container.querySelectorAll(".folder-suggest__option")].find((el) =>
      el.textContent?.includes("temporality"),
    );
    expect(option).toBeDefined();
    await act(async () => {
      (option as HTMLElement).dispatchEvent(new MouseEvent("mousedown", { bubbles: true, cancelable: true }));
    });
    expect(picked).toEqual(["@folder:~/Projects/temporality/"]);
  });

  it("без токена подсказки нет", async () => {
    await render("просто задача");
    expect(labels()).toEqual([]);
  });
});
