/**
 * «Среды исполнения» (§13.2) — реестр сред: список карточек, карточка среды
 * (§3.4) с рабочими областями и активными мандатами (§13.4), управление
 * доступностью (§3.5) и регистрация server-сред (§3.1).
 */

import { useCallback, useEffect, useState } from "react";

import type {
  CreateExecutionTargetCommand,
  DesktopMandate,
  ExecutionTarget,
  ExecutionTargetDetail,
  ExecutionWorkspace,
} from "../../api/types";
import { Button, EmptyState, Spinner } from "../../design";
import { useLocale } from "../../i18n";
import { PlusIcon } from "./icons";
import { TargetCard } from "./TargetCard";
import { TargetCreateForm } from "./TargetCreateForm";
import { TargetDetailView, type WorkspaceDraft } from "./TargetDetailView";
import {
  createTarget,
  createWorkspace,
  deleteWorkspace,
  getTargetDetail,
  listMandates,
  listTargets,
  revokeMandate,
  revokeTarget,
  updateTarget,
} from "./targetsApi";
import { availabilityUpdate } from "./targetsModel";
import "./targets.css";

function errorMessage(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

export function ExecutionEnvsScreen() {
  const { t } = useLocale();
  const [loading, setLoading] = useState(true);
  const [targets, setTargets] = useState<ExecutionTarget[]>([]);
  const [listError, setListError] = useState<string | null>(null);
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [detail, setDetail] = useState<ExecutionTargetDetail | null>(null);
  const [mandates, setMandates] = useState<DesktopMandate[]>([]);
  const [status, setStatus] = useState<string | null>(null);
  const [createOpen, setCreateOpen] = useState(false);
  const [createError, setCreateError] = useState<string | null>(null);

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

  useEffect(() => {
    void refresh();
  }, [refresh]);

  useEffect(() => {
    if (selectedId !== null) {
      void loadDetail(selectedId);
    } else {
      setDetail(null);
      setMandates([]);
    }
  }, [selectedId, loadDetail]);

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

  const onRevoke = (target: ExecutionTarget) =>
    void action(() => revokeTarget(target.id), t("execenv.revokedNotice"), () => {
      if (selectedId === target.id) {
        setSelectedId(null);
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
      () => createWorkspace({ target_id: target.id, name: draft.name, kind: draft.kind, root_path: draft.root_path }),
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

      {loading ? (
        <Spinner label={t("execenv.loading")} />
      ) : selectedId !== null && detail !== null && detail.target.id === selectedId ? (
        <TargetDetailView
          detail={detail}
          mandates={mandates}
          status={status}
          onBack={() => {
            setSelectedId(null);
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
            />
          ))}
        </div>
      )}

      <TargetCreateForm
        open={createOpen}
        error={createError}
        onSubmit={onCreate}
        onClose={() => {
          setCreateOpen(false);
          setCreateError(null);
        }}
      />
    </div>
  );
}

export { TargetCard } from "./TargetCard";
export { TargetDetailView } from "./TargetDetailView";
export { TargetCreateForm } from "./TargetCreateForm";
export * from "./targetsModel";
