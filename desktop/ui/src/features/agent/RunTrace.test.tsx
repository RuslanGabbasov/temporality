// @vitest-environment jsdom
/**
 * Трейс рана (§6.2/§6.3): свёртка по ходам, сводка секции для шапки
 * «Ход N» (инструменты, токены, превью, статус) и пометка урезанного
 * трейса — тот же язык, что у веб-отладчика (web-desktop-parity §6.4).
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import type { AgentRunTraceEntry } from "../../api/types";
import { setLocale } from "../../i18n";
import { foldTraceSections, RunTraceList, traceRowTitle, traceSectionSummary, traceStepKey } from "./RunTrace";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function entry(partial: Partial<AgentRunTraceEntry>): AgentRunTraceEntry {
  return { occurred_at: "2026-12-18T10:00:00Z", event: "model.completed", ...partial };
}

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
});

describe("foldTraceSections", () => {
  it("записи одного хода — в одну секцию, знания — в сводку, хвост — в строки", () => {
    const sections = foldTraceSections([
      entry({ event: "run.started" }),
      entry({ event: "model.completed", turn: 1 }),
      entry({ event: "tool.completed", turn: 1 }),
      entry({ event: "model.completed", turn: 2 }),
      entry({ event: "hint.progress" }),
      entry({ event: "knowledge.delivered" }),
    ]);
    expect(sections).toHaveLength(4);
    expect(sections[0]).toEqual({ kind: "rows", rows: [expect.anything()] });
    expect(sections[1]).toMatchObject({ kind: "turn", turn: 1 });
    expect(sections[2]).toMatchObject({ kind: "turn", turn: 2 });
    expect(sections[3]).toMatchObject({ kind: "knowledge" });
  });

  it("чередующиеся номера ходов не склеиваются в одну секцию", () => {
    const sections = foldTraceSections([
      entry({ turn: 20 }),
      entry({ turn: 21 }),
      entry({ turn: 20 }),
    ]);
    const kinds = sections.map((section) => section.kind === "turn" ? section.turn : null);
    expect(kinds).toEqual([20, 21, 20]);
  });
});

describe("traceSectionSummary", () => {
  it("инструменты, токены, превью из последнего текста хода", () => {
    const summary = traceSectionSummary([
      entry({ event: "model.reasoning", turn: 1, detail: "думаю", markdown: true }),
      entry({ event: "model.completed", turn: 1, detail: "Ответ   модели\n\nвторой абзац", markdown: true, tokens: 120 }),
      entry({ event: "tool.completed", turn: 1, text: "execution.exec" }),
      entry({ event: "tool.completed", turn: 1, text: "run_command", tokens: 5 }),
    ]);
    expect(summary.tools).toBe(2);
    expect(summary.tokens).toBe(125);
    // reasoning в превью не попадает: это не то, что агент говорит миру.
    expect(summary.preview).toBe("Ответ модели второй абзац");
    expect(summary.status).toBe("done");
  });

  it("статусы: живая операция — running, ошибка тулзы — error", () => {
    expect(traceSectionSummary([entry({ event: "tool.running", running: true })]).status).toBe("running");
    expect(traceSectionSummary([entry({ event: "tool.failed", text: "x" })]).status).toBe("error");
  });
});

describe("RunTraceList", () => {
  it("шапка хода несёт номер, счётчик тулз и превью", async () => {
    await act(async () => {
      root.render(
        <RunTraceList
          trace={[
            entry({ event: "model.completed", turn: 3, detail: "Промежуточный ответ", markdown: true, tokens: 77 }),
            entry({ event: "tool.completed", turn: 3, text: "run_command" }),
          ]}
        />,
      );
    });
    const head = container.querySelector(".runs-trace__group-head")!;
    expect(head.textContent).toContain("Ход 3");
    // Счётчик инструментов показан числом, а иконка рядом — настоящий SVG, а
    // не символ ⚙, подмешанный в текст.
    const tools = head.querySelector(".runs-trace__group-tools")!;
    expect(tools.textContent?.trim()).toBe("1");
    expect(tools.querySelector("svg"), "иконка инструментов — svg").not.toBeNull();
    expect(head.textContent).toContain("77 токенов");
    expect(container.querySelector(".runs-trace__group-preview")!.textContent).toBe("Промежуточный ответ");
    expect(container.querySelector(".runs-trace__group-dot--done")).not.toBeNull();
  });

  // §10.2: «Необходимо сохранять точку перехода: пользователь должен попадать
  // на конкретный шаг, а не в начало большого журнала».
  it("переход с ключом шага открывает и подсвечивает именно его (§10.2)", async () => {
    const target = entry({ event: "tool.failed", turn: 2, text: "read_file", detail: "permission denied" });
    const trace = [
      entry({ event: "run.started" }),
      entry({ event: "model.completed", turn: 1, detail: "x", markdown: true }),
      target,
      entry({ event: "model.completed", turn: 3, detail: "y", markdown: true }),
    ];
    await act(async () => {
      root.render(<RunTraceList trace={trace} focusStepKey={traceStepKey(target)} />);
    });
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 80));
    });

    const focused = container.querySelector(".runs-trace__row--focused");
    expect(focused, "целевой шаг должен быть подсвечен").not.toBeNull();
    expect(focused?.getAttribute("data-step-key")).toBe(traceStepKey(target));
    // Тело целевого шага раскрыто — человек сразу видит подробности. Тело
    // вызова инструмента рисуется консольным блоком, а не голым <pre>.
    const body = focused?.querySelector(".tool-output__console");
    expect(body, "тело вызова показано консольным блоком").not.toBeNull();
    expect(body?.textContent).toContain("permission denied");
    // Остальные шаги не подсвечены.
    expect(container.querySelectorAll(".runs-trace__row--focused").length).toBe(1);
  });

  it("truncated: пометка «показаны последние ходы» вместо молчаливой потери", async () => {
    await act(async () => {
      root.render(
        <RunTraceList
          truncated
          trace={[
            entry({ event: "model.completed", turn: 8, detail: "x", markdown: true }),
            entry({ event: "model.completed", turn: 9, detail: "y", markdown: true }),
          ]}
        />,
      );
    });
    const note = container.querySelector(".runs-trace__note");
    expect(note).not.toBeNull();
    expect(note!.textContent).toContain("последние 2 ходов");
  });

  it("без truncated пометки нет", async () => {
    await act(async () => {
      root.render(<RunTraceList trace={[entry({ event: "model.completed", turn: 1 })]} />);
    });
    expect(container.querySelector(".runs-trace__note")).toBeNull();
  });
});

describe("traceRowTitle", () => {
  it("аннотация модели называется по словарю, а не сырым annotation.progress", () => {
    const title = traceRowTitle(entry({ event: "annotation.progress", text: "Читаю src/a.ts" }), (key) => key, "ru");
    expect(title).toBe("Аннотация: ход работы");
  });

  it("тулза без имени падает в словарь, а не показывает голый тип", () => {
    expect(traceRowTitle(entry({ event: "tool.started", text: "" }), (key) => key, "ru")).toBe("Вызов инструмента начат");
    expect(traceRowTitle(entry({ event: "tool.completed", text: "shell" }), (key) => key, "ru")).toBe("shell");
  });
});
