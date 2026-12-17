/**
 * Факты среды в Activity UI (docs/uee-execution-control-fixes.md §6):
 * описания файлов/процессов/git/сети, provenance (§6.6) и фильтры Focus Map
 * (§7.2). Честность: отказ не выглядит как обычное чтение, отсутствие слоя
 * наблюдения не притворяется подтверждением.
 */

import { describe, expect, it } from "vitest";

import {
  eventProvenance,
  filterFocusTargets,
  focusTargetKinds,
  type ActivityEvent,
  type FocusMapData,
} from "./model";
import { describeActivityEvent, isCriticalActivityEvent, provenanceText } from "./semantic";

function factEvent(type: string, data: Record<string, unknown>, sequence = 1): ActivityEvent {
  return {
    event_id: `evt-${sequence}`,
    run_id: "run-1",
    sequence,
    timestamp: new Date(1700000000000 + sequence * 1000).toISOString(),
    type,
    source: "agent_runtime",
    visibility: "user",
    data,
  };
}

describe("описания фактов среды (§6)", () => {
  it("файловые факты описываются ресурсом, отказ — как отказ", () => {
    const read = describeActivityEvent(
      factEvent("file.read", { path: "README.md" }),
      "ru",
    );
    expect(read).toContain("README.md");

    const denied = describeActivityEvent(
      factEvent("file.access_denied", { path: ".env" }),
      "ru",
    );
    expect(denied).toContain("Доступ к файлу отклонён");
    expect(denied).not.toContain("Читаю");
  });

  it("процесс и сеть получают понятные описания на RU и EN", () => {
    const process = describeActivityEvent(factEvent("process.started", { command: "make test" }), "en");
    expect(process).toContain("Process started");
    expect(process).toContain("make test");

    const network = describeActivityEvent(
      factEvent("network.denied", { host: "db.internal", port: 5432 }),
      "ru",
    );
    expect(network).toContain("Сетевой доступ отклонён");
    expect(network).toContain("db.internal");
  });

  it("git-факты не подменяют file.* и описываются как git", () => {
    const commit = describeActivityEvent(
      factEvent("git.commit_created", { repository: "/srv/repo" }),
      "ru",
    );
    expect(commit).toContain("Git");
    expect(commit).toContain("коммит");
  });
});

describe("provenance (§6.6)", () => {
  it("подтверждённые источники показываются как подтверждённые", () => {
    expect(
      provenanceText(
        { data: { observation_method: "runtime", observation_confidence: "confirmed" } },
        "ru",
      ),
    ).toBe("подтверждено: Runtime");
    expect(
      provenanceText(
        { data: { observation_method: "desktop_connector", observation_confidence: "confirmed" } },
        "ru",
      ),
    ).toBe("подтверждено: Desktop Connector");
    expect(
      provenanceText({ data: { observation_method: "adapter", observation_confidence: "confirmed" } }, "en"),
    ).toBe("confirmed by Adapter");
  });

  it("заявления и выводы не выдаются за подтверждённые факты", () => {
    expect(
      provenanceText({ data: { observation_method: "agent", observation_confidence: "reported" } }, "ru"),
    ).toBe("заявлено агентом");
    expect(
      provenanceText({ data: { observation_method: "model", observation_confidence: "inferred" } }, "ru"),
    ).toBe("выведено моделью");
  });

  it("отсутствие слоя наблюдения — «источник неизвестен»", () => {
    expect(provenanceText({ data: {} }, "ru")).toBe("источник неизвестен");
    expect(eventProvenance({ data: {} })).toEqual({ source: "unknown", confidence: "unknown" });
  });
});

describe("Focus Map: ресурсы и фильтры (§7.2)", () => {
  const map: FocusMapData = {
    run_id: "run-1",
    targets: [
      {
        target: { type: "file", id: "a.go", operation: "update", status: "completed" },
        first_at: "2026-12-17T10:00:00Z",
        last_at: "2026-12-17T10:01:00Z",
        modified: true,
        operations: [],
      },
      {
        target: { type: "process", id: "make", operation: "execute", status: "completed" },
        first_at: "2026-12-17T10:00:00Z",
        last_at: "2026-12-17T10:01:00Z",
        modified: false,
        operations: [],
      },
      {
        target: { type: "service", id: "api.example.com:443", operation: "read", status: "completed" },
        first_at: "2026-12-17T10:00:00Z",
        last_at: "2026-12-17T10:01:00Z",
        modified: false,
        operations: [],
      },
    ],
  };

  it("ресурсы разделены по типам: файлы, процессы, хосты", () => {
    expect(focusTargetKinds(map)).toEqual(["file", "process", "service"]);
  });

  it("фильтр по типу показывает только его ресурсы", () => {
    expect(filterFocusTargets(map, "process").map((entry) => entry.target.id)).toEqual(["make"]);
    expect(filterFocusTargets(map, "all")).toHaveLength(3);
  });
});

describe("критические факты (§5.3)", () => {
  it("отказы и таймауты показываются немедленно", () => {
    expect(isCriticalActivityEvent({ type: "network.denied" })).toBe(true);
    expect(isCriticalActivityEvent({ type: "file.access_denied" })).toBe(true);
    expect(isCriticalActivityEvent({ type: "process.timeout" })).toBe(true);
    expect(isCriticalActivityEvent({ type: "file.read" })).toBe(false);
    expect(isCriticalActivityEvent({ type: "network.connection_observed" })).toBe(false);
  });
});
