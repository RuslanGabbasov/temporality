/**
 * «Среды исполнения» (§13.2) — реестр сред: список карточек, карточка среды
 * (§3.4) с рабочими областями и активными мандатами (§13.4), управление
 * доступностью (§3.5) и регистрация server-сред (§3.1).
 */

import { useCallback, useEffect, useState } from "react";

import type { EcpExecutionEvent, EcpRunRow, EcpSession } from "../../api/ecpTypes";
import {
  emergencyStopTarget,
  fetchControlRoom,
  fetchExecutionEvents,
  listSessions,
  pauseTargetRuns,
  runControlAction,
} from "../../api/ecpApi";
import type {
  CreateExecutionTargetCommand,
  DesktopMandate,
  ExecutionTarget,
  ExecutionTargetDetail,
  ExecutionWorkspace,
} from "../../api/types";
import { Button, EmptyState, Modal, Spinner } from "../../design";
import { useLocale } from "../../i18n";
import type { MessageKey } from "../../i18n";
import { useEcpAction } from "../controlRoom/useEcpAction";
import { requestLiveView } from "../controlRoom/navigation";
import { PlusIcon, TrashIcon } from "./icons";
import { CredentialsPanel } from "./CredentialsPanel";
import { consumePendingTargetMonitor, onTargetMonitor, type TargetMonitorRequest } from "./navigation";
import { TargetCard } from "./TargetCard";
import { TargetCreateForm } from "./TargetCreateForm";
import { TargetDetailView, type WorkspaceDraft } from "./TargetDetailView";
import {
  createTarget,
  createWorkspace,
  deleteTarget,
  deleteWorkspace,
  getTargetDetail,
  listMandates,
  listTargets,
  revokeMandate,
  revokeTarget,
  updateTarget,
} from "./targetsApi";
import { availabilityUpdate, sshSettings } from "./targetsModel";
import "./targets.css";

