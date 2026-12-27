// @vitest-environment jsdom
/**
 * Композер диалога (§6.4): кнопки действия собраны в одну группу, выбор агента
 * доступен только до начала беседы, пустая строка вложений не занимает место.
 *
 * Три претензии к прежней вёрстке:
 *  1. строка действий была justify-content: space-between, и селект агента с
 *     четырьмя кнопками разносило по углам через равные промежутки;
 *  2. после первого сообщения беседа уже начата, но селект агента оставался —
 *     адресата идущего разговора можно было сменить посреди переписки;
 *  3. скрепка жила отдельной строкой над полем ввода, и пока ничего не
 *     приложено, эта строка просто расходовала место.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient, type DesktopClient, type EventHandler } from "../../api/client";
import type { ClientMessage } from "../../api/types";
import { setLocale } from "../../i18n";
import { DialogWorkspace } from "./DialogWorkspace";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const mock = new MockDesktopClient();

/**
 * Мок отдаёт один и тот же засеянный диалог любому потоку, поэтому «новый
 * диалог без единого сообщения» на нём не воспроизвести. Подменяем только
 * list_dialog — остальное делегируем моку, чтобы тест говорил именно о
 * состоянии беседы (начата / не начата), а не о фикстурах.
 */
function clientWithEmptyDialog(): DesktopClient {
  return {
    invoke<T>(cmd: string, args?: Record<string, unknown>): Promise<T> {
      if (cmd === "list_dialog") return Promise.resolve([] as T);
      return mock.invoke<T>(cmd, args);
    },
    subscribe: (handler: EventHandler) => mock.subscribe(handler),
    subscribeStateSnapshot: (handler: () => void) => mock.subscribeStateSnapshot(handler),
    send: (msg: ClientMessage) => mock.send(msg),
  };
}

let client: DesktopClient = mock;

// jsdom не реализует scrollIntoView — композер прокручивает ленту к низу.
Element.prototype.scrollIntoView = Element.prototype.scrollIntoView ?? (() => undefined);

let root: Root;
let container: HTMLElement;

beforeEach(() => {
  setLocale("ru");
  setDesktopClient(client);
  globalThis.localStorage?.clear();
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
});

async function settle(): Promise<void> {
  for (let i = 0; i < 3; i++) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 60));
    });
  }
}

interface RenderOptions {
  /** Черновой диалог (создан локально) или серверный. */
  draft?: boolean;
}

async function renderDialog({ draft = false }: RenderOptions = {}): Promise<void> {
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
        agents={[{ id: "agent-1", name: "Delivery Operations" }]}
        draftIds={draft ? ["at-1"] : []}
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

/** Беседа ещё не начата: сервер не вернул ни одного сообщения. */
async function renderFreshDialog(draft: boolean): Promise<void> {
  client = clientWithEmptyDialog();
  setDesktopClient(client);
  await renderDialog({ draft });
}

function composer(): HTMLTextAreaElement {
  const node = container.querySelector(".composer__input");
  if (!(node instanceof HTMLTextAreaElement)) throw new Error("композер не найден");
  return node;
}

function buttons(label: string): HTMLElement[] {
  return [...container.querySelectorAll("button")].filter(
    (el) => el.getAttribute("aria-label") === label || el.getAttribute("title") === label,
  ) as HTMLElement[];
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

describe("композер: вёрстка строки действий", () => {
  it("кнопки действия собраны в одну группу, а не разнесены по строке", async () => {
    await renderDialog();
    const actions = container.querySelector(".composer__actions");
    expect(actions, "строка действий должна быть").not.toBeNull();

    const group = actions?.querySelector(".composer__buttons");
    expect(group, "кнопки должны быть в общей группе .composer__buttons").not.toBeNull();

    // Отправка и прикрепление файла — внутри группы, а не вразброс по строке.
    expect(group?.contains(buttons("Отправить")[0] ?? null)).toBe(true);
    expect(group?.contains(buttons("Файл")[0] ?? null)).toBe(true);
  });

  it("скрепка прикрепления живёт в строке действий, а не отдельной строкой", async () => {
    await renderDialog();
    const attach = buttons("Файл")[0];
    expect(attach, "кнопка прикрепления должна быть").toBeDefined();
    expect(attach.closest(".composer__actions")).not.toBeNull();
  });

  it("пока вложений нет, строка вложений не рендерится вовсе", async () => {
    await renderDialog();
    // Раньше над полем ввода всегда была пустая строка с одной скрепкой.
    expect(container.querySelector(".composer__attachments")).toBeNull();
    expect(container.querySelector(".composer__input-wrap")).not.toBeNull();
  });
});

describe("выбор агента доступен только до начала беседы", () => {
  it("в новом диалоге агента можно выбрать", async () => {
    await renderFreshDialog(true);
    expect(container.querySelector(".composer__agent")).not.toBeNull();
  });

  it("после первого сообщения селект агента исчезает", async () => {
    await renderFreshDialog(true);
    expect(container.querySelector(".composer__agent")).not.toBeNull();

    await type("привет");
    await act(async () => {
      buttons("Отправить")[0]?.click();
    });
    await settle();

    // Беседа начата — менять адресата посреди переписки больше нельзя.
    expect(container.querySelector(".composer__agent")).toBeNull();
  });

  it("в серверном диалоге селекта агента нет — имя показано в шапке", async () => {
    client = mock;
    setDesktopClient(client);
    await renderDialog({ draft: false });
    expect(container.querySelector(".composer__agent")).toBeNull();
    expect(container.querySelector(".dialog-pane__agent")?.textContent).toBe("Delivery Operations");
  });
});
