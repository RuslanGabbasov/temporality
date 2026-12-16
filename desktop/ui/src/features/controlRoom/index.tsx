/**
 * Control Room (docs/execution-control-plane.md §8): главный оперативный экран
 * «Что сейчас делают мои агенты и где нужно вмешаться?».
 *
 * Список исполнений (§8.2), группировка §8.3 (по умолчанию — активные Run),
 * сортировка §8.4 (требует внимания → … → недавно завершено), быстрые действия
 * §8.5 (иконками) и показатель внимания §8.6 (Normal/Attention/Critical/Unknown
 * с причинами). Живые обновления: подписка на события Core + опрос 12 с.
 * Данные — только серверные (§2.5): нет данных — «нет данных».
 */

import { useCallback, useEffect, useMemo, useState } from "react";

import type { EcpControlRoom, EcpRunRow } from "../../api/ecpTypes";
import {
  emergencyStopTarget,
  fetchControlRoom,
  runControlAction,
} from "../../api/ecpApi";
import type { ExecutionTarget } from "../../api/types";
import { useAsync, useReloadOnEvents } from "../../app/useAsync";
import { Badge, Button, EmptyState, Select, Spinner, Tabs } from "../../design";
import { useLocale, type MessageKey } from "../../i18n";
import { requestDialogJump } from "../agents/navigation";
import { requestTargetMonitor } from "../execution/navigation";
import { listTargets } from "../execution/targetsApi";
import { LiveExecutionView } from "../liveView";
import { AlertsScreen } from "../alerts/AlertsScreen";
import { WatchesScreen } from "../watches/WatchesScreen";

import { RefreshIcon } from "./icons";
import {
  ATTENTION_KEYS,
  GROUP_BY_MODES,
  type ControlRoomGroupBy,
  computeAttentionCounts,
  groupRuns,
  sortRuns,
} from "./model";
import { consumePendingLiveView, onLiveView, requestLiveView } from "./navigation";
import { ControlRoomGroupHeader, RunRow } from "./RunRow";
import { useEcpAction } from "./useEcpAction";
import "./controlRoom.css";

/** Опрос списка: 12 с — между 10–15 с по §8 (живые обновления списка). */
const REFRESH_MS = 12_000;

const GROUP_KEYS: Record<ControlRoomGroupBy, MessageKey> = {
  run: "ecp.groupBy.run",
  target: "ecp.groupBy.target",
  project: "ecp.groupBy.project",
  workspace: "ecp.groupBy.workspace",
  status: "ecp.groupBy.status",
  attention: "ecp.groupBy.attention",
};

/** События, обновляющие список (§4.4): run/operation/target/session/mandate/intervention/alert. */
function isControlRoomEvent(type: string): boolean {
  return /^(run|operation|target|session|mandate|intervention|alert)\./.test(type);
}

/**
 * Вкладки раздела (§12–§13): «Исполнения | Алерты | Подписки» — без
 * перегружания навигации, по образцу внутренних вкладок экрана.
 */
export type ControlRoomTab = "runs" | "alerts" | "watches";

export { RunRow, ControlRoomGroupHeader } from "./RunRow";
export * from "./model";
export { useEcpAction } from "./useEcpAction";

