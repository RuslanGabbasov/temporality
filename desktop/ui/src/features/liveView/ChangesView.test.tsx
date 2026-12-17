/**
 * Structured Observability (docs/uee-execution-control-fixes.md §6): секции
 * Changes/Processes/Network и их честные состояния — «нет данных» ≠
 * «наблюдение недоступно» (§6.6), diff без сохранённого содержимого не
 * выдумывается (§6.2). Рендер в строки — по образцу LiveExecutionView.test.tsx.
 */

import { describe, expect, it } from "vitest";
import { createElement } from "react";
import { renderToString } from "react-dom/server";

import type { EcpExecutionEvent } from "../../api/ecpTypes";
import { setLocale } from "../../i18n";
import { ChangesSection, NetworkSection, ProcessesSection, ProvenanceBadge } from "./ChangesView";
import {
  changeEntries,
  eventProvenance,
  groupChanges,
  networkRows,
  processRows,
  sectionState,
} from "./model";

function factEvent(overrides: Partial<EcpExecutionEvent> & { event_type: string }): EcpExecutionEvent {
  return {
    event_id: overrides.event_id ?? `ev-${overrides.event_type}`,
    event_type: overrides.event_type,
    timestamp: overrides.timestamp ?? "2026-12-17T10:00:00Z",
    source: overrides.source ?? { component: "agent_runtime", adapter: "native" },
    correlation: overrides.correlation ?? { run_id: "run-1", operation_id: "op-1" },
    actor: overrides.actor ?? { type: "agent", id: "agent-1" },
    payload: overrides.payload ?? {},
    severity: overrides.severity ?? "info",
    observation: overrides.observation ?? { method: "runtime", confidence: "confirmed" },
  };
}

const changedFile = factEvent({
  event_type: "file.modified",
  payload: {
    path: "kernel/agent/foo.go",
    change: "modified",
    size: 42,
    size_before: 10,
    hash_before: "aa11bb22cc33dd44",
    hash_after: "ee55ff6677889900",
    diff_ref: "operation://op-1",
    diff_stored: false,
    area: "workspace",
  },
});

const createdFile = factEvent({
  event_type: "file.created",
  payload: { path: "out/report.md", change: "created", size: 5, diff_ref: "operation://op-2", diff_stored: false },
});

const gitCommit = factEvent({
  event_type: "git.commit_created",
  payload: {
    repository: "/srv/repo",
    git_command: "commit",
    branch: "main",
    commit_sha: "1234abc",
    result: "success",
    diff_ref: "operation://op-3",
    diff_stored: false,
    observation_method: "adapter",
    observation_confidence: "confirmed",
  },
});

const processStarted = factEvent({
  event_type: "process.started",
  payload: { executable: "make", command: "make test", working_directory: "/srv/app", observation_scope: "executed_via_operation" },
});

const networkDenied = factEvent({
  event_type: "network.denied",
  payload: {
    host: "169.254.169.254",
    port: 80,
    protocol: "http",
    decision: "denied",
    policy: "mandate.network_policy",
    result: "denied",
    observation_method: "adapter",
    observation_confidence: "confirmed",
  },
});

describe("Changes View (§5.4, §6.2)", () => {
  it("показывает изменения с типом, путём и авторством; git — отдельным видом", () => {
    setLocale("ru");
    const html = renderToString(createElement(ChangesSection, { events: [changedFile, createdFile, gitCommit] }));
    expect(html).toContain("Изменения");
    expect(html).toContain("kernel/agent/foo.go");
    expect(html).toContain("изменён");
    expect(html).toContain("создан");
    expect(html).toContain("в рамках операции агента");
    // §6.4: git-событие показывается как git, а не подменяет file.*.
    expect(html).toContain("git");
    expect(html).toContain("/srv/repo");
  });

  it("честно называет отсутствие diff-store, а не выдумывает содержимое", () => {
    setLocale("ru");
    const entries = changeEntries([changedFile]);
    expect(entries[0]?.diff).toEqual({
      ref: "operation://op-1",
      stored: false,
      hashBefore: "aa11bb22cc33dd44",
      hashAfter: "ee55ff6677889900",
    });
    // Метаданные изменения (размеры/хеши) доступны без содержимого.
    expect(entries[0]?.size).toBe(42);
    expect(entries[0]?.sizeBefore).toBe(10);
  });

  it("пустые секции — «нет данных», а не пустая заглушка без объяснений", () => {
    setLocale("ru");
    const html = renderToString(createElement(ChangesSection, { events: [] }));
    expect(html).toContain("Нет данных по разделу");
  });
});

