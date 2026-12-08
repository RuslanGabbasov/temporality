/**
 * Локальное окружение (§5.4 плана UX): технический мониторинг локального
 * исполнения — состояние узла, доступность runtime, активные операции,
 * ошибки и конфигурация. Только диагностика: разрешения и остановка живут
 * в контексте диалога, монитор не является этапом обычной работы.
 */

import { useCallback, useEffect, useState } from "react";

import { getDesktopClient } from "../../api/client";
import type { ExecutionNode, ExecutionSession, ServerMessage } from "../../api/types";
import { Badge, EmptyState } from "../../design";
import { useLocale } from "../../i18n";
import { SessionDetailView, statusLabel, statusTone } from "../execution/detail";
import type { ExecutionEntry, ExecutionState } from "../execution/model";
import {
  applyServerMessage,
  formatTime,
  initialExecutionState,
  orderedEntries,
  upsertNodes,
  upsertSessions,
} from "../execution/model";
import "../execution/execution.css";

export function LocalEnvironment() {
  const { t } = useLocale();
  const [state, setState] = useState<ExecutionState>(initialExecutionState);
  const [selectedId, setSelectedId] = useState<string | undefined>(undefined);
  const [showDetails, setShowDetails] = useState(true);
  const [showLog, setShowLog] = useState(false);
  const [loadError, setLoadError] = useState<string | undefined>(undefined);

  const refresh = useCallback(async () => {
    const client = getDesktopClient();
    try {
      const [nodes, sessions] = await Promise.all([
        client.invoke<ExecutionNode[]>("list_execution_nodes"),
        client.invoke<ExecutionSession[]>("list_execution_sessions"),
      ]);
      setState((prev) => upsertSessions(upsertNodes(prev, nodes), sessions));
      setLoadError(undefined);
    } catch (error) {
      setLoadError(String(error));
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

  return (
    <div className="exec-panel">
      {loadError !== undefined && <div className="error-banner">{loadError}</div>}
      {state.nodes.map((node: ExecutionNode) => (
        <div key={node.id} className="exec-node">
          <strong>{node.owner}</strong> — {node.os} · client {node.client_version} ·{" "}
          <span className="exec-muted">{node.connection_state}</span> ·{" "}
          <span className={node.security_status === "ok" ? "exec-ok" : "exec-bad"}>
            {node.security_status}
          </span>
          <div className="exec-muted">
            {t("exec.toolsLabel", { list: node.available_tools.join(", ") })}
          </div>
        </div>
      ))}
      {state.nodes.length === 0 && <p className="exec-muted">{t("settings.noLocalNodes")}</p>}

      {entries.length === 0 ? (
        <EmptyState compact title={t("exec.empty")} />
      ) : (
        <ul className="exec-list exec-entries">
          {entries.map((entry) => (
            <li key={entry.session.request_id}>
              <button
                type="button"
                className={`exec-entry${entry === selected ? " exec-entry--selected" : ""}`}
                onClick={() => setSelectedId(entry.session.request_id)}
              >
                <Badge tone={statusTone(entry.session.status)}>{statusLabel(entry.session.status)}</Badge>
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
          onToggleDetails={() => setShowDetails((value) => !value)}
          onToggleLog={() => setShowLog((value) => !value)}
        />
      )}
    </div>
  );
}
