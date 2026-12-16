/**
 * Execution Graph (docs/agent-observability.md §6, §6.3): визуальное
 * представление реальной работы — дерево этапов с параллельными ветками,
 * зависимостями и связями с артефактами. Не визуализация Chain-of-Thought:
 * узлы строятся только из фактических событий плана/графа. Завершённые
 * ветки сворачиваются, активная выделяется, выбор узла открывает подробности
 * и ведёт к событию в Activity Feed.
 */

import { useState, type ReactNode } from "react";
import { activityStatusLabel, type ExecutionGraphData, type GraphNode } from "./model";

export interface ExecutionGraphLabels {
  title: string;
  empty: string;
  nodes: string;
  artifacts: string;
  result: string;
  executor: string;
  dependencies: string;
  /** «К событию» (§6.3 «связь узла с Activity Feed»). */
  openEvent: string;
  /** Локализация типов узла; неизвестный тип показывается как есть. */
  nodeTypes: Record<string, string>;
}

function formatRange(node: GraphNode, locale: string): string {
  const format = (value: string | undefined) => {
    if (!value) return "";
    const date = new Date(value);
    return Number.isNaN(date.getTime()) ? "" : date.toLocaleTimeString(locale === "ru" ? "ru-RU" : "en-US", { hour: "2-digit", minute: "2-digit", second: "2-digit" });
  };
  const started = format(node.started_at);
  const finished = format(node.finished_at);
  if (started && finished) return `${started} → ${finished}`;
  return started || finished;
}

/** Панель графа (§6): дерево с раскрытием веток и подробностями узла. */
export function ExecutionGraphPanel({
  graph,
  locale,
  labels,
  onOpenEvent,
}: {
  graph: ExecutionGraphData;
  locale: string;
  labels: ExecutionGraphLabels;
  onOpenEvent?: (eventID: string) => void;
}) {
  const [collapsed, setCollapsed] = useState<ReadonlySet<string>>(new Set());
  const [selected, setSelected] = useState<string | undefined>(undefined);
  const byID = new Map<string, GraphNode>();
  for (const node of graph.nodes) byID.set(node.id, node);
  const children = new Map<string, GraphNode[]>();
  for (const node of graph.nodes) {
    // Корень — верхний уровень, а не ребёнок сам себя; неизвестный родитель
    // дополняется под root (сервер строит дерево так же).
    if (node.id === "root") continue;
    const parent =
      node.parent_id && node.parent_id !== node.id && byID.has(node.parent_id) ? node.parent_id : "root";
    const list = children.get(parent);
    if (list) list.push(node);
    else children.set(parent, [node]);
  }
  const roots = byID.has("root") ? [byID.get("root")!] : (children.get("root") ?? []);
  const selectedNode = selected ? byID.get(selected) : undefined;

  const toggle = (id: string) =>
    setCollapsed((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });

  const renderRows = (nodes: GraphNode[], depth: number, path: ReadonlySet<string>): ReactNode =>
    nodes.map((node) => {
      // Защита от циклов в данных (parent_id → … → parent_id).
      if (path.has(node.id)) return null;
      const nextPath = new Set(path).add(node.id);
      const kids = children.get(node.id) ?? [];
      const isCollapsed = collapsed.has(node.id);
      return (
        <li key={node.id} className={`activity-graph__node activity-graph__node--${node.status}`}>
          <div className="activity-graph__row" style={{ paddingLeft: `${depth * 0.9}rem` }}>
            {kids.length > 0 ? (
              <button
                type="button"
                className="activity-graph__toggle"
                aria-expanded={!isCollapsed}
                onClick={() => toggle(node.id)}
              >
                <span aria-hidden="true">{isCollapsed ? "▸" : "▾"}</span>
              </button>
            ) : (
              <span className="activity-graph__toggle activity-graph__toggle--leaf" aria-hidden="true">·</span>
            )}
            <button type="button" className="activity-graph__head" onClick={() => setSelected(node.id === selected ? undefined : node.id)}>
              <span className="activity-graph__status">{activityStatusLabel(node.status, locale)}</span>
              <span className="activity-graph__title">{node.title}</span>
              <span className="activity-graph__type">{labels.nodeTypes[node.type] ?? node.type}</span>
              {node.executor && <span className="activity-graph__executor">{node.executor}</span>}
              {kids.length > 0 && <span className="activity-graph__branches">{kids.length}</span>}
            </button>
          </div>
          {kids.length > 0 && !isCollapsed && (
            <ul className="activity-graph__children">{renderRows(kids, depth + 1, nextPath)}</ul>
          )}
        </li>
      );
    });

  return (
    <div className="activity-graph">
      <div className="activity-graph__title">
        {labels.title} · {labels.nodes}: {graph.nodes.length}
      </div>
      {graph.nodes.length === 0 ? (
        <div className="activity-graph__empty">{labels.empty}</div>
      ) : (
        <ul className="activity-graph__tree">{renderRows(roots, 0, new Set())}</ul>
      )}
      {selectedNode && (
        <div className="activity-graph__details">
          <div className="activity-graph__details-title">
            {selectedNode.title} · {activityStatusLabel(selectedNode.status, locale)}
          </div>
          {selectedNode.description && <p className="activity-graph__description">{selectedNode.description}</p>}
          <div className="activity-graph__meta">
            <span>{formatRange(selectedNode, locale)}</span>
            {selectedNode.executor && (
              <span>
                {labels.executor}: {selectedNode.executor}
              </span>
            )}
            {selectedNode.edges && selectedNode.edges.length > 0 && (
              <span>
                {labels.dependencies}: {selectedNode.edges.join(", ")}
              </span>
            )}
          </div>
          {selectedNode.result && (
            <p className="activity-graph__result">
              {labels.result}: {selectedNode.result}
            </p>
          )}
          {selectedNode.artifacts && selectedNode.artifacts.length > 0 && (
            <div className="activity-graph__artifacts">
              {labels.artifacts}: {selectedNode.artifacts.join(", ")}
            </div>
          )}
          {selectedNode.event_id && onOpenEvent && (
            <button type="button" className="activity-graph__event" onClick={() => onOpenEvent(selectedNode.event_id!)}>
              {labels.openEvent}
            </button>
          )}
        </div>
      )}
    </div>
  );
}
