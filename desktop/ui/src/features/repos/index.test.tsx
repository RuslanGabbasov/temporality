// @vitest-environment jsdom
/**
 * Разводящая страница «Репозитории» (§20): разработчик видит свои папки,
 * связанный с ними проект, его эпики (саги) и открытые тикеты — и может
 * начать работу в папке, не заходя в «Мой день».
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import type { Project, Task } from "../../api/types";
import { MockDesktopClient } from "../../api/mock";
import { setLocale } from "../../i18n";
import { ReposScreen } from "./index";
import { consumeComposerDraft } from "../agents/navigation";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

// Экран ходит в клиент через getDesktopClient() — подставляем мок.
const client = new MockDesktopClient();
(globalThis as unknown as { __TEMPORALITY_MOCK__?: unknown }).__TEMPORALITY_MOCK__ = client;
import { setDesktopClient } from "../../api/client";

const projects: Project[] = [
  {
    id: "proj-reporting",
    name: "Reporting",
    task_ids: [],
    members: [],
    workspace_ids: [],
    agent_ids: [],
    artifact_ids: [],
    created_at: "2026-12-01T00:00:00Z",
    updated_at: "2026-12-01T00:00:00Z",
  } as unknown as Project,
];

const tasks: Task[] = [
  {
    id: "task-1",
    title: "Свести квартальный отчёт",
    status: "in_progress",
    priority: "high",
    project_id: "proj-reporting",
    workspace_ids: [],
    created_at: "2026-12-20T00:00:00Z",
    updated_at: "2026-12-20T00:00:00Z",
  } as unknown as Task,
  {
    id: "task-2",
    title: "Закрытый тикет",
    status: "completed",
    priority: "low",
    project_id: "proj-reporting",
    workspace_ids: [],
    created_at: "2026-12-20T00:00:00Z",
    updated_at: "2026-12-21T00:00:00Z",
  } as unknown as Task,
];

let root: Root;
let container: HTMLElement;

beforeEach(() => {
  setLocale("ru");
  setDesktopClient(client);
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  consumeComposerDraft();
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
});

async function settle(): Promise<void> {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 0));
    });
  }
}

async function render(props: Partial<Parameters<typeof ReposScreen>[0]> = {}): Promise<void> {
  await act(async () => {
    root.render(
      <ReposScreen
        projects={projects}
        tasks={tasks}
        home="/Users/dev"
        onOpenAgents={props.onOpenAgents}
        onOpenBoards={props.onOpenBoards}
      />,
    );
  });
  await settle();
}

function text(): string {
  return container.textContent ?? "";
}

describe("ReposScreen (§20)", () => {
  it("показывает репозитории, их проект, эпики и открытые тикеты", async () => {
    await render();
    expect(text()).toContain("temporality");
    expect(text()).toContain("~/Projects/temporality");
    expect(text()).toContain("Reporting");
    expect(text()).toContain("Эпики (саги)");
    expect(text()).toContain("Миграция отчётности");
    expect(text()).toContain("Открытые тикеты");
    expect(text()).toContain("Свести квартальный отчёт");
    // Завершённый тикет в работу не попадает.
    expect(text()).not.toContain("Закрытый тикет");
  });

  it("папка без проекта честно говорит, что эпиков и тикетов нет", async () => {
    await render();
    const infra = [...container.querySelectorAll(".repo-card")].find((card) => card.textContent?.includes("infra"));
    expect(infra).toBeDefined();
    await act(async () => {
      (infra as HTMLElement).click();
    });
    await settle();
    expect(text()).toContain("Проект не выбран");
  });

  it("«Работать в этой папке» готовит черновик с @folder: и открывает диалог", async () => {
    let opened = 0;
    await render({ onOpenAgents: () => { opened += 1; } });
    const button = [...container.querySelectorAll("button")].find((el) => el.textContent?.includes("Работать в этой папке"));
    expect(button).toBeDefined();
    await act(async () => {
      (button as HTMLElement).click();
    });
    expect(opened).toBe(1);
    expect(consumeComposerDraft()).toBe("@folder:/Users/dev/Projects/temporality ");
  });
});
