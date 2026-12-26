// @vitest-environment jsdom
/**
 * Локальная среда разработки в сессии (§7.3): сервисы, адреса запущенных
 * приложений, имена переменных окружения и открытие терминала/IDE — по
 * запросу, а не постоянно.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import type { WorkSession } from "../../api/types";
import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import { SessionEnvironments, loadSessionEnvironments } from "./SessionEnvironments";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const client = new MockDesktopClient();

const session: WorkSession = {
  id: "wsess-sync",
  title: "Переработка архитектуры синхронизации",
  created_at: "2026-12-20T10:00:00Z",
  links: [
    { session_id: "wsess-sync", kind: "environment", ref_id: "ws-node-1", added_at: "2026-12-20T10:00:00Z" },
  ],
};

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
  for (let i = 0; i < 8; i++) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
  }
}

async function render(): Promise<void> {
  await act(async () => {
    root.render(<SessionEnvironments session={session} project="omni" />);
  });
  await settle();
}

function text(): string {
  return container.textContent ?? "";
}

function buttons(label: string): HTMLElement[] {
  return [...container.querySelectorAll("button")].filter((el) => el.textContent?.includes(label)) as HTMLElement[];
}

describe("SessionEnvironments (§7.3)", () => {
  it("до раскрытия среды не видно — она открывается по запросу", async () => {
    await render();
    expect(text()).not.toContain("8080->80");
  });

  it("показывает сервисы, адреса приложений и имена переменных", async () => {
    await render();
    await act(async () => {
      buttons("Среды разработки")[0]!.click();
    });
    await settle();
    expect(text()).toContain("api");
    expect(text()).toContain("running");
    expect(text()).toContain("8080->80");
    expect(text()).toContain("docker-compose.yml");
    // Переменные показаны ИМЕНАМИ — значения секретов в интерфейс не попадают.
    expect(text()).toContain("DATABASE_URL");
    expect(text()).toContain("API_KEY");
  });

  it("предлагает открыть терминал и IDE в каталоге среды", async () => {
    await render();
    await act(async () => {
      buttons("Среды разработки")[0]!.click();
    });
    await settle();
    expect(buttons("Открыть терминал").length).toBeGreaterThan(0);
    expect(buttons("Открыть в IDE").length).toBeGreaterThan(0);
  });

  it("в среде можно выполнить команду и управлять сервисами (§7.3)", async () => {
    await render();
    await act(async () => {
      buttons("Среды разработки")[0]!.click();
    });
    await settle();
    expect(text()).toContain("cargo test");
    expect(buttons("Выполнить").length).toBeGreaterThan(0);
    expect(buttons("compose up").length).toBe(1);
    expect(buttons("compose down").length).toBe(1);
    // Изменяющее действие спрашивает подтверждение, а не выполняется сразу.
    await act(async () => {
      buttons("compose up")[0]!.click();
    });
    await settle();
    expect(text()).toContain("Это изменит состояние вашей машины");
  });

  it("сессия без привязанных сред не показывает чужих сред", async () => {
    const empty: WorkSession = { ...session, id: "wsess-empty", links: [] };
    const views = await loadSessionEnvironments(empty);
    expect(views).toEqual([]);
  });
});
