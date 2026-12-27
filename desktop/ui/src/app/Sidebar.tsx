/** Боковая навигация: основные разделы и дополнительные поверхности (§19). */

import type { Project, WorkSession } from "../api/types";
import type { ConnectionView } from "./connection";
import type { RouteId } from "./routes";
import { ROUTES } from "./routes";
import { Badge, Button, Tooltip, cx } from "../design";
import type { MessageKey, MessageVars } from "../i18n";
import { tPlural, useLocale } from "../i18n";
import { ProjectSwitcher } from "./ProjectSwitcher";
import { SessionSwitcher } from "./SessionSwitcher";

/** Что означает число рядом с индикатором: очередь или отказ сервера. */
function connectionHint(view: ConnectionView, translate: (key: MessageKey, vars?: MessageVars) => string): string {
  if (view.rejectedMutations > 0) {
    return translate("connection.syncRejectedHint", { error: view.syncError ?? "—" });
  }
  if (view.queuedMutations > 0) {
    return translate("connection.syncPendingHint");
  }
  return translate("sidebar.protocol", { version: view.protocolVersion });
}

export interface SidebarProps {
  active: RouteId;
  onNavigate: (id: RouteId) => void;
  /** Проекты для переключателя текущего проекта (§5.5). */
  projects?: Project[];
  /** Открыть сессию из переключателя (§2.1 — сессия как контекст работы). */
  onOpenSession?: (session: WorkSession) => void;
  /** Счётчик ожидающих решений (§13.3). */
  pendingDecisions?: number;
  activeAgents?: number;
  /** Новые элементы Inbox. */
  newInboxItems?: number;
  /** Состояние подключения — индикатор offline (§16.3). */
  connection?: ConnectionView;
  onOpenQuickPanel?: () => void;
  /** Ручной разбор offline-очереди (§16.3): «Синхронизировать». */
  onSyncNow?: () => void;
  syncing?: boolean;
}

export function Sidebar({
  active,
  onNavigate,
  projects = [],
  onOpenSession,
  pendingDecisions = 0,
  activeAgents,
  newInboxItems = 0,
  connection,
  onOpenQuickPanel,
  onSyncNow,
  syncing,
}: SidebarProps) {
  const { t } = useLocale();
  const main = ROUTES.filter((r) => r.kind === "main");
  const secondary = ROUTES.filter((r) => r.kind === "secondary");

  const badge = (id: RouteId): string | null => {
    if (id === "activity" && pendingDecisions > 0) return String(pendingDecisions);
    if (id === "inbox" && newInboxItems > 0) return String(newInboxItems);
    if (id === "agents" && activeAgents !== undefined && activeAgents > 0) return String(activeAgents);
    return null;
  };

  const renderItem = (id: RouteId, title: string, shortcut?: string) => {
    const b = badge(id);
    return (
      <button
        key={id}
        type="button"
        className={cx("nav-item", active === id && "nav-item--active")}
        aria-current={active === id ? "page" : undefined}
        onClick={() => onNavigate(id)}
      >
        <span className="nav-item-title">{title}</span>
        {b !== null && <span className="nav-badge">{b}</span>}
        {b === null && shortcut !== undefined && <span className="nav-shortcut">{shortcut}</span>}
      </button>
    );
  };

  return (
    <nav className="sidebar">
      <div className="sidebar-brand">Temporality</div>
      {/* Сессия — ключевой элемент рабочего места: она над проектом, потому что
          человек мыслит работой, а не структурой. Переключение сессий —
          главный способ сменить контекст (§2.1). */}
      <SessionSwitcher onOpenSession={onOpenSession} />
      <ProjectSwitcher projects={projects} />
      <div className="sidebar-group">{main.map((r) => renderItem(r.id, t(r.titleKey), r.shortcut))}</div>
      <div className="sidebar-separator" />
      <div className="sidebar-group">{secondary.map((r) => renderItem(r.id, t(r.titleKey)))}</div>

      <div className="sidebar-footer">
        {onOpenQuickPanel !== undefined && (
          <Button block size="sm" variant="secondary" onClick={onOpenQuickPanel}>
            {t("quick.panelName")}
            <kbd className="nav-kbd">⌘K</kbd>
          </Button>
        )}
        {connection !== undefined && (
          <Tooltip label={connectionHint(connection, t)} placement="top">
            <div className={cx("connection-indicator", `connection-indicator--${connection.tone}`)}>
              <span className="connection-dot" aria-hidden="true" />
              <span className="connection-label">{connection.label}</span>
            </div>
          </Tooltip>
        )}
        {/* Число «ожидает синхронизации» обязано быть понятным и
            управляемым: что это за изменения и как отправить их сейчас. */}
        {connection !== undefined && (connection.queuedMutations > 0 || connection.rejectedMutations > 0) && (
          <div className="connection-sync">
            <span className="connection-note">{connectionHint(connection, t)}</span>
            <Button block size="sm" variant="secondary" onClick={() => void onSyncNow?.()} disabled={syncing === true}>
              {syncing === true ? t("connection.syncRunning") : t("connection.syncNow")}
            </Button>
          </div>
        )}
        {connection !== undefined && connection.phase === "offline" && (
          <div className="connection-note">
            {t("sidebar.offlineNote")}
          </div>
        )}
        {(pendingDecisions > 0 || (activeAgents ?? 0) > 0) && (
          <div className="sidebar-status">
            {activeAgents !== undefined && activeAgents > 0 && (
              <Badge tone="info" dot>
                {tPlural("sidebar.agentsRunning", activeAgents)}
              </Badge>
            )}
            {pendingDecisions > 0 && (
              <Badge tone="warning" dot>
                {tPlural("sidebar.decisionsWaiting", pendingDecisions)}
              </Badge>
            )}
          </div>
        )}
      </div>
    </nav>
  );
}
