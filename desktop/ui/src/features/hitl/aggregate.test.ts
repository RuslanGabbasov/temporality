import { describe, expect, it } from "vitest";

import type { Artifact, Notification, Task } from "../../api/types";
import {
  buildWaitingItems,
  countNeedsAction,
  groupWaiting,
  needsAttention,
  waitingUrgency,
} from "./aggregate";
import type { HitlItem } from "./logic";

const NOW = new Date("2026-12-06T12:00:00Z");

function task(overrides: Partial<Task> = {}): Task {
  return {
    id: "task-1",
    title: "Review Q4 planning draft",
    status: "planned",
    priority: "high",
    workspace_ids: [],
    created_at: "2026-12-01T10:00:00Z",
    updated_at: "2026-12-06T10:00:00Z",
    ...overrides,
  };
}

function artifact(overrides: Partial<Artifact> = {}): Artifact {
  return {
    id: "art-1",
    kind: "report",
    title: "Meeting notes summary",
    created_at: "2026-12-06T09:00:00Z",
    current_version: "art-1-v1",
    versions: [
      { id: "art-1-v1", version: 1, created_at: "2026-12-06T09:00:00Z" },
    ],
    review_state: "pending",
    ...overrides,
  };
}

function notification(overrides: Partial<Notification> = {}): Notification {
  return {
    id: "notif-1",
    class: "critical",
    priority: "urgent",
    title: "Execution node offline",
    created_at: "2026-12-06T11:00:00Z",
    read: false,
    ...overrides,
  };
}

function hitl(id: string, overrides: Partial<HitlItem> = {}): HitlItem {
  return {
    request: {
      id,
      requester: "agent-1",
      reason: "Deploy staging configuration update",
      effect_summary: "Restarts the staging API container",
      affected_resources: [],
      risks: [],
      reviewer_summaries: [],
      risk: "R2",
      created_at: "2026-12-06T10:00:00Z",
      critical: false,
    },
    state: "pending",
    ...overrides,
  };
}

describe("needsAttention", () => {
  it("flags open tasks due within 24h or stalled for 72h", () => {
    expect(needsAttention(task({ due_at: "2026-12-07T00:00:00Z" }), NOW)).toBe(true);
    expect(needsAttention(task({ updated_at: "2026-12-01T00:00:00Z" }), NOW)).toBe(true);
    expect(needsAttention(task({ due_at: "2026-12-20T00:00:00Z" }), NOW)).toBe(false);
    expect(
      needsAttention(task({ status: "completed", updated_at: "2026-12-01T00:00:00Z" }), NOW),
    ).toBe(false);
    expect(needsAttention(task({ status: "cancelled", due_at: "2026-12-07T00:00:00Z" }), NOW)).toBe(
      false,
    );
  });
});

