/**
 * Карточка среды (§3.4): имя, тип, подключение, состояние, возможности,
 * рабочие области (§2.2) и активные мандаты (§13.4). Управление доступностью —
 * §3.5: приостановить/включить, отозвать (с подтверждением), удалить область.
 * Секреты и чувствительные параметры подключения не отображаются.
 */

import { useState } from "react";
import type { ReactNode } from "react";

import type {
  DesktopMandate,
  ExecutionTargetDetail,
  ExecutionWorkspace,
  ExecutionWorkspaceKind,
} from "../../api/types";
import { Badge, Button, Card, Input, Select } from "../../design";
import { useLocale } from "../../i18n";
import type { MessageKey } from "../../i18n";
import { ConfirmDialog } from "../../shared/ConfirmDialog";
import { BanIcon, FolderIcon, KeyIcon, PauseIcon, PlayIcon, PlusIcon } from "./icons";
import { targetIcon } from "./TargetCard";
import {
  connectionLabelKey,
  connectionTone,
  formatLastSeen,
  isRevoked,
  limitsSummary,
  mandateRelatedToTarget,
  scopeKindKey,
  scopeRefId,
  shortId,
  trustLabelKey,
  trustTone,
  typeLabelKey,
  workspaceKindKey,
} from "./targetsModel";

const WORKSPACE_KINDS: ExecutionWorkspaceKind[] = ["repository", "directory", "project", "native"];

export interface WorkspaceDraft {
  name: string;
  kind: ExecutionWorkspaceKind;
  root_path: string;
}

export interface TargetDetailViewProps {
  detail: ExecutionTargetDetail;
  mandates: DesktopMandate[];
  status?: string | null;
  onBack: () => void;
  onRename: (name: string) => void;
  onToggleAvailability: (enable: boolean) => void;
  onRevokeTarget: () => void;
  onAddWorkspace: (draft: WorkspaceDraft) => void;
  onDeleteWorkspace: (workspace: ExecutionWorkspace) => void;
  onRevokeMandate: (mandate: DesktopMandate) => void;
}

function Field({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="execenv-field">
      <span className="execenv-meta-label">{label}</span>
      <span>{children}</span>
    </div>
  );
}

