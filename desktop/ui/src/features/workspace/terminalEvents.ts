/**
 * Подписка на вывод терминала.
 *
 * Вывод приходит событием приложения (`desktop://terminal-data`). Вне Tauri —
 * в браузерной разработке и тестах — подписки нет, и это честно: терминала без
 * приложения не существует, и притворяться не нужно.
 */

import { getDesktopClient } from "../../api/client";
import type { ServerMessage } from "../../api/types";
import { TERMINAL_DATA_EVENT, type TerminalChunk } from "../../api/terminal";

export function subscribeTerminalData(handler: (chunk: TerminalChunk) => void): () => void {
  // В Tauri события приходят через собственный канал событий приложения.
  let unlisten: (() => void) | undefined;
  let cancelled = false;
  void (async () => {
    try {
      const { listen } = await import("@tauri-apps/api/event");
      if (cancelled) return;
      unlisten = await listen<TerminalChunk>(TERMINAL_DATA_EVENT, (event) => handler(event.payload));
    } catch {
      // Вне Tauri канала событий нет — терминал в браузере не работает, и это
      // видно по интерфейсу, а не маскируется.
    }
  })();

  // Mock-клиент dev-режима шлёт те же данные через свою подписку.
  const unsubscribeMock = getDesktopClient().subscribe((message: ServerMessage) => {
    const payload = message as unknown as { type?: string; payload?: TerminalChunk };
    if (payload.type === "terminal_data" && payload.payload !== undefined) handler(payload.payload);
  });

  return () => {
    cancelled = true;
    unlisten?.();
    unsubscribeMock();
  };
}