function errorMessage(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

/** Активные Run среды в анонсе Pause all (§9.5): UI-строки + Run сессий. */
function activeRunsCount(sessions: EcpSession[], runs: EcpRunRow[]): number {
  const ids = new Set<string>();
  for (const run of runs) {
    if (run.status === "running" && run.control_state !== "paused") {
      ids.add(run.run_id);
    }
  }
  for (const session of sessions) {
    if (session.closed !== true && session.run_id !== undefined && session.run_id !== "") {
      ids.add(session.run_id);
    }
  }
  return ids.size;
}

/** Результат паузы Run → ключ словаря (null — сырой статус без перевода). */
function pauseRunStatusKey(status: string): MessageKey | null {
  switch (status) {
    case "applied":
      return "ecp.target.pauseRunApplied";
    case "already_applied":
      return "ecp.target.pauseRunAlready";
    case "partial":
      return "ecp.target.pauseRunPartial";
    case "failed":
      return "ecp.target.pauseRunFailed";
    case "skipped":
      return "ecp.target.pauseRunSkipped";
    default:
      return null;
  }
}

export function ExecutionEnvsScreen() {
  const { t } = useLocale();
  const [loading, setLoading] = useState(true);
  const [targets, setTargets] = useState<ExecutionTarget[]>([]);
  const [listError, setListError] = useState<string | null>(null);
  const [initialRequest] = useState(() => consumePendingTargetMonitor());
  const [selectedId, setSelectedId] = useState<string | null>(initialRequest?.targetId ?? null);
  const [scrollSection, setScrollSection] = useState<TargetMonitorRequest["section"] | null>(
    initialRequest?.section ?? null,
  );
  const [detail, setDetail] = useState<ExecutionTargetDetail | null>(null);
  const [mandates, setMandates] = useState<DesktopMandate[]>([]);
  const [runs, setRuns] = useState<EcpRunRow[]>([]);
  const [events, setEvents] = useState<EcpExecutionEvent[]>([]);
  const [sessions, setSessions] = useState<EcpSession[]>([]);
  const [status, setStatus] = useState<string | null>(null);
  const [createOpen, setCreateOpen] = useState(false);
  const [createError, setCreateError] = useState<string | null>(null);
  const [execVersion, setExecVersion] = useState(0);
  const ecpAction = useEcpAction();

  // Переходы в Target Monitor (§9) из Control Room и Live View.
  useEffect(
    () =>
      onTargetMonitor((request) => {
        setSelectedId(request.targetId);
        setScrollSection(request.section ?? null);
      }),
    [],
  );

  const refresh = useCallback(async () => {
    try {
      setTargets(await listTargets());
      setListError(null);
    } catch (error) {
      setListError(errorMessage(error));
    } finally {
      setLoading(false);
    }
  }, []);

  const loadDetail = useCallback(async (targetId: string) => {
    try {
      const [nextDetail, nextMandates] = await Promise.all([
        getTargetDetail(targetId),
        listMandates().catch(() => [] as DesktopMandate[]),
      ]);
      setDetail(nextDetail);
      setMandates(nextMandates);
    } catch (error) {
      setListError(errorMessage(error));
    }
  }, []);

  // Данные Target Monitor (§9.3–9.4): active Run среды, события по target_id
  // и сессии среды (§9.2, GET /v1/desktop/sessions).
  const loadExecution = useCallback(async (targetId: string) => {
    const [room, page, targetSessions] = await Promise.all([
      fetchControlRoom().catch(() => null),
      fetchExecutionEvents({ target_id: targetId, limit: 100 }).catch(() => null),
      listSessions({ target_id: targetId }).catch(() => [] as EcpSession[]),
    ]);
    setRuns((room?.runs ?? []).filter((run) => run.correlation?.target_id === targetId));
    setEvents(page?.events ?? []);
    setSessions(targetSessions);
  }, []);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  useEffect(() => {
    if (selectedId !== null) {
      void loadDetail(selectedId);
      void loadExecution(selectedId);
    } else {
      setDetail(null);
      setMandates([]);
      setRuns([]);
      setEvents([]);
      setSessions([]);
    }
  }, [selectedId, execVersion, loadDetail, loadExecution]);

  // Живые обновления Target Monitor: опрос 15 с (§9).
  useEffect(() => {
    if (selectedId === null) return;
    const timer = globalThis.setInterval(() => setExecVersion((value) => value + 1), 15_000);
    return () => globalThis.clearInterval(timer);
  }, [selectedId]);

  const action = async (run: () => Promise<unknown>, ok: string, after?: () => void | Promise<void>) => {
    try {
      await run();
      setStatus(ok);
      await refresh();
      if (after !== undefined) {
        await after();
      }
    } catch (error) {
      setStatus(t("execenv.actionFailed", { error: errorMessage(error) }));
    }
  };

  const onToggleAvailability = (target: ExecutionTarget) =>
    void action(
      () => updateTarget(availabilityUpdate(target, !target.enabled)),
      t("execenv.availabilityUpdated"),
    );

  // Удаление отозванной среды (§3.5): только по явному подтверждению —
  // действие безвозвратное.
  const [pendingDelete, setPendingDelete] = useState<ExecutionTarget | null>(null);

  const onRevoke = (target: ExecutionTarget) =>
    void action(() => revokeTarget(target.id), t("execenv.revokedNotice"), () => {
      if (selectedId === target.id) {
        setSelectedId(null);
      }
    });

  const onDeleteTarget = (target: ExecutionTarget) => {
    setPendingDelete(null);
    void action(() => deleteTarget(target.id), t("execenv.deletedNotice"), () => {
      if (selectedId === target.id) {
        setSelectedId(null);
      }
    });
  };

  // Возврат отозванной среды в строй (§3.5): PATCH availability=enabled —
  // сервер снимает отзыв и возвращает узел машины.
  const onReinstate = (target: ExecutionTarget) =>
    void action(() => updateTarget(availabilityUpdate(target, true)), t("execenv.reinstatedNotice"), () => {
      if (selectedId === target.id) {
        void loadDetail(target.id);
      }
    });

  const onCreate = (cmd: CreateExecutionTargetCommand) => {
    setCreateError(null);
    void (async () => {
      try {
        await createTarget(cmd);
        setCreateOpen(false);
        setStatus(t("execenv.created"));
        await refresh();
      } catch (error) {
        setCreateError(errorMessage(error));
      }
    })();
  };

  const onAddWorkspace = (target: ExecutionTarget, draft: WorkspaceDraft) =>
    void action(
      () =>
        createWorkspace({
          target_id: target.id,
          name: draft.name,
          kind: draft.kind,
          root_path: draft.root_path,
          // Настройки подключения (§2.2) — только для ssh-среды (§4.3).
          ...(target.adapter === "ssh" ? { settings: sshSettings(draft.ssh) } : {}),
        }),
      t("execenv.workspaceAdded"),
      () => loadDetail(target.id),
    );

  const onDeleteWorkspace = (target: ExecutionTarget, workspace: ExecutionWorkspace) =>
    void action(() => deleteWorkspace(workspace.id), t("execenv.workspaceDeleted"), () => loadDetail(target.id));

  const onRevokeMandate = (mandate: DesktopMandate) =>
    void action(() => revokeMandate(mandate.id), t("execenv.mandateRevoked"), () => {
      if (selectedId !== null) {
        void loadDetail(selectedId);
      }
    });

  // Управление Run из Target Monitor (§9.3): те же контуры, что в Control Room.
  const onRunAction = useCallback(
    (run: EcpRunRow, kind: "pause" | "resume" | "stop") => {
      const titles: Record<"pause" | "resume" | "stop", string> = {
        pause: t("ecp.action.pause"),
        resume: t("ecp.action.resume"),
        stop: t("ecp.confirm.stopTitle"),
      };
      ecpAction.run({
        title: titles[kind],
        description: kind === "stop" ? t("ecp.confirm.stopDesc", { run: run.title || run.run_id }) : undefined,
        limitsNote: kind === "stop" ? t("ecp.confirm.limitsNote") : undefined,
        confirmLabel: t("ecp.action.stop"),
        execute: (confirm) => runControlAction(run.run_id, kind, { confirm }),
        onDone: () => setExecVersion((value) => value + 1),
      });
    },
    [ecpAction, t],
  );

  // «Приостановить все исполнения» (§9.5/§7.9): составная серверная команда
  // POST /v1/desktop/targets/{id}/pause — тот же pause для каждого Run среды;
  // результат показывается по каждому Run (§22.5).
  const onPauseAll = useCallback(() => {
    if (selectedId === null) return;
    ecpAction.run({
      title: t("ecp.target.pauseAll"),
      description: t("ecp.target.pauseAllDesc", { count: activeRunsCount(sessions, runs) }),
      execute: async () => {
        const result = await pauseTargetRuns(selectedId);
        const items = (result.results ?? [])
          .map((run) => {
            const key = pauseRunStatusKey(run.status);
            const label = key === null ? run.status : t(key);
            const note = run.errors?.length ? run.errors.join("; ") : (run.detail ?? "");
            return `${run.run_id}: ${label}${note === "" ? "" : ` (${note})`}`;
          })
          .join("; ");
        setStatus(items === "" ? t("ecp.target.pauseAllNoRuns") : t("ecp.target.pauseAllSummary", { items }));
        return { application: result.application ?? null };
      },
      onDone: () => setExecVersion((value) => value + 1),
    });
  }, [ecpAction, runs, sessions, selectedId, t]);

  // Emergency Stop (§9.5/§7.8): без confirm — только анонс (§16.3), затем повтор.
  const onEmergencyStop = useCallback(() => {
    if (selectedId === null) return;
    const targetName = detail?.target.name ?? selectedId;
    ecpAction.run({
      title: t("ecp.confirm.emergencyTitle"),
      description: t("ecp.confirm.emergencyDesc", { target: targetName }),
      limitsNote: t("ecp.confirm.limitsNote"),
      confirmLabel: t("ecp.action.emergencyStop"),
      execute: (confirm) => emergencyStopTarget(selectedId, { confirm }),
      onDone: () => setExecVersion((value) => value + 1),
    });
  }, [detail?.target.name, ecpAction, selectedId, t]);

  return (
    <div className="screen execenv-screen">
      <header className="screen-header">
        <div>
          <h1>{t("nav.executionEnvs")}</h1>
          <div className="screen-subtitle">{t("execenv.subtitle")}</div>
        </div>
        <Button variant="primary" icon={<PlusIcon />} onClick={() => setCreateOpen(true)}>
          {t("execenv.add")}
        </Button>
      </header>

      {listError !== null && <div className="execenv-error">{t("execenv.loadError", { error: listError })}</div>}
      {status !== null && selectedId === null && <p className="execenv-status">{status}</p>}
      {ecpAction.status !== null && <p className="ecp-status">{ecpAction.status}</p>}
      {ecpAction.error !== null && <p className="ecp-status ecp-status--error">{ecpAction.error}</p>}

      {loading ? (
        <Spinner label={t("execenv.loading")} />
      ) : selectedId !== null && detail !== null && detail.target.id === selectedId ? (
        <TargetDetailView
          detail={detail}
          mandates={mandates}
          status={status}
          runs={runs}
          events={events}
          sessions={sessions}
          scrollToSection={scrollSection}
          onRunAction={onRunAction}
          onOpenLiveView={(runId) => requestLiveView({ runId, targetId: detail.target.id })}
          onPauseAll={onPauseAll}
          onEmergencyStop={onEmergencyStop}
          onBack={() => {
            setSelectedId(null);
            setScrollSection(null);
            setStatus(null);
          }}
          onRename={(name) =>
            void action(() => updateTarget({ target_id: detail.target.id, name }), t("execenv.nameSaved"), () =>
              loadDetail(detail.target.id),
            )
          }
          onToggleAvailability={(enable) =>
            void action(
              () => updateTarget({ target_id: detail.target.id, availability: enable ? "enabled" : "paused" }),
              t("execenv.availabilityUpdated"),
              () => loadDetail(detail.target.id),
            )
          }
          onRevokeTarget={() =>
            void action(() => revokeTarget(detail.target.id), t("execenv.revokedNotice"), () => {
              setSelectedId(null);
            })
          }
          onAddWorkspace={(draft) => onAddWorkspace(detail.target, draft)}
          onDeleteWorkspace={(workspace) => onDeleteWorkspace(detail.target, workspace)}
          onRevokeMandate={onRevokeMandate}
        />
      ) : targets.length === 0 ? (
        <EmptyState title={t("execenv.empty")} description={t("execenv.emptyDesc")} />
      ) : (
        <div className="execenv-grid">
          {targets.map((target) => (
            <TargetCard
              key={target.id}
              target={target}
              onOpen={() => setSelectedId(target.id)}
              onToggleAvailability={() => onToggleAvailability(target)}
              onRevoke={() => onRevoke(target)}
              onReinstate={() => onReinstate(target)}
              onDelete={() => setPendingDelete(target)}
            />
          ))}
        </div>
      )}

      {selectedId === null && <CredentialsPanel />}

      <Modal
        open={pendingDelete !== null}
        title={t("execenv.deleteTargetConfirm")}
        onClose={() => setPendingDelete(null)}
        footer={
          <>
            <Button variant="ghost" onClick={() => setPendingDelete(null)}>
              {t("common.cancel")}
            </Button>
            <Button
              variant="danger"
              icon={<TrashIcon />}
              onClick={() => pendingDelete !== null && onDeleteTarget(pendingDelete)}
            >
              {t("execenv.delete")}
            </Button>
          </>
        }
      >
        <p>{t("execenv.deleteTargetWarning")}</p>
      </Modal>

      <TargetCreateForm
        open={createOpen}
        error={createError}
        onSubmit={onCreate}
        onClose={() => {
          setCreateOpen(false);
          setCreateError(null);
        }}
      />
      {ecpAction.dialog}
    </div>
  );
}

export { TargetCard } from "./TargetCard";
export { TargetDetailView } from "./TargetDetailView";
export { TargetCreateForm } from "./TargetCreateForm";
export * from "./targetsModel";
