/**
 * Общая модель ошибок клиентов (docs/web-desktop-parity.md §5 «Error Model»,
 * §8.4 «Повторные запросы и устаревшие команды безопасно обрабатываются
 * сервером»): типизированные коды + локализуемые сообщения — ОДИН источник
 * для web и desktop.
 *
 * Серверные конверты ошибок, которые понимает парсер:
 *   {"error": "stale_request: …", "code": "stale_request", "state": "decided"}
 *   {"code": "payload_mismatch", "message": "…"}   (desktopAPIError)
 *   {"error": "просто текст"}                       (writeError без кода)
 * Код также выводится из HTTP-статуса, когда тело кода не несёт.
 */

export type ClientErrorCode =
  | "stale_request"
  | "unauthorized"
  | "forbidden"
  | "not_found"
  | "validation"
  | "payload_mismatch"
  | "conflict"
  | "server_error"
  | "network_error"
  | "timeout"
  | "unknown";

export interface ClientErrorModel {
  code: ClientErrorCode;
  /** HTTP-статус ответа; отсутствует для сетевых сбоев. */
  status?: number;
  /** Деталь сервера (как дана) — слой диагностики, не заголовок UI. */
  message: string;
  /** Текущее состояние сущности, если сервер его прислал (state HITL и т.п.). */
  state?: string;
  /** Исходный код сервера, если он не из общего словаря. */
  rawCode?: string;
  /** Операцию можно безопасно повторить (сеть/сервер временно недоступны). */
  retryable: boolean;
}

export const ERROR_CODE_LABELS: Record<ClientErrorCode, LocalizedLabel> = {
  stale_request: { ru: "Запрос устарел и больше не действует", en: "This request is stale and no longer applies" },
  unauthorized: { ru: "Нет доступа: требуется вход", en: "Unauthorized — sign in required" },
  forbidden: { ru: "Недостаточно прав для операции", en: "Not allowed to perform this operation" },
  not_found: { ru: "Сущность не найдена", en: "Not found" },
  validation: { ru: "Некорректные данные запроса", en: "Invalid request" },
  payload_mismatch: { ru: "Содержимое запроса изменилось", en: "Request payload mismatch" },
  conflict: { ru: "Конфликт состояния", en: "State conflict" },
  server_error: { ru: "Ошибка сервера", en: "Server error" },
  network_error: { ru: "Сеть недоступна", en: "Network unreachable" },
  timeout: { ru: "Превышено время ожидания", en: "Timed out" },
  unknown: { ru: "Неизвестная ошибка", en: "Unknown error" },
};

type LocalizedLabel = { ru: string; en: string };

/** Коды из словаря сервера (префикс desktopAPIError / поле code). */
const KNOWN_CODES: ReadonlySet<string> = new Set<string>([
  "stale_request",
  "unauthorized",
  "forbidden",
  "not_found",
  "validation",
  "invalid",
  "payload_mismatch",
  "conflict",
  "server_error",
  "network_error",
  "timeout",
  "temporal_unavailable",
  "internal",
]);

function codeFromStatus(status: number): ClientErrorCode {
  switch (status) {
    case 401:
      return "unauthorized";
    case 403:
      return "forbidden";
    case 404:
      return "not_found";
    case 408:
      return "timeout";
    case 409:
      return "conflict";
    case 410:
      // Gone — команда/запрос устарел и не будет применена.
      return "stale_request";
    case 422:
      return "validation";
    default:
      return status >= 500 ? "server_error" : "unknown";
  }
}

function normalizeCode(raw: string, status: number): { code: ClientErrorCode; rawCode?: string } {
  const value = raw.trim().toLowerCase();
  if (!value) return { code: codeFromStatus(status) };
  if (value === "invalid") return { code: "validation", rawCode: raw };
  if (value === "internal") return { code: "server_error", rawCode: raw };
  if (value === "temporal_unavailable") return { code: "server_error", rawCode: raw };
  if ((KNOWN_CODES as ReadonlySet<string>).has(value)) {
    return { code: value as ClientErrorCode };
  }
  return { code: codeFromStatus(status), rawCode: raw };
}

function model(status: number | undefined, code: ClientErrorCode, message: string, state?: string, rawCode?: string): ClientErrorModel {
  return {
    code,
    status,
    message: message || ERROR_CODE_LABELS[code].en,
    state,
    rawCode,
    retryable: code === "network_error" || code === "timeout" || code === "server_error",
  };
}

