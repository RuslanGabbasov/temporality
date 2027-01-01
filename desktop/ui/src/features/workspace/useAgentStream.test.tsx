// @vitest-environment jsdom
/**
 * «Пишешь в чат — прогресса нет, тупит минуту и сразу ответ» (вторая и
 * дальнейшие реплики того же диалога).
 *
 * Поток держит состояние ОДНОГО диалога, и первый ход закрывал его фазой
 * done — applyToken навсегда держал эту фазу, и каждый следующий ход диалога
 * шёл без живого прогресса: дельты нового хода отбрасывались, ответ
 * появлялся только догоном ленты. Регрессия проверяет, что новый ход
 * (другой ключ потока) начинает свежий сегмент, а поздние дельты старого
 * хода по-прежнему не подмешиваются.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { useAgentStream } from "./useAgentStream";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let client: MockDesktopClient;
let root: Root;
let container: HTMLElement;

function Harness(): ReturnType<typeof useAgentStream> {
  return useAgentStream("at-1");
}

beforeEach(() => {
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

function emitToken(runId: string, turn: number, kind: string, text: string): void {
  const internals = client as unknown as { emit: (msg: unknown) => void };
  act(() => {
    internals.emit({
      type: "token_stream",
      payload: {
        run_id: runId,
        task_id: "at-1",
        turn,
        kind,
        text,
        reasoning: "",
        tool: "",
        args: "",
      },
    });
  });
}

/** Первый рендер монтирует хук: эффект подписывается на транспорт. */
async function mount(): Promise<void> {
  await act(async () => {
    root.render(<HarnessView value={() => {}} />);
  });
}

async function view(): Promise<string> {
  let shown = "";
  await act(async () => {
    root.render(<HarnessView value={(stream) => (shown = `${stream?.phase ?? "none"}:${stream?.shown ?? ""}`)} />);
  });
  return shown;
}

function HarnessView(props: { value: (stream: ReturnType<typeof useAgentStream>) => void }): null {
  props.value(Harness());
  return null;
}

describe("живой поток диалога переживает несколько ходов", () => {
  it("новый ход того же диалога начинает свежий сегмент после done", async () => {
    await mount();
    const first = "conversation:turn-1";
    emitToken(first, 0, "delta", "перв");
    expect(await view()).toBe("streaming:перв");

    emitToken(first, 0, "done", "первый ответ");
    expect(await view()).toBe("done:первый ответ");

    // Второй ход диалога — новый ключ потока: без сброса дельта отбрасывалась
    // бы навсегда (фаза done), и ход шёл бы без живого прогресса.
    const second = "conversation:turn-2";
    emitToken(second, 0, "delta", "втор");
    expect(await view()).toBe("streaming:втор");

    emitToken(second, 0, "done", "второй ответ");
    expect(await view()).toBe("done:второй ответ");
  });

  it("смена хода внутри одного потока начинает новый сегмент, поздняя дельта не подмешивается", async () => {
    await mount();
    const stream = "conversation:turn-1";
    emitToken(stream, 1, "delta", "ход раз");
    expect(await view()).toBe("streaming:ход раз");

    // Смена хода сбрасывает сегмент: показывается только новый текст.
    emitToken(stream, 2, "delta", "ход два");
    expect(await view()).toBe("streaming:ход два");

    // Поздняя дельта завершившегося хода отбрасывается guard'ом по turn.
    emitToken(stream, 1, "delta", "поздняя");
    expect(await view()).toBe("streaming:ход два");
  });
});
