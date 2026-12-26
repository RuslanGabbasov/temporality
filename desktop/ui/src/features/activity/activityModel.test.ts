import { describe, expect, it } from "vitest";

import {
  activityGroupOf,
  groupByActivity,
  isPrimaryActivityGroup,
  sessionOfItem,
  type WaitingItem,
} from "../hitl/aggregate";
import type { HITLRequest } from "../../api/types";

function request(patch: Partial<HITLRequest> = {}): HITLRequest {
  return {
    id: "hreq-1",
    requester: "agent-1",
    reason: "Какую ветку использовать?",
    effect_summary: "агент создаст ветку и запустит сборку",
    affected_resources: [],
    risks: [],
    reviewer_summaries: [],
    risk: "R2",
    created_at: "2026-12-26T10:00:00Z",
    critical: false,
    ...patch,
  };
}

function item(patch: Partial<WaitingItem> = {}): WaitingItem {
  return {
    id: "hitl:hreq-1",
    kind: "hitl",
    title: "Какую ветку использовать?",
    created_at: "2026-12-26T10:00:00Z",
    critical: false,
    resolved: false,
    request: request(),
    ...patch,
  };
}

describe("группы центра активности (§3.2)", () => {
  it("запрос к человеку — требует решения", () => {
    expect(activityGroupOf(item())).toBe("decision");
    // Отложенный запрос остаётся обязательством человека, а не историей.
    expect(activityGroupOf(item({ deferred_until: "2026-12-27T10:00:00Z" }))).toBe("decision");
  });

  it("ошибки и блокировки — требуют внимания", () => {
    expect(activityGroupOf(item({ kind: "obligation", request: undefined, critical: true }))).toBe("attention");
    expect(activityGroupOf(item({ status_notice: "failed" }))).toBe("attention");
  });

  it("результаты — готовы к проверке", () => {
    expect(activityGroupOf(item({ kind: "artifact_review", request: undefined }))).toBe("review");
  });

  it("решённое и второстепенное — последняя активность", () => {
    expect(activityGroupOf(item({ resolved: true }))).toBe("recent");
    expect(activityGroupOf(item({ kind: "notice", request: undefined, critical: false }))).toBe("recent");
  });

  it("группы идут в порядке обязательств человека, пустые не показываются", () => {
    const items = [
      item({ id: "a", resolved: true }),
      item({ id: "b", kind: "artifact_review", request: undefined }),
      item({ id: "c" }),
    ];
    const groups = groupByActivity(items);
    expect(groups.map((group) => group.key)).toEqual(["decision", "review", "recent"]);
    expect(groups[0]!.items.map((entry) => entry.id)).toEqual(["c"]);
  });

  it("главный экран фокусируется на незавершённых обязательствах", () => {
    expect(isPrimaryActivityGroup("decision")).toBe(true);
    expect(isPrimaryActivityGroup("attention")).toBe(true);
    expect(isPrimaryActivityGroup("review")).toBe(true);
    expect(isPrimaryActivityGroup("recent")).toBe(false);
  });
});

describe("сессия в запросе (§5.2)", () => {
  it("запрос несёт свою сессию", () => {
    const withSession = item({ request: request({ session_id: "wsess-sync", session_title: "Синхронизация" }) });
    expect(sessionOfItem(withSession)).toEqual({ id: "wsess-sync", title: "Синхронизация" });
  });

  it("запрос вне сессии и не-hitl элемент её не имеют", () => {
    expect(sessionOfItem(item())).toBeUndefined();
    expect(sessionOfItem(item({ kind: "notice", request: undefined }))).toBeUndefined();
  });
});
