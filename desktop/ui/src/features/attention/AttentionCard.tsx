/**
 * Подробности запроса к человеку (§5.3 ТЗ next-ux-refactoring2).
 *
 * Раскрывается по требованию прямо в очереди: кто спрашивает, зачем, что
 * произойдёт и чем грозит отказ. Отдельной «страницы согласования» нет.
 */

import type { HITLDecisionKind } from "../../api/types";
import { Badge } from "../../design";
import { useLocale } from "../../i18n";
import type { WaitingItem } from "./aggregate";

export interface AttentionCardProps {
  item: WaitingItem;
  onDecide: (kind: HITLDecisionKind) => void;
}

export function AttentionCard({ item, onDecide }: AttentionCardProps) {
  const { t } = useLocale();
  const request = item.request;
  if (request === undefined) return null;
  const options = request.affected_resources ?? [];
  return (
    <div className="attention__card">
      <dl className="kv">
        <dt>{t("attention.who")}</dt>
        <dd>{request.requester}</dd>
        <dt>{t("attention.why")}</dt>
        <dd>{request.reason}</dd>
        <dt>{t("attention.effect")}</dt>
        <dd>{request.effect_summary}</dd>
        {options.length > 0 && (
          <>
            <dt>{t("attention.options")}</dt>
            <dd className="attention__options">
              {options.map((option) => (
                <button
                  key={option}
                  type="button"
                  className="attention__option"
                  onClick={() => onDecide("approve")}
                >
                  {option}
                </button>
              ))}
            </dd>
          </>
        )}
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
