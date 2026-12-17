/** @vitest-environment jsdom */
/**
 * Terminal Output (docs/uee-execution-control-fixes.md §9.2): потоковое
 * обновление Live View через моки потока — длительная операция, несколько
 * подписчиков, потеря/восстановление, большой объём, завершение во время
 * переподключения, fallback-опрос при недоступном потоке.
 */

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createElement, type ReactElement } from "react";
import { createRoot, type Root } from "react-dom/client";

import { setLocale } from "../../i18n";
import {
  applyConsoleStreamEvent,
  initialTerminalState,
  MAX_STREAM_CHARS,
  mergeConsoleTail,
  TerminalOutput,
  type ConsoleStreamEvent,
  type EcpConsoleTailEx,
} from "./TerminalOutput";

// ── Моки потока (§9.2 «тестами (моки потока)») ───────────────────────────────

const mocks = vi.hoisted(() => {
  type Handler = (event: { payload: ConsoleStreamEvent }) => void;
  return {
    listeners: new Map<string, Set<Handler>>(),
    invokes: [] as Array<{ cmd: string; args?: Record<string, unknown> }>,
    fetches: 0,
    nextTail: null as EcpConsoleTailEx | null,
    failInvoke: false,
    fetchError: null as Error | null,
  };
});

vi.mock("../../api/ecpApi", () => ({
  fetchConsoleTail: vi.fn(async () => {
    mocks.fetches += 1;
    if (mocks.fetchError !== null) throw mocks.fetchError;
    return mocks.nextTail;
  }),
  ecpErrorMessage: (failure: unknown) => String(failure),
}));

vi.mock("../../api/client", () => ({
  getDesktopClient: () => ({
    invoke: async (cmd: string, args?: Record<string, unknown>) => {
      mocks.invokes.push({ cmd, args });
      if (mocks.failInvoke) throw new Error("tauri unavailable");
    },
    subscribe: () => () => undefined,
    send: () => undefined,
  }),
}));

vi.mock("@tauri-apps/api/event", () => ({
  listen: async (name: string, handler: (event: { payload: ConsoleStreamEvent }) => void) => {
    const set = mocks.listeners.get(name) ?? new Set();
    set.add(handler);
    mocks.listeners.set(name, set);
    return () => {
      set.delete(handler);
    };
  },
}));

function emitConsole(payload: ConsoleStreamEvent): void {
  for (const handler of mocks.listeners.get("desktop://console-stream") ?? []) {
    handler({ payload });
  }
}

function streamEvent(partial: Partial<ConsoleStreamEvent> & { kind: ConsoleStreamEvent["kind"] }): ConsoleStreamEvent {
  return partial as ConsoleStreamEvent;
}

// ── Рендер с эффектами (jsdom + act) ─────────────────────────────────────────

interface Mounted {
  container: HTMLElement;
  unmount: () => void;
}

function mount(element: ReactElement): Mounted {
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root: Root = createRoot(container);
  act(() => {
    root.render(element);
  });
  return {
    container,
    unmount: () => {
      act(() => root.unmount());
      container.remove();
    },
  };
}

async function flush(): Promise<void> {
  await act(async () => {
    await Promise.resolve();
  });
}

function tailFixture(extra: Partial<EcpConsoleTailEx> = {}): EcpConsoleTailEx {
  return {
    operation_id: "op-1",
    console_uri: "console://op-1",
    stdout_tail: "base\n",
    stderr_tail: "",
    bytes: 5,
    lines: 1,
    truncated: false,
    done: false,
    exit_code: null,
    last_seq: 2,
    ...extra,
  };
}

beforeEach(() => {
  setLocale("ru");
  mocks.listeners.clear();
  mocks.invokes = [];
  mocks.fetches = 0;
  mocks.nextTail = null;
  mocks.failInvoke = false;
  mocks.fetchError = null;
});

afterEach(() => {
  vi.useRealTimers();
});

// ── Reducer: инварианты §9.1 ─────────────────────────────────────────────────

