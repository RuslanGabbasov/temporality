/**
 * Execution Panel (§19.7): наблюдение за локальным исполнением на машине пользователя.
 *
 * Данные: команды `list_execution_nodes` / `list_execution_sessions`, живой поток …
 * события `execution_stream` через `getDesktopClient().subscribe`.
 */

import { useCallback, useEffect, useState } from "react";

import { getDesktopClient } from "../../api/client";
import type { ExecutionNode, ExecutionSession, ServerMessage, ToolRequest } from "../../api/types";
import { Badge } from "../../design";

import { SessionDetailView, statusLabel, statusTone } from "./detail";
import type { ExecutionEntry, ExecutionState } from "./model";
import {
  applyServerMessage,
  formatTime,
  initialExecutionState,
  orderedEntries,
  upsertNodes,
  upsertSessions,
} from "./model";

import { useLocale } from "../../i18n";
import "./execution.css";

export function ExecutionPanel() {
  const { t } = useLocale();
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
      <p className="screen-placeholder">{t("exec.subtitle")}</p>

      {state.nodes.map((node: ExecutionNode) => (
        <div key={node.id} className="exec-node">
          <strong>{node.owner}</strong> — {node.os} · client {node.client_version} ·{" "}
          <span className="exec-muted">{node.connection_state}</span> ·{" "}
          <span className={node.security_status === "ok" ? "exec-ok" : "exec-bad"}>
            {node.security_status}
          </span>
          <div className="exec-muted">{t("exec.toolsLabel", { list: node.available_tools.join(", ") })}</div>
        </div>
      ))}

      {entries.length === 0 ? (
        <p className="exec-empty">{t("exec.empty")}</p>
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
                <Badge tone={statusTone(entry.session.status)}>
                  {statusLabel(entry.session.status)}
                </Badge>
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
