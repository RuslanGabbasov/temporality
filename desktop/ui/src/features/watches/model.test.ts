/**
 * Тесты модели Watch (docs/execution-control-plane.md §13.2): валидация формы,
 * частичный PATCH (nil — поле не меняется, clear_expires_at снимает срок) и
 * конвертация сроков действия.
 */

import { describe, expect, it } from "vitest";

import type { EcpWatch } from "../../api/ecpTypes";
import {
  buildCreateDraft,
  buildUpdateDraft,
  emptyWatchDraft,
  formatEventTypes,
  isExpired,
  parseEventTypes,
  toDatetimeLocal,
  toRfc3339,
  validateWatchDraft,
  watchToDraft,
} from "./model";

function watch(overrides: Partial<EcpWatch> = {}): EcpWatch {
  return {
    id: "watch-1",
    owner_id: "u1",
    name: "Staging",
    scope_type: "target",
    scope_ref: "ws-n1",
    event_types: ["operation.denied", "mandate.suspended"],
    min_severity: "attention",
    channels: ["in_app", "matrix"],
    aggregation: "digest",
    enabled: true,
    ...overrides,
  };
}

describe("типы событий и сроки", () => {
  it("список типов ↔ строка формы; пусто — все типы", () => {
    expect(parseEventTypes("operation.denied, mandate.suspended")).toEqual([
      "operation.denied",
      "mandate.suspended",
    ]);
    expect(parseEventTypes("  ")).toEqual([]);
    expect(formatEventTypes(["a", "b"])).toBe("a, b");
  });

  it("datetime-local ↔ RFC3339", () => {
    expect(toDatetimeLocal("2026-12-20T10:30:00Z")).not.toBe("");
    expect(toDatetimeLocal(undefined)).toBe("");
    expect(toRfc3339("")).toBe("");
    const iso = toRfc3339("2026-12-20T10:30");
    expect(Number.isNaN(Date.parse(iso))).toBe(false);
  });

  it("истечение срока (§13.2) — по времени, без выдумывания", () => {
    const now = Date.parse("2026-12-16T10:00:00Z");
    expect(isExpired(watch({ expires_at: "2026-12-15T10:00:00Z" }), now)).toBe(true);
    expect(isExpired(watch({ expires_at: "2026-12-17T10:00:00Z" }), now)).toBe(false);
    expect(isExpired(watch({ expires_at: "" }), now)).toBe(false);
  });
});

describe("валидация §13.2", () => {
  it("имя обязательно; scope_ref обязателен только для объектных областей", () => {
    expect(validateWatchDraft({ ...emptyWatchDraft(), name: "" })).toBe("ecp.watch.error.name");
    expect(
      validateWatchDraft({ ...emptyWatchDraft(), name: "x", scope_type: "run", scope_ref: "" }),
    ).toBe("ecp.watch.error.scopeRef");
    expect(
      validateWatchDraft({ ...emptyWatchDraft(), name: "x", scope_type: "event_type", scope_ref: "" }),
    ).toBe("ecp.watch.error.scopeRef");
    expect(
      validateWatchDraft({ ...emptyWatchDraft(), name: "x", scope_type: "risk", scope_ref: "" }),
    ).toBeNull();
    expect(
      validateWatchDraft({ ...emptyWatchDraft(), name: "x", scope_type: "workspace", scope_ref: "" }),
    ).toBeNull();
  });

  it("нужен хотя бы один канал доставки (§13.4)", () => {
    expect(
      validateWatchDraft({ ...emptyWatchDraft(), name: "x", scope_ref: "ws-1", channels: [] }),
    ).toBe("ecp.watch.error.channels");
    expect(validateWatchDraft({ ...emptyWatchDraft(), name: "x", scope_ref: "ws-1" })).toBeNull();
  });
});

describe("тела POST/PATCH (§13.2)", () => {
  it("POST несёт все поля; пустой срок не отправляется", () => {
    const body = buildCreateDraft({
      ...emptyWatchDraft(),
      name: " Staging ",
      scope_type: "target",
      scope_ref: " ws-n1 ",
      eventTypesText: "operation.denied",
      min_severity: "critical",
      channels: ["in_app"],
      aggregation: "digest",
      expiresAt: "",
      enabled: false,
    });
    expect(body.name).toBe("Staging");
    expect(body.scope_ref).toBe("ws-n1");
    expect(body.event_types).toEqual(["operation.denied"]);
    expect(body.enabled).toBe(false);
    expect(body.expires_at).toBeUndefined();
    expect(body.clear_expires_at).toBeUndefined();
  });

  it("PATCH — только изменившиеся поля; nil — без изменений", () => {
    const original = watch();
    const draft = { ...watchToDraft(original), name: "Staging-2" };
    const body = buildUpdateDraft(draft, original);
    expect(body).toEqual({ name: "Staging-2" });
    expect(body.event_types).toBeUndefined();
    expect(body.channels).toBeUndefined();
    expect(body.enabled).toBeUndefined();
    expect(body.clear_expires_at).toBeUndefined();
  });

  it("PATCH снимает срок действия через clear_expires_at", () => {
    const original = watch({ expires_at: "2026-12-20T10:30:00Z" });
    const draft = { ...watchToDraft(original), expiresAt: "" };
    const body = buildUpdateDraft(draft, original);
    expect(body.clear_expires_at).toBe(true);
    expect(body.expires_at).toBeUndefined();
  });

  it("PATCH заменяет списки целиком (§13.2)", () => {
    const original = watch();
    const draft = {
      ...watchToDraft(original),
      eventTypesText: "run.started",
      channels: ["desktop"],
    };
    const body = buildUpdateDraft(draft, original);
    expect(body.event_types).toEqual(["run.started"]);
    expect(body.channels).toEqual(["desktop"]);
    expect(body.name).toBeUndefined();
  });
});
