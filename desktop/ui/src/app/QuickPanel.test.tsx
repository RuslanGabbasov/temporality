// @vitest-environment jsdom
/**
 * Командная палитра (§13 ТЗ next-ux-refactoring): «открыть сессию; перейти к
 * диалогу; … открыть запрос из очереди; начать новый диалог». Раньше палитра
 * умела только создать задачу/цель и перейти по разделу — до работы она не
 * доводила.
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
}

async function renderPanel(props: RenderOptions = {}): Promise<void> {
  await act(async () => {
    root.render(
      <QuickPanel
        open
        onClose={() => {}}
        onNavigate={() => {}}
        counters={{ activeAgents: 0, pendingDecisions: 0, unreadNotifications: 0 }}
        projects={[]}
        onTaskCreated={() => {}}
        onOpenSession={props.onOpenSession}
        onNewDialog={props.onNewDialog}
        onOpenActivity={props.onOpenActivity}
      />,
    );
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
});
