/**
 * Данные виджетов Cockpit: единая загрузка через транспорт (§11.3) с
 * graceful-fallback на пустые списки, если команда недоступна.
 */

import { useCallback, useEffect, useState } from "react";

import { getDesktopClient } from "../../api/client";
import type {
  Agent,
  AgentTask,
  CalendarEvent,
  ExecutionNode,
  ExecutionSession,
  Goal,
  HITLRequestWithContext,
  InboxItem,
  Notification,
  Project,
  Task,
  TimeBlock,
  Workspace,
} from "../../api/types";
import type { ConnectionStatus } from "../../app/connection";

export interface CockpitData {
  tasks: Task[];
  events: CalendarEvent[];
  blocks: TimeBlock[];
  projects: Project[];
  inbox: InboxItem[];
  agentTasks: AgentTask[];
  agents: Agent[];
  hitl: HITLRequestWithContext[];
  notifications: Notification[];
  nodes: ExecutionNode[];
  sessions: ExecutionSession[];
  workspaces: Workspace[];
  goals: Goal[];
  connection: ConnectionStatus | null;
  loadedAt: Date;
}

export const EMPTY_COCKPIT_DATA: CockpitData = {
  tasks: [],
  events: [],
  blocks: [],
  projects: [],
  inbox: [],
  agentTasks: [],
  agents: [],
  hitl: [],
  notifications: [],
  nodes: [],
  sessions: [],
  workspaces: [],
  goals: [],
  connection: null,
  loadedAt: new Date(0),
};

/** Загрузка данных всех виджетов одним батчем (падения отдельных команд не критичны). */
export function useCockpitData(refreshKey?: number): {
  data: CockpitData;
  loading: boolean;
  reload: () => void;
} {
  const client = getDesktopClient();
  const [data, setData] = useState<CockpitData>(EMPTY_COCKPIT_DATA);
  const [loading, setLoading] = useState(true);
  const [nonce, setNonce] = useState(0);

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    const from = new Date(Date.now() - 7 * 24 * 3600_000).toISOString();
    const to = new Date(Date.now() + 14 * 24 * 3600_000).toISOString();

    const fallback = <T,>(value: T) => () => value;

    Promise.all([
      client.invoke<Task[]>("list_tasks").catch(fallback([] as Task[])),
      client.invoke<CalendarEvent[]>("list_calendar_events", { from, to }).catch(fallback([] as CalendarEvent[])),
      client.invoke<TimeBlock[]>("list_time_blocks").catch(fallback([] as TimeBlock[])),
      client.invoke<Project[]>("list_projects").catch(fallback([] as Project[])),
      client.invoke<InboxItem[]>("list_inbox").catch(fallback([] as InboxItem[])),
      client.invoke<AgentTask[]>("list_agent_tasks").catch(fallback([] as AgentTask[])),
      client.invoke<Agent[]>("list_agents").catch(fallback([] as Agent[])),
      client.invoke<HITLRequestWithContext[]>("list_hitl_requests").catch(fallback([] as HITLRequestWithContext[])),
      client.invoke<Notification[]>("list_notifications").catch(fallback([] as Notification[])),
      client.invoke<ExecutionNode[]>("list_execution_nodes").catch(fallback([] as ExecutionNode[])),
      client.invoke<ExecutionSession[]>("list_execution_sessions").catch(fallback([] as ExecutionSession[])),
      client.invoke<Workspace[]>("list_workspaces").catch(fallback([] as Workspace[])),
      client.invoke<Goal[]>("list_goals").catch(fallback([] as Goal[])),
      client
        .invoke<ConnectionStatus>("get_connection_status")
        .catch(fallback(null as ConnectionStatus | null)),
    ])
      .then(
        ([
          tasks,
          events,
          blocks,
          projects,
          inbox,
          agentTasks,
          agents,
          hitl,
          notifications,
          nodes,
          sessions,
          workspaces,
          goals,
          connection,
        ]) => {
          if (cancelled) return;
          setData({
            tasks,
            events,
            blocks,
            projects,
            inbox,
            agentTasks,
            agents,
            hitl,
            notifications,
            nodes,
            sessions,
            workspaces,
            goals,
            connection,
            loadedAt: new Date(),
          });
        },
      )
      .finally(() => {
        if (!cancelled) setLoading(false);
      });

    return () => {
      cancelled = true;
    };
  }, [client, nonce, refreshKey]);

  return {
    data,
    loading,
    reload: useCallback(() => setNonce((value) => value + 1), []),
  };
}
