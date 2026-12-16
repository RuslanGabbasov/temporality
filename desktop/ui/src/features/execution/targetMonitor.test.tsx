/**
 * Smoke-тесты Target Monitor (§9): активные Run среды (§9.3), активность среды
 * (§9.4) и экстренное управление (§9.5) с честными пустыми состояниями (§2.5).
 */

import { describe, expect, it } from "vitest";
import { createElement } from "react";
import { renderToString } from "react-dom/server";

import type { EcpExecutionEvent, EcpRunRow } from "../../api/ecpTypes";
import type { ExecutionTargetDetail } from "../../api/types";
import { setLocale } from "../../i18n";
import { TargetDetailView } from "./TargetDetailView";

const detail: ExecutionTargetDetail = {
  target: {
    id: "ws-n1",
    owner_id: "u1",
    name: "MacBook Pro",
    type: "workstation",
    adapter: "connector",
    trust_level: "standard",
    enabled: true,
    capabilities: ["shell.exec"],
    node_id: "node-1",
    registered_at: "2026-12-01T10:00:00Z",
    updated_at: "2026-12-02T09:00:00Z",
    connection_state: "online",
    workspaces_count: 1,
  },
  workspaces: [],
  active_sessions: 1,
  last_seen_at: "2026-12-16T08:30:00Z",
};

const runs: EcpRunRow[] = [
  {
    run_id: "run-1",
    task_id: "task-7",
    title: "Сборка релиза",
    status: "running",
    attention: "normal",
    started_at: "2026-12-16T11:00:00Z",
    last_activity_at: "2026-12-16T11:59:00Z",
    current_operation: { operation_id: "op-1", name: "shell.exec" },
    correlation: { target_id: "ws-n1", workspace_id: "exws-1" },
    attention_reasons: [],
    open_alerts: 0,
    open_interventions: 0,
    needs_human: false,
  },
];

const events: EcpExecutionEvent[] = [
  {
    event_id: "ev-1",
    event_type: "file.modified",
    timestamp: "2026-12-16T11:30:00Z",
    source: { component: "execution_dispatcher" },
    correlation: { run_id: "run-1", target_id: "ws-n1" },
    actor: { type: "agent", id: "agent-1" },
    payload: { path: "/srv/app.yaml" },
    severity: "info",
    observation: { method: "adapter", confidence: "confirmed" },
  },
];

const baseProps = {
  detail,
  mandates: [],
  onBack: () => undefined,
  onRename: () => undefined,
  onToggleAvailability: () => undefined,
  onRevokeTarget: () => undefined,
  onAddWorkspace: () => undefined,
  onDeleteWorkspace: () => undefined,
  onRevokeMandate: () => undefined,
};

describe("TargetDetailView (§9)", () => {
  it("показывает активные Run, активность среды и экстренное управление", () => {
    setLocale("ru");
    const html = renderToString(
      createElement(TargetDetailView, {
        ...baseProps,
        runs,
        events,
        onRunAction: () => undefined,
        onOpenLiveView: () => undefined,
        onPauseAll: () => undefined,
        onEmergencyStop: () => undefined,
      }),
    );
    expect(html).toContain("Активные Run");
    expect(html).toContain("Сборка релиза");
    expect(html).toContain("Активность среды");
    expect(html).toContain("file.modified");
    expect(html).toContain("/srv/app.yaml");
    // §9.5: анонс затрагиваемых объектов и ограничения остановки.
    expect(html).toContain("Экстренное управление");
    expect(html).toContain("Приостановить все исполнения");
    expect(html).toContain("Emergency Stop");
    expect(html).toContain("Затрагивается Run: 1");
    expect(html).toContain("активные операции: 1");
    // §9.3: доступные вмешательства Run — иконками.
    expect(html).toContain('aria-label="Открыть Live View"');
    expect(html).toContain('aria-label="Остановить"');
  });

  it("без событий и Run показывает честные «нет данных» (§2.5)", () => {
    setLocale("ru");
    const html = renderToString(createElement(TargetDetailView, { ...baseProps, runs: [], events: [] }));
    expect(html).toContain("Активных Run на среде нет");
    expect(html).toContain("Нет данных по разделу");
    // Приостановка без активных Run недоступна (действие ничего не делает).
    expect(html).toContain(
      '<button type="button" class="btn btn--secondary btn--sm" disabled="">',
    );
  });
});
