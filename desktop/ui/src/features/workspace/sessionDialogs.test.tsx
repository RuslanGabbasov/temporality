// @vitest-environment jsdom
/**
 * «Диалог всегда пуст» — диалоги рабочей сессии (docs/worksessions.md §4.1).
 *
 * Живой случай: сессия «Инструменты персональной и командной эффективности»
 * ссылалась на семь диалогов, но ни один из них не приходил в общем списке
 * агентских задач — ядро убирало оттуда диалог, породивший запуск. Рабочее
 * место брало диалоги сессии пересечением с этим списком и показывало пустой
 * чат, хотя переписка на сервере была.
 *
 * Здесь проверяется поведение: сессия показывает свои диалоги по собственным
 * связям, а диалог, которого нет в общем списке, восстанавливается по своей
 * переписке. Связь без единого сообщения пустым диалогом не показывается.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import { SessionWorkspace } from "./SessionWorkspace";
import type { AgentTask, DialogMessage, WorkSession } from "../../api/types";
import { dialogTaskFromHistory } from "./model";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
Element.prototype.scrollIntoView = Element.prototype.scrollIntoView ?? (() => undefined);

let client: MockDesktopClient;
let root: Root;
let container: HTMLElement;

/** Ровно тот случай, что на стенде: связь есть, а в общем списке диалога нет. */
const session = {
  id: "wsess-tools",
  title: "Инструменты персональной и командной эффективности",
  created_at: "2026-12-27T12:00:00Z",
  updated_at: "2026-12-29T10:16:00Z",
  last_activity_at: "2026-12-29T10:16:00Z",
  links: [
    { session_id: "wsess-tools", kind: "dialog", ref_id: "dialog-has-history", added_at: "2026-12-28T09:54:00Z" },
    { session_id: "wsess-tools", kind: "dialog", ref_id: "dialog-never-sent", added_at: "2026-12-27T12:49:00Z" },
  ],
} as unknown as WorkSession;

const history: DialogMessage[] = [
  {
    id: "dm-1",
    role: "user",
    content: "Разберись с требованиями и сделай прототип",
    created_at: "2026-12-29T10:16:00Z",
    done: true,
    attachment_ids: [],
    linked_task_ids: [],
  },
  {
    id: "msg-2",
    role: "agent",
    content: "Запустил работу — фоновая задача уже активна",
    created_at: "2026-12-29T10:17:00Z",
    done: true,
    attachment_ids: [],
    linked_task_ids: [],
  },
];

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

/** Общий список агентских задач намеренно не содержит диалогов сессии. */
function hideSessionDialogsFromTaskList(): void {
  const internals = client as unknown as {
    agentTasks: AgentTask[];
    dialogs: Record<string, DialogMessage[]>;
  };
  internals.agentTasks = internals.agentTasks.filter(
    (task) => task.id !== "dialog-has-history" && task.id !== "dialog-never-sent",
  );
  internals.dialogs["dialog-has-history"] = history;
  // dialog-never-sent переписки не имеет вовсе — так и выглядит неотправленное
  // сообщение: связь в сессии осталась, разговора нет.
  delete internals.dialogs["dialog-never-sent"];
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

async function openDialogTab(): Promise<void> {
  const tab = [...container.querySelectorAll('[role="tab"]')].find(
    (el) => el.textContent?.trim() === "Диалог",
  );
  if (tab !== undefined) {
    await act(async () => (tab as HTMLElement).click());
    await settle();
  }
}

describe("диалоги сессии не исчезают, если их нет в общем списке (§4.1)", () => {
  it("диалог восстанавливается по своей переписке и открывается непустым", async () => {
    hideSessionDialogsFromTaskList();
    await render();
    await openDialogTab();

    const text = container.textContent ?? "";
    expect(text, "переписка диалога сессии видна на экране").toContain("Разберись с требованиями и сделай прототип");
    expect(text, "ответ агента тоже на месте").toContain("фоновая задача уже активна");
  });

  it("связь без единого сообщения пустым диалогом не показывается", async () => {
    hideSessionDialogsFromTaskList();
    await render();
    await openDialogTab();

    // Черновик «Новый диалог» на месте, а пустого диалога-призрака в списке нет.
    const options = [...container.querySelectorAll("option")].map((el) => el.textContent ?? "");
    expect(options.join("|")).not.toContain("dialog-never-sent");
  });

  it("диалог, известный общему списку, показывается как прежде", async () => {
    const internals = client as unknown as {
      agentTasks: AgentTask[];
      dialogs: Record<string, DialogMessage[]>;
    };
    internals.agentTasks = [
      ...internals.agentTasks,
      {
        id: "dialog-has-history",
        agent_id: "agent-1",
        title: "Разберись с требованиями и сделай прототип",
        status: "idle",
        artifact_ids: [],
        created_at: "2026-12-29T10:16:00Z",
        updated_at: "2026-12-29T10:17:00Z",
      } as AgentTask,
    ];
    internals.dialogs["dialog-has-history"] = history;

    await render();
    await openDialogTab();
    expect(container.textContent ?? "").toContain("фоновая задача уже активна");
  });
});

describe("dialogTaskFromHistory — восстановление диалога по переписке", () => {
  it("имя даёт первое осмысленное сообщение человека, а не «@»", () => {
    const task = dialogTaskFromHistory(
      "dialog-x",
      [
        {
          id: "dm-0",
          role: "user",
          content: "@",
          created_at: "2026-12-29T10:15:00Z",
          done: true,
          attachment_ids: [],
          linked_task_ids: [],
        },
        {
          id: "dm-1",
          role: "user",
          content: "@folder:~/Projects/workspace/ изучи документацию",
          created_at: "2026-12-29T10:16:00Z",
          done: true,
          attachment_ids: [],
          linked_task_ids: [],
        },
      ],
      "Новый диалог",
    );
    expect(task?.id).toBe("dialog-x");
    expect(task?.title).toBe("изучи документацию");
    expect(task?.status).toBe("idle");
  });

  it("когда осмысленного сообщения нет, остаётся запасное имя", () => {
    const task = dialogTaskFromHistory(
      "dialog-y",
      [
        {
          id: "dm-0",
          role: "user",
          content: "@",
          created_at: "2026-12-29T10:15:00Z",
          done: true,
          attachment_ids: [],
          linked_task_ids: [],
        },
      ],
      "Новый диалог",
    );
    expect(task?.title).toBe("Новый диалог");
  });

  it("пустая переписка диалога не даёт", () => {
    expect(dialogTaskFromHistory("dialog-x", [], "Новый диалог")).toBeUndefined();
  });
});
