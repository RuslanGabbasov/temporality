// @vitest-environment jsdom
/**
 * Командная палитра (§13 ТЗ next-ux-refactoring): «открыть сессию; перейти к
 * диалогу; найти work item; найти репозиторий; открыть результат; открыть
 * запрос из очереди; начать новый диалог; выполнить основные действия над
 * сессией». Раньше палитра умела только создать задачу/цель и перейти по
 * разделу — до работы она не доводила.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../api/mock";
import { setDesktopClient } from "../api/client";
import { setLocale } from "../i18n";
import { QuickPanel } from "./QuickPanel";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const client = new MockDesktopClient();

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
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 30));
    });
  }
}

interface RenderOptions {
  onOpenSession?: (sessionId: string) => void;
  onNewDialog?: () => void;
  onOpenActivity?: () => void;
  onOpenDialog?: (dialogId: string) => void;
  onOpenTask?: (taskId: string) => void;
  onOpenRepository?: (repositoryId: string) => void;
  onOpenArtifact?: (artifactId: string) => void;
  onOpenRepos?: () => void;
  activeSessionId?: string;
  projects?: { id: string; name: string; created_at: string }[];
}

async function renderPanel(props: RenderOptions = {}): Promise<void> {
  await act(async () => {
    root.render(
      <QuickPanel
        open
        onClose={() => {}}
        onNavigate={() => {}}
        counters={{ activeAgents: 0, pendingDecisions: 0, unreadNotifications: 0 }}
        projects={(props.projects ?? []) as never}
        onTaskCreated={() => {}}
        onOpenSession={props.onOpenSession}
        onNewDialog={props.onNewDialog}
        onOpenActivity={props.onOpenActivity}
        onOpenDialog={props.onOpenDialog}
        onOpenTask={props.onOpenTask}
        onOpenRepository={props.onOpenRepository}
        onOpenArtifact={props.onOpenArtifact}
        onOpenRepos={props.onOpenRepos}
        activeSessionId={props.activeSessionId}
      />,
    );
  });
  await settle();
}

async function type(text: string): Promise<void> {
  const input = container.querySelector("input") as HTMLInputElement;
  await act(async () => {
    // React контролирует поле, поэтому значение ставится через родной сеттер.
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set;
    setter?.call(input, text);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await settle();
}

function commands(): string[] {
  return [...container.querySelectorAll(".quick-command-title")].map((el) => el.textContent ?? "");
}

function clickCommand(label: string): void {
  const node = [...container.querySelectorAll(".quick-command")].find((el) =>
    el.textContent?.includes(label),
  ) as HTMLElement | undefined;
  node?.click();
}

describe("командная палитра (§13)", () => {
  it("умеет начать новый диалог и открыть центр активности", async () => {
    let newDialog = 0;
    let activity = 0;
    await renderPanel({
      onNewDialog: () => {
        newDialog += 1;
      },
      onOpenActivity: () => {
        activity += 1;
      },
    });
    expect(commands().some((title) => title.includes("Начать новый диалог"))).toBe(true);
    expect(commands().some((title) => title.includes("Открыть центр активности"))).toBe(true);

    await act(async () => {
      clickCommand("Начать новый диалог");
    });
    expect(newDialog).toBe(1);
    await act(async () => {
      clickCommand("Открыть центр активности");
    });
    expect(activity).toBe(1);
  });

  it("предлагает открыть сессию по названию", async () => {
    const opened: string[] = [];
    await renderPanel({
      onOpenSession: (sessionId) => opened.push(sessionId),
    });
    const sessionCommand = commands().find((title) => title.startsWith("Сессия:"));
    expect(sessionCommand, "сессии должны быть в палитре").not.toBeUndefined();

    await act(async () => {
      clickCommand("Сессия:");
    });
    expect(opened.length).toBe(1);
  });

  it("предлагает открыть запрос из очереди", async () => {
    let activity = 0;
    await renderPanel({
      onOpenActivity: () => {
        activity += 1;
      },
    });
    // Очередь мока содержит запросы — они должны быть в палитре.
    expect(commands().some((title) => title.startsWith("Запрос:"))).toBe(true);
    await act(async () => {
      clickCommand("Запрос:");
    });
    expect(activity).toBe(1);
  });

  it("находит диалог, work item, репозиторий и результат по названию", async () => {
    const opened = { dialog: [] as string[], task: [] as string[], repo: [] as string[], artifact: [] as string[] };
    await renderPanel({
      onOpenDialog: (id) => opened.dialog.push(id),
      onOpenTask: (id) => opened.task.push(id),
      onOpenRepository: (id) => opened.repo.push(id),
      onOpenArtifact: (id) => opened.artifact.push(id),
      projects: [{ id: "proj-reporting", name: "Reporting", created_at: new Date().toISOString() }],
    });

    await type("Review");
    expect(commands().some((title) => title.startsWith("Задача:"))).toBe(true);
    await act(async () => {
      clickCommand("Задача:");
    });
    expect(opened.task).toEqual(["task-1"]);

    await type("backend");
    expect(commands().some((title) => title.startsWith("Репозиторий:"))).toBe(true);
    await act(async () => {
      clickCommand("Репозиторий:");
    });
    expect(opened.repo).toEqual(["repo-backend"]);

    await type("бюджету");
    expect(commands().some((title) => title.startsWith("Открыть результат:"))).toBe(true);
    await act(async () => {
      clickCommand("Открыть результат:");
    });
    expect(opened.artifact).toEqual(["art-1"]);

    await type("Summarize");
    expect(commands().some((title) => title.startsWith("Диалог:"))).toBe(true);
    await act(async () => {
      clickCommand("Диалог:");
    });
    expect(opened.dialog).toEqual(["at-1"]);
  });

  it("держит палитру компактной: без запроса нет списков задач и репозиториев", async () => {
    await renderPanel({
      onOpenTask: () => {},
      onOpenRepository: () => {},
      onOpenArtifact: () => {},
      projects: [{ id: "proj-reporting", name: "Reporting", created_at: new Date().toISOString() }],
    });
    expect(commands().some((title) => title.startsWith("Задача:"))).toBe(false);
    expect(commands().some((title) => title.startsWith("Репозиторий:"))).toBe(false);
    expect(commands().some((title) => title.startsWith("Открыть результат:"))).toBe(false);
  });

  it("выполняет действия над открытой сессией (§13)", async () => {
    await renderPanel({ activeSessionId: "wsess-sync" });
    expect(commands().some((title) => title.includes("Переименовать сессию"))).toBe(true);
    expect(commands().some((title) => title.includes("Закрепить сессию"))).toBe(true);
    expect(commands().some((title) => title.includes("Архивировать сессию"))).toBe(true);
  });

  it("закрепляет сессию из палитры и переключается на «открепить»", async () => {
    await renderPanel({ activeSessionId: "wsess-sync" });
    await act(async () => {
      clickCommand("Закрепить сессию");
    });
    await settle();
    expect(commands().some((title) => title.includes("Открепить сессию"))).toBe(true);
  });

  it("переименовывает сессию, не уходя из палитры", async () => {
    await renderPanel({ activeSessionId: "wsess-sync", onOpenSession: () => {} });
    await act(async () => {
      clickCommand("Переименовать сессию");
    });
    await settle();
    await type("Новое название сессии");
    expect(commands().some((title) => title.includes("Сохранить название"))).toBe(true);
    await act(async () => {
      clickCommand("Сохранить название");
    });
    await settle();
    const input = container.querySelector("input") as HTMLInputElement;
    // После сохранения палитра возвращается к обычному режиму.
    expect(input.getAttribute("aria-label")).toBe("Быстрый ввод задачи");
    expect(commands().some((title) => title.startsWith("Сессия: Новое название сессии"))).toBe(true);
  });
});