export function ControlRoomScreen() {
  const { t } = useLocale();
  const [groupBy, setGroupBy] = useState<ControlRoomGroupBy>("run");
  const [tab, setTab] = useState<ControlRoomTab>("runs");
  const [openRun, setOpenRun] = useState<{ runId: string; focusInstruction: boolean } | null>(() => {
    const request = consumePendingLiveView();
    return request === null
      ? null
      : { runId: request.runId, focusInstruction: request.focusInstruction === true };
  });
  const action = useEcpAction();
  const [version, setVersion] = useState(0);

  // Live View из других экранов (Target Monitor): AppShell уже переключил раздел.
  useEffect(
    () =>
      onLiveView((request) =>
        setOpenRun({ runId: request.runId, focusInstruction: request.focusInstruction === true }),
      ),
    [],
  );

  const dataState = useAsync(
    () =>
      Promise.all([fetchControlRoom(), listTargets().catch(() => [] as ExecutionTarget[])]).then(
        ([room, targets]) => ({ room, targets }),
      ),
    [version],
  );
  const reload = useCallback(() => setVersion((value) => value + 1), []);
  useReloadOnEvents(reload, isControlRoomEvent);

  // Живые обновления списка (§8): опрос 12 с + перезагрузка по событиям Core.
  useEffect(() => {
    const timer = globalThis.setInterval(() => reload(), REFRESH_MS);
    return () => globalThis.clearInterval(timer);
  }, [reload]);

  const room: EcpControlRoom = dataState.data?.room ?? {
    runs: [],
    attention_counts: { normal: 0, attention: 0, critical: 0, unknown: 0 },
  };
  const targets = dataState.data?.targets ?? [];
  const targetName = useCallback(
    (targetId: string | undefined): string | undefined =>
      targetId === undefined || targetId === ""
        ? undefined
        : targets.find((target) => target.id === targetId)?.name ?? targetId,
    [targets],
  );

  const runs = room.runs;
  const counts = useMemo(() => {
    const sum =
      room.attention_counts.normal +
      room.attention_counts.attention +
      room.attention_counts.critical +
      room.attention_counts.unknown;
    return sum > 0 ? room.attention_counts : computeAttentionCounts(runs);
  }, [room.attention_counts, runs]);
  const groups = useMemo(() => groupRuns(runs, groupBy), [runs, groupBy]);

  const runAction = useCallback(
    (run: EcpRunRow, kind: "pause" | "resume" | "stop") => {
      const titles: Record<"pause" | "resume" | "stop", MessageKey> = {
        pause: "ecp.action.pause",
        resume: "ecp.action.resume",
        stop: "ecp.confirm.stopTitle",
      };
      action.run({
        title: t(titles[kind]),
        description: kind === "stop" ? t("ecp.confirm.stopDesc", { run: run.title || run.run_id }) : undefined,
        limitsNote: kind === "stop" ? t("ecp.confirm.limitsNote") : undefined,
        confirmLabel: t("ecp.action.stop"),
        execute: (confirm) => runControlAction(run.run_id, kind, { confirm }),
        onDone: reload,
      });
    },
    [action, reload, t],
  );

  const onEmergencyStop = useCallback(
    (targetId: string) => {
      action.run({
        title: t("ecp.confirm.emergencyTitle"),
        description: t("ecp.confirm.emergencyDesc", { target: targetName(targetId) ?? targetId }),
        limitsNote: t("ecp.confirm.limitsNote"),
        confirmLabel: t("ecp.action.emergencyStop"),
        execute: (confirm) => emergencyStopTarget(targetId, { confirm }),
        onDone: reload,
      });
    },
    [action, reload, t, targetName],
  );

  if (openRun !== null) {
    return (
      <LiveExecutionView
        runId={openRun.runId}
        focusInstruction={openRun.focusInstruction}
        onBack={() => setOpenRun(null)}
      />
    );
  }

  return (
    <div className="screen ecp-screen">
      <header className="screen-header">
        <div>
          <h1>{t("nav.controlRoom")}</h1>
          {tab === "runs" && <div className="screen-subtitle">{t("ecp.subtitle")}</div>}
        </div>
        {tab === "runs" && (
        <div className="ecp-toolbar">
          <span className="ecp-counts">
            <Badge tone="success">
              {t(ATTENTION_KEYS.normal)}: {counts.normal}
            </Badge>
            <Badge tone="warning">
              {t(ATTENTION_KEYS.attention)}: {counts.attention}
            </Badge>
            <Badge tone="danger">
              {t(ATTENTION_KEYS.critical)}: {counts.critical}
            </Badge>
            <Badge tone="neutral">
              {t(ATTENTION_KEYS.unknown)}: {counts.unknown}
            </Badge>
          </span>
          <Select
            label={t("ecp.groupBy.label")}
            value={groupBy}
            options={GROUP_BY_MODES.map((mode) => ({ value: mode, label: t(GROUP_KEYS[mode]) }))}
            onValueChange={(value) => setGroupBy(value as ControlRoomGroupBy)}
          />
          <Button
            size="sm"
            variant="ghost"
            icon={<RefreshIcon />}
            aria-label={t("ecp.refresh")}
            title={t("ecp.refresh")}
            onClick={reload}
          />
        </div>
        )}
      </header>

      {action.status !== null && <p className="ecp-status">{action.status}</p>}
      {action.error !== null && <p className="ecp-status ecp-status--error">{action.error}</p>}
      {dataState.error !== undefined && (
        <div className="ecp-status ecp-status--error">{t("ecp.loadError", { error: dataState.error })}</div>
      )}

      {/* Вкладки §12–§13: исполнения, алерты и подписки — без новой навигации. */}
      <Tabs
        tabs={[
          { id: "runs", label: t("ecp.tab.runs") },
          { id: "alerts", label: t("ecp.tab.alerts") },
          { id: "watches", label: t("ecp.tab.watches") },
        ]}
        active={tab}
        onChange={(id) => setTab(id as ControlRoomTab)}
        ariaLabel={t("ecp.tabs.label")}
      />

      {tab === "alerts" && <AlertsScreen />}
      {tab === "watches" && <WatchesScreen />}

      {tab === "runs" && (dataState.loading && dataState.data === undefined ? (
        <Spinner label={t("ecp.loading")} />
      ) : runs.length === 0 ? (
        <EmptyState title={t("ecp.empty")} description={t("ecp.emptyDesc")} />
      ) : (
        <div className="ecp-groups">
          {groups.map((group) => (
            <section key={group.key} className="ecp-group">
              {groupBy !== "run" && (
                <ControlRoomGroupHeader
                  group={group}
                  mode={groupBy}
                  targets={targets}
                  onOpenTarget={(targetId) => requestTargetMonitor({ targetId })}
                  onOpenMandates={(targetId) => requestTargetMonitor({ targetId, section: "mandates" })}
                  onEmergencyStop={onEmergencyStop}
                />
              )}
              {sortRuns(group.runs).map((run) => (
                <RunRow
                  key={run.run_id}
                  run={run}
                  targetName={targetName(run.correlation?.target_id)}
                  actions={{
                    onOpenLive: (row) =>
                      requestLiveView({ runId: row.run_id, targetId: row.correlation?.target_id }),
                    onInstruction: (row) =>
                      requestLiveView({
                        runId: row.run_id,
                        focusInstruction: true,
                        targetId: row.correlation?.target_id,
                      }),
                    onConversation: (row) => {
                      if (row.task_id !== undefined && row.task_id !== "") {
                        requestDialogJump({ taskId: row.task_id });
                      }
                    },
                    onPause: (row) => runAction(row, "pause"),
                    onResume: (row) => runAction(row, "resume"),
                    onStop: (row) => runAction(row, "stop"),
                  }}
                />
              ))}
            </section>
          ))}
        </div>
      ))}
      {action.dialog}
    </div>
  );
}
