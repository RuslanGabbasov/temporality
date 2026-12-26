// @vitest-environment jsdom
/**
 * Консоль рана (web-desktop-parity §6.4): у вкладки рана свой ввод
 * «докинуть в ход» (только живому Run) и свой трейс — не чат.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { AgentRun, AgentRunDetail } from "../../api/types";
import { RunTabView } from "./RunTabView";
import { setLocale } from "../../i18n";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function runOf(status: string): AgentRun {
  return {
    run_id: "run-1234567890",
    task_id: "task-1",
    agent_id: "agent-1",
    title: "Проверка стенда",
    project: "omni",
    status: status as AgentRun["status"],
  } as AgentRun;
}

const detail: AgentRunDetail = {
  ...runOf("running"),
  answer: "",
  trace: [
    { occurred_at: "2026-12-18T10:00:00Z", event: "tool.completed", text: "execution.exec", turn: 1, detail: "ok" },
  ],
} as AgentRunDetail;

let root: Root;
let container: HTMLElement;

beforeEach(() => {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  setLocale("ru");
});

afterEach(async () => {
  await act(async () => {
    root.unmount();
  });
  container.remove();
  vi.unstubAllGlobals();
});

describe("RunTabView (§6.4)", () => {
  it("живой Run: трейс и ввод «докинуть в ход»", async () => {
    const instructions: string[] = [];
    await act(async () => {
      root.render(
        <RunTabView
          run={runOf("running")}
          detail={detail}
          loading={false}
          notice={null}
          onInstruction={(text) => {
            instructions.push(text);
            return true;
          }}
          onStop={() => {}}
          onContinue={() => {}}
        />,
      );
    });
    expect(container.textContent).toContain("Проверка стенда");
    // Трейс рендерится строкой тулза.
    expect(container.textContent).toContain("execution.exec");
    // Свой ввод вкладки.
    const field = container.querySelector<HTMLTextAreaElement>(".run-console__field")!;
    expect(field).not.toBeNull();
    expect(field.placeholder).toContain("Докинуть в ход");
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
      setter.call(field, "смени каталог на /srv/logs");
      field.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const send = container.querySelector<HTMLButtonElement>(".run-console__input button")!;
    await act(async () => {
      send.click();
    });
    expect(instructions).toEqual(["смени каталог на /srv/logs"]);
  });

  it("завершённый Run: ввод закрыт, предложено продолжение", async () => {
    await act(async () => {
      root.render(
        <RunTabView
          run={runOf("failed")}
          detail={detail}
          loading={false}
          notice={null}
          onInstruction={() => true}
          onStop={() => {}}
          onContinue={() => {}}
        />,
      );
    });
    expect(container.querySelector(".run-console__field")).toBeNull();
    expect(container.textContent).toContain("Ран завершён");
  });

  it("урезанный трейс: пометка о последних ходах в консоли", async () => {
    const long: AgentRunDetail = {
      ...detail,
      trace_truncated: true,
      trace: [
        { occurred_at: "2026-12-18T10:00:00Z", event: "model.completed", turn: 18, detail: "a", markdown: true },
        { occurred_at: "2026-12-18T10:01:00Z", event: "model.completed", turn: 19, detail: "b", markdown: true },
      ],
    } as AgentRunDetail;
    await act(async () => {
      root.render(
        <RunTabView
          run={runOf("running")}
          detail={long}
          loading={false}
          notice={null}
          onInstruction={() => true}
          onStop={() => {}}
          onContinue={() => {}}
        />,
      );
    });
    const note = container.querySelector(".runs-trace__note");
    expect(note).not.toBeNull();
    expect(note!.textContent).toContain("последние 2 ходов");
  });
});
