/**
 * Общая компонентная база рабочего места.
 *
 * Здесь остаётся только то, что действительно используется: подсказка путей
 * `@folder:` и тона статусов. Всё, что обслуживало удалённые экраны (строки
 * задач, тела артефактов, лента диалога, ECP-диалоги), убрано вместе с ними —
 * держать мёртвый код «на всякий случай» ТЗ запрещает прямо (§2.1).
 */

import "./shared.css";

export {
  AGENT_STATUS_TONE,
  PRIORITY_LABEL,
  PRIORITY_TONE,
  TASK_STATUS_LABEL,
  TASK_STATUS_TONE,
} from "./tones";
export { FolderSuggest, folderTokenAtEnd } from "./FolderSuggest";
export type { FolderSuggestion } from "./FolderSuggest";