describe("TerminalStreamState (§9.1)", () => {
  it("длительная операция: чанки нарастают с sequence, stdout/stderr разделены", () => {
    let state = mergeConsoleTail(initialTerminalState(), tailFixture());
    for (let seq = 3; seq <= 6; seq += 1) {
      state = applyConsoleStreamEvent(
        state,
        streamEvent({ kind: "chunk", subscription_id: "s", operation_id: "op-1", stream: seq % 2 ? "stdout" : "stderr", seq, text: `c${seq}\n` }),
      );
    }
    expect(state.stdout).toBe("base\nc3\nc5\n");
    expect(state.stderr).toBe("c4\nc6\n");
    expect(state.lastSeq).toBe(6);
    expect(state.lifecycle).toBe("running");
    expect(state.gaps).toHaveLength(0);
  });

  it("потеря и восстановление: маркеры dropped видны, продолжение без дублей", () => {
    let state = mergeConsoleTail(initialTerminalState(), tailFixture());
    state = applyConsoleStreamEvent(
      state,
      streamEvent({ kind: "chunk", subscription_id: "s", operation_id: "op-1", stream: "stdout", seq: 3, text: "before" }),
    );
    state = applyConsoleStreamEvent(
      state,
      streamEvent({ kind: "dropped", subscription_id: "s", operation_id: "op-1", from_seq: 4, to_seq: 6, dropped: 3 }),
    );
    state = applyConsoleStreamEvent(
      state,
      streamEvent({ kind: "chunk", subscription_id: "s", operation_id: "op-1", stream: "stdout", seq: 7, text: "after" }),
    );
    // Дубль после переподключения (тот же sequence) — отбрасывается.
    const duplicated = applyConsoleStreamEvent(
      state,
      streamEvent({ kind: "chunk", subscription_id: "s", operation_id: "op-1", stream: "stdout", seq: 7, text: "after" }),
    );
    expect(duplicated).toBe(state);

    expect(state.stdout).toBe("base\nbeforeafter");
    expect(state.gaps).toEqual([{ fromSeq: 4, toSeq: 6, count: 3 }]);
    expect(state.lastSeq).toBe(7);
  });

  it("жизненный цикл отделён от вывода: done несёт код выхода и cursor", () => {
    let state = mergeConsoleTail(initialTerminalState(), tailFixture());
    state = applyConsoleStreamEvent(
      state,
      streamEvent({ kind: "chunk", subscription_id: "s", operation_id: "op-1", stream: "stdout", seq: 3, text: "x" }),
    );
    state = applyConsoleStreamEvent(
      state,
      streamEvent({ kind: "reconnecting", subscription_id: "s", operation_id: "op-1", attempt: 2 }),
    );
    expect(state.lifecycle).toBe("reconnecting");
    expect(state.reconnectAttempt).toBe(2);
    state = applyConsoleStreamEvent(
      state,
      streamEvent({ kind: "done", subscription_id: "s", operation_id: "op-1", exit_code: 7, last_seq: 3 }),
    );
    expect(state.lifecycle).toBe("done");
    expect(state.exitCode).toBe(7);
    // Вывод при этом не меняется.
    expect(state.stdout).toBe("base\nx");
  });

  it("большой объём: буфер отображения ограничен, потеря помечается", () => {
    let state = mergeConsoleTail(initialTerminalState(), tailFixture({ stdout_tail: "", last_seq: 0 }));
    state = applyConsoleStreamEvent(
      state,
      streamEvent({
        kind: "chunk",
        subscription_id: "s",
        operation_id: "op-1",
        stream: "stdout",
        seq: 1,
        text: "a".repeat(MAX_STREAM_CHARS + 100),
      }),
    );
    expect(state.stdout.length).toBe(MAX_STREAM_CHARS);
    expect(state.omittedChars).toBe(100);
  });

  it("snapshot: cursor продолжения и честные пометки усечения", () => {
    const state = mergeConsoleTail(
      initialTerminalState(),
      tailFixture({ truncated: true, dropped_chunks: 4, stdout_tail: "only tail" }),
    );
    expect(state.stdout).toBe("only tail");
    expect(state.lastSeq).toBe(2);
    expect(state.truncated).toBe(true);
    expect(state.droppedChunks).toBe(4);
    expect(mergeConsoleTail(state, null).noData).toBe(true);
  });
});

// ── Компонент: подписка на поток через моки ──────────────────────────────────

