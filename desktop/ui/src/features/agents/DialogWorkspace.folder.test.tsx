// @vitest-environment jsdom
/**
 * Дополнение пути `@folder:` в композере диалога (§20): набрал `@folder:` —
 * сразу видишь каталоги домашней папки и углубляешься в них, как в редакторе.
 * Без подсказок механизмом рабочей папки никто не пользуется.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import { DialogWorkspace } from "./DialogWorkspace";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const client = new MockDesktopClient();

// jsdom не реализует scrollIntoView — композер прокручивает ленту к низу.
Element.prototype.scrollIntoView = Element.prototype.scrollIntoView ?? (() => undefined);

let root: Root;
let container: HTMLElement;

beforeEach(() => {
  setLocale("ru");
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
  // Дополнение пути запрашивается с задержкой (набор не должен порождать
  // запрос на каждую букву) — ждём дольше неё.
  for (let i = 0; i < 3; i++) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 120));
    });
  }
}

async function renderDialog(): Promise<void> {
  await act(async () => {
    root.render(
      <DialogWorkspace
        tasks={[
          {
            id: "at-1",
            agent_id: "agent-1",
            title: "Диалог",
            status: "idle",
            artifact_ids: [],
            created_at: "2026-12-26T10:00:00Z",
            updated_at: "2026-12-26T10:00:00Z",
          },
        ]}
        artifacts={[]}
        agents={[{ id: "agent-1", name: "Агент" }]}
        draftIds={[]}
        selectedTaskId="at-1"
        onSelectTask={() => {}}
        onOpenArtifact={() => {}}
        onNewDialog={() => {}}
        onDraftAgent={() => {}}
        onDialogDeleted={() => {}}
      />,
    );
  });
  await settle();
}

function composer(): HTMLTextAreaElement {
  const node = container.querySelector(".composer__input");
  if (!(node instanceof HTMLTextAreaElement)) throw new Error("композер не найден");
  return node;
}

async function type(text: string): Promise<void> {
  const input = composer();
  const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set;
  await act(async () => {
    setter?.call(input, text);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await settle();
}

function menuLabels(): string[] {
  return [...container.querySelectorAll(".mention-option__label")].map((el) => el.textContent ?? "");
}

describe("@folder: дополнение пути в композере", () => {
  it("после @folder: сразу предлагает каталоги домашней папки", async () => {
    await renderDialog();
    await type("работай в @folder:");
    const labels = menuLabels();
    expect(labels).toContain("Projects");
    expect(labels).toContain("Documents");
    // И сам домашний каталог можно выбрать, не углубляясь.
    expect(labels.some((label) => label.startsWith("Выбрать"))).toBe(true);
  });

  it("набранное сужает список, а выбор каталога углубляет путь", async () => {
    await renderDialog();
    await type("@folder:Projects/t");
    let labels = menuLabels();
    expect(labels).toContain("temporality");
    expect(labels).not.toContain("infra");

    const option = [...container.querySelectorAll(".mention-option")].find((el) =>
      el.textContent?.includes("temporality"),
    );
    expect(option).toBeDefined();
    await act(async () => {
      (option as HTMLElement).dispatchEvent(new MouseEvent("mousedown", { bubbles: true, cancelable: true }));
    });
    await settle();
    // Каталог вставлен со слэшем: дополнение продолжается внутрь.
    expect(composer().value).toBe("@folder:~/Projects/temporality/");
  });

  it("строка «Выбрать» заканчивает дополнение пробелом", async () => {
    await renderDialog();
    await type("@folder:~/Projects/temporality");
    const choose = [...container.querySelectorAll(".mention-option")].find((el) =>
      el.textContent?.includes("Выбрать ~/Projects/temporality"),
    );
    expect(choose).toBeDefined();
    await act(async () => {
      (choose as HTMLElement).dispatchEvent(new MouseEvent("mousedown", { bubbles: true, cancelable: true }));
    });
    await settle();
    expect(composer().value).toBe("@folder:~/Projects/temporality ");
  });
});
