/**
 * Транспортный слой UI: единый API доступа к Rust Core (invoke + события).
 * UI не обращается к системным API напрямую (§11.3 ТЗ).
 *
 * Реализации:
 * - `TauriDesktopClient` — команды и события Tauri;
 * - `MockDesktopClient` — разработка и тесты UI без Rust-обёртки.
 */

import type { ClientMessage, ServerMessage } from "./types";
import { MockDesktopClient } from "./mock";

export type EventHandler = (msg: ServerMessage) => void;

export interface DesktopClient {
  /** Выполнить команду Rust Core (tauri::command). */
  invoke<T>(cmd: string, args?: Record<string, unknown>): Promise<T>;
  /** Подписка на серверные события и поток исполнения. Возвращает отписку. */
  subscribe(handler: EventHandler): () => void;
  /**
   * Подписка на применение снимка состояния (§16.3): bootstrap-снимок Core
   * загружается асинхронно, и списки из State Sync (проекты, агенты),
   * прочитанные до его прихода, оставались пустыми до перезапуска. Сигнал
   * опционален: транспорт без него просто не уведомляет подписчиков.
   */
  subscribeStateSnapshot?(handler: () => void): () => void;
  /** Отправить сообщение потокового протокола (ack, resume, ping). */
  send(msg: ClientMessage): void;
}

interface TauriGlobals {
  __TAURI_INTERNALS__?: { invoke: (cmd: string, args?: Record<string, unknown>) => Promise<unknown> };
  __TEMPORALITY_MOCK__?: boolean;
}

function tauriAvailable(): boolean {
  const g = globalThis as unknown as TauriGlobals;
  return typeof g.__TAURI_INTERNALS__?.invoke === "function";
}

class TauriDesktopClient implements DesktopClient {
  private handlers = new Set<EventHandler>();
  private snapshotHandlers = new Set<() => void>();
  private unlisten: (() => void) | null = null;
  private unlistenSnapshot: (() => void) | null = null;

  async init(): Promise<void> {
    const { listen } = await import("@tauri-apps/api/event");
    this.unlisten = await listen<{ message: ServerMessage }>("desktop://server-message", (e) => {
      for (const h of this.handlers) h(e.payload.message);
    });
    this.unlistenSnapshot = await listen("desktop://state-snapshot", () => {
      for (const h of this.snapshotHandlers) h();
    });
  }

  invoke<T>(cmd: string, args?: Record<string, unknown>): Promise<T> {
    const g = globalThis as unknown as TauriGlobals;
    return g.__TAURI_INTERNALS__!.invoke(cmd, args) as Promise<T>;
  }

  subscribe(handler: EventHandler): () => void {
    this.handlers.add(handler);
    return () => this.handlers.delete(handler);
  }

  subscribeStateSnapshot(handler: () => void): () => void {
    this.snapshotHandlers.add(handler);
    return () => this.snapshotHandlers.delete(handler);
  }

  send(msg: ClientMessage): void {
    void this.invoke("send_protocol_message", { msg }).catch((err) => {
      console.error("failed to send protocol message", err);
    });
  }

  dispose(): void {
    this.unlisten?.();
    this.unlisten = null;
    this.unlistenSnapshot?.();
    this.unlistenSnapshot = null;
    this.handlers.clear();
    this.snapshotHandlers.clear();
  }
}

let cached: DesktopClient | null = null;
/** Тот же клиент, но без обёртки-наблюдателя: для проверок типа. */
let cachedRaw: DesktopClient | null = null;

/**
 * Наблюдатель команд: dev-инструмент для отладки и проверок в браузере.
 *
 * В приложении не используется; включается из консоли как
 * `__temporalityOnInvoke = (cmd, args) => …`. Нужен, когда надо увидеть, что
 * именно интерфейс отправил в PTY, — например, что Tab дошёл как «\t», а не
 * превратился в отправленную строку.
 */
type InvokeObserver = (cmd: string, args: Record<string, unknown>) => void;

export function observeInvokes(observer: InvokeObserver | null): void {
  (globalThis as unknown as { __temporalityOnInvoke?: InvokeObserver | null }).__temporalityOnInvoke = observer;
}

/** Клиент приложения: Tauri в десктопе, mock — в браузерной разработке и тестах. */
export function getDesktopClient(): DesktopClient {
  if (cached === null) {
    const g = globalThis as unknown as TauriGlobals;
    if (tauriAvailable() && !g.__TEMPORALITY_MOCK__) {
      const client = new TauriDesktopClient();
      void client.init();
      cached = client;
    } else {
      cached = new MockDesktopClient();
    }
    cachedRaw = cached;
  }
  return wrapWithObserver(cached);
}

/**
 * Обёртка-наблюдатель. Читает наблюдателя в момент вызова, а не при создании
 * клиента: его включают уже после загрузки приложения. Создаётся заново на
 * каждый вызов — сам клиент при этом один и тот же.
 */
function wrapWithObserver(inner: DesktopClient): DesktopClient {
  const observerOf = (): InvokeObserver | null | undefined =>
    (globalThis as unknown as { __temporalityOnInvoke?: InvokeObserver | null }).__temporalityOnInvoke;
  return {
    invoke: <T,>(cmd: string, args: Record<string, unknown> = {}) => {
      const observer = observerOf();
      if (observer) observer(cmd, args);
      return inner.invoke<T>(cmd, args);
    },
    subscribe: (handler) => inner.subscribe(handler),
    subscribeStateSnapshot: inner.subscribeStateSnapshot?.bind(inner),
    send: (msg) => inner.send(msg),
  };
}

/** Только для тестов: подмена клиента. */
export function setDesktopClient(client: DesktopClient | null): void {
  cached = client;
  cachedRaw = client;
}

/**
 * Демо-данные (фикстуры экранов) допустимы только в mock-режиме — браузерная
 * разработка UI. В десктоп-приложении с сервером показываются только
 * реальные данные (§2.2 — сервер источник истины).
 */
export function isMockMode(): boolean {
  // Проверяется исходный клиент, а не обёртка-наблюдатель: обёртка — обычный
  // объект и instanceof на ней всегда давал бы false.
  getDesktopClient();
  return cachedRaw instanceof MockDesktopClient;
}
