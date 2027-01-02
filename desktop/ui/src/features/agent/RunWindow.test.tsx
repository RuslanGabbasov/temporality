// @vitest-environment jsdom
/**
 * Отдельное окно трассы Agent Run (§3.2 ТЗ multi-window): метаданные, ответ
 * и трасса тем же RunTraceList, что в панели «Работа агентов», без навигации
 * главного окна. Переход «Открыть диалог» ведёт в отдельное окно сессии
 * (§8.4), а не меняет маршрута главного окна (§5).
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import type { AgentRun, AgentRunDetail, WorkSession } from "../../api/types";
import { RunWindow } from "./RunWindow";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const client = new MockDesktopClient();

let root: Root;
let container: HTMLElement;
let calls: Array<{ cmd: string; args: Record<string, unknown> }>;

const RUN: AgentRun = {
  run_id: "run-1",
  title: "Ночной разбор репозитория",
  status: "completed",
  project: "omni",
  started_at: "2027-01-01T08:00:00Z",
  dialog_id: "dlg-7",
};

const DETAIL: AgentRunDetail = {
  ...RUN,
  answer: "Итог: правки внесены.",
  trace: [],
};

const SESSION: WorkSession = {
  id: "wsess-1",
  title: "Разбор репозитория",
  created_at: "2027-01-01T07:00:00Z",
  links: [{ session_id: "wsess-1", kind: "dialog", ref_id: "dlg-7", added_at: "2027-01-01T07:00:00Z" }],
};

function wireClient(): void {
  calls = [];
  const original = client.invoke.bind(client);
  client.invoke = (async <T,>(cmd: string, args?: Record<string, unknown>): Promise<T> => {
    calls.push({ cmd, args: args ?? {} });
    if (cmd === "list_agent_runs") return [RUN] as T;
    if (cmd === "get_agent_run") return DETAIL as T;
    if (cmd === "list_work_sessions") return [SESSION] as T;
    return original<T>(cmd, args);
  }) as typeof client.invoke;
}

beforeEach(() => {
  setLocale("ru");
  wireClient();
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
  for (let i = 0; i < 6; i += 1) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 15));
    });
  }
}

async function render(runId: string): Promise<void> {
  await act(async () => {
    root.render(<RunWindow runId={runId} />);
  });
  await settle();
}

function buttons(label: string): HTMLElement[] {
  return [...container.querySelectorAll("button")].filter((el) => el.textContent?.trim() === label) as HTMLElement[];
}

function text(): string {
  return container.textContent ?? "";
}

describe("окно трассы запуска (многооконность)", () => {
  it("метаданные, ответ и трасса — без навигации главного окна", async () => {
    await render("run-1");
    expect(text()).toContain("Ночной разбор репозитория");
    expect(text()).toContain("Завершена");
    expect(text()).toContain("omni");
    expect(text()).toContain("Итог: правки внесены.");
    // Пустая трасса фиксуты — честное «пока нет записей», не молчание.
    expect(text()).toContain("В трассе этого запуска пока нет записей.");
    expect(container.querySelector(".runwindow__dialog"), "кнопка перехода к диалогу на месте").not.toBeNull();
    const cmds = new Set(calls.map((call) => call.cmd));
    expect(cmds.has("list_agent_runs")).toBe(true);
    expect(cmds.has("get_agent_run")).toBe(true);
    expect(cmds.has("list_work_sessions")).toBe(true);
  });

  it("переход к диалогу открывает окно сессии (§8.4), а не маршрут главного окна", async () => {
    await render("run-1");
    await act(async () => {
      buttons("Открыть диалог")[0]!.click();
    });
    await settle();
    const opened = calls.find((call) => call.cmd === "open_entity_window");
    expect(opened, "диалог открылся отдельным окном").toBeDefined();
    expect(opened!.args).toMatchObject({ kind: "session", entity_id: "wsess-1", tab: "dialog", dialog_id: "dlg-7" });
  });

  it("ран без диалога-родителя не показывает кнопку перехода", async () => {
    const original = client.invoke.bind(client);
    client.invoke = (async <T,>(cmd: string, args?: Record<string, unknown>): Promise<T> => {
      if (cmd === "list_agent_runs") return [{ ...RUN, dialog_id: undefined }] as T;
      if (cmd === "get_agent_run") return { ...DETAIL, dialog_id: undefined } as T;
      return original<T>(cmd, args);
    }) as typeof client.invoke;
    await render("run-1");
    expect(container.querySelector(".runwindow__dialog")).toBeNull();
  });

  it("не найденный ран — честная ошибка, а не пустой экран", async () => {
    const original = client.invoke.bind(client);
    client.invoke = (async <T,>(cmd: string, args?: Record<string, unknown>): Promise<T> => {
      if (cmd === "list_agent_runs") return [] as T;
      if (cmd === "get_agent_run") return null as T;
      return original<T>(cmd, args);
    }) as typeof client.invoke;
    await render("run-missing-999");
    expect(text()).toContain("Запуск не загрузился: not found");
  });

  it("ошибка загрузки показывается с причиной", async () => {
    const original = client.invoke.bind(client);
    client.invoke = (async <T,>(cmd: string, args?: Record<string, unknown>): Promise<T> => {
      if (cmd === "list_agent_runs") throw new Error("ядро недоступно");
      return original<T>(cmd, args);
    }) as typeof client.invoke;
    await render("run-1");
    expect(text()).toContain("Запуск не загрузился: ядро недоступно");
  });

  it("заблокированный ран показывает бейдж «Ждёт подтверждения» и предупреждение с причиной", async () => {
    const blockedRun: AgentRun = {
      ...RUN,
      status: "blocked",
      error: "Разрешить локальный инструмент «shell» на вашей машине?",
    };
    const original = client.invoke.bind(client);
    client.invoke = (async <T,>(cmd: string, args?: Record<string, unknown>): Promise<T> => {
      if (cmd === "list_agent_runs") return [blockedRun] as T;
      if (cmd === "get_agent_run") return { ...blockedRun, trace: [] } as T;
      return original<T>(cmd, args);
    }) as typeof client.invoke;

    await render("run-1");
    const badge = [...container.querySelectorAll(".badge")].find((el) => el.textContent?.trim() === "Ждёт подтверждения");
    expect(badge, "бейдж «Ждёт подтверждения» на месте").not.toBeUndefined();
    expect(badge!.getAttribute("title")).toBe(blockedRun.error);
    const warn = container.querySelector(".runwindow__error--warn") as HTMLElement | null;
    expect(warn, "причина выведена в warning-блоке").not.toBeNull();
    expect(warn!.textContent).toContain(blockedRun.error);
  });
});
