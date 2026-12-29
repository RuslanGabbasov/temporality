// @vitest-environment jsdom
/**
 * «В результаты агентов попали вообще все результаты, незнаю по какому
 * признаку, их там полсотни, и клик по ним открывает пустой диалог»
 * (docs/worksessions.md §4.2, §6, §8.2).
 *
 * Проверяется поведение, а не наличие блоков: обзор показывает запуски именно
 * этой сессии, чужие результаты в него не попадают, а клик по результату
 * открывает содержимое — диалог, которому запуск принадлежит, либо сам
 * результат с итогом и трассой. Пустого экрана не бывает.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import { SessionWorkspace } from "./SessionWorkspace";
import type { AgentRun, AgentRunDetail, AgentTask, DialogMessage, WorkSession } from "../../api/types";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
Element.prototype.scrollIntoView = Element.prototype.scrollIntoView ?? (() => undefined);

let client: MockDesktopClient;
let root: Root;
let container: HTMLElement;

const session = {
  id: "wsess-sync",
  title: "Инструменты персональной и командной эффективности",
  created_at: "2026-12-20T10:00:00Z",
  updated_at: "2026-12-20T10:00:00Z",
  last_activity_at: "2026-12-27T10:00:00Z",
  links: [{ session_id: "wsess-sync", kind: "dialog", ref_id: "dialog-mine", added_at: "2026-12-20T10:00:00Z" }],
} as unknown as WorkSession;

function message(id: string, content: string, linked: string[] = []): DialogMessage {
  return {
    id,
    role: "user",
    content,
    created_at: "2026-12-29T10:00:00Z",
    done: true,
    attachment_ids: [],
    linked_task_ids: linked,
  };
}

const myDialog: AgentTask = {
  id: "dialog-mine",
  agent_id: "agent-1",
  title: "Разберись с требованиями",
  status: "idle",
  artifact_ids: [],
  created_at: "2026-12-29T10:00:00Z",
  updated_at: "2026-12-29T10:00:00Z",
};

const mineRun: AgentRun = {
  run_id: "run-mine",
  task_id: "dialog-mine",
  agent_id: "agent-1",
  title: "Макеты по описанию продукта",
  status: "completed",
  started_at: "2026-12-29T10:00:00Z",
};

/** Запуск, привязанный к сессии напрямую, без диалога: так тоже бывает. */
const looseRun: AgentRun = {
  run_id: "run-loose",
  task_id: "bgtask-loose",
  agent_id: "agent-1",
  title: "Разбор требований без диалога",
  status: "completed",
  started_at: "2026-12-29T10:05:00Z",
};

const foreignRun: AgentRun = {
  run_id: "run-foreign",
  task_id: "dialog-foreign",
  agent_id: "agent-2",
  title: "Чужая работа другой сессии",
  status: "completed",
  started_at: "2026-12-28T10:00:00Z",
};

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

/**
 * Данные как на стенде: у пользователя полсотни запусков разных сессий, а
 * переписка диалога знает, какие запуски породили её сообщения.
 */
function seed(): void {
  const internals = client as unknown as {
    agentTasks: AgentTask[];
    agentRuns: AgentRun[];
    dialogs: Record<string, DialogMessage[]>;
  };
  internals.agentTasks = [...internals.agentTasks, myDialog];
  internals.agentRuns = [mineRun, foreignRun, looseRun];
  internals.dialogs["dialog-mine"] = [
    message("dm-1", "сделай макеты", ["run-mine"]),
  ];
  internals.dialogs["dialog-foreign"] = [message("dm-2", "чужая работа")];
}

/** Трасса и итог результата — то, что человек должен увидеть по клику. */
function seedRunDetail(runId: string, detail: Partial<AgentRunDetail>): void {
  const original = client.invoke.bind(client);
  client.invoke = (async <T,>(cmd: string, args?: Record<string, unknown>): Promise<T> => {
    if (cmd === "get_agent_run") {
      const id = String(args?.run_id ?? args?.runId ?? "");
      if (id === runId) return { run_id: runId, trace: [], ...detail } as T;
    }
    return original<T>(cmd, args);
  }) as typeof client.invoke;
}

async function render(): Promise<void> {
  await act(async () => {
    root.render(
      <SessionWorkspace
        session={session}
        sessions={[session]}
        projects={[]}
        home="/Users/dev"
        onSessionChanged={() => undefined}
      />,
    );
  });
  await settle();
}

function text(): string {
  return container.textContent ?? "";
}

function buttons(label: string): HTMLElement[] {
  return [...container.querySelectorAll("button")].filter((el) => el.textContent?.trim() === label) as HTMLElement[];
}

describe("результаты агентов в обзоре (§4.2, §6, §8.2)", () => {
  it("показывает запуски этой сессии и не показывает чужие", async () => {
    seed();
    await render();

    expect(text()).toContain("Макеты по описанию продукта");
    expect(text(), "чужая работа другой сессии в обзор не попадает").not.toContain(
      "Чужая работа другой сессии",
    );
  });

  it("клик по результату без диалога открывает итог и трассу, а не пустой экран", async () => {
    seed();
    // Запуск привязан к сессии связью run, но диалога у него нет.
    const withRunLink = {
      ...session,
      links: [
        ...(session.links ?? []),
        { session_id: "wsess-sync", kind: "run", ref_id: "run-loose", added_at: "2026-12-29T10:05:00Z" },
      ],
    } as unknown as WorkSession;
    seedRunDetail("run-loose", {
      ...looseRun,
      answer: "Разобрал требования и разложил по экранам.",
      trace: [
        { occurred_at: "2026-12-29T10:06:00Z", event: "tool.started", text: "read_file" },
        { occurred_at: "2026-12-29T10:07:00Z", event: "tool.completed", text: "write_file" },
      ],
    });
    await act(async () => {
      root.render(
        <SessionWorkspace
          session={withRunLink}
          sessions={[withRunLink]}
          projects={[]}
          home="/Users/dev"
          onSessionChanged={() => undefined}
        />,
      );
    });
    await settle();

    const open = buttons("Посмотреть diff").find((el) =>
      el.closest(".overview__row")?.textContent?.includes("Разбор требований без диалога"),
    );
    expect(open, "кнопка результата без диалога есть").not.toBeUndefined();
    await act(async () => open!.click());
    await settle();

    expect(text(), "итог работы агента на экране").toContain("Разобрал требования и разложил по экранам.");
    expect(text(), "шаги трассы видны").toContain("read_file");
    expect(container.querySelector(".overview__outcome"), "результат раскрылся").not.toBeNull();
    const active = container.querySelector('[role="tab"][aria-selected="true"]');
    expect(active?.textContent?.trim(), "остались в обзоре, диалога у запуска нет").toBe("Обзор");
  });

  it("клик по результату, у которого есть диалог сессии, открывает этот диалог", async () => {
    seed();
    const internals = client as unknown as {
      agentTasks: AgentTask[];
      dialogs: Record<string, DialogMessage[]>;
    };
    // Запуск принадлежит диалогу, а диалог известен сессии.
    internals.dialogs["dialog-mine"] = [message("dm-1", "сделай макеты", ["run-mine"])];
    await render();

    const open = buttons("Посмотреть diff")[0]!;
    await act(async () => open.click());
    await settle();

    const active = container.querySelector('[role="tab"][aria-selected="true"]');
    expect(active?.textContent?.trim(), "открылась вкладка диалога").toBe("Диалог");
    expect(text(), "переписка диалога на экране").toContain("сделай макеты");
  });
});
