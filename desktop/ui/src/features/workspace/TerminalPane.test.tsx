// @vitest-environment jsdom
/**
 * Интерактивный терминал рабочего места (§8.4 ТЗ next-ux-refactoring2):
 * «не смешивать процессы разных сессий; не завершать процессы при
 * переключении; показывать фактическое состояние… не запускать процессы
 * автоматически».
 *
 * Главное, что здесь закреплено: это НАСТОЯЩИЙ терминал, а не поле ввода с
 * кнопкой «отправить». Нажатия клавиш уходят в PTY как есть — поэтому работают
 * дополнение по Tab, история команд по стрелкам и Ctrl+C. Прежняя версия
 * дописывала перевод строки и отправляла текст, и ни Tab, ни история до
 * оболочки не доходили — пользоваться этим было невозможно.
 *
 * Эмулятор (wterm) подменён: он рисует через WebAssembly, в jsdom его нет.
 * Подмена отдаёт его наружу, чтобы можно было проверить именно проводку.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import { TerminalPane } from "./TerminalPane";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

/** Что эмулятор получил и что он «напечатал» — заполняется подменой. */
const emulator = {
  written: [] as string[],
  props: {} as Record<string, unknown>,
  ready: false,
  write(data: string) {
    this.written.push(data);
  },
};

vi.mock("@wterm/react", () => ({
  Terminal: (props: Record<string, unknown> & { onReady?: (wt: unknown) => void }) => {
    emulator.props = props;
    // Эмулятор «готов» сразу: настоящий сообщает об этом, загрузив WASM.
    if (!emulator.ready) {
      emulator.ready = true;
      props.onReady?.({ cols: 100, rows: 28 });
    }
    return null;
  },
  useTerminal: () => ({
    ref: { current: null },
    write: (data: string) => emulator.write(data),
    resize: () => undefined,
    focus: () => undefined,
  }),
}));

vi.mock("@wterm/react/css", () => ({}));

let client: MockDesktopClient;
let root: Root;
let container: HTMLElement;

beforeEach(() => {
  globalThis.localStorage?.clear();
  setLocale("ru");
  client = new MockDesktopClient();
  setDesktopClient(client);
  emulator.written = [];
  emulator.props = {};
  emulator.ready = false;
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

/** Открывает терминал и возвращает его id из состояния мока. */
async function openTerminal(): Promise<string> {
  await act(async () => {
    buttons("Новый терминал")[0]!.click();
  });
  await settle();
  const list = await client.invoke<{ id: string }[]>("terminal_list", { session_id: "wsess-sync" });
  return list[0]!.id;
}

describe("терминал рабочего места (§8.4)", () => {
  it("не запускает процесс сам — ждёт явного действия человека", async () => {
    await render("wsess-sync", "/Users/dev/Projects/backend");
    expect(text()).toContain("Терминал не запущен");
    expect(buttons("Новый терминал").length).toBe(1);
  });

  // «он не поддерживает никакие привычные действия, например tab для
  // подстановок и не показывает историю команд» — теперь поддерживает.
  it("нажатия клавиш уходят в оболочку как есть: Tab, стрелки, Ctrl+C", async () => {
    await render("wsess-sync", "/Users/dev/Projects/backend");
    const id = await openTerminal();
    const onData = emulator.props.onData as (data: string) => void;
    expect(onData, "эмулятор отдаёт нажатия клавиш наружу").toBeTypeOf("function");

    // Tab — это ровно табуляция, а не «отправить строку».
    await act(async () => onData("\t"));
    await settle();
    // Стрелка вверх — escape-последовательность, как в настоящем терминале.
    await act(async () => onData("[A"));
    await settle();
    // Ctrl+C — управляющий символ.
    await act(async () => onData(""));
    await settle();
    // Обычный текст — как набран, без дописанного перевода строки.
    await act(async () => onData("ls -la"));
    await settle();

    const sent = await client.invoke<string[]>("terminal_debug_input", {});
    expect(sent).toEqual(["\t", "[A", "", "ls -la"]);
    expect(sent.some((chunk) => chunk.includes("\n")), "перевод строки за человека не дописывается").toBe(false);
    expect(id).toBeTruthy();
  });

  it("вывод оболочки попадает на экран терминала", async () => {
    await render("wsess-sync", "/Users/dev/Projects/backend");
    const id = await openTerminal();
    emulator.written = [];

    await act(async () => {
      await client.invoke("terminal_debug_output", { terminal_id: id, chunk: "документация.md\r\n$ " });
    });
    await settle();

    expect(emulator.written.join("")).toContain("документация.md");
  });

  it("размер сетки сообщает эмулятор, и PTY подстраивается под него", async () => {
    await render("wsess-sync", "/Users/dev/Projects/backend");
    const id = await openTerminal();
    const onResize = emulator.props.onResize as (cols: number, rows: number) => void;
    await act(async () => onResize(132, 43));
    await settle();
    const sizes = await client.invoke<Record<string, [number, number]>>("terminal_debug_sizes", {});
    expect(sizes[id]).toEqual([132, 43]);
  });

  it("экран терминала занимает блок без подписи о горячих клавишах", async () => {
    // «Про горячие клавиши можно не писать — только место жрёт впустую, просто
    // терминал в границах всего этого блока». Подсказка убрана, а сами
    // клавиши работают по-прежнему: за это отвечают тесты проводки выше.
    await render("wsess-sync", "/Users/dev/Projects/backend");
    await openTerminal();
    expect(container.querySelector(".term__screen"), "экран терминала на месте").not.toBeNull();
    expect(container.querySelector(".term__hint"), "строка про горячие клавиши убрана").toBeNull();
    expect(text()).not.toContain("Tab — дополнить");
  });

  it("терминалы разных сессий не смешиваются", async () => {
    await render("wsess-sync", "/Users/dev/Projects/backend");
    await openTerminal();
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
    const id = await openTerminal();

    expect(text()).not.toContain("неверный рабочий каталог");
    expect(text()).not.toContain("папка не найдена");

    // Каталог, в котором на самом деле открылась оболочка, — раскрытый:
    // человек должен видеть фактическое состояние, а не свои тильду.
    const opened = await client.invoke<{ id: string; cwd: string }[]>("terminal_list", { session_id: "wsess-sync" });
    expect(opened).toHaveLength(1);
    expect(opened[0]!.id).toBe(id);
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
