/** Дополнение пути `@folder:` (§20): подсказки каталогов на машине пользователя. */

import { getDesktopClient } from "../../api/client";
import type { FolderCompletion } from "../../api/types";

/**
 * Каталоги, подходящие под набранное. Пустой ввод — домашний каталог, поэтому
 * подсказки появляются сразу после `@folder:`, как в редакторе, а не после
 * того, как человек наберёт путь целиком.
 */
export async function completeFolder(prefix: string): Promise<FolderCompletion> {
  return getDesktopClient().invoke<FolderCompletion>("complete_folder", { prefix });
}
