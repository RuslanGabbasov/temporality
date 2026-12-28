// @vitest-environment jsdom
/**
 * Доставка ответа агента в ленту диалога (§8.1 ТЗ next-ux-refactoring2).
 *
 * Регрессия, ради которой это написано: после пересборки чата ответ агента не
 * появлялся вовсе. Сообщение уходило на сервер, а лента о нём не узнавала —
 * прежний экран диалога слушал события журнала и догонял историю, а новый чат
 * читал её только при смене диалога.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { DialogMessage, ServerMessage } from "../../api/types";
import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient, type DesktopClient, type EventHandler } from "../../api/client";
import { setLocale } from "../../i18n";
import { useDialogFeed } from "./useDialogFeed";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let container: HTMLElement;

beforeEach(() => {
  setLocale("ru");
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

const userMessage: DialogMessage = {
  id: "m-1",
  role: "user",
  content: "изучи документацию",
  created_at: "2026-12-28T10:00:00Z",
  done: true,
  attachment_ids: [],
  linked_task_ids: [],
} as DialogMessage;

const agentReply: DialogMessage = {
  id: "m-2",
  role: "agent",
  content: "Изучил: в документации описан протокол и модель сессий.",
  created_at: "2026-12-28T10:00:05Z",
  done: true,
  attachment_ids: [],
  linked_task_ids: [],
} as DialogMessage;

/** Клиент, у которого история меняется после события журнала. */
function lateReplyClient(): DesktopClient & { emit: (message: ServerMessage) => void; reads: number } {
  const handlers = new Set<EventHandler>();
  let answered = false;
  const client = {
    reads: 0,
    emit(message: ServerMessage) {
      for (const handler of [...handlers]) handler(message);
    },
    invoke<T>(cmd: string): Promise<T> {
      if (cmd === "list_dialog") {
        client.reads += 1;
        return Promise.resolve((answered ? [userMessage, agentReply] : [userMessage]) as T);
      }
      return Promise.reject(new Error(`unexpected: ${cmd}`));
    },
    subscribe(handler: EventHandler): () => void {
      handlers.add(handler);
      return () => handlers.delete(handler);
    },
    send(): void {
      // тестам отправка протокола не нужна
    },
  };
  // Ответ появляется после события журнала — как в настоящем приложении.
  const originalEmit = client.emit;
  client.emit = (message: ServerMessage): void => {
    answered = true;
    originalEmit(message);
  };
  return client;
}

describe("доставка ответа агента", () => {
  it("ответ появляется после события журнала, а не только при смене диалога", async () => {
    const client = lateReplyClient();
    setDesktopClient(client);
    const history: Array<{ id: string; messages: DialogMessage[] }> = [];

    function Probe(): null {
      useDialogFeed({
        dialogId: "at-1",
        isJustCreated: () => false,
        onHistory: (id, messages) => history.push({ id, messages }),
        onAgentReply: () => undefined,
      });
      return null;
    }

    await act(async () => {
      root.render(<Probe />);
    });
    await settle();
    const readsBefore = client.reads;

    // Событие журнала: агент ответил.
    await act(async () => {
      client.emit({
        type: "events",
        payload: {
          cursor: "1",
          gap: false,
          events: [
            {
              event_id: "e-1",
              event_type: "agent.message",
              occurred_at: "2026-12-28T10:00:05Z",
              context: { task: "at-1" },
              data: {},
            },
          ],
        },
      } as unknown as ServerMessage);
    });
    await settle();

    expect(client.reads, "история перечитана по событию").toBeGreaterThan(readsBefore);
    const last = history[history.length - 1];
    expect(last?.messages.some((message) => message.role === "agent")).toBe(true);
  });

  it("событие вне списка диалоговых не дёргает перечитку", async () => {
    const client = lateReplyClient();
    setDesktopClient(client);

    function Probe(): null {
      useDialogFeed({
        dialogId: "at-1",
        isJustCreated: () => false,
        onHistory: () => undefined,
        onAgentReply: () => undefined,
      });
      return null;
    }

    await act(async () => {
      root.render(<Probe />);
    });
    await settle();
    const readsBefore = client.reads;
    await act(async () => {
      client.emit({
        type: "events",
        payload: {
          cursor: "2",
          gap: false,
          events: [{ event_id: "e-2", event_type: "calendar.changed", occurred_at: "", data: {} }],
        },
      } as unknown as ServerMessage);
    });
    await settle();
    expect(client.reads).toBe(readsBefore);
  });

  it("разрыв последовательности заставляет перечитать историю", async () => {
    const client = lateReplyClient();
    setDesktopClient(client);

    function Probe(): null {
      useDialogFeed({
        dialogId: "at-1",
        isJustCreated: () => false,
        onHistory: () => undefined,
        onAgentReply: () => undefined,
      });
      return null;
    }

    await act(async () => {
      root.render(<Probe />);
    });
    await settle();
    const readsBefore = client.reads;
    await act(async () => {
      client.emit({ type: "events", payload: { cursor: "3", gap: true, events: [] } } as unknown as ServerMessage);
    });
    await settle();
    expect(client.reads).toBeGreaterThan(readsBefore);
  });
});

describe("мок-клиент отдаёт переписку по диалогу", () => {
  it("разные диалоги — разная переписка", async () => {
    const client = new MockDesktopClient();
    setDesktopClient(client);
    const a = await client.invoke<DialogMessage[]>("list_dialog", { agent_task_id: "at-1" });
    const b = await client.invoke<DialogMessage[]>("list_dialog", { agent_task_id: "at-3" });
    expect(a).not.toEqual(b);
  });
});
