/**
 * Подробности запроса к человеку (§5.3 ТЗ next-ux-refactoring2).
 *
 * «Неудобно отвечать на HITL-запросы агента: варианты ответов скрыты под
 * спойлером, а когда его разворачиваешь, текст дублируется дважды.»
 *
 * Поэтому здесь только то, чего нет в строке очереди: кто спрашивает, чем
 * грозит отказ и каков риск. Варианты ответа показаны прямо в строке, сразу
 * и без раскрытия, — повторять их в карточке значило бы вернуть то самое
 * дублирование, на которое человек и жаловался.
 */

import type { HITLDecisionKind } from "../../api/types";
import { Badge } from "../../design";
import { useLocale } from "../../i18n";
import type { WaitingItem } from "./aggregate";

export interface AttentionCardProps {
  item: WaitingItem;
  onDecide: (kind: HITLDecisionKind, response?: string) => void;
}

export function AttentionCard({ item }: AttentionCardProps) {
  const { t } = useLocale();
  const request = item.request;
  if (request === undefined) return null;
  return (
    <div className="attention__card">
      <dl className="kv">
        <dt>{t("attention.who")}</dt>
        <dd>{request.requester}</dd>
        <dt>{t("attention.risk")}</dt>
        <dd>
          <Badge tone={request.critical ? "danger" : "neutral"}>{request.risk}</Badge>
        </dd>
        {request.on_reject !== undefined && (
          <>
            <dt>{t("attention.onReject")}</dt>
            <dd>{request.on_reject}</dd>
          </>
        )}
      </dl>
    </div>
  );
}
