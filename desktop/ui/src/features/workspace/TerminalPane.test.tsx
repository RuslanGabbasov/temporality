// @vitest-environment jsdom
/**
 * Интерактивный терминал рабочего места (§8.4 ТЗ next-ux-refactoring2):
 * «не смешивать процессы разных сессий; не завершать процессы при
 * переключении; показывать фактическое состояние… не запускать процессы
 * автоматически».
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import { TerminalPane } from "./TerminalPane";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

// Мок создаётся заново на каждый тест: терминалы живут в его состоянии, и общий
// клиент переносил бы их из предыдущей проверки в следующую.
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

async function render(sessionId: string, folder?: string): Promise<void> {
  await act(async () => {
    root.render(<TerminalPane sessionId={sessionId} folder={folder} />);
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

async function runCommand(command: string): Promise<void> {
  const input = container.querySelector(".term__input") as HTMLInputElement;
  await act(async () => {
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set;
    setter?.call(input, command);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await settle();
  await act(async () => {
    input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    container.querySelector("form")?.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
  });
  await settle();
}

describe("терминал рабочего места (§8.4)", () => {
  it("не запускает процесс сам — ждёт явного действия человека", async () => {
    await render("wsess-sync", "/Users/dev/Projects/backend");
    expect(text()).toContain("Терминал не запущен");
    expect(container.querySelector(".term__input")).toBeNull();
    expect(buttons("Новый терминал").length).toBe(1);
  });

  it("открывается по нажатию и выполняет команды в каталоге сессии", async () => {
    await render("wsess-sync", "/Users/dev/Projects/backend");
    await act(async () => {
      buttons("Новый терминал")[0]!.click();
    });
    await settle();
    expect(container.querySelector(".term__input")).not.toBeNull();

    await runCommand("ls");
    const output = container.querySelector(".term__output")?.textContent ?? "";
    expect(output).toContain("auth");
    expect(output).toContain("$ ls");
  });

  it("терминалы разных сессий не смешиваются", async () => {
    await render("wsess-sync", "/Users/dev/Projects/backend");
    await act(async () => {
      buttons("Новый терминал")[0]!.click();
    });
    await settle();
    expect(container.querySelectorAll(".term__tab").length).toBe(1);

    // Другая сессия — другой список терминалов (§8.4).
    await render("wsess-defect", "/Users/dev/Projects/frontend");
    expect(container.querySelectorAll(".term__tab").length).toBe(0);
    expect(text()).toContain("Терминал не запущен");
  });

  it("без рабочего каталога терминал не предлагает запуск в никуда", async () => {
    await render("wsess-sync", undefined);
    expect(text()).toContain("Выберите каталог");
    expect(buttons("Новый терминал").length).toBe(0);
  });

  // «неверный рабочий каталог: ~/Projects/workspace» — именно это человек
  // видел на вкладке «Терминалы». Путь пишется так, как его пишет человек, и
  // терминал обязан раскрыть его так же, как оболочка.
  it("раскрывает ~ в рабочем каталоге, а не отвечает «неверный рабочий каталог»", async () => {
    await render("wsess-sync", "~/Projects/workspace");
    await act(async () => {
      buttons("Новый терминал")[0]!.click();
    });
    await settle();

    expect(text()).not.toContain("неверный рабочий каталог");
    expect(text()).not.toContain("папка не найдена");
    expect(container.querySelector(".term__input"), "терминал открылся").not.toBeNull();

    // Каталог, в котором на самом деле открылась оболочка, — раскрытый:
    // человек должен видеть фактическое состояние, а не свои тильду.
    const opened = await client.invoke<{ cwd: string }[]>("terminal_list", { session_id: "wsess-sync" });
    expect(opened).toHaveLength(1);
    expect(opened[0]!.cwd).toBe("/Users/dev/Projects/workspace");
  });

  it("отсутствующий каталог называет и введённый путь, и место, где искали", async () => {
    await render("wsess-sync", "~/Projects/missing-place");
    await act(async () => {
      buttons("Новый терминал")[0]!.click();
    });
    await settle();

    expect(text()).toContain("~/Projects/missing-place");
    expect(text()).toContain("/Users/dev/Projects/missing-place");
  });
});
