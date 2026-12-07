/**
 * Логика Settings: состояние формы, настройки уведомлений (§13),
 * правила показа нативных уведомлений. Чистые функции — тестируются без DOM.
 */

import type {
  AppSettings,
  Notification,
  NotificationClass,
  NotificationSettings,
} from "../../api/types";

export const defaultNotificationSettings: NotificationSettings = {
  do_not_disturb: false,
  min_native_class: "informational",
  per_origin: [],
};

// --- Server URL (http/https → ws/wss) ----------------------------------------

export type ServerScheme = "http" | "https";
export type EventsScheme = "ws" | "wss";

export interface ServerUrlInfo {
  /** Нормализованный адрес без завершающих '/'; undefined — адрес по умолчанию. */
  url?: string;
  scheme: ServerScheme;
  /** WS-схема канала событий: https → wss. */
  eventsScheme: EventsScheme;
}

/**
 * Нормализация Server URL: только `http://`/`https://`, без завершающих '/';
 * https включает TLS и wss-канал событий. Пустое значение — адрес по умолчанию,
 * всё остальное — ошибка (`null`).
 */
export function normalizeServerUrl(raw: string | undefined): ServerUrlInfo | null {
  const trimmed = raw?.trim() ?? "";
  if (trimmed === "") {
    return { url: undefined, scheme: "http", eventsScheme: "ws" };
  }
  let parsed: URL;
  try {
    // Адрес без схемы («host:3000») — предполагаем http://.
    parsed = new URL(trimmed.includes("://") ? trimmed : `http://${trimmed}`);
  } catch {
    return null;
  }
  const scheme: ServerScheme | null =
    parsed.protocol === "https:" ? "https" : parsed.protocol === "http:" ? "http" : null;
  if (scheme === null || parsed.host === "") return null;
  const path = parsed.pathname.replace(/\/+$/, "");
  return {
    url: `${scheme}://${parsed.host}${path}`,
    scheme,
    eventsScheme: scheme === "https" ? "wss" : "ws",
  };
}

/** Классы по возрастанию значимости (§13.2); runtime — уровень «прогресса» исполнения. */
export const NOTIFICATION_CLASS_ORDER: NotificationClass[] = [
  "informational",
  "progress",
  "runtime",
  "success",
  "attention",
  "critical",
];

export function notificationClassRank(value: NotificationClass): number {
  const index = NOTIFICATION_CLASS_ORDER.indexOf(value);
  return index === -1 ? NOTIFICATION_CLASS_ORDER.length - 1 : index;
}

/**
 * Покажется ли уведомление нативно при текущих настройках:
 * DND пропускает только critical/urgent; per-origin переопределения
 * отключают источник; min_native_class отсекает нижние классы.
 */
export function shouldNotify(notification: Notification, settings: NotificationSettings): boolean {
  if (settings.do_not_disturb && notification.class !== "critical" && notification.priority !== "urgent") {
    return false;
  }
  const override = settings.per_origin.find(([origin]) => origin === notification.origin);
  if (override !== undefined && !override[1]) return false;
  return notificationClassRank(notification.class) >= notificationClassRank(settings.min_native_class);
}

// --- Состояние формы --------------------------------------------------------

export interface SettingsState {
  settings: AppSettings;
  notifications: NotificationSettings;
  loading: boolean;
  saving: boolean;
  dirty: boolean;
  error?: string;
  /** Последнее успешное сохранение (ISO) — для обратной связи. */
  savedAt?: string;
}

export type SettingsAction =
  | { type: "load"; settings: AppSettings; notifications: NotificationSettings }
  | { type: "load_error"; error: string }
  | { type: "set_theme"; theme: AppSettings["theme"] }
  | { type: "set_language"; value: AppSettings["language"] }
  | { type: "set_server_url"; url: string }
  | { type: "set_server_profile"; profileId: string }
  | { type: "set_launch_at_login"; value: boolean }
  | { type: "set_dnd"; value: boolean }
  | { type: "set_min_class"; value: NotificationClass }
  | { type: "toggle_origin"; origin: string; enabled: boolean }
  | { type: "save_started" }
  | { type: "save_finished"; at: string }
  | { type: "save_failed"; error: string };

export const initialSettingsState: SettingsState = {
  settings: {
    theme: "system",
    do_not_disturb: false,
    launch_at_login: true,
  },
  notifications: defaultNotificationSettings,
  loading: true,
  saving: false,
  dirty: false,
};

export function settingsReducer(state: SettingsState, action: SettingsAction): SettingsState {
  switch (action.type) {
    case "load":
      return {
        ...state,
        settings: action.settings,
        notifications: action.notifications,
        loading: false,
        dirty: false,
        error: undefined,
      };
    case "load_error":
      return { ...state, loading: false, error: action.error };
    case "set_theme":
      return { ...state, settings: { ...state.settings, theme: action.theme }, dirty: true };
    case "set_language":
      return { ...state, settings: { ...state.settings, language: action.value }, dirty: true };
    case "set_server_url":
      return {
        ...state,
        settings: { ...state.settings, server_url: action.url.trim() || undefined },
        dirty: true,
      };
    case "set_server_profile":
      return {
        ...state,
        settings: { ...state.settings, server_profile_id: action.profileId || undefined },
        dirty: true,
      };
    case "set_launch_at_login":
      return { ...state, settings: { ...state.settings, launch_at_login: action.value }, dirty: true };
    case "set_dnd":
      return {
        ...state,
        settings: { ...state.settings, do_not_disturb: action.value },
        notifications: { ...state.notifications, do_not_disturb: action.value },
        dirty: true,
      };
    case "set_min_class":
      return {
        ...state,
        notifications: { ...state.notifications, min_native_class: action.value },
        dirty: true,
      };
    case "toggle_origin": {
      const rest = state.notifications.per_origin.filter(([origin]) => origin !== action.origin);
      return {
        ...state,
        notifications: {
          ...state.notifications,
          per_origin: [...rest, [action.origin, action.enabled]],
        },
        dirty: true,
      };
    }
    case "save_started":
      return { ...state, saving: true, error: undefined };
    case "save_finished":
      return { ...state, saving: false, dirty: false, savedAt: action.at };
    case "save_failed":
      return { ...state, saving: false, error: action.error };
    default:
      return state;
  }
}

/** Известные источники уведомлений для per-origin настроек. */
export function knownOrigins(observed: Array<string | undefined>, configured: [string, boolean][]): string[] {
  const set = new Set<string>(configured.map(([origin]) => origin));
  for (const origin of observed) {
    if (origin !== undefined && origin.length > 0) set.add(origin);
  }
  return [...set].sort();
}
