import { describe, expect, it } from "vitest";

import type { ExecutionSession, ServerMessage, ToolResult } from "../../api/types";

import type { ExecutionState } from "./model";
import {
  applyServerMessage,
  applyStreamChunk,
  initialExecutionState,
  orderedEntries,
  upsertSessions,
} from "./model";

function chunk(
  stream: "stdout" | "stderr" | "status",
  text: string,
  seq: number,
  requestId = "req-1",
  sessionId = "session-1",
) {
  return {
    tool_request_id: requestId,
    session_id: sessionId,
    stream,
    chunk: text,
    seq,
  };
}

function status(payload: Record<string, unknown>, seq: number, requestId = "req-1") {
  return chunk("status", JSON.stringify(payload), seq, requestId);
}

describe("execution model", () => {
  it("accumulates live stdout/stderr lines", () => {
    let state = initialExecutionState();
    state = applyStreamChunk(state, chunk("stdout", "hello\n", 0));
    state = applyStreamChunk(state, chunk("stderr", "warn\n", 1));
    const [entry] = orderedEntries(state);
    expect(entry.lines.map((l) => l.text)).toEqual(["hello\n", "warn\n"]);
    expect(entry.lines.map((l) => l.kind)).toEqual(["stdout", "stderr"]);
    expect(entry.session.id).toBe("session-1");
  });

  it("tracks lifecycle statuses from status messages", () => {
    let state = initialExecutionState();
    state = applyStreamChunk(state, status({ kind: "lifecycle", status: "running", detail: "исполняется" }, 0));
    expect(orderedEntries(state)[0].session.status).toBe("running");
    state = applyStreamChunk(state, status({ kind: "lifecycle", status: "completed" }, 1));
    expect(orderedEntries(state)[0].session.status).toBe("completed");
  });

  it("stores local policy decision with reasons", () => {
    let state = initialExecutionState();
    state = applyStreamChunk(
      state,
      status(
        {
          kind: "policy",
          allowed: false,
          require_human: false,
          reasons: [{ code: "command_not_allowed", detail: "команда `rm` не входит в allowlist" }],
        },
        0,
      ),
    );
    const entry = orderedEntries(state)[0];
    expect(entry.policy?.allowed).toBe(false);
    expect(entry.policy?.reasons[0].code).toBe("command_not_allowed");
  });

  it("marks human approval requirement", () => {
    let state = initialExecutionState();
    state = applyStreamChunk(state, status({ kind: "human", required: true }, 0));
    expect(orderedEntries(state)[0].human_required).toBe(true);
    expect(orderedEntries(state)[0].session.status).toBe("pending");
  });

  it("stores result, inspection and handoff state", () => {
    const result: ToolResult = {
      request_id: "req-1",
      status: "completed",
      exit_code: 0,
      output: "password=***redacted:password_assignment***",
      output_truncated: false,
      redactions: [{ kind: "password_assignment", count: 1 }],
      finished_at: new Date().toISOString(),
    };
    let state = initialExecutionState();
    state = applyStreamChunk(
      state,
      status(
        {
          kind: "result",
          result,
          inspection: {
            redactions: [{ kind: "password_assignment", count: 1 }],
            injection_flags: [{ rule: "tool_coercion", summary: "suspicious directive pattern matched" }],
            schema_ok: null,
            output_truncated: false,
          },
          handoff: "delivered",
        },
        0,
      ),
    );
    const entry = orderedEntries(state)[0];
    expect(entry.session.status).toBe("completed");
    expect(entry.result?.output).toContain("***redacted");
    expect(entry.inspection?.redactions[0].count).toBe(1);
    expect(entry.inspection?.injection_flags[0].rule).toBe("tool_coercion");
    expect(entry.handoff).toBe("delivered");
  });

  it("stores runtime observation as фактические действия", () => {
    let state = initialExecutionState();
    state = applyStreamChunk(
      state,
      status(
        {
          kind: "observation",
          observation: {
            processes: ["/bin/sh -c echo hi"],
            file_operations: ["read:/work/a.txt"],
            network_connections: ["http://127.0.0.1:8080"],
            violations: ["timeout_exceeded"],
          },
        },
        0,
      ),
    );
    const observation = orderedEntries(state)[0].observation;
    expect(observation?.processes).toEqual(["/bin/sh -c echo hi"]);
    expect(observation?.violations).toEqual(["timeout_exceeded"]);
  });

  it("stores journal entries and errors", () => {
    let state = initialExecutionState();
    state = applyStreamChunk(state, status({ kind: "journal", entries: ["запрос принят", "исполнение начато"] }, 0));
    state = applyStreamChunk(state, status({ kind: "error", message: "payload_hash не совпадает" }, 1));
    const entry = orderedEntries(state)[0];
    expect(entry.journal).toEqual(["запрос принят", "исполнение начато"]);
    expect(entry.error).toContain("payload_hash");
  });

  it("ignores non-execution server messages", () => {
    const state = initialExecutionState();
    const message: ServerMessage = { type: "pong" };
    expect(applyServerMessage(state, message)).toBe(state);
  });

  it("routes execution_stream messages into entries", () => {
    let state = initialExecutionState();
    const message: ServerMessage = {
      type: "execution_stream",
      payload: chunk("stdout", "data\n", 0),
    };
    state = applyServerMessage(state, message);
    expect(orderedEntries(state)[0].lines[0].text).toBe("data\n");
  });

  it("keeps streamed data when sessions are upserted", () => {
    let state = initialExecutionState();
    state = applyStreamChunk(state, chunk("stdout", "hello\n", 0));
    const session: ExecutionSession = {
      id: "session-1",
      request_id: "req-1",
      node_id: "node-1",
      started_at: new Date().toISOString(),
      finished_at: new Date().toISOString(),
      status: "failed",
      pid: 42,
    };
    state = upsertSessions(state, [session]);
    const entry = orderedEntries(state)[0];
    expect(entry.session.status).toBe("failed");
    expect(entry.session.pid).toBe(42);
    expect(entry.lines).toHaveLength(1);
  });

  it("does not downgrade status of finished entries from stale sessions", () => {
    let state: ExecutionState = initialExecutionState();
    state = applyStreamChunk(state, status({ kind: "lifecycle", status: "completed" }, 0));
    state = upsertSessions(state, [
      {
        id: "session-1",
        request_id: "req-1",
        node_id: "node-1",
        started_at: new Date().toISOString(),
        status: "running",
      },
    ]);
    expect(orderedEntries(state)[0].session.status).toBe("completed");
  });

  it("survives malformed status payloads", () => {
    let state = initialExecutionState();
    state = applyStreamChunk(state, chunk("status", "not-json", 0));
    const entry = orderedEntries(state)[0];
    expect(entry.lines[0].text).toBe("not-json");
    expect(entry.result).toBeUndefined();
  });
});
