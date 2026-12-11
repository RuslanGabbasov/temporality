import { describe, expect, it } from "vitest";

import { deriveConnectionView } from "./connection";
import type { ConnectionStatus } from "./connection";

const status: ConnectionStatus = {
  connection_state: "connected",
  last_event_at: "2026-12-06T10:00:00.000Z",
  queued_mutations: 0,
  reconnect_attempts: 0,
  protocol_version: "temporality.desktop/1",
};

describe("deriveConnectionView", () => {
  it("shows connecting before the first status", () => {
    expect(deriveConnectionView(null, false)).toMatchObject({ phase: "connecting" });
  });

  it("shows offline when the core is unreachable", () => {
    expect(deriveConnectionView(null, true)).toMatchObject({ phase: "offline", tone: "danger" });
    expect(deriveConnectionView(status, true).phase).toBe("offline");
  });

  it("distinguishes connected and degraded with queued mutations", () => {
    expect(deriveConnectionView(status, false)).toMatchObject({ phase: "connected", tone: "success" });
    const queued = deriveConnectionView({ ...status, queued_mutations: 3 }, false);
    expect(queued).toMatchObject({ phase: "degraded", tone: "warning", queuedMutations: 3 });
    expect(queued.label).toContain("3");
  });

  it("maps transitional and unknown states", () => {
    const reconnecting = deriveConnectionView({ ...status, connection_state: "reconnecting" }, false);
    expect(reconnecting.phase).toBe("connecting");
    expect(reconnecting.label).not.toBe(
      deriveConnectionView({ ...status, connection_state: "connecting" }, false).label,
    );
    expect(deriveConnectionView({ ...status, connection_state: "revoked" }, false).phase).toBe("offline");
  });

  it("passes through diagnostics counters", () => {
    const view = deriveConnectionView(
      { ...status, reconnect_attempts: 2, cached_entities: 57 },
      false,
    );
    expect(view.reconnectAttempts).toBe(2);
    expect(view.cachedEntities).toBe(57);
    expect(view.protocolVersion).toBe("temporality.desktop/1");
  });
});
