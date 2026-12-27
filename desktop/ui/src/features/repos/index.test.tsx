// @vitest-environment jsdom
/**
 * Разводящая страница «Репозитории» (§20): проект → его ОБЩИЕ репозитории
 * (у проекта их несколько) → локальная копия на этой машине, плюс эпики и
 * открытые тикеты проекта — один раз на проект, а не на каждый репозиторий.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import type { Project, Task } from "../../api/types";
import { MockDesktopClient } from "../../api/mock";
import { setLocale } from "../../i18n";
import { ReposScreen } from "./index";
import { consumeComposerDraft } from "../agents/navigation";
import { consumeRepositoryJump, requestRepositoryJump } from "./navigation";
import { setDesktopClient } from "../../api/client";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const client = new MockDesktopClient();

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
  {
    id: "proj-onboarding",
    name: "Onboarding",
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
  consumeRepositoryJump();
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
});

async function settle(): Promise<void> {
  for (let i = 0; i < 8; i++) {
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

function buttons(label: string): HTMLElement[] {
  return [...container.querySelectorAll("button")].filter((el) => el.textContent?.includes(label)) as HTMLElement[];
}

describe("ReposScreen (§20)", () => {
  it("проект показывает свои репозитории, копии, эпики и тикеты", async () => {
    await render();
    // У проекта Reporting два общих репозитория.
    expect(text()).toContain("Reporting");
    expect(text()).toContain("backend");
    expect(text()).toContain("frontend");
    expect(text()).toContain("репозиториев: 2");
    // Локальная копия есть только у backend.
    expect(text()).toContain("~/Projects/backend");
    expect(text()).toContain("копии на этой машине нет");
    // Эпики и тикеты — один раз на проект.
    expect(text()).toContain("Миграция отчётности");
    expect(text()).toContain("Свести квартальный отчёт");
    expect(text()).not.toContain("Закрытый тикет");
  });

  it("«Работать в этой папке» готовит черновик с @folder: по пути копии", async () => {
    let opened = 0;
    await render({ onOpenAgents: () => { opened += 1; } });
    const workButtons = buttons("Работать в этой папке");
    expect(buttons("Работать в этой папке").length, "работа доступна только там, где есть локальная копия").toBe(1);
    await act(async () => {
      workButtons[0]!.click();
    });
    expect(opened).toBe(1);
    expect(consumeComposerDraft()).toBe("@folder:/Users/dev/Projects/backend ");
  });

  it("репозиторий без копии предлагает указать папку, а не работать в ней", async () => {
    await render();
    expect(buttons("Указать папку").length).toBeGreaterThan(0);
    // Кнопок «работать» меньше, чем репозиториев: только у копий.
    expect(buttons("Работать в этой папке").length).toBe(1);
  });

  it("подсвечивает репозиторий, к которому привела командная палитра (§13)", async () => {
    requestRepositoryJump({ repositoryId: "repo-frontend" });
    await render();
    const focused = container.querySelector('[data-repository-id="repo-frontend"]');
    expect(focused, "карточка найденного репозитория должна быть в разметке").not.toBeNull();
    expect(focused?.className).toContain("repo-card--focused");
    const other = container.querySelector('[data-repository-id="repo-backend"]');
    expect(other?.className).not.toContain("repo-card--focused");
  });

  it("переход к репозиторию при уже открытом экране тоже подсвечивает карточку", async () => {
    await render();
    await act(async () => {
      requestRepositoryJump({ repositoryId: "repo-backend" });
    });
    await settle();
    const focused = container.querySelector('[data-repository-id="repo-backend"]');
    expect(focused?.className).toContain("repo-card--focused");
  });
});
