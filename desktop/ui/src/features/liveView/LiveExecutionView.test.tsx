/**
 * Smoke-тесты Live Execution View (§10–§11): адресат инструкции (§10.4),
 * преобразование в политику (§11.3), стадии результата вмешательства (§11.4),
 * честные «нет данных» пустых разделов (§2.5). Рендер в строки — по образцу
 * features/execution/TargetsScreen.test.tsx.
 */

import { describe, expect, it } from "vitest";
import { createElement } from "react";
import { renderToString } from "react-dom/server";

import type { EcpIntervention } from "../../api/ecpTypes";
import { setLocale } from "../../i18n";
import { InterventionPanel } from "./InterventionPanel";
import { TerminalOutput } from "./TerminalOutput";
import { LiveExecutionView } from "./index";

const intervention: EcpIntervention = {
  id: "iv-1",
  type: "instruction",
  scope: { type: "run", run_id: "run-1" },
  run_id: "run-1",
  created_by: "u1",
  content: "Не запускай миграции на этой базе",
  constraints: { operation: "shell.exec", effect: "deny" },
  created_at: "2026-12-16T10:00:00Z",
  status: "acknowledged",
  delivered_at: "2026-12-16T10:01:00Z",
  acknowledged_at: "2026-12-16T10:02:00Z",
  understanding: "миграции на основную базу не запускаю",
  plan_changes: "план показан до действий",
};

describe("InterventionPanel (§11)", () => {
  it("показывает адресата, ограничения и стадии результата раздельно (§11.4)", () => {
    setLocale("ru");
    const html = renderToString(
      createElement(InterventionPanel, {
        runId: "run-1",
        runTitle: "Выкатить релиз",
        currentOperationName: "shell.exec",
        interventions: [intervention],
        busy: false,
        onSend: () => undefined,
        onPauseRun: () => undefined,
        onResumeRun: () => undefined,
        onStopRun: () => undefined,
      }),
    );
    // §10.4: адресат показывается всегда явно.
    expect(html).toContain("Сообщение будет доставлено только в Run run-1");
    expect(html).toContain("Текущая операция: shell.exec");
    // §11.3: ограничение показывается как применяемое, а не тихо.
    expect(html).toContain("Применяемые ограничения");
    // §11.4: стадии не склеиваются в одно «Успешно».
    expect(html).toContain("Доставлено агенту");
    expect(html).toContain("Подтверждено агентом");
    expect(html).toContain("План изменён");
    expect(html).toContain("Как понял агент");
    expect(html).not.toContain(">Успешно<");
  });

  it("быстрые действия §11.1 присутствуют, инструкция без текста не отправляется", () => {
    setLocale("en");
    const html = renderToString(
      createElement(InterventionPanel, {
        runId: "run-1",
        interventions: [],
        busy: false,
        onSend: () => undefined,
        onPauseRun: () => undefined,
        onResumeRun: () => undefined,
        onStopRun: () => undefined,
      }),
    );
    expect(html).toContain("Quick actions");
    expect(html).toContain("Pause");
    expect(html).toContain("Resume");
    expect(html).toContain("Stop");
    expect(html).toContain("No interventions for this run");
    expect(html).toContain('disabled=""');
    // §11.3: переключатель технического ограничения присутствует; без
    // однозначного преобразования (см. model.test) инструкция остаётся текстовой.
    expect(html).toContain("Convert into a technical constraint");
  });
});

describe("TerminalOutput (§5.5)", () => {
  it("без снапшота показывает состояние загрузки (данных нет — ничего не выдумываем)", () => {
    setLocale("ru");
    const html = renderToString(createElement(TerminalOutput, { operationId: "op-1", active: true }));
    expect(html).toContain("Вывод операции");
    expect(html).toContain("Загрузка");
  });
});

describe("LiveExecutionView (§10)", () => {
  it("без данных показывает честные «нет данных» по разделам и заголовок Run", () => {
    setLocale("ru");
    const html = renderToString(createElement(LiveExecutionView, { runId: "run-42" }));
    expect(html).toContain("run-42");
    for (const section of ["Лента активности", "Изменения", "Процессы", "Сеть", "Мандат", "Вмешательства"]) {
      expect(html).toContain(section);
    }
    // §2.5: пустые разделы — явное «нет данных по разделу», не пустые заглушки.
    expect(html).toContain("Нет данных по разделу");
    expect(html).toContain("События не зафиксированы");
    expect(html).toContain("Связанные мандаты не найдены");
  });

  it("вкладки §5.2 и блок «Алерты рана» §12 рядом с Intervention Panel", () => {
    setLocale("ru");
    const html = renderToString(createElement(LiveExecutionView, { runId: "run-42" }));
    // Вкладки: обзор (§10–§11) и аналитика (Intent Map §5.2).
    expect(html).toContain("Обзор");
    expect(html).toContain("Аналитика");
    // §12: алерты рана — фильтр run_id, рядом с панелью вмешательств.
    expect(html).toContain("Алерты рана");
    const alertsAt = html.indexOf("Алерты рана");
    const panelAt = html.indexOf("Сообщение будет доставлено только в Run");
    expect(alertsAt).toBeGreaterThan(-1);
    expect(panelAt).toBeGreaterThan(alertsAt);
  });
});
