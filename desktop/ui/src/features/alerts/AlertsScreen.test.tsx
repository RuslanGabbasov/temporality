/**
 * Smoke-тесты Alerts (docs/execution-control-plane.md §12): карточка с
 * основанием §12.4 (оценка не показывается как подтверждённое нарушение),
 * раскрываемые подтверждающие события, дедуп-повторы и действия §12.6
 * иконками. Рендер в строки — по образцу features/liveView/LiveExecutionView.test.tsx.
 */

import { describe, expect, it } from "vitest";
import { createElement } from "react";
import { renderToString } from "react-dom/server";

import type { EcpAlert } from "../../api/ecpTypes";
import { setLocale } from "../../i18n";
import { AlertCard } from "./AlertCard";
import { AlertsScreen } from "./AlertsScreen";

function alert(overrides: Partial<EcpAlert> = {}): EcpAlert {
  return {
    id: "alert-1",
    rule_id: "rule-net-1",
    source: "analyzer",
    severity: "attention",
    title: "Новое сетевое направление",
    detail: "Агент обратился к новому хосту",
    run_id: "run-1",
    target_id: "ws-n1",
    mandate_id: "m-1",
    evidence_refs: ["ev-1", "ev-2"],
    basis: "model_assessment",
    confirmed: false,
    confidence: 0.6,
    impact: "возможна утечка данных",
    recommended_action: "проверить назначение хоста",
    status: "open",
    occurrences: 3,
    first_seen_at: "2026-12-16T10:00:00Z",
    last_seen_at: "2026-12-16T10:05:00Z",
    ...overrides,
  };
}

describe("AlertCard (§12.2–§12.5)", () => {
  it("model_assessment — оценка, а не подтверждённое нарушение (§12.4)", () => {
    setLocale("ru");
    const html = renderToString(createElement(AlertCard, { alert: alert() }));
    expect(html).toContain("Оценка модели");
    expect(html).toContain("Не подтверждённое нарушение");
    expect(html).not.toContain("Нарушение политики");
    expect(html).not.toContain("Подтверждено");
  });

  it("policy_violation показывается как нарушение политики без пометки об оценке", () => {
    setLocale("ru");
    const html = renderToString(
      createElement(AlertCard, {
        alert: alert({ basis: "policy_violation", confirmed: true }),
      }),
    );
    expect(html).toContain("Нарушение политики");
    expect(html).not.toContain("Не подтверждённое нарушение");
  });

  it("корреляция §12.5, дедуп-повторы и подтверждающие события", () => {
    setLocale("ru");
    const html = renderToString(
      createElement(AlertCard, {
        alert: alert(),
        targetName: "Staging",
        onOpenLive: () => undefined,
        onOpenTarget: () => undefined,
      }),
    );
    expect(html).toContain("Корреляция");
    expect(html).toContain("run-1");
    expect(html).toContain("Staging");
    expect(html).toContain("Повторы: 3");
    // §12.4: подтверждающие события — раскрываемый список, не теряются.
    expect(html).toContain("Подтверждающие события (2)");
    expect(html).toContain("ev-1");
    expect(html).toContain("ev-2");
  });

  it("действия §12.6 иконками; закрытый алерт не управляется", () => {
    setLocale("ru");
    const open = renderToString(
      createElement(AlertCard, {
        alert: alert(),
        onAcknowledge: () => undefined,
        onResolve: () => undefined,
        onReact: () => undefined,
      }),
    );
    for (const label of [
      'aria-label="Принять к сведению"',
      'aria-label="Разрешить алерт"',
      'aria-label="Реакции на алерт"',
    ]) {
      expect(open).toContain(label);
    }

    const closed = renderToString(
      createElement(AlertCard, {
        alert: alert({ status: "resolved" }),
        onAcknowledge: () => undefined,
        onResolve: () => undefined,
        onReact: () => undefined,
      }),
    );
    expect(closed).not.toContain('aria-label="Принять к сведению"');
    expect(closed).not.toContain('aria-label="Разрешить алерт"');
    expect(closed).toContain("Разрешён");
  });

  it("без подтверждающих событий — честное «нет данных» (§2.5)", () => {
    setLocale("en");
    const html = renderToString(
      createElement(AlertCard, { alert: alert({ evidence_refs: [] }) }),
    );
    expect(html).toContain("No evidence events recorded");
  });
});

describe("AlertsScreen (§12.1)", () => {
  it("рендерится с фильтрами и в состоянии загрузки", () => {
    setLocale("ru");
    const html = renderToString(createElement(AlertsScreen));
    expect(html).toContain("Важность");
    expect(html).toContain("Состояние");
    expect(html).toContain("Группировка");
    expect(html).toContain("Загрузка");
  });
});