describe("buildWaitingItems", () => {
  it("aggregates hitl, artifact reviews, obligations and critical notices (§6.5)", () => {
    const items = buildWaitingItems(
      {
        hitl: [hitl("approval-1")],
        artifacts: [artifact()],
        tasks: [task({ due_at: "2026-12-07T00:00:00Z" })],
        notifications: [notification()],
      },
      NOW,
    );
    expect(items.map((i) => i.kind).sort()).toEqual([
      "artifact_review",
      "hitl",
      "notice",
      "obligation",
    ]);
  });

  it("skips resolved hitl, reviewed artifacts, calm tasks and read notices", () => {
    const items = buildWaitingItems(
      {
        hitl: [hitl("approval-1", { state: "decided" })],
        artifacts: [artifact({ review_state: "approved" }), artifact({ review_state: "changes_requested" })],
        tasks: [task({ due_at: "2026-12-20T00:00:00Z", updated_at: "2026-12-06T11:00:00Z" })],
        notifications: [notification({ read: true }), notification({ class: "progress", priority: "normal" })],
      },
      NOW,
    );
    expect(items).toEqual([]);
  });

  it("shows unread attention notices and carries their action route (§13)", () => {
    const items = buildWaitingItems(
      {
        hitl: [],
        artifacts: [],
        tasks: [],
        notifications: [
          notification({
            id: "notif-a",
            class: "attention",
            priority: "normal",
            title: "Требуется решение: локальная операция",
            action_route: "task://task-9#hreq-req-1",
          }),
        ],
      },
      NOW,
    );
    expect(items).toHaveLength(1);
    expect(items[0].kind).toBe("notice");
    expect(items[0].critical).toBe(false);
    expect(items[0].action_route).toBe("task://task-9#hreq-req-1");
    expect(countNeedsAction(items)).toBe(1);
    // Прочитанные attention-уведомления пропадают из списка.
    const read = buildWaitingItems(
      {
        hitl: [],
        artifacts: [],
        tasks: [],
        notifications: [notification({ class: "attention", priority: "normal", read: true })],
      },
      NOW,
    );
    expect(read).toEqual([]);
  });

  it("keeps deferred hitl items but excludes them from the counter", () => {
    const items = buildWaitingItems(
      {
        hitl: [
          hitl("approval-1"),
          hitl("approval-2", { state: "deferred", deferred_until: "2026-12-07T00:00:00Z" }),
        ],
        artifacts: [],
        tasks: [],
        notifications: [],
      },
      NOW,
    );
    expect(items).toHaveLength(2);
    expect(countNeedsAction(items)).toBe(1);
    expect(waitingUrgency(items[1], NOW)).toBe("deferred");
  });

  it("marks overdue obligations and groups them first among non-critical", () => {
    const items = buildWaitingItems(
      {
        hitl: [],
        artifacts: [],
        tasks: [task({ id: "t-late", due_at: "2026-12-05T00:00:00Z", priority: "critical" })],
        notifications: [],
      },
      NOW,
    );
    expect(items[0].critical).toBe(true);
    const groups = groupWaiting(items, NOW);
    expect(groups[0].key).toBe("critical");
    expect(countNeedsAction(items)).toBe(1);
  });

  it("normalizes requests missing affected_resources/risks/reviewer_summaries", () => {
    const broken = {
      request: {
        id: "approval-x",
        requester: "agent-1",
        reason: "Deploy staging configuration update",
        effect_summary: "Restarts the staging API container",
        risk: "R2",
        created_at: "2026-12-06T10:00:00Z",
        critical: false,
      },
      state: "pending",
    } as unknown as HitlItem;
    const items = buildWaitingItems(
      { hitl: [broken], artifacts: [], tasks: [], notifications: [] },
      NOW,
    );
    expect(items).toHaveLength(1);
    expect(items[0].request?.affected_resources).toEqual([]);
    expect(items[0].request?.risks).toEqual([]);
    expect(items[0].request?.reviewer_summaries).toEqual([]);
  });

  it("keeps provided request lists untouched when normalizing", () => {
    const items = buildWaitingItems(
      {
        hitl: [
          hitl("approval-1", {
            request: {
              ...hitl("approval-1").request,
              affected_resources: ["db:staging"],
              risks: ["restart"],
              reviewer_summaries: ["rev-1: pass"],
            },
          }),
        ],
        artifacts: [],
        tasks: [],
        notifications: [],
      },
      NOW,
    );
    expect(items[0].request?.affected_resources).toEqual(["db:staging"]);
    expect(items[0].request?.risks).toEqual(["restart"]);
    expect(items[0].request?.reviewer_summaries).toEqual(["rev-1: pass"]);
  });

  it("skips hitl entries without a request body", () => {
    const items = buildWaitingItems(
      { hitl: [{ state: "pending" } as unknown as HitlItem], artifacts: [], tasks: [], notifications: [] },
      NOW,
    );
    expect(items).toEqual([]);
  });

  it("does not crash on artifacts without versions", () => {
    const items = buildWaitingItems(
      { hitl: [], artifacts: [artifact({ versions: undefined })], tasks: [], notifications: [] },
      NOW,
    );
    expect(items).toHaveLength(1);
    expect(items[0].kind).toBe("artifact_review");
  });
});

describe("groupWaiting", () => {
  it("orders by criticality then deadlines", () => {
    const items = buildWaitingItems(
      {
        hitl: [
          hitl("a", { request: { ...hitl("a").request, deadline: "2026-12-07T00:00:00Z" } }),
          hitl("b", { request: { ...hitl("b").request, critical: true } }),
          hitl("c", { request: { ...hitl("c").request, deadline: "2026-12-01T00:00:00Z" } }),
        ],
        artifacts: [],
        tasks: [],
        notifications: [],
      },
      NOW,
    );
    const groups = groupWaiting(items, NOW);
    expect(groups.map((g) => g.key)).toEqual(["critical", "overdue", "due_soon"]);
    expect(groups.map((g) => g.items[0].id)).toEqual(["hitl:b", "hitl:c", "hitl:a"]);
  });
});