describe("TerminalOutput (§9.1–§9.2)", () => {
  it("подписывается на поток после снапшота и продолжает с cursor", async () => {
    mocks.nextTail = tailFixture();
    const mounted = mount(createElement(TerminalOutput, { operationId: "op-1", active: true }));
    await flush();

    const start = mocks.invokes.find((call) => call.cmd === "ecp_console_stream_start");
    expect(start).toBeDefined();
    expect(start?.args).toMatchObject({ operation_id: "op-1", from_seq: 2 });

    act(() => {
      emitConsole(
        streamEvent({ kind: "chunk", subscription_id: String(start?.args?.subscription_id), operation_id: "op-1", stream: "stdout", seq: 3, text: "live\n" }),
      );
    });
    expect(mounted.container.textContent).toContain("base\nlive\n");
    mounted.unmount();
    expect(mocks.invokes.some((call) => call.cmd === "ecp_console_stream_stop")).toBe(true);
  });

  it("несколько подписчиков: события фильтруются по подписке", async () => {
    mocks.nextTail = tailFixture();
    const first = mount(createElement(TerminalOutput, { operationId: "op-1", active: true }));
    await flush();
    const second = mount(createElement(TerminalOutput, { operationId: "op-1", active: true }));
    await flush();

    const starts = mocks.invokes.filter((call) => call.cmd === "ecp_console_stream_start");
    expect(starts).toHaveLength(2);
    const firstId = String(starts[0]?.args?.subscription_id);
    const secondId = String(starts[1]?.args?.subscription_id);
    expect(firstId).not.toBe(secondId);

    act(() => {
      emitConsole(
        streamEvent({ kind: "chunk", subscription_id: firstId, operation_id: "op-1", stream: "stdout", seq: 3, text: "only-first" }),
      );
    });
    expect(first.container.textContent).toContain("only-first");
    expect(second.container.textContent).not.toContain("only-first");
    first.unmount();
    second.unmount();
  });

  it("потеря вывода показывается явно, поток продолжается", async () => {
    mocks.nextTail = tailFixture();
    const mounted = mount(createElement(TerminalOutput, { operationId: "op-1", active: true }));
    await flush();
    const id = String(mocks.invokes.find((call) => call.cmd === "ecp_console_stream_start")?.args?.subscription_id);

    act(() => {
      emitConsole(streamEvent({ kind: "dropped", subscription_id: id, operation_id: "op-1", from_seq: 3, to_seq: 5, dropped: 3 }));
      emitConsole(streamEvent({ kind: "chunk", subscription_id: id, operation_id: "op-1", stream: "stdout", seq: 6, text: "resumed\n" }));
    });
    expect(mounted.container.textContent).toContain("Пропуск вывода: 3 фрагм.");
    expect(mounted.container.textContent).toContain("resumed\n");
    mounted.unmount();
  });

  it("завершение во время переподключения: статусы и код выхода", async () => {
    mocks.nextTail = tailFixture();
    const mounted = mount(createElement(TerminalOutput, { operationId: "op-1", active: true }));
    await flush();
    const id = String(mocks.invokes.find((call) => call.cmd === "ecp_console_stream_start")?.args?.subscription_id);

    act(() => {
      emitConsole(streamEvent({ kind: "reconnecting", subscription_id: id, operation_id: "op-1", attempt: 2 }));
    });
    expect(mounted.container.textContent).toContain("Переподключение (попытка 2)…");

    act(() => {
      emitConsole(streamEvent({ kind: "done", subscription_id: id, operation_id: "op-1", exit_code: 7, last_seq: 9 }));
    });
    const text = mounted.container.textContent ?? "";
    expect(text).toContain("код выхода: 7");
    expect(text).not.toContain("Переподключение");
    mounted.unmount();
  });

  it("fallback: без Tauri поток не навязывается, работает опрос", async () => {
    mocks.failInvoke = true;
    mocks.nextTail = tailFixture({ stdout_tail: "polled\n" });
    vi.useFakeTimers();
    const mounted = mount(createElement(TerminalOutput, { operationId: "op-1", active: true }));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    const fetchesAfterMount = mocks.fetches;
    expect(fetchesAfterMount).toBeGreaterThanOrEqual(1);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(2 * 2_500);
    });
    expect(mocks.fetches).toBeGreaterThan(fetchesAfterMount);
    expect(mounted.container.textContent).toContain("polled\n");
    mounted.unmount();
    vi.useRealTimers();
  });

  it("ошибка потока переводит в fallback-опрос с честной пометкой", async () => {
    mocks.nextTail = tailFixture();
    const mounted = mount(createElement(TerminalOutput, { operationId: "op-1", active: true }));
    await flush();
    const id = String(mocks.invokes.find((call) => call.cmd === "ecp_console_stream_start")?.args?.subscription_id);

    act(() => {
      emitConsole(streamEvent({ kind: "error", subscription_id: id, operation_id: "op-1", message: "stream closed" }));
    });
    expect(mounted.container.textContent).toContain("Поток недоступен");
    mounted.unmount();
  });
});
