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
  private unlisten: (() => void) | null = null;

  async init(): Promise<void> {
    const { listen } = await import("@tauri-apps/api/event");
    this.unlisten = await listen<{ message: ServerMessage }>("desktop://server-message", (e) => {
      for (const h of this.handlers) h(e.payload.message);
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

  send(msg: ClientMessage): void {
    void this.invoke("send_protocol_message", { msg }).catch((err) => {
      console.error("failed to send protocol message", err);
    });
  }

  dispose(): void {
    this.unlisten?.();
    this.unlisten = null;
    this.handlers.clear();
  }
}

let cached: DesktopClient | null = null;

/** Клиент приложения: Tauri в десктопе, mock — в браузерной разработке и тестах. */
export function getDesktopClient(): DesktopClient {
  if (cached) return cached;
  const g = globalThis as unknown as TauriGlobals;
  if (tauriAvailable() && !g.__TEMPORALITY_MOCK__) {
    const client = new TauriDesktopClient();
    void client.init();
    cached = client;
  } else {
    cached = new MockDesktopClient();
  }
  return cached;
}

/** Только для тестов: подмена клиента. */
export function setDesktopClient(client: DesktopClient | null): void {
  cached = client;
}

/**
 * Демо-данные (фикстуры экранов) допустимы только в mock-режиме — браузерная
 * разработка UI. В десктоп-приложении с сервером показываются только
 * реальные данные (§2.2 — сервер источник истины).
 */
export function isMockMode(): boolean {
  return getDesktopClient() instanceof MockDesktopClient;
}