export function TargetDetailView({
  detail,
  mandates,
  status,
  onBack,
  onRename,
  onToggleAvailability,
  onRevokeTarget,
  onAddWorkspace,
  onDeleteWorkspace,
  onRevokeMandate,
}: TargetDetailViewProps) {
  const { t } = useLocale();
  const target = detail.target;
  const revoked = isRevoked(target);
  const [nameDraft, setNameDraft] = useState(target.name);
  const [workspaceDraft, setWorkspaceDraft] = useState<WorkspaceDraft>({
    name: "",
    kind: "repository",
    root_path: "",
  });
  const [pendingRevoke, setPendingRevoke] = useState(false);
  const [pendingWorkspace, setPendingWorkspace] = useState<ExecutionWorkspace | null>(null);

  const related = mandates
    .filter((mandate) => mandateRelatedToTarget(mandate, target, detail.workspaces))
    .map((mandate) => mandate.id);
  const sortedMandates = [...mandates].sort(
    (a, b) => Number(related.includes(b.id)) - Number(related.includes(a.id)),
  );

  return (
    <div className="execenv-detail">
      <Button size="sm" variant="ghost" onClick={onBack}>
        {t("execenv.backToList")}
      </Button>

      <Card
        title={
          <span className="execenv-card-title">
            <span className="execenv-card-icon" aria-hidden="true">
              {targetIcon(target.type)}
            </span>
            {target.name}
          </span>
        }
        subtitle={
          <span className="execenv-badges">
            <Badge tone="neutral">{t(typeLabelKey(target.type))}</Badge>
            <Badge tone={trustTone(target.trust_level)}>{t(trustLabelKey(target.trust_level))}</Badge>
            <Badge tone={connectionTone(target.connection_state)}>
              {t(connectionLabelKey(target.connection_state))}
            </Badge>
            {revoked && <Badge tone="danger">{t("execenv.state.revoked")}</Badge>}
          </span>
        }
      >
        {revoked && <p className="execenv-notice">{t("execenv.revokedNotice")}</p>}
        {status !== undefined && status !== null && <p className="execenv-status">{status}</p>}

        <div className="execenv-rename">
          <Input
            label={t("execenv.fieldName")}
            value={nameDraft}
            onValueChange={setNameDraft}
            disabled={revoked}
          />
          <Button
            size="sm"
            variant="primary"
            disabled={revoked || nameDraft.trim() === "" || nameDraft.trim() === target.name}
            onClick={() => onRename(nameDraft.trim())}
          >
            {t("common.save")}
          </Button>
        </div>

        <div className="execenv-meta">
          <Field label={t("execenv.fieldAdapter")}>
            <code>{target.adapter || "—"}</code>
          </Field>
          <Field label={t("execenv.fieldNode")}>
            <code>{target.node_id || "—"}</code>
          </Field>
          <Field label={t("execenv.fieldState")}>{t(connectionLabelKey(target.connection_state))}</Field>
          <Field label={t("execenv.fieldLastSeen")}>{formatLastSeen(detail.last_seen_at)}</Field>
          <Field label={t("execenv.fieldActiveSessions")}>{detail.active_sessions}</Field>
          <Field label={t("execenv.fieldRegistered")}>{formatLastSeen(target.registered_at)}</Field>
          <Field label={t("execenv.fieldUpdated")}>{formatLastSeen(target.updated_at)}</Field>
        </div>

        <div className="execenv-section">
          <h3>{t("execenv.capabilities")}</h3>
          {target.capabilities.length === 0 ? (
            <p className="execenv-muted">{t("execenv.capabilitiesEmpty")}</p>
          ) : (
            <span className="execenv-badges">
              {target.capabilities.map((capability) => (
                <Badge key={capability} tone="info">
                  {capability}
                </Badge>
              ))}
            </span>
          )}
        </div>

        {!revoked && (
          <div className="execenv-actions execenv-actions--bar">
            <Button
              size="sm"
              onClick={() => onToggleAvailability(!target.enabled)}
              icon={target.enabled ? <PauseIcon /> : <PlayIcon />}
            >
              {target.enabled ? t("execenv.pause") : t("execenv.enable")}
            </Button>
            <Button size="sm" variant="danger" onClick={() => setPendingRevoke(true)} icon={<BanIcon />}>
              {t("execenv.revoke")}
            </Button>
          </div>
        )}
      </Card>

      <Card title={t("execenv.workspaces")} subtitle={t("execenv.workspacesCountLabel", { count: detail.workspaces.length })}>
        {detail.workspaces.length === 0 ? (
          <p className="execenv-muted">{t("execenv.workspacesEmpty")}</p>
        ) : (
          <ul className="execenv-list">
            {detail.workspaces.map((workspace) => (
              <li key={workspace.id} className="execenv-list-row">
                <span className="execenv-list-icon" aria-hidden="true">
                  <FolderIcon />
                </span>
                <span className="execenv-list-main">
                  <strong>{workspace.name}</strong>
                  <Badge tone="neutral">{t(workspaceKindKey(workspace.kind))}</Badge>
                  {workspace.root_path !== "" && <code className="execenv-muted">{workspace.root_path}</code>}
                </span>
                {!revoked && (
                  <Button size="sm" variant="ghost" onClick={() => setPendingWorkspace(workspace)}>
                    {t("common.delete")}
                  </Button>
                )}
              </li>
            ))}
          </ul>
        )}

        {!revoked && (
          <div className="execenv-ws-form">
            <Input
              label={t("execenv.workspaceName")}
              value={workspaceDraft.name}
              onValueChange={(name) => setWorkspaceDraft((draft) => ({ ...draft, name }))}
            />
            <Select
              label={t("execenv.workspaceKindLabel")}
              value={workspaceDraft.kind}
              options={WORKSPACE_KINDS.map((kind) => ({ value: kind, label: t(workspaceKindKey(kind)) }))}
              onValueChange={(kind) =>
                setWorkspaceDraft((draft) => ({ ...draft, kind: kind as ExecutionWorkspaceKind }))
              }
            />
            <Input
              label={t("execenv.workspaceRoot")}
              value={workspaceDraft.root_path}
              onValueChange={(root_path) => setWorkspaceDraft((draft) => ({ ...draft, root_path }))}
              placeholder="/home/user/project"
            />
            <Button
              size="sm"
              variant="primary"
              icon={<PlusIcon />}
              disabled={workspaceDraft.name.trim() === ""}
              onClick={() => {
                onAddWorkspace({
                  name: workspaceDraft.name.trim(),
                  kind: workspaceDraft.kind,
                  root_path: workspaceDraft.root_path.trim(),
                });
                setWorkspaceDraft({ name: "", kind: "repository", root_path: "" });
              }}
            >
              {t("execenv.addWorkspace")}
            </Button>
          </div>
        )}
      </Card>

      <Card title={t("execenv.mandates")} subtitle={t("execenv.mandatesSub")}>
        {mandates.length === 0 ? (
          <p className="execenv-muted">{t("execenv.mandatesEmpty")}</p>
        ) : (
          <>
            <table className="execenv-table">
              <thead>
                <tr>
                  <th>{t("execenv.mandateScope")}</th>
                  <th>{t("execenv.mandateLimits")}</th>
                  <th>{t("execenv.mandateExpires")}</th>
                  <th aria-label={t("execenv.mandateRevoke")} />
                </tr>
              </thead>
              <tbody>
                {sortedMandates.map((mandate) => {
                  const scopeKind = mandate.scope?.kind ?? mandate.scope_kind ?? "";
                  const kindKey: MessageKey | null = scopeKindKey(scopeKind);
                  const scopeId = scopeRefId(mandate.scope ?? { kind: scopeKind }) || mandate.scope_id || "—";
                  return (
                    <tr key={mandate.id} title={mandate.id}>
                      <td>
                        <span className="execenv-badges">
                          <KeyIcon />
                          <span>{kindKey !== null ? t(kindKey) : scopeKind}</span>
                          <code>{shortId(scopeId)}</code>
                          {related.includes(mandate.id) && (
                            <Badge tone="accent">{t("execenv.mandateThisTarget")}</Badge>
                          )}
                        </span>
                      </td>
                      <td className="execenv-muted">{limitsSummary(mandate.limits) || "—"}</td>
                      <td>{mandate.expires_at ? formatLastSeen(mandate.expires_at) : t("execenv.mandateNever")}</td>
                      <td>
                        <Button size="sm" variant="danger" onClick={() => onRevokeMandate(mandate)}>
                          {t("execenv.mandateRevoke")}
                        </Button>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
            <p className="execenv-muted">{t("execenv.mandateLinkNote")}</p>
          </>
        )}
      </Card>

      <ConfirmDialog
        open={pendingRevoke}
        title={t("execenv.revoke")}
        description={t("execenv.revokeConfirm", { name: target.name })}
        confirmLabel={t("execenv.revoke")}
        onConfirm={onRevokeTarget}
        onClose={() => setPendingRevoke(false)}
      />
      <ConfirmDialog
        open={pendingWorkspace !== null}
        title={t("common.delete")}
        description={t("execenv.workspaceDeleteConfirm", { name: pendingWorkspace?.name ?? "" })}
        onConfirm={() => {
          if (pendingWorkspace !== null) {
            onDeleteWorkspace(pendingWorkspace);
          }
        }}
        onClose={() => setPendingWorkspace(null)}
      />
    </div>
  );
}
