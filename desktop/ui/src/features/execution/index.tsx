/**
 * Execution Panel (§19.7): &#1085;&#1072;&#1073;&#1083;&#1102;&#1076;&#1077;&#1085;&#1080;&#1077; &#1079;&#1072; &#1083;&#1086;&#1082;&#1072;&#1083;&#1100;&#1085;&#1099;&#1084; &#1080;&#1089;&#1087;&#1086;&#1083;&#1085;&#1077;&#1085;&#1080;&#1077;&#1084; &#1085;&#1072; &#1084;&#1072;&#1096;&#1080;&#1085;&#1077; &#1087;&#1086;&#1083;&#1100;&#1079;&#1086;&#1074;&#1072;&#1090;&#1077;&#1083;&#1103;.
 *
 * &#1044;&#1072;&#1085;&#1085;&#1099;&#1077;: &#1082;&#1086;&#1084;&#1072;&#1085;&#1076;&#1099; `list_execution_nodes` / `list_execution_sessions`, &#1078;&#1080;&#1074;&#1086;&#1081; &#1087;&#1086;&#1090;&#1086;&#1082; —
 * &#1089;&#1086;&#1073;&#1099;&#1090;&#1080;&#1103; `execution_stream` &#1095;&#1077;&#1088;&#1077;&#1079; `getDesktopClient().subscribe`.
 */

import { useCallback, useEffect, useState } from "react";

import { getDesktopClient } from "../../api/client";
import type { ExecutionNode, ExecutionSession, ServerMessage, ToolRequest } from "../../api/types";

import { SessionDetailView, statusLabel } from "./detail";
import type { ExecutionEntry, ExecutionState } from "./model";
import {
  applyServerMessage,
  formatTime,
  initialExecutionState,
  orderedEntries,
  upsertNodes,
  upsertSessions,
} from "./model";

import "./execution.css";

export function ExecutionPanel() {
  const [state, setState] = useState<ExecutionState>(initialExecutionState);
  const [selectedId, setSelectedId] = useState<string | undefined>(undefined);
  const [showDetails, setShowDetails] = useState(true);
  const [showLog, setShowLog] = useState(false);
  const [busy, setBusy] = useState(false);
  const [actionError, setActionError] = useState<string | undefined>(undefined);

  const refresh = useCallback(async () => {
    const client = getDesktopClient();
    try {
      const [nodes, sessions] = await Promise.all([
        client.invoke<ExecutionNode[]>("list_execution_nodes"),
        client.invoke<ExecutionSession[]>("list_execution_sessions"),
      ]);
      setState((prev) => upsertSessions(upsertNodes(prev, nodes), sessions));
      setActionError(undefined);
    } catch (error) {
      setActionError(String(error));
    }
  }, []);

  useEffect(() => {
    const client = getDesktopClient();
    const unsubscribe = client.subscribe((message: ServerMessage) => {
      setState((prev) => applyServerMessage(prev, message));
    });
    void refresh();
    return unsubscribe;
  }, [refresh]);

  const entries = orderedEntries(state);
  const selected: ExecutionEntry | undefined = selectedId
    ? state.entries[selectedId]
    : entries[entries.length - 1];

  const stopById = async (requestId: string) => {
    setBusy(true);
    try {
      await getDesktopClient().invoke("cancel_tool_request", { requestId });
    } catch (error) {
      setActionError(String(error));
    } finally {
      setBusy(false);
    }
  };

  const decide = async (request: ToolRequest, decision: "approve" | "reject") => {
    setBusy(true);
    try {
      await getDesktopClient().invoke("execute_tool_request", {
        request,
        humanDecision: decision,
      });
      await refresh();
    } catch (error) {
      setActionError(String(error));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="screen exec-panel">
      <h1>Execution Panel</h1>
      <p className="screen-placeholder">&#1051;&#1086;&#1082;&#1072;&#1083;&#1100;&#1085;&#1086;&#1077; &#1080;&#1089;&#1087;&#1086;&#1083;&#1085;&#1077;&#1085;&#1080;&#1077; &#1086;&#1087;&#1077;&#1088;&#1072;&#1094;&#1080;&#1081; &#1072;&#1075;&#1077;&#1085;&#1090;&#1086;&#1074; (§10, §19.7).</p>

      {state.nodes.map((node: ExecutionNode) => (
        <div key={node.id} className="exec-node">
          <strong>{node.owner}</strong> · {node.os} · client {node.client_version} ·{" "}
          <span className="exec-muted">{node.connection_state}</span> ·{" "}
          <span className={node.security_status === "ok" ? "exec-ok" : "exec-bad"}>
            {node.security_status}
          </span>
          <div className="exec-muted">&#1080;&#1085;&#1089;&#1090;&#1088;&#1091;&#1084;&#1077;&#1085;&#1090;&#1099;: {node.available_tools.join(", ")}</div>
        </div>
      ))}

      {entries.length === 0 ? (
        <p className="exec-empty">&#1040;&#1082;&#1090;&#1080;&#1074;&#1085;&#1099;&#1093; &#1086;&#1087;&#1077;&#1088;&#1072;&#1094;&#1080;&#1081; &#1085;&#1077;&#1090;. &#1054;&#1087;&#1077;&#1088;&#1072;&#1094;&#1080;&#1080; &#1072;&#1075;&#1077;&#1085;&#1090;&#1086;&#1074; &#1087;&#1086;&#1103;&#1074;&#1103;&#1090;&#1089;&#1103; &#1079;&#1076;&#1077;&#1089;&#1100;.</p>
      ) : (
        <ul className="exec-list exec-entries">
          {entries.map((entry) => (
            <li key={entry.session.request_id}>
              <button
                type="button"
                className={`exec-entry${entry === selected ? " exec-entry--selected" : ""}`}
                onClick={() => {
                  setSelectedId(entry.session.request_id);
                  setShowLog(false);
                }}
              >
                <span className={`exec-badge exec-badge--${entry.session.status}`}>
                  {statusLabel(entry.session.status)}
                </span>
                <span className="exec-entry__tool">{entry.request?.tool_id ?? entry.session.request_id}</span>
                <span className="exec-muted">{formatTime(entry.session.started_at)}</span>
              </button>
            </li>
          ))}
        </ul>
      )}

      {selected && (
        <SessionDetailView
          entry={selected}
          showDetails={showDetails}
          showLog={showLog}
          busy={busy}
          actionError={actionError}
          onToggleDetails={() => setShowDetails((value) => !value)}
          onToggleLog={() => setShowLog((value) => !value)}
          onStop={() => void stopById(selected.session.request_id)}
          onDecide={(decision) => {
            if (selected.request) {
              void decide(selected.request, decision);
            }
          }}
        />
      )}
    </div>
  );
}