describe("Provenance (§6.6)", () => {
  it("показывает происхождение: подтверждено Runtime/Adapter, заявлено агентом, выведено моделью", () => {
    setLocale("ru");
    const confirmed = renderToString(
      createElement(ProvenanceBadge, {
        event: factEvent({ event_type: "file.created", observation: { method: "runtime", confidence: "confirmed" } }),
      }),
    );
    expect(confirmed).toContain("подтверждено: Runtime");

    const connector = renderToString(
      createElement(ProvenanceBadge, {
        event: factEvent({
          event_type: "file.created",
          observation: { method: "desktop_connector", confidence: "confirmed" },
        }),
      }),
    );
    expect(connector).toContain("подтверждено: Desktop Connector");

    const claimed = renderToString(
      createElement(ProvenanceBadge, {
        event: factEvent({ event_type: "file.created", observation: { method: "agent", confidence: "reported" } }),
      }),
    );
    expect(claimed).toContain("сообщено: агентом");

    const inferred = renderToString(
      createElement(ProvenanceBadge, {
        event: factEvent({ event_type: "git.status", observation: { method: "model", confidence: "inferred" } }),
      }),
    );
    expect(inferred).toContain("выведено: моделью");
  });

  it("неизвестный слой наблюдения — «источник неизвестен», а не молчаливое доверие", () => {
    setLocale("ru");
    const ev = {
      ...factEvent({ event_type: "file.created" }),
      observation: { method: "unknown", confidence: "unknown" },
    };
    const html = renderToString(createElement(ProvenanceBadge, { event: ev }));
    expect(html).toContain("источник неизвестен");
    expect(eventProvenance(ev)).toEqual({ source: "unknown", confidence: "unknown" });
  });
});

describe("Processes (§6.3) и Network (§6.5)", () => {
  it("процессы показывают команду и честный охват наблюдения (§6.4)", () => {
    setLocale("ru");
    const rows = processRows([processStarted]);
    expect(rows).toHaveLength(1);
    expect(rows[0]?.command).toBe("make test");
    expect(rows[0]?.scope).toBe("executed_via_operation");

    const html = renderToString(createElement(ProcessesSection, { events: [processStarted], coverage: "partial" }));
    expect(html).toContain("make test");
    expect(html).toContain("не полное дерево ОС");
  });

  it("сетевые события несут решение политики и адресацию без payload", () => {
    const rows = networkRows([networkDenied]);
    expect(rows[0]?.host).toBe("169.254.169.254");
    expect(rows[0]?.decision).toBe("denied");
    expect(rows[0]?.policy).toBe("mandate.network_policy");
    expect(JSON.stringify(rows[0])).not.toContain("body");
  });

  it("«наблюдение недоступно» и «нет данных» — разные состояния (§6.5/§6.6)", () => {
    setLocale("ru");
    const unavailable = renderToString(createElement(NetworkSection, { events: [], coverage: "none" }));
    expect(unavailable).toContain("Наблюдение сетевой активности недоступно для этой среды");
    expect(unavailable).not.toContain("Нет данных за период");

    const nodata = renderToString(createElement(NetworkSection, { events: [], coverage: "partial" }));
    expect(nodata).toContain("Нет данных за период: отсутствие событий не означает отсутствия сетевых действий");
    expect(nodata).not.toContain("недоступно");

    expect(sectionState(0, "none")).toBe("unavailable");
    expect(sectionState(0, "partial")).toBe("nodata");
    expect(sectionState(1, "partial")).toBe("data");
  });
});

describe("Группировка изменений (§5.4)", () => {
  it("группирует по пути и по типу изменения", () => {
    const entries = changeEntries([changedFile, createdFile]);
    expect(groupChanges(entries, "path").map((group) => group.key).sort()).toEqual([
      "kernel/agent/foo.go",
      "out/report.md",
    ]);
    expect(groupChanges(entries, "kind").map((group) => group.key).sort()).toEqual(["changed", "created"]);
  });
});
