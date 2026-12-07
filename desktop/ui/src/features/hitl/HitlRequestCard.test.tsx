/**
 * Регрессия крэша «undefined is not an object (evaluating 'b.affected_resources.length')»:
 * карточка и PolicySummary обязаны рендериться, даже если сервер прислал запрос
 * или решение Policy Engine без списков (affected_resources/risks/reviewer_summaries/
 * constraints/reviewer_reports/concerns).
 */

import { describe, expect, it } from "vitest";
import { createElement } from "react";
import { renderToString } from "react-dom/server";

import type { HITLRequest, PolicyDecision } from "../../api/types";
import { HitlRequestCard } from "./HitlRequestCard";
import type { WaitingItem } from "./aggregate";

/** Запрос без списков — ровно та форма данных, что роняла рендер. */
const brokenRequest = {
  id: "approval-1",
  requester: "agent-1",
  reason: "Deploy staging configuration update",
  effect_summary: "Restarts the staging API container",
  risk: "R2",
  created_at: "2026-12-06T10:00:00Z",
  critical: false,
} as unknown as HITLRequest;

/** Решение Policy Engine без constraints и concerns у reviewer_reports. */
const brokenPolicyDecision = {
  id: "pd-1",
  stage: "pre_tool",
  risk: "R2",
  decision: "escalate",
  reviewer_reports: [{ reviewer: "rev-1", verdict: "pass", summary: "no blockers" }],
  decided_at: "2026-12-06T10:00:00Z",
  policy_versions: [],
} as unknown as PolicyDecision;

function item(overrides: Partial<WaitingItem> = {}): WaitingItem {
  return {
    id: "hitl:approval-1",
    kind: "hitl",
    title: "Deploy staging configuration update",
    created_at: "2026-12-06T10:00:00Z",
    critical: false,
    resolved: false,
    request: brokenRequest,
    ...overrides,
  };
}

function render(candidate: WaitingItem): string {
  return renderToString(
    createElement(HitlRequestCard, {
      item: candidate,
      onDecide: () => {},
      onDefer: () => {},
    }),
  );
}

describe("HitlRequestCard", () => {
  it("renders a request without affected_resources/risks/reviewer_summaries", () => {
    const html = render(item());
    expect(html).toContain("Deploy staging configuration update");
    expect(html).toContain("Restarts the staging API container");
  });

  it("renders PolicySummary without constraints and report concerns", () => {
    const html = render(item({ policy_decision: brokenPolicyDecision }));
    expect(html).toContain("Deploy staging configuration update");
    expect(html).toContain("no blockers");
  });

  it("renders nothing when the request body is missing", () => {
    expect(render(item({ request: undefined }))).toBe("");
  });
});
