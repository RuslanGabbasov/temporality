import { beforeAll, describe, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";

import { setDesktopClient } from "../../api/client";
import type { DesktopClient } from "../../api/client";
import type { ExecutionNode, ExecutionSession, ServerMessage } from "../../api/types";
import { setLocale } from "../../i18n";

import { SessionDetailView, statusLabel } from "./detail";
import type { ExecutionEntry } from "./model";
import { applyStreamChunk, initialExecutionState, orderedEntries } from "./model";
import { ExecutionPanel } from "./index";

function chunk(
  stream: "stdout" | "stderr" | "status",
  text: string,
  seq: number,
  requestId = "req-1",
) {
  return { tool_request_id: requestId, session_id: "session-1", stream, chunk: text, seq };
}

function status(payload: Record<string, unknown>, seq: number) {
  return chunk("status", JSON.stringify(payload), seq);
}

function buildEntry(): ExecutionEntry {
  let state = initialExecutionState();
  state = applyStreamChunk(
    state,
    status(
      {
        kind: "lifecycle",
        status: "running",
      },
      0,
    ),
  );
  state = applyStreamChunk(
    state,
    status(
      {
        kind: "policy",
        allowed: true,
        require_human: true,
        reasons: [{ code: "human_approval_required", detail: "требуется решение пользователя" }],
      },
      1,
    ),
  );
  state = applyStreamChunk(state, chunk("stdout", "hello world\n", 2));
  state = applyStreamChunk(
    state,
    status(
      {
        kind: "result",
        result: {
          request_id: "req-1",
          status: "completed",
          exit_code: 0,
          output: "deploy key: ***redacted:openai_api_key***",
          output_truncated: false,
          redactions: [{ kind: "openai_api_key", count: 1 }],
          finished_at: "2026-12-06T10:00:00Z",
        },
        inspection: {
          redactions: [{ kind: "openai_api_key", count: 1 }],
          injection_flags: [{ rule: "hidden_directive", summary: "suspicious directive pattern matched" }],
          schema_ok: true,
          output_truncated: false,
        },
        handoff: "delivered",
      },
      3,
    ),
  );
  const entry = orderedEntries(state)[0];
  return {
    ...entry,
    request: {
      request_id: "req-1",
      agent_id: "agent-42",
      task_id: "task-7",
      node_id: "node-1",
      tool_id: "shell",
      tool_version: "1.0",
      arguments: { command: "echo hello" },
      working_directory: "/work",
      requested_resources: [],
      expected_effects: [],
      requested_capabilities: [],
      payload_hash: "sha256:abc",
      created_at: "2026-12-06T09:59:00Z",
    },
    session: {
      ...entry.session,
      id: "session-1",
      started_at: "2026-12-06T09:59:30Z",
    },
  };
}

const noopHandlers = {
  onToggleDetails: () => undefined,
  onToggleLog: () => undefined,
  onStop: () => undefined,
  onDecide: () => undefined,
};

beforeAll(() => setLocale("ru"));

describe("SessionDetailView", () => {
  it("shows initiator, tool, stream, observation, result and inspection", () => {
    const entry = buildEntry();
    const html = renderToStaticMarkup(
      <SessionDetailView
        entry={entry}
        showDetails
        showLog={false}
        busy={false}
        {...noopHandlers}
      />,
    );
    expect(html).toContain("agent-42");
    expect(html).toContain("task-7");
    expect(html).toContain("shell@1.0");
    expect(html).toContain("hello world");
    expect(html).toContain("***redacted:openai_api_key***");
    expect(html).toContain("openai_api_key");
    expect(html).toContain("injection: hidden_directive");
    expect(html).toContain("Передан агенту");
    expect(html).toContain("Требовалось явное разрешение пользователя");
  });

  it("offers user decision while awaiting human approval", () => {
    const entry: ExecutionEntry = {
      ...buildEntry(),
      human_required: true,
      session: {
        id: "session-1",
        request_id: "req-1",
        node_id: "node-1",
        started_at: "2026-12-06T09:59:30Z",
        status: "awaiting_human",
      },
      result: undefined,
      inspection: undefined,
      handoff: "pending",
    };
    const html = renderToStaticMarkup(
      <SessionDetailView
        entry={entry}
        showDetails={false}
        showLog={false}
        busy={false}
        {...noopHandlers}
      />,
    );
    expect(html).toContain("Разрешить");
    expect(html).toContain("Отклонить");
    expect(html).toContain("Ждёт решения");
  });

  it("renders full journal on demand", () => {
    const entry = buildEntry();
    const withJournal: ExecutionEntry = {
      ...entry,
      journal: ["[10:00:00] запрос принят", "[10:00:01] исполнение начато"],
    };
    const html = renderToStaticMarkup(
      <SessionDetailView
        entry={withJournal}
        showDetails={false}
        showLog
        busy={false}
        {...noopHandlers}
      />,
    );
    expect(html).toContain("запрос принят");
    expect(html).toContain("Полный журнал");
  });

  it("maps statuses to human-readable labels", () => {
    expect(statusLabel("awaiting_human")).toBe("Ждёт решения");
    expect(statusLabel("unknown_state")).toBe("unknown_state");
  });
});

describe("ExecutionPanel", () => {
  it("renders without a live runtime and refreshes from commands", async () => {
    const node: ExecutionNode = {
      id: "node-1",
      owner: "ruslan",
      os: "macos",
      client_version: "0.1.0",
      available_tools: ["shell", "docker"],
      connection_state: "connected",
      security_status: "ok",
    };
    const session: ExecutionSession = {
      id: "session-1",
      request_id: "req-1",
      node_id: "node-1",
      started_at: "2026-12-06T09:59:30Z",
      status: "running",
    };
    const invoke = vi.fn(async (cmd: string) => {
      if (cmd === "list_execution_nodes") return [node] as unknown[];
      if (cmd === "list_execution_sessions") return [session] as unknown[];
      return [];
    });
    const handlers: ((msg: ServerMessage) => void)[] = [];
    const client: DesktopClient = {
      invoke: invoke as unknown as DesktopClient["invoke"],
      subscribe: (handler) => {
        handlers.push(handler);
        return () => undefined;
      },
      send: () => undefined,
    };
    setDesktopClient(client);
    try {
      const html = renderToStaticMarkup(<ExecutionPanel />);
      expect(html).toContain("Execution Panel");
      expect(html).toContain("Локальное исполнение операций агентов");
    } finally {
      setDesktopClient(null);
    }
  });
});
