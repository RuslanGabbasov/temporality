// @vitest-environment jsdom
/**
 * «В центре уведомлений появляются операции, которые делает агент, но
 * перейти к ним невозможно, и при этом в самом клиенте я вообще не вижу
 * трейс этих фоновых ранов нигде.»
 *
 * ТЗ требует обратного: «Сохранить существующие диалоги и трассы» (§8.2) и
 * «Сохранить фоновые Agent Run» (§17, этап 1). Проверяется, что работа
 * агентов и её трасса доступны из клиента.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import { RunsPanel } from "./RunsPanel";
import type { AgentRun, AgentRunDetail } from "../../api/types";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
Element.prototype.scrollIntoView = Element.prototype.scrollIntoView ?? (() => undefined);

let client: MockDesktopClient;
let root: Root;
let container: HTMLElement;

const running: AgentRun = {
  run_id: "run-shell",
  task_id: "bgtask-shell",
  project: "rd",
  agent_id: "agent-1",
  title: "Разбор документации и прототип",
  status: "running",
  started_at: "2026-12-29T10:00:00Z",
  dialog_id: "dialog-test",
};

const finished: AgentRun = {
  run_id: "run-done",
  task_id: "bgtask-done",
  project: "omni",
  agent_id: "agent-2",
  title: "Правка сборки",
  status: "completed",
  started_at: "2026-12-28T09:00:00Z",
};

const failed: AgentRun = {
  run_id: "run-failed",
  task_id: "bgtask-failed",
  project: "omni",
  agent_id: "agent-2",
  title: "Регрессионный прогон",
  status: "failed",
  started_at: "2026-12-27T09:00:00Z",
  error: "стенд недоступен",
};

const blocked: AgentRun = {
  run_id: "bgtask-ccc-run",
  task_id: "bgtask-ccc",
  project: "rd",
  agent_id: "agent-1",
  title: "Анализ документов проекта",
  status: "blocked",
  started_at: "2026-12-29T11:00:00Z",
  dialog_id: "dialog-test",
  error: "Разрешить локальный инструмент «shell» на вашей машине?",
};

const DETAIL: AgentRunDetail = {
  run_id: "run-shell",
  task_id: "bgtask-shell",
  project: "rd",
  title: "Разбор документации и прототип",
  status: "running",
  started_at: "2026-12-29T10:00:00Z",
  answer: "Документ прочитан, прототип собран.",
  trace: [
    { occurred_at: "2026-12-29T10:00:00Z", event: "run.started", text: "Разбор документации и прототип" },
    {
      occurred_at: "2026-12-29T10:01:00Z",
      event: "tool.completed",
      text: "shell",
      detail: "exit_code=0\ntotal 136",
      duration_ms: 420,
      turn: 1,
    },
    { occurred_at: "2026-12-29T10:02:00Z", event: "model.completed", turn: 1, tokens: 18420 },
    { occurred_at: "2026-12-29T10:03:00Z", event: "agent.summary", detail: "Документ прочитан, прототип собран.", markdown: true, turn: 1 },
  ],
};

beforeEach(() => {
  globalThis.localStorage?.clear();
  setLocale("ru");
  client = new MockDesktopClient();
  const internals = client as unknown as { agentRuns: AgentRun[] };
  internals.agentRuns = [running, finished, failed];
  const original = client.invoke.bind(client);
  client.invoke = (async <T,>(cmd: string, args?: Record<string, unknown>): Promise<T> => {
    if (cmd === "get_agent_run") {
      const id = String(args?.run_id ?? args?.runId ?? "");
      return (id === "run-shell" ? DETAIL : { ...finished, trace: [] }) as T;
    }
    return original<T>(cmd, args);
  }) as typeof client.invoke;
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

async function render(onOpenDialog?: (run: AgentRun) => void): Promise<void> {
  await act(async () => {
    root.render(<RunsPanel onOpenDialog={onOpenDialog} />);
  });
  await settle();
}

function text(): string {
  return container.textContent ?? "";
}

function buttons(label: string): HTMLElement[] {
  return [...container.querySelectorAll("button")].filter((el) => el.textContent?.trim() === label) as HTMLElement[];
}

describe("работа агентов и трасса фоновых ранов (§8.2)", () => {
  it("показывает все запуски пользователя, а не только текущую сессию", async () => {
    await render();
    expect(text()).toContain("Разбор документации и прототип");
    expect(text()).toContain("Правка сборки");
    expect(text()).toContain("Регрессионный прогон");
  });

  it("раскрытие запуска показывает итог и подробную трассу", async () => {
    await render();
    const row = container.querySelector(".runs__row-main") as HTMLElement;
    await act(async () => row.click());
    await settle();

    expect(container.querySelector(".runs__detail"), "карточка запуска раскрылась").not.toBeNull();
    expect(text(), "итог работы агента виден").toContain("Документ прочитан, прототип собран.");
    expect(container.querySelector(".runs-trace"), "трасса отрисована").not.toBeNull();
    // Имена инструментов, а не сырые типы событий.
    expect(text(), "в трассе видно имя инструмента").toContain("shell");
    expect(text(), "в трассе видно, что запуск начался").toContain("Запуск начат");
  });

  it("фильтр по состоянию оставляет только нужные запуски", async () => {
    await render();
    // У фильтра «В работе» внутри ещё счётчик, поэтому ищем по классу, а не
    // по точному тексту кнопки.
    const filters = (): HTMLElement[] => [...container.querySelectorAll(".runs__filter")] as HTMLElement[];
    await act(async () => filters()[1]!.click());
    await settle();
    expect(text()).toContain("Разбор документации и прототип");
    expect(text(), "завершённые скрыты фильтром").not.toContain("Правка сборки");

    await act(async () => filters()[3]!.click());
    await settle();
    expect(text()).toContain("Регрессионный прогон");
    expect(text(), "работающий скрыт фильтром").not.toContain("Разбор документации и прототип");
  });

  it("ошибка запуска видна в карточке, а не спрятана", async () => {
    await render();
    await act(async () => buttons("С ошибкой")[0]!.click());
    await settle();
    const row = container.querySelector(".runs__row-main") as HTMLElement;
    await act(async () => row.click());
    await settle();
    expect(text()).toContain("стенд недоступен");
  });

  it("из запуска можно перейти в диалог (§8.2 «перейти к агенту»)", async () => {
    const opened: string[] = [];
    await render((run) => opened.push(run.dialog_id ?? ""));
    const row = container.querySelector(".runs__row-main") as HTMLElement;
    await act(async () => row.click());
    await settle();

    await act(async () => buttons("Открыть диалог")[0]!.click());
    expect(opened, "переход из запуска в диалог").toEqual(["dialog-test"]);
  });

  it("заблокированный запуск показывает «Ждёт подтверждения», причину и не увеличивает счётчик «В работе»", async () => {
    const internals = client as unknown as { agentRuns: AgentRun[] };
    internals.agentRuns = [blocked, finished, failed];
    await render();

    expect(text(), "подзаголовок сообщает о ждущих подтверждения").toContain("ждут подтверждения: 1");
    const filters = (): HTMLElement[] => [...container.querySelectorAll(".runs__filter")] as HTMLElement[];
    // Фильтр «В работе» не должен показывать счётчик running, когда есть только blocked.
    expect(filters()[1]!.querySelector(".badge")).toBeNull();

    const badge = [...container.querySelectorAll(".badge")].find((el) => el.textContent?.trim() === "Ждёт подтверждения");
    expect(badge, "бейдж «Ждёт подтверждения» отрисован").not.toBeUndefined();
    expect(badge!.getAttribute("title")).toBe(blocked.error);

    const rowReason = container.querySelector(".runs__row-reason") as HTMLElement | null;
    expect(rowReason, "причина блокировки видна прямо в строке").not.toBeNull();
    expect(rowReason!.textContent).toContain(blocked.error);
    expect(rowReason!.getAttribute("title")).toBe(blocked.error);

    const row = container.querySelector(".runs__row-main") as HTMLElement;
    await act(async () => row.click());
    await settle();
    const detailError = container.querySelector(".runs__error--warn") as HTMLElement | null;
    expect(detailError, "в раскрытой карточке причина выделена предупреждением").not.toBeNull();
    expect(detailError!.textContent).toContain(blocked.error);
  });
});
