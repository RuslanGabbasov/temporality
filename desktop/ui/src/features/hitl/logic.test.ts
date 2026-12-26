import { describe, expect, it } from "vitest";

import type { HITLRequest } from "../../api/types";
import {
  computeDeferUntil,
  isCritical,
  makeDecision,
  nextMorning,
  requestKind,
  resolveState,
  type HitlItem,
} from "./logic";

const NOW = new Date("2026-12-06T12:00:00Z");

function request(overrides: Partial<HITLRequest> = {}): HITLRequest {
  return {
    id: "approval-1",
    requester: "agent-1",
    reason: "Deploy staging configuration update",
    effect_summary: "Restarts the staging API container",
    affected_resources: ["staging/api"],
    risks: ["service restart"],
    reviewer_summaries: ["risk: low"],
    risk: "R2",
    created_at: "2026-12-06T10:00:00Z",
    critical: false,
    ...overrides,
  };
}

function item(overrides: Partial<HitlItem> = {}): HitlItem {
  return {
    request: request(),
    state: "pending",
    ...overrides,
  };
}

describe("resolveState (§8.5)", () => {
  it("keeps decided and cancelled states unchanged", () => {
    expect(resolveState(item({ state: "decided" }), NOW)).toBe("decided");
    expect(resolveState(item({ state: "cancelled" }), NOW)).toBe("cancelled");
  });

  it("expires requests past deadline without auto-approval", () => {
    const expired = item({
      request: request({ deadline: "2026-12-06T11:00:00Z" }),
      state: "pending",
    });
    expect(resolveState(expired, NOW)).toBe("expired");
    // Истечение срока не является решением: запрос всё ещё требует участия.
    const fresh = item({ request: request({ id: "fresh" }) });
    expect(resolveState(fresh, NOW)).toBe("pending");
  });

  it("resurfaces deferred requests when defer deadline passes", () => {
    const deferred = item({
      state: "deferred",
      deferred_until: "2026-12-06T11:30:00Z",
    });
    expect(resolveState(deferred, NOW)).toBe("pending");
  });

  it("keeps deferred requests deferred before defer deadline", () => {
    const deferred = item({
      state: "deferred",
      deferred_until: "2026-12-06T13:00:00Z",
    });
    expect(resolveState(deferred, NOW)).toBe("deferred");
  });
});

describe("isCritical (§7.4)", () => {
  it("treats explicit flag and R3+ risk as critical", () => {
    expect(isCritical({ request: request({ critical: true }) })).toBe(true);
    expect(isCritical({ request: request({ risk: "R3" }) })).toBe(true);
    expect(isCritical({ request: request({ risk: "R1" }) })).toBe(false);
  });
});

describe("computeDeferUntil", () => {
  it("computes relative offsets", () => {
    expect(computeDeferUntil(NOW, "in_30m").getTime()).toBe(NOW.getTime() + 30 * 60 * 1000);
    expect(computeDeferUntil(NOW, "in_1h").getTime()).toBe(NOW.getTime() + 60 * 60 * 1000);
    expect(computeDeferUntil(NOW, "in_4h").getTime()).toBe(NOW.getTime() + 4 * 60 * 60 * 1000);
    expect(computeDeferUntil(NOW, "in_3d").getTime()).toBe(NOW.getTime() + 3 * 86400_000);
    expect(computeDeferUntil(NOW, "in_1w").getTime()).toBe(NOW.getTime() + 7 * 86400_000);
  });

  it("computes next morning at 09:00 local time", () => {
    const beforeNine = new Date(2026, 11, 6, 7, 30);
    expect(nextMorning(beforeNine)).toEqual(new Date(2026, 11, 6, 9, 0));
    const afterNine = new Date(2026, 11, 6, 18, 45);
    expect(nextMorning(afterNine)).toEqual(new Date(2026, 11, 7, 9, 0));
    expect(computeDeferUntil(afterNine, "next_morning")).toEqual(new Date(2026, 11, 7, 9, 0));
  });

  it("deferred request past its deadline is expired, not approved", () => {
    const deferred = item({
      state: "deferred",
      deferred_until: "2026-12-06T12:30:00Z",
      request: request({ deadline: "2026-12-06T12:30:00Z" }),
    });
    const later = new Date("2026-12-06T14:00:00Z");
    expect(resolveState(deferred, later)).toBe("expired");
  });
});

describe("makeDecision", () => {
  it("binds decision to the concrete request and action (§8.4)", () => {
    const req = request({ id: "approval-9" });
    const decision = makeDecision(
      req,
      "grant_scoped_permission",
      { comment: "только staging", granted_mandate_id: "mandate-1" },
      "user",
      NOW,
    );
    expect(decision.request_id).toBe("approval-9");
    expect(decision.decision).toBe("grant_scoped_permission");
    expect(decision.granted_mandate_id).toBe("mandate-1");
    expect(decision.decided_at).toBe(NOW.toISOString());
  });
});

describe("requestKind", () => {
  it("classifies permission requests and approvals", () => {
    expect(requestKind(request({ grants_permission: "deploy:staging" }))).toBe("permission");
    expect(requestKind(request({ tool_request_id: "tr-1" }))).toBe("approval");
    expect(requestKind(request())).toBe("decision");
  });
});
