/**
 * Вкладка «Аналитика» Live Execution View (docs/execution-control-plane.md
 * §5.2): загружает Intent Map, находки план-факт и сводку операций рана и
 * рисует их через [`IntentMapBody`]. Обновление без перезагрузки (§22.6):
 * события Core + опрос 10 с.
 */

import { useCallback, useEffect, useState } from "react";

import {
  fetchRunDeviations,
  fetchRunIntentMap,
  fetchRunOperations,
} from "../../api/ecpApi";
import { useAsync, useReloadOnEvents } from "../../app/useAsync";
import { Spinner } from "../../design";
import { useLocale } from "../../i18n";

import { IntentMapBody } from "./IntentMapBody";
import "./analytics.css";

/** Опрос аналитики: 10 с — тот же ритм, что у Live View (§22.6). */
const REFRESH_MS = 10_000;

/** События, обновляющие аналитику (§4.4): ход рана и операций. */
function isAnalyticsEvent(type: string): boolean {
  return /^(run|operation|mandate|target)\./.test(type);
}

export { IntentMapBody } from "./IntentMapBody";
export * from "./model";

export interface RunAnalyticsViewProps {
  runId: string;
}

export function RunAnalyticsView({ runId }: RunAnalyticsViewProps) {
  const { t } = useLocale();
  const [version, setVersion] = useState(0);
  const reload = useCallback(() => setVersion((value) => value + 1), []);
  useReloadOnEvents(reload, isAnalyticsEvent);

  useEffect(() => {
    const timer = globalThis.setInterval(() => reload(), REFRESH_MS);
    return () => globalThis.clearInterval(timer);
  }, [reload]);

  const dataState = useAsync(
    () =>
      Promise.all([
        fetchRunIntentMap(runId),
        fetchRunDeviations(runId),
        fetchRunOperations(runId),
      ]).then(([map, deviations, report]) => ({ map, deviations, report })),
    [runId, version],
  );
  const data = dataState.data;

  return (
    <div className="ecp-analytics-view">
      {dataState.loading && data === undefined && <Spinner label={t("ecp.loading")} />}
      {dataState.error !== undefined && (
        <p className="ecp-status ecp-status--error">{t("ecp.loadError", { error: dataState.error })}</p>
      )}
      <IntentMapBody map={data?.map} deviations={data?.deviations} report={data?.report} />
    </div>
  );
}
