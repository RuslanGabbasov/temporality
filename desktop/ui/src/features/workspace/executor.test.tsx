// @vitest-environment jsdom
/**
 * Карточка «Локальный исполнитель».
 *
 * «Почему по умолчанию не доступен локальный исполнитель в десктоп-клиенте?
 * Узел: user-cd2cf1fa127654bb, Состояние: unavailable».
 *
 * Причин было три, и все три чинятся здесь:
 * 1. Клиент один раз регистрировал узел при подключении и больше о себе не
 *    напоминал. Ядро через две минуты тишины помечало узел недоступным —
 *    поэтому исполнитель и был «unavailable», хотя машина работала.
 *    (Это чинится в Rust: desktop/src-tauri/src/commands/connection.rs.)
 * 2. Интерфейс брал первый узел списка, а не свою машину. (Чинится в Rust:
 *    list_execution_nodes ставит локальный узел первым.)
 * 3. В строке «Узел» печатался owner, который сервер перезаписывает
 *    идентификатором пользователя, — вместо имени машины. А состояние
 *    показывалось сырым «unavailable» вместо человеческих слов.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import { TerminalsView } from "./TerminalsView";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let client: MockDesktopClient;
let root: Root;
let container: HTMLElement;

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

async function render(folder?: string): Promise<void> {
  await act(async () => {
    root.render(<TerminalsView sessionId="wsess-sync" folder={folder} />);
  });
  await settle();
}

function text(): string {
  return container.textContent ?? "";
}

describe("локальный исполнитель", () => {
  it("показывает имя машины, а не идентификатор учётной записи", async () => {
    await render("/Users/dev/Projects/backend");
    const node = container.querySelector(".terminals__node")!;
    expect(node.textContent, "имя машины из name").toContain("MacBook Pro");
    // Раньше здесь было «user-dev» — идентификатор, который сервер пишет в owner.
    expect(node.textContent).not.toContain("user-dev");
  });

  it("состояние написано по-человечески, а не словом протокола", async () => {
    await render("/Users/dev/Projects/backend");
    expect(text()).toContain("подключён");
    expect(text()).not.toContain("unavailable");
    expect(text()).not.toContain("connected");
  });

  it("недоступный узел объясняет причину словами", async () => {
    // Подменяем ответ реестра: узел давно не выходил на связь.
    const original = client.invoke.bind(client);
    client.invoke = (async (cmd: string, args?: Record<string, unknown>) => {
      if (cmd === "list_execution_nodes") {
        return [
          {
            id: "node-1",
            owner: "user-dev",
            host_user: "dev",
            name: "MacBook Pro",
            os: "macOS",
            client_version: "0.1.0",
            available_tools: ["shell"],
            connection_state: "unavailable",
            security_status: "ok",
          },
        ];
      }
      return original(cmd, args);
    }) as typeof client.invoke;

    await render("/Users/dev/Projects/backend");
    expect(text()).toContain("недоступен — нет связи с сервером");
  });

  it("без каталога карточка не показывается — показывать нечего", async () => {
    await render(undefined);
    expect(container.querySelector(".terminals__node")).toBeNull();
    expect(text()).toContain("Выберите каталог");
  });
});
