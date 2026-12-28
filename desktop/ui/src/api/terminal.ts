/**
 * Интерактивный терминал рабочего места (§8.4 ТЗ next-ux-refactoring2).
 *
 * Тонкий транспорт к командам Rust: терминал принадлежит рабочей сессии, а не
 * открытой вкладке, поэтому список запрашивается по `session_id` и переживает
 * переключение сессий.
 */

import { getDesktopClient } from "./client";

export interface TerminalInfo {
  id: string;
  session_id: string;
  cwd: string;
  shell: string;
  cols: number;
  rows: number;
  /** Процесс жив: закрытый терминал не притворяется работающим. */
  alive: boolean;
  /** Хвост вывода: то, что человек увидит, вернувшись в сессию. */
  scrollback: string;
}

export const TERMINAL_DATA_EVENT = "desktop://terminal-data";

export interface TerminalChunk {
  terminal_id: string;
  /** Пустая строка означает, что процесс завершился. */
  chunk: string;
}

export async function openTerminal(input: {
  sessionId: string;
  path: string;
  cols: number;
  rows: number;
}): Promise<TerminalInfo> {
  return getDesktopClient().invoke<TerminalInfo>("terminal_open", {
    session_id: input.sessionId,
    path: input.path,
    cols: input.cols,
    rows: input.rows,
  });
}

export async function writeTerminal(terminalId: string, data: string): Promise<void> {
  await getDesktopClient().invoke<void>("terminal_write", { terminal_id: terminalId, data });
}

export async function resizeTerminal(terminalId: string, cols: number, rows: number): Promise<void> {
  await getDesktopClient().invoke<void>("terminal_resize", { terminal_id: terminalId, cols, rows });
}

export async function closeTerminal(terminalId: string): Promise<void> {
  await getDesktopClient().invoke<void>("terminal_close", { terminal_id: terminalId });
}

export async function listTerminals(sessionId: string): Promise<TerminalInfo[]> {
  const rows = await getDesktopClient().invoke<TerminalInfo[] | null>("terminal_list", {
    session_id: sessionId,
  });
  return rows ?? [];
}
