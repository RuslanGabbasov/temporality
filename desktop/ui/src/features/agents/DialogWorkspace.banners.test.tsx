// @vitest-environment jsdom
/**
 * Баннеры состояния диалога: прерванный Run и остановка работы.
 *
 * Три претензии к прежнему виду:
 *  1. одно и то же сообщалось двумя плашками подряд — общей «Работа остановлена»
 *     и конкретной про прерванный Run;
 *  2. конкретная плашка была по-английски в русской локали: ключ
 *     agents.runInterruptedBanner в ru.ts содержал «was interrupted»;
 *  3. кнопка «Продолжить» шла вплотную к тексту и при переносе строки
 *     оказывалась посреди фразы, а не справа.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient, type DesktopClient, type EventHandler } from "../../api/client";
import type { AgentRun } from "../../api/types";
import { setLocale } from "../../i18n";
import { DialogWorkspace } from "./DialogWorkspace";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const mock = new MockDesktopClient();

// jsdom не реализует scrollIntoView — композер прокручивает ленту к низу.
Element.prototype.scrollIntoView = Element.prototype.scrollIntoView ?? (() => undefined);

const INTERRUPTED_RUN: AgentRun = {
  run_id: "bgtask-3269fc8bc990ade47093e60316cafc9f-run",
  task_id: "at-1",
  title: "Обзор папки ~/Projects/hh и план возможных действий",
  status: "cancelled",
  started_at: "2026-12-27T10:00:00.000Z",
} as AgentRun;

/** Мок с подменёнными списками: нужен прерванный ран и отменённая задача. */
function clientWithInterruptedRun(): DesktopClient {
  return {
    invoke<T>(cmd: string, args?: Record<string, unknown>): Promise<T> {
      if (cmd === "list_agent_runs") return Promise.resolve([INTERRUPTED_RUN] as T);
      // Сообщение диалога с correlation_id рана — так ран связывается с тредом
      // (runIdsForThread), и ровно это происходит, когда ран запущен из диалога.
      if (cmd === "list_dialog") {
        return Promise.resolve([
          {
            id: "msg-1",
            role: "user",
            content: "обзор папки",
            created_at: "2026-12-27T10:00:00.000Z",
            done: true,
            attachment_ids: [],
            linked_task_ids: [],
            correlation_id: INTERRUPTED_RUN.run_id,
          },
        ] as T);
      }
      return mock.invoke<T>(cmd, args);
    },
    subscribe: (handler: EventHandler) => mock.subscribe(handler),
    subscribeStateSnapshot: (handler: () => void) => mock.subscribeStateSnapshot(handler),
    send: (msg) => mock.send(msg),
  };
}

let root: Root;
let container: HTMLElement;

beforeEach(() => {
  setLocale("ru");
  globalThis.localStorage?.clear();
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
});

async function settle(): Promise<void> {
  for (let i = 0; i < 4; i++) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 40));
    });
  }
}

async function renderInterrupted(): Promise<void> {
  setDesktopClient(clientWithInterruptedRun());
  await act(async () => {
    root.render(
      <DialogWorkspace
        tasks={[
          {
            id: "at-1",
            agent_id: "agent-1",
            title: "Диалог",
            // Отмена в модели задачи — не отдельный статус, а причина блокировки
            // (AgentStatus не содержит «cancelled»).
            status: "blocked",
            blocked_reason: "cancelled",
            artifact_ids: [],
            created_at: "2026-12-27T10:00:00.000Z",
            updated_at: "2026-12-27T10:05:00.000Z",
          },
        ]}
        artifacts={[]}
        agents={[{ id: "agent-1", name: "Delivery Operations" }]}
        draftIds={[]}
        selectedTaskId="at-1"
        onSelectTask={() => {}}
        onOpenArtifact={() => {}}
        onNewDialog={() => {}}
        onDraftAgent={() => {}}
        onDialogDeleted={() => {}}
      />,
    );
  });
  await settle();
}

function banners(): HTMLElement[] {
  return [...container.querySelectorAll<HTMLElement>(".info-banner")];
}

describe("баннер прерванного рана", () => {
  it("не дублирует общий текст остановки — показывается одна плашка", async () => {
    await renderInterrupted();
    const list = banners();
    expect(list).toHaveLength(1);
    // Общая формулировка «Работа остановлена…» не показывается рядом с
    // конкретной про ран — они об одном и том же событии.
    expect(container.textContent).not.toContain("Работа остановлена");
  });

  it("локализован по-русски, без английского «was interrupted»", async () => {
    await renderInterrupted();
    const text = container.textContent ?? "";
    expect(text).not.toContain("was interrupted");
    expect(text).toContain("прерван");
    // Название рана и его id на месте.
    expect(text).toContain("Обзор папки ~/Projects/hh");
  });

  it("кнопка «Продолжить» — в баннере с действием, то есть прижата вправо", async () => {
    await renderInterrupted();
    const banner = banners()[0]!;
    expect(banner.classList.contains("info-banner--action")).toBe(true);

    const button = [...banner.querySelectorAll("button")].find((el) =>
      el.textContent?.includes("Продолжить"),
    );
    expect(button, "кнопка «Продолжить» должна быть в баннере").toBeDefined();
    // Текст отделён от кнопки — баннер раскладывается flex'ом с space-between.
    expect(banner.querySelector(".info-banner__text")).not.toBeNull();
    expect(banner.querySelector(".info-banner__text")?.contains(button!)).toBe(false);
  });
});
