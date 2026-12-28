/**
 * Локальное окружение машины (§7.1, §8.4 ТЗ next-ux-refactoring2): рабочий
 * каталог, сервисы docker compose, открытие терминала и IDE.
 *
 * Только фактическое чтение и явные действия человека. Ничего не запускается
 * автоматически и не восстанавливается «понарошку» (§4.2 ТЗ: «Внешние процессы,
 * которые нельзя безопасно восстановить, должны отображаться с честным
 * статусом»).
 */

import { getDesktopClient } from "../../api/client";
import type { EnvironmentState } from "../../api/types";

/** Что есть в рабочем каталоге: compose-файл, сервисы, имена переменных. */
export async function inspectEnvironment(path: string): Promise<EnvironmentState> {
  return getDesktopClient().invoke<EnvironmentState>("inspect_environment", { path });
}

/** Открыть каталог в системном терминале. */
export async function openTerminal(path: string): Promise<void> {
  await getDesktopClient().invoke<void>("open_terminal", { path });
}

/** Открыть файл или каталог в IDE разработчика. */
export async function openInIde(path: string): Promise<void> {
  await getDesktopClient().invoke<void>("open_in_ide", { path });
}