/**
 * Разбор тела ошибки сервера в типизированную модель. `body` — сырой текст
 * ответа или уже разобранный JSON-объект. Распознаётся и код-префикс
 * (`"stale_request: …"`), и поле code.
 */
export function parseErrorBody(status: number, body: unknown): ClientErrorModel {
  let parsed: Record<string, unknown> | null = null;
  if (typeof body === "string") {
    const text = body.trim();
    if (text.startsWith("{")) {
      try {
        const value: unknown = JSON.parse(text);
        if (value && typeof value === "object") parsed = value as Record<string, unknown>;
      } catch {
        parsed = null;
      }
    }
    if (!parsed) return parsePlainMessage(status, text);
  } else if (body && typeof body === "object") {
    parsed = body as Record<string, unknown>;
  }

  const envelope = parsed ?? {};
  const errorText = typeof envelope.error === "string" ? envelope.error : "";
  const messageText = typeof envelope.message === "string" ? envelope.message : "";
  const rawCodeField = typeof envelope.code === "string" ? envelope.code.trim() : "";
  let message = errorText || messageText;
  let rawCode = rawCodeField;
  if (!rawCode && message.includes(":")) {
    const prefix = message.slice(0, message.indexOf(":")).trim().toLowerCase();
    if ((KNOWN_CODES as ReadonlySet<string>).has(prefix)) {
      rawCode = message.slice(0, message.indexOf(":")).trim();
    }
  }
  // Код-префикс («stale_request: …») — служебная часть; сообщение без него.
  if (rawCode && message.toLowerCase().startsWith(rawCode.toLowerCase() + ":")) {
    message = message.slice(rawCode.length + 1).trim();
  }
  const normalized = normalizeCode(rawCode, status);
  const state = typeof envelope.state === "string" ? envelope.state : undefined;
  return model(status, normalized.code, message, state, normalized.rawCode);
}

function parsePlainMessage(status: number, text: string): ClientErrorModel {
  let message = text;
  let rawCode = "";
  if (message.includes(":")) {
    const prefix = message.slice(0, message.indexOf(":")).trim().toLowerCase();
    if ((KNOWN_CODES as ReadonlySet<string>).has(prefix)) {
      rawCode = message.slice(0, message.indexOf(":")).trim();
      message = message.slice(message.indexOf(":") + 1).trim();
    }
  }
  const normalized = normalizeCode(rawCode, status);
  return model(status, normalized.code, message, undefined, normalized.rawCode);
}

/** Разбор (status, сырой текст ответа) — типичная пара из fetch. */
export function parseErrorResponse(status: number, rawBody: string): ClientErrorModel {
  return parseErrorBody(status, rawBody);
}

/**
 * Сетевой сбой fetch (кроме 4xx/5xx ответов сервера): сеть недоступна или
 * время ожидания истекло. Операцию можно повторить, состояние неизвестно —
 * §5.3: это НЕ ошибка операции и НЕ остановка Run.
 */
export function clientErrorFromException(failure: unknown): ClientErrorModel {
  const name = failure instanceof Error ? failure.name : "";
  const message = failure instanceof Error ? failure.message : String(failure);
  if (name === "TimeoutError" || name === "AbortError" || /timeout/i.test(message)) {
    return model(undefined, "timeout", message);
  }
  return model(undefined, "network_error", message);
}

export function errorLabel(code: ClientErrorCode | string, locale: string): string {
  const entry = ERROR_CODE_LABELS[code as ClientErrorCode] ?? ERROR_CODE_LABELS.unknown;
  return entry[(locale === "ru" ? "ru" : "en") as "ru" | "en"];
}

/**
 * Локализованное сообщение об ошибке для UI: общий заголовок по коду +
 * серверная деталь (та же схема, что у переводимых сообщений приложений).
 */
export function describeError(error: ClientErrorModel, locale: string): string {
  const headline = errorLabel(error.code, locale);
  const detail = (error.message || "").trim();
  if (!detail || detail === headline) return headline;
  return `${headline}: ${detail}`;
}

/** Устаревшая команда/запрос (§4.4 H-07): не применять, объяснить, обновить состояние. */
export function isStaleRequest(error: ClientErrorModel): boolean {
  return error.code === "stale_request";
}
