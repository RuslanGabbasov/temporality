import { describe, expect, it } from "vitest";

import type { HITLRequest } from "../../api/types";
import {
  computeDeferUntil,
  countPendingDecisions,
  filterItems,
  groupByUrgency,
  makeDecision,
  needsDecision,
  nextMorning,
  requestKind,
  resolveState,
  urgencyGroup,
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
    expect(needsDecision(resolveState(expired, NOW))).toBe(true);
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

describe("countPendingDecisions", () => {
  it("counts pending and expired, skips deferred and resolved", () => {
    const items: HitlItem[] = [
      item({ request: request({ id: "a" }) }),
      item({ request: request({ id: "b", deadline: "2026-12-05T00:00:00Z" }) }),
      item({ request: request({ id: "c" }), state: "deferred", deferred_until: "2026-12-07T00:00:00Z" }),
      item({ request: request({ id: "d" }), state: "decided" }),
    ];
    expect(countPendingDecisions(items, NOW)).toBe(2);
  });
});

describe("groupByUrgency", () => {
  it("orders groups by importance: critical, overdue, due_soon, deferred, upcoming", () => {
    const items: HitlItem[] = [
      item({ request: request({ id: "plain", deadline: "2026-12-10T00:00:00Z" }) }),
      item({ request: request({ id: "soon", deadline: "2026-12-07T00:00:00Z" }) }),
      item({ request: request({ id: "late", deadline: "2026-12-01T00:00:00Z" }) }),
      item({ request: request({ id: "crit", critical: true }) }),
      item({
        request: request({ id: "def" }),
        state: "deferred",
        deferred_until: "2026-12-08T00:00:00Z",
      }),
    ];
    const groups = groupByUrgency(items, NOW);
    expect(groups.map((g) => g.key)).toEqual([
      "critical",
      "overdue",
      "due_soon",
      "deferred",
      "upcoming",
    ]);
    expect(groups[0].items[0].request.id).toBe("crit");
    expect(groups[1].items[0].request.id).toBe("late");
  });

  it("marks R3+ risk as critical even without explicit flag", () => {
    const high = item({ request: request({ id: "r3", risk: "R3" }) });
    expect(urgencyGroup(high, NOW)).toBe("critical");
    const low = item({ request: request({ id: "r1", risk: "R1" }) });
    expect(urgencyGroup(low, NOW)).toBe("no_deadline");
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

describe("filterItems", () => {
  const items: HitlItem[] = [
    item({ request: request({ id: "a", critical: true, risk: "R3" }) }),
    item({ request: request({ id: "b", risk: "R1" }) }),
    item({ request: request({ id: "c" }), state: "decided" }),
  ];

  it("hides resolved by default and can show them", () => {
    expect(filterItems(items, {}, NOW).map((i) => i.request.id)).toEqual(["a", "b"]);
    expect(filterItems(items, { showResolved: true }, NOW)).toHaveLength(3);
  });

  it("filters by criticality and risk", () => {
    expect(filterItems(items, { onlyCritical: true }, NOW).map((i) => i.request.id)).toEqual(["a"]);
    expect(filterItems(items, { minRisk: "R2" }, NOW).map((i) => i.request.id)).toEqual(["a"]);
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
