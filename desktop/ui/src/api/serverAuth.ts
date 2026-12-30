/**
 * Подключение и вход на сервер (§9.2 ТЗ next-ux-refactoring2).
 *
 * Вход — это то, без чего рабочее место не работает вовсе: сессии, диалоги и
 * очередь внимания живут на сервере. Транспорт собран здесь, а не разбросан по
 * компоненту, чтобы форма входа оставалась простой и проверяемой.
 *
 * Пароль и токен не сохраняются нигде в интерфейсе: пароль сразу уходит в
 * `login_server` и стирается из состояния, токен — в защищённое хранилище
 * машины (§17.1), обратно не читается и на экран не выводится.
 */

import { getDesktopClient } from "./client";
import { updateAppSettings } from "./settings";

export interface ServerAuthStatus {
  base_url: string;
  /** unconfigured | unauthenticated | authenticated */
  auth_state: string;
  user_id?: string;
}

export interface LoginResult {
  token: string;
  user_id: string;
  subject: string;
}

export interface ServerPing {
  protocol_version: string;
  server_time?: string;
}

/** Что известно о входе прямо сейчас. */
export async function loadAuthStatus(): Promise<ServerAuthStatus | null> {
  try {
    return await getDesktopClient().invoke<ServerAuthStatus>("get_server_auth");
  } catch {
    return null;
  }
}

/**
 * Вход по логину и паролю.
 *
 * Адрес сервера фиксируется ДО входа: иначе команда возьмёт ранее сохранённый
 * адрес и уйдёт не туда, куда человек только что его исправил.
 */
export async function signIn(input: {
  serverUrl: string;
  login: string;
  password: string;
}): Promise<LoginResult> {
  await updateAppSettings({ server_url: input.serverUrl });
  return getDesktopClient().invoke<LoginResult>("login_server", {
    login: input.login,
    password: input.password,
  });
}

/** Вход по готовому токену: OIDC или выданный вручную (§17.1). */
export async function signInWithToken(token: string): Promise<ServerAuthStatus> {
  return getDesktopClient().invoke<ServerAuthStatus>("set_server_token", { token });
}

/** Проверка связи: версия протокола и время сервера. */
export async function pingServer(): Promise<ServerPing> {
  return getDesktopClient().invoke<ServerPing>("ping_server");
}

/** Ручной разбор offline-очереди: «отправить сейчас», не дожидаясь тика. */
export async function syncState(): Promise<void> {
  await getDesktopClient().invoke("sync_state");
}

/**
 * Адрес сервера в пригодном виде. Возвращает null, если адрес явно неверен —
 * тогда форма говорит об этом, а не молча сохраняет мусор.
 */
export function normalizeServerUrl(raw: string): string | null {
  const value = raw.trim();
  if (value === "") return null;
  let url: URL;
  try {
    url = new URL(value);
  } catch {
    return null;
  }
  if (url.protocol !== "http:" && url.protocol !== "https:") return null;
  return url.toString().replace(/\/$/, "");
}

/**
 * Почему вход не удался — человеческим языком.
 *
 * Сервер отвечает одинаковым 401 на все причины (защита от перебора), поэтому
 * подсказка перечисляет возможные, а не угадывает одну.
 */
export function explainLoginError(message: string): "credentials" | "other" {
  return /401|unauthorized|invalid login/i.test(message) ? "credentials" : "other";
}
