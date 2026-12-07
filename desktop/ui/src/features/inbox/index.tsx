/**
 * Inbox — единая точка поступления и разбора новой информации (§3.4, §19.3).
 * Слева — виртуализированный список с фильтрами по источникам,
 * справа — карточка с подсказками Supervisor и действиями разбора.
 */

import { useEffect, useMemo, useReducer, useState } from "react";

import type { Agent, InboxItem, Project } from "../../api/types";
import { getDesktopClient } from "../../api/client";
import {
  Button,
  Card,
  EmptyState,
  Input,
  Select,
  Skeleton,
  Toggle,
  VirtualList,
  cx,
} from "../../design";
import type { DetailMode } from "./InboxItemDetail";
import { InboxItemDetail } from "./InboxItemDetail";
import type { InboxFilters, SourceFilter, TriageForm } from "./triage";
import {
  SOURCE_FILTERS,
  applyTriageAction,
  createTaskFromTriage,
  defaultInboxFilters,
  filterInboxItems,
  inboxReducer,
  initialInboxState,
  sourceLabel,
} from "./triage";
import "./inbox.css";

const ROW_HEIGHT = 72;

export function InboxScreen() {
  const [state, dispatch] = useReducer(inboxReducer, initialInboxState);
  const [filters, setFilters] = useState<InboxFilters>(defaultInboxFilters);
  const [projects, setProjects] = useState<Project[]>([]);
  const [agents, setAgents] = useState<Agent[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | undefined>(undefined);
  const [busy, setBusy] = useState(false);
  const [status, setStatus] = useState<string | null>(null);
  const [nonce, setNonce] = useState(0);

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    const client = getDesktopClient();
    Promise.all([
      client.invoke<InboxItem[]>("list_inbox"),
      client.invoke<Project[]>("list_projects").catch(() => [] as Project[]),
      client.invoke<Agent[]>("list_agents").catch(() => [] as Agent[]),
    ])
      .then(([items, projectList, agentList]) => {
        if (cancelled) return;
        dispatch({ type: "load", items });
        setProjects(projectList);
        setAgents(agentList);
        setError(undefined);
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        setError(err instanceof Error ? err.message : String(err));
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [nonce]);

  const filtered = useMemo(() => filterInboxItems(state.items, filters), [state.items, filters]);
  const selected = state.items.find((i) => i.id === state.selectedId) ?? filtered[0] ?? null;

  const client = getDesktopClient();

  const runTriage = async (
    item: InboxItem,
    action: "process" | "dismiss" | "reopen",
  ): Promise<void> => {
    const previousState = item.state;
    const nextState = applyTriageAction(previousState, action);
    dispatch({ type: "set_state", id: item.id, state: nextState });
    setBusy(true);
    try {
      await client.invoke("triage_inbox_item", { item_id: item.id, action });
      dispatch({ type: "confirm", id: item.id });
      setStatus(action === "dismiss" ? "Item dismissed" : "Item processed");
    } catch (err) {
      dispatch({ type: "fail", id: item.id, previousState });
      setStatus(err instanceof Error ? err.message : "Triage failed");
    } finally {
      setBusy(false);
    }
  };

  const createTask = async (form: TriageForm, mode: DetailMode): Promise<void> => {
    if (!selected) return;
    const item = selected;
    const previousState = item.state;
    dispatch({ type: "set_state", id: item.id, state: "triaging" });
    setBusy(true);
    try {
      const { task, warnings } = await createTaskFromTriage(
        (cmd, args) => client.invoke(cmd, args),
        item,
        form,
      );
      dispatch({ type: "set_state", id: item.id, state: "processed", taskId: task.id });
      dispatch({ type: "confirm", id: item.id });
      setStatus(
        warnings.length > 0
          ? `Task created: ${task.title} (not confirmed: ${warnings.join(", ")})`
          : mode === "delegate"
            ? `Task created and delegated: ${task.title}`
            : `Task created: ${task.title}`,
      );
    } catch (err) {
      dispatch({ type: "fail", id: item.id, previousState });
      setStatus(err instanceof Error ? err.message : "Failed to create task");
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="screen inbox">
      <header className="screen-header">
        <div>
          <h1>Inbox</h1>
          <div className="screen-subtitle">
            {state.items.filter((i) => i.state === "new" || i.state === "triaging").length} to triage
            {status !== null && <span className="inbox-status"> — {status}</span>}
          </div>
        </div>
      </header>

      <div className="inbox-filters">
        <Input
          value={filters.query}
          onValueChange={(query) => setFilters((f) => ({ ...f, query }))}
          placeholder="Search inbox«"
          aria-label="Search inbox"
          inputClassName="inbox-search"
        />
        <Select
          value={filters.sort}
          options={[
            { value: "newest", label: "Newest first" },
            { value: "oldest", label: "Oldest first" },
            { value: "state", label: "Needs attention first" },
          ]}
          onValueChange={(sort) =>
            setFilters((f) => ({ ...f, sort: sort as InboxFilters["sort"] }))
          }
          aria-label="Sort inbox"
        />
        <Toggle
          checked={filters.showProcessed}
          onChange={(showProcessed) => setFilters((f) => ({ ...f, showProcessed }))}
          label="Show processed"
        />
      </div>

      <div className="inbox-source-filters" role="group" aria-label="Filter by source">
        {SOURCE_FILTERS.map((filter) => (
          <button
            key={filter.value}
            type="button"
            className={cx(
              "chip",
              filters.source === filter.value && "chip--active",
            )}
            onClick={() => setFilters((f) => ({ ...f, source: filter.value as SourceFilter }))}
          >
            {filter.label}
          </button>
        ))}
      </div>

      {error !== undefined && (
        <Card title="Failed to load Inbox" subtitle={error}>
          <Button onClick={() => setNonce((n) => n + 1)}>Retry</Button>
        </Card>
      )}
      {loading && state.items.length === 0 && <Skeleton lines={6} />}

      <div className="inbox-grid">
        <div className="inbox-list-pane">
          {filtered.length === 0 && !loading ? (
            <EmptyState
              title="Inbox is clear"
              description="New information from email, meetings, notes and agent dialogs lands here for triage."
            />
          ) : (
            <VirtualList
              items={filtered}
              itemHeight={ROW_HEIGHT}
              height={560}
              getKey={(item) => item.id}
              ariaLabel="Inbox items"
              onActivate={(item) => dispatch({ type: "select", id: item.id })}
              renderItem={(item) => (
                <div
                  className={cx(
                    "inbox-row",
                    selected?.id === item.id && "inbox-row--selected",
                    state.pendingIds.includes(item.id) && "inbox-row--pending",
                  )}
                >
                  <div className="inbox-row-top">
                    <span className="inbox-row-title">{item.title}</span>
                    {item.triage_hints.length > 0 && (
                      <span className="inbox-row-hints">{item.triage_hints.length}</span>
                    )}
                  </div>
                  <div className="inbox-row-meta">
                    <span className="inbox-row-source">{sourceLabel(item.source)}</span>
                    <span>{new Date(item.received_at).toLocaleDateString()}</span>
                    {item.state !== "new" && <span className="inbox-row-state">{item.state}</span>}
                  </div>
                </div>
              )}
            />
          )}
        </div>

        <div className="inbox-detail-pane">
          {selected === null ? (
            <EmptyState
              title="Nothing selected"
              description="Choose an item on the left to see triage suggestions and actions."
            />
          ) : (
            <InboxItemDetail
              item={selected}
              projects={projects}
              agents={agents}
              busy={busy}
              onCreateTask={createTask}
              onProcess={() => void runTriage(selected, "process")}
              onDismiss={() => void runTriage(selected, "dismiss")}
              onReopen={() => void runTriage(selected, "reopen")}
            />
          )}
        </div>
      </div>
    </div>
  );
}
