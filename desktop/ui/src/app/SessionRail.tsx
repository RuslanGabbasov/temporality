/**
 * Рейка рабочих сессий (§5.1 ТЗ next-ux-refactoring2).
 *
 * «Разработчик должен быстро: увидеть свои рабочие сессии; понять, где есть
 * работа, требующая его участия; открыть нужную сессию; создать новую;
 * переключиться между ними; найти сессию по названию или связанному Work Item».
 *
 * Поэтому рейка — не каталог карточек со статусами, а компактный список:
 * точка состояния, название, предмет работы и один сигнал справа — работают ли
 * там агенты или ждут ли решения (§5.1 «Не показывай технические счётчики,
 * если они не помогают принять решение»).
 */

import { useMemo, useState } from "react";

import type { WorkSession } from "../api/types";
import { Badge, Icon, Input, cx } from "../design";
import { useLocale } from "../i18n";
import type { ConnectionView } from "./connection";

/**
 * Табы рейки — области приложения, между которыми переключается человек.
 * Ровно одна активна в любой момент: клик по табу переключает, клик по уже
 * активному ничего не делает (это табы, а не toggle-кнопки и не модальные
 * панели — «закрыть» у области нет, из неё только переключаются).
 */
export type RailArea = "workspace" | "attention" | "runs";

export interface SessionRailProps {
  sessions: WorkSession[];
  loading: boolean;
  activeSessionId?: string;
  /** Сколько событий ждут человека — одна цифра на всю очередь (§5.3). */
  attentionCount: number;
  /** Активный таб рейки: подсвечивается ровно один. */
  area: RailArea;
  /** Сколько запусков агентов идёт прямо сейчас: работа, за которой следят. */
  runningCount: number;
  connection: ConnectionView;
  creating: boolean;
  onOpenSession: (sessionId: string) => void;
  onCreateSession: (title?: string) => void;
  /** Удалить сессию: спрашиваем подтверждение, действие необратимо. */
  onDeleteSession: (session: WorkSession) => void;
  /** Переключить таб: рабочее место, центр внимания или работа агентов. */
  onSelectArea: (area: RailArea) => void;
  onOpenSettings: () => void;
}

/** Сессия считается активной, если в ней есть живая работа или свежая активность. */
const RECENT_MS = 3 * 24 * 60 * 60 * 1000;

function lastActivity(session: WorkSession): number {
  const raw = session.last_activity_at ?? session.updated_at ?? session.created_at;
  const parsed = Date.parse(raw ?? "");
  return Number.isNaN(parsed) ? 0 : parsed;
}

