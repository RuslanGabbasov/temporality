/**
 * Статус задачи агента: общий бейдж потоков, панели контекста и активности.
 */

import type { AgentTask } from "../../api/types";
import { Badge } from "../../design";
import { useLocale } from "../../i18n";
import type { MessageKey } from "../../i18n";

export const STATUS_TITLES: Record<AgentTask["status"], MessageKey> = {
  idle: "agentStatus.idle",
  running: "agentStatus.running",
  waiting: "agentStatus.waiting",
  blocked: "agentStatus.blocked",
  failed: "agentStatus.failed",
  completed: "agentStatus.completed",
};

const STATUS_TONES: Record<AgentTask["status"], "neutral" | "accent" | "warning" | "danger" | "success"> = {
  idle: "neutral",
  running: "accent",
  waiting: "warning",
  blocked: "danger",
  failed: "danger",
  completed: "success",
};

export function StatusBadge({ status }: { status: AgentTask["status"] }) {
  const { t } = useLocale();
  return (
    <Badge tone={STATUS_TONES[status]} dot>
      {t(STATUS_TITLES[status])}
    </Badge>
  );
}
