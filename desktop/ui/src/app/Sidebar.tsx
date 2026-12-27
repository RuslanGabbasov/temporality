/** Боковая навигация: основные разделы и дополнительные поверхности (§19). */

import { useEffect, useRef, useState } from "react";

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
  /**
   * Открыт ли список сессий (§6.3): «Не использовать отдельный переключатель
   * сессий поверх уже существующего списка сессий, если это создаёт
   * дублирование». На главной странице список и так перед глазами, поэтому
   * переключатель там не показывается.
   */
  sessionsListVisible?: boolean;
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
  sessionsListVisible = false,
  pendingDecisions = 0,
  activeAgents,
  newInboxItems = 0,
  connection,
  onOpenQuickPanel,
  onSyncNow,
  syncing,
}: SidebarProps) {
  const { t } = useLocale();
  const [moreOpen, setMoreOpen] = useState(false);
  const moreRef = useRef<HTMLDivElement | null>(null);
  const main = ROUTES.filter((r) => r.kind === "main");
  // Вторичные поверхности (§6.2) больше не занимают постоянную навигацию:
  // ТЗ §6.1 прямо запрещает «размещать в основном Sidebar все существующие
  // функциональные разделы». Они открываются дополнительным меню (оно
  // перечислено в §6.2), командной палитрой и поиском — ничего не удалено.
  // Настройки §6.1 разрешает держать в нижней области — они там и живут.
  const secondary = ROUTES.filter((r) => r.kind === "secondary" && r.id !== "settings");

  useEffect(() => {
    if (!moreOpen) return;
    const onDown = (event: MouseEvent) => {
      if (moreRef.current !== null && !moreRef.current.contains(event.target as Node)) setMoreOpen(false);
    };
    const onKey = (event: KeyboardEvent) => {
      if (event.key === "Escape") setMoreOpen(false);
    };
    document.addEventListener("mousedown", onDown);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDown);
      document.removeEventListener("keydown", onKey);
    };
  }, [moreOpen]);

  const badge = (id: RouteId): string | null => {
    if (id === "activity" && pendingDecisions > 0) return String(pendingDecisions);
    if (id === "inbox" && newInboxItems > 0) return String(newInboxItems);
    if (id === "agents" && activeAgents !== undefined && activeAgents > 0) return String(activeAgents);
    return null;
  };

  // Счётчик на кнопке дополнительного меню (§2.4, §12.3): то, что раньше
  // висело бейджами на постоянно видимых пунктах, теперь собрано в одном
  // месте — спрятав разделы, мы не потеряли сигналы о новой работе.
  const moreBadge = newInboxItems > 0 ? String(newInboxItems) : null;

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
          главный способ сменить контекст (§2.1). На главной странице список
          сессий и так перед глазами, поэтому там переключатель не показывается
          (§6.3: не дублировать список сессий отдельным переключателем). */}
      {!sessionsListVisible && <SessionSwitcher onOpenSession={onOpenSession} />}
      <ProjectSwitcher projects={projects} />
      <div className="sidebar-group">{main.map((r) => renderItem(r.id, t(r.titleKey), r.shortcut))}</div>

      {/* Дополнительное меню (§6.2): каталоги, контроль исполнения, среды,
          календарь и прочее открываются отсюда, из командной палитры (⌘K) и из
          контекста работы. Постоянная навигация сведена к сессиям, центру
          активности и поиску (§6.1). */}
      <div className="sidebar-more" ref={moreRef}>
        <button
          type="button"
          className={cx("nav-item", moreOpen && "nav-item--active")}
          aria-expanded={moreOpen}
          aria-haspopup="menu"
          onClick={() => setMoreOpen((open) => !open)}
        >
          <span className="nav-item-title">{t("nav.more")}</span>
          {moreBadge !== null && <span className="nav-badge">{moreBadge}</span>}
          <span className="nav-shortcut" aria-hidden="true">
            {moreOpen ? "▴" : "▾"}
          </span>
        </button>
        {moreOpen && (
          <div className="sidebar-more__menu" role="menu" aria-label={t("nav.more")}>
            {secondary.map((r) => (
              <button
                key={r.id}
                type="button"
                role="menuitem"
                className={cx("sidebar-more__item", active === r.id && "sidebar-more__item--active")}
                aria-current={active === r.id ? "page" : undefined}
                onClick={() => {
                  setMoreOpen(false);
                  onNavigate(r.id);
                }}
              >
                <span className="nav-item-title">{t(r.titleKey)}</span>
                {badge(r.id) !== null && <span className="nav-badge">{badge(r.id)}</span>}
              </button>
            ))}
          </div>
        )}
      </div>

      <div className="sidebar-footer">
        {/* Настройки — нижняя область (§6.1 прямо это разрешает): они нужны
           редко, но должны быть предсказуемо на одном месте. */}
        {renderItem("settings", t("nav.settings"))}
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
