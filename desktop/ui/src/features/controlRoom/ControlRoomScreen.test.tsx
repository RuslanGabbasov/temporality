/**
 * Smoke-тесты Control Room (§8): строка исполнения (§8.2), заголовок группы
 * с быстрыми действиями Target (§8.5), показатель внимания (§8.6: unknown —
 * «недостаточно наблюдения»). Рендер в строки — по образцу
 * features/execution/TargetsScreen.test.tsx.
 */

import { describe, expect, it } from "vitest";
import { createElement } from "react";
import { renderToString } from "react-dom/server";

import type { EcpRunRow } from "../../api/ecpTypes";
import { setLocale } from "../../i18n";
import { ControlRoomGroupHeader, RunRow } from "./RunRow";
import { ControlRoomScreen } from "./index";

function run(overrides: Partial<EcpRunRow> = {}): EcpRunRow {
  return {
    run_id: "run-42",
    task_id: "task-7",
    title: "Выкатить релиз",
    project: "alpha",
    agent_id: "agent-1",
    status: "running",
    control_state: "",
    started_at: "2026-12-16T11:00:00Z",
    last_activity_at: "2026-12-16T11:59:00Z",
    current_operation: {
      operation_id: "op-9",
      name: "shell.exec",
      tool_id: "shell.exec",
      started_at: "2026-12-16T11:58:00Z",
    },
    correlation: { target_id: "ws-n1", workspace_id: "exws-1", mandate_id: "m-1" },
    last_event: { type: "operation.started", at: "2026-12-16T11:58:00Z", summary: "shell.exec" },
    attention: "attention",
    attention_reasons: ["rule-long-idle"],
    open_alerts: 2,
    open_interventions: 1,
    needs_human: true,
    ...overrides,
  };
}

describe("RunRow (§8.2)", () => {
  it("показывает поля строки, внимание с причинами и быстрые действия иконками", () => {
    setLocale("ru");
    const clicks: string[] = [];
    const html = renderToString(
      createElement(RunRow, {
        run: run(),
        targetName: "MacBook Pro",
        actions: {
          onOpenLive: () => clicks.push("live"),
          onPause: () => clicks.push("pause"),
          onStop: () => clicks.push("stop"),
          onInstruction: () => clicks.push("instruction"),
          onConversation: () => clicks.push("conversation"),
        },
      }),
    );
    expect(html).toContain("Выкатить релиз");
    expect(html).toContain("MacBook Pro");
    expect(html).toContain("agent-1");
    expect(html).toContain("shell.exec");
    expect(html).toContain("Требуется участие человека");
    expect(html).toContain("rule-long-idle");
    expect(html).toContain("Внимание");
    // Иконки действий — кнопки с доступными именами (§8.5), а не текстовые кнопки.
    for (const label of [
      "Открыть Live View",
      "Пауза",
      "Остановить",
      "Отправить инструкцию",
      "Открыть диалог",
    ]) {
      expect(html).toContain(`aria-label="${label}"`);
    }
  });

  it("пауза показывает resume, терминальный Run не управляется", () => {
    setLocale("ru");
    const paused = renderToString(
      createElement(RunRow, {
        run: run({ control_state: "paused" }),
        actions: { onPause: () => undefined, onResume: () => undefined, onStop: () => undefined },
      }),
    );
    expect(paused).toContain("Пауза");
    expect(paused).toContain('aria-label="Продолжить"');

    const finished = renderToString(
      createElement(RunRow, {
        run: run({ status: "completed", attention: "normal" }),
        actions: { onPause: () => undefined, onResume: () => undefined, onStop: () => undefined },
      }),
    );
    expect(finished).not.toContain('aria-label="Остановить"');
    expect(finished).toContain("Завершён");
  });

  it("unknown — честное «Нет наблюдения», не «Норма»", () => {
    setLocale("ru");
    const html = renderToString(
      createElement(RunRow, { run: run({ attention: "unknown", attention_reasons: ["observability_lost"] }) }),
    );
    expect(html).toContain("Нет наблюдения");
    expect(html).toContain("Потеря наблюдения");
    expect(html).not.toContain("Норма");
  });
});

describe("ControlRoomGroupHeader (§8.3/§8.5)", () => {
  it("для группы Target показывает действия среды иконками", () => {
    setLocale("ru");
    const html = renderToString(
      createElement(ControlRoomGroupHeader, {
        group: { key: "ws-n1", label: "ws-n1", runs: [run()] },
        mode: "target",
        targets: [],
        onOpenTarget: () => undefined,
        onOpenMandates: () => undefined,
        onEmergencyStop: () => undefined,
      }),
    );
    expect(html).toContain("ws-n1");
    for (const label of ["Открыть Target Monitor", "Открыть активные мандаты", "Emergency Stop"]) {
      expect(html).toContain(`aria-label="${label}"`);
    }
  });
});

describe("ControlRoomScreen (§8)", () => {
  it("рендерится в состоянии загрузки с заголовком и счётчиками внимания", () => {
    setLocale("en");
    const html = renderToString(createElement(ControlRoomScreen));
    expect(html).toContain("Control Room");
    expect(html).toContain("Normal");
    expect(html).toContain("No observation");
  });

  it("вкладки «Исполнения | Алерты | Подписки» без новой навигации (§12–§13)", () => {
    setLocale("ru");
    const html = renderToString(createElement(ControlRoomScreen));
    for (const tab of ["Исполнения", "Алерты", "Подписки"]) {
      expect(html).toContain(tab);
    }
  });
});