export function SessionRail({
  sessions,
  loading,
  activeSessionId,
  attentionCount,
  area,
  runningCount,
  connection,
  creating,
  onOpenSession,
  onCreateSession,
  onDeleteSession,
  onSelectArea,
  onOpenSettings,
}: SessionRailProps) {
  const { t } = useLocale();
  const [query, setQuery] = useState("");

  const visible = useMemo(() => {
    const needle = query.trim().toLowerCase();
    if (needle === "") return sessions;
    // Поиск по названию и предмету работы (§5.1 «найти сессию по названию или
    // связанному Work Item»).
    return sessions.filter((session) =>
      [session.title, session.description, session.last_change_summary]
        .some((field) => (field ?? "").toLowerCase().includes(needle)),
    );
  }, [sessions, query]);

  const { active, recent } = useMemo(() => {
    const threshold = Date.now() - RECENT_MS;
    const sorted = [...visible].sort((a, b) => lastActivity(b) - lastActivity(a));
    return {
      active: sorted.filter((session) => session.id === activeSessionId || lastActivity(session) >= threshold),
      recent: sorted.filter((session) => session.id !== activeSessionId && lastActivity(session) < threshold),
    };
  }, [visible, activeSessionId]);

  // Строка сессии — таб рабочего места: подсвечена как активный таб только
  // когда открыта именно она. В центре внимания / работе агентов активна
  // кнопка области, а текущая сессия остаётся видна живой точкой — два
  // «активных» таба одновременно вводят в заблуждение.
  const workspaceShown = area === "workspace";

  const renderSession = (session: WorkSession, muted: boolean) => (
    // Строка сессии — не одна кнопка: внутри ещё действие удаления, а вложенные
    // кнопки в разметке недопустимы.
    <div
      key={session.id}
      className={cx(
        "rail__session-row",
        workspaceShown && session.id === activeSessionId && "rail__session-row--active",
        muted && "rail__session-row--muted",
      )}
    >
      <button
        type="button"
        className="rail__session"
        aria-current={workspaceShown && session.id === activeSessionId ? "true" : undefined}
        onClick={() => onOpenSession(session.id)}
      >
        <span className={cx("rail__dot", session.id === activeSessionId && "rail__dot--live")} aria-hidden="true" />
        <span className="rail__session-body">
          <span className="rail__session-title">{session.title}</span>
          {(session.description ?? "") !== "" && (
            <span className="rail__session-subject">{session.description}</span>
          )}
        </span>
      </button>
      <button
        type="button"
        className="rail__session-delete"
        title={t("session.delete")}
        aria-label={t("session.deleteNamed", { name: session.title })}
        onClick={(event) => {
          event.stopPropagation();
          onDeleteSession(session);
        }}
      >
        <Icon name="close" size={14} />
      </button>
    </div>
  );

  return (
    <nav className="rail" aria-label={t("rail.label")}>
      {/* Названия приложения здесь нет намеренно: его несут заголовок окна и
          док, а пустая строка «Temporality» в углу не сообщает ничего и
          отнимает место у работы (§2.3 не усложнять ради демонстрации). */}
      <div className="rail__search">
        <Input
          value={query}
          onValueChange={setQuery}
          placeholder={t("rail.searchPlaceholder")}
          aria-label={t("rail.searchLabel")}
        />
      </div>

      <button
        type="button"
        className="rail__create"
        disabled={creating}
        onClick={() => onCreateSession(query.trim() === "" ? undefined : query.trim())}
      >
        <Icon name="plus" size={15} /> {t("rail.newSession")}
      </button>

      <div className="rail__list">
        {loading && <p className="rail__hint">{t("rail.loading")}</p>}
        {!loading && visible.length === 0 && (
          <p className="rail__hint">{query.trim() === "" ? t("rail.empty") : t("rail.searchEmpty")}</p>
        )}
        {active.length > 0 && (
          <>
            <h2 className="rail__group">{t("rail.activeGroup")}</h2>
            {active.map((session) => renderSession(session, false))}
          </>
        )}
        {recent.length > 0 && (
          <>
            <h2 className="rail__group">{t("rail.recentGroup")}</h2>
            {recent.map((session) => renderSession(session, true))}
          </>
        )}
      </div>

      <div className="rail__footer">
        {/* Очередь внимания — таб, а не раздел: цифра появляется только когда
            действительно есть, что разобрать. Клик по активному табу ничего не
            делает — переключаются на другой таб (сессию или другую область). */}
        <button
          type="button"
          className={cx("rail__action", area === "attention" && "rail__action--active", attentionCount > 0 && "rail__action--attention")}
          onClick={() => onSelectArea("attention")}
          aria-current={area === "attention" ? "true" : undefined}
        >
          <span className={cx("rail__dot", attentionCount > 0 && "rail__dot--attention")} aria-hidden="true" />
          <span className="rail__action-title">{t("rail.attention")}</span>
          {attentionCount > 0 && <Badge tone="warning">{attentionCount}</Badge>}
        </button>
        {/* Работа агентов — все запуски пользователя с трассой. Без этой точки
            входа трасса фонового рана была недоступна нигде в клиенте. */}
        <button
          type="button"
          className={cx("rail__action", area === "runs" && "rail__action--active", runningCount > 0 && "rail__action--attention")}
          onClick={() => onSelectArea("runs")}
          aria-current={area === "runs" ? "true" : undefined}
        >
          <span className={cx("rail__dot", runningCount > 0 && "rail__dot--live")} aria-hidden="true" />
          <span className="rail__action-title">{t("rail.runs")}</span>
          {runningCount > 0 && <Badge tone="accent">{runningCount}</Badge>}
        </button>
        <button type="button" className="rail__action" onClick={onOpenSettings}>
          <Icon name="settings" size={15} className="rail__action-icon" />
          <span className="rail__action-title">{t("rail.settings")}</span>
          <span className={cx("rail__dot", `rail__dot--${connection.tone}`)} title={connection.label} aria-hidden="true" />
        </button>
      </div>
    </nav>
  );
}
