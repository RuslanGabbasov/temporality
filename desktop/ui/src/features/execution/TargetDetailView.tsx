/**
 * Target Monitor (docs/execution-control-plane.md §9): сводка среды (§3.4),
 * активные Run (§9.3), активность среды (§9.4: операции, изменения, процессы,
 * сеть, ошибки — с привязкой к Run, когда она достоверна), активные мандаты
 * (§13.4) и экстренное управление (§9.5: Pause all, Emergency Stop).
 * Управление доступностью — §3.5. Секреты и чувствительные параметры
 * подключения не отображаются; без данных — честное «нет данных» (§2.5).
 */

import { useEffect, useRef, useState } from "react";
import type { ReactNode } from "react";

import type { EcpExecutionEvent, EcpRunRow, EcpSession } from "../../api/ecpTypes";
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
import { listSecrets, type SecretRow } from "../../api/secretsApi";
import { probeSshHostKey } from "./targetsApi";
import { BanIcon, FolderIcon, KeyIcon, PauseIcon, PlayIcon, PlusIcon } from "./icons";
import { targetIcon } from "./TargetCard";
import { RunRow } from "../controlRoom/RunRow";
import { EmergencyIcon } from "../controlRoom/icons";
import { eventSummary } from "../liveView/model";
import {
  connectionLabelKey,
  connectionTone,
  emptySshDraft,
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
  type SshConnectionDraft,
} from "./targetsModel";

const WORKSPACE_KINDS: ExecutionWorkspaceKind[] = ["repository", "directory", "project", "native"];

/** Состояние сессии → ключ словаря (§14.3: производные состояния). */
export function sessionStateKey(state: string): MessageKey {
  switch (state) {
    case "created":
      return "ecp.sessions.state.created";
    case "connecting":
      return "ecp.sessions.state.connecting";
    case "connected":
      return "ecp.sessions.state.connected";
    case "degraded":
      return "ecp.sessions.state.degraded";
    case "disconnecting":
      return "ecp.sessions.state.disconnecting";
    case "disconnected":
      return "ecp.sessions.state.disconnected";
    case "failed":
      return "ecp.sessions.state.failed";
    case "revoked":
      return "ecp.sessions.state.revoked";
    default:
      return "ecp.sessions.state.unknown";
  }
}

export interface WorkspaceDraft {
  name: string;
  kind: ExecutionWorkspaceKind;
  root_path: string;
  /** Настройки подключения (§2.2) — только для ssh-среды; секретов нет (§9). */
  ssh: SshConnectionDraft;
}

export interface TargetDetailViewProps {
  detail: ExecutionTargetDetail;
  mandates: DesktopMandate[];
  status?: string | null;
  /** Активные Run среды (§9.3): control-room по correlation.target_id. */
  runs?: EcpRunRow[];
  /** Активность среды (§9.4): события target_id с привязкой к Run. */
  events?: EcpExecutionEvent[];
  /** Сессии среды (§3.5/§9.2): `GET /v1/desktop/sessions` — живые и закрытые. */
  sessions?: EcpSession[];
  /** Якорь раздела карточки («mandates» — к активным мандатам, §8.5). */
  scrollToSection?: "mandates" | "runs" | "activity" | null;
  onBack: () => void;
  onRename: (name: string) => void;
  onToggleAvailability: (enable: boolean) => void;
  onRevokeTarget: () => void;
  onAddWorkspace: (draft: WorkspaceDraft) => void;
  onDeleteWorkspace: (workspace: ExecutionWorkspace) => void;
  onRevokeMandate: (mandate: DesktopMandate) => void;
  /** Быстрое вмешательство Run (§9.3 «доступные вмешательства»). */
  onRunAction?: (run: EcpRunRow, kind: "pause" | "resume" | "stop") => void;
  onOpenLiveView?: (runId: string) => void;
  /** «Приостановить все исполнения» (§9.5). */
  onPauseAll?: () => void;
  /** Emergency Stop (§9.5) — с подтверждением. */
  onEmergencyStop?: () => void;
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
  runs = [],
  events = [],
  sessions = [],
  scrollToSection = null,
  onBack,
  onRename,
  onToggleAvailability,
  onRevokeTarget,
  onAddWorkspace,
  onDeleteWorkspace,
  onRevokeMandate,
  onRunAction,
  onOpenLiveView,
  onPauseAll,
  onEmergencyStop,
}: TargetDetailViewProps) {
  const { t, locale } = useLocale();
  const target = detail.target;
  const revoked = isRevoked(target);
  const [nameDraft, setNameDraft] = useState(target.name);
  const [workspaceDraft, setWorkspaceDraft] = useState<WorkspaceDraft>({
    name: "",
    kind: "repository",
    root_path: "",
    ssh: emptySshDraft,
  });
  // Учётные данные Credential Broker — для выбора credential_ref (§9).
  const [secrets, setSecrets] = useState<SecretRow[]>([]);
  useEffect(() => {
    void listSecrets()
      .then(setSecrets)
      .catch(() => setSecrets([]));
  }, []);
  const [pendingRevoke, setPendingRevoke] = useState(false);
  const [pendingWorkspace, setPendingWorkspace] = useState<ExecutionWorkspace | null>(null);
  const [probing, setProbing] = useState(false);
  const [probeError, setProbeError] = useState<string | null>(null);

  // Отпечаток host key (§15.1): проба рукопожатия без аутентификации —
  // значение заполняет поле пиннинга, пиннинг остаётся обязательным.
  const fetchFingerprint = async () => {
    const host = workspaceDraft.ssh.host.trim();
    if (host === "") {
      setProbeError(t("execenv.hostRequired"));
      return;
    }
    setProbing(true);
    setProbeError(null);
    try {
      const fingerprint = await probeSshHostKey(host, Number(workspaceDraft.ssh.port.trim()) || 22);
      setWorkspaceDraft((draft) => ({ ...draft, ssh: { ...draft.ssh, host_key_fingerprint: fingerprint } }));
    } catch (cause) {
      setProbeError(cause instanceof Error ? cause.message : String(cause));
    } finally {
      setProbing(false);
    }
  };
  // Подключение наследуется от базовой рабочей области (§2.2): если оно уже
  // настроено, форма не спрашивает хост/учётные данные/отпечаток повторно.
  const hasConfiguredConnection = detail.workspaces.some((workspace) => Boolean(workspace.connection?.host));
  const sectionRefs = useRef<Record<string, HTMLElement | null>>({});

  // Якорь раздела (§8.5 «Open active Mandates») — прокрутка к блоку карточки.
  useEffect(() => {
    if (scrollToSection !== null) {
      sectionRefs.current[scrollToSection]?.scrollIntoView({ behavior: "smooth", block: "start" });
    }
  }, [scrollToSection]);

  const activeRuns = runs.filter((run) => run.status === "running" || run.control_state === "paused");
  const openOperations = runs.filter((run) => run.current_operation != null).length;
  const activeSessions = sessions.filter((session) => session.closed !== true);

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
          <div className="execenv-field execenv-field--sessions">
            <span className="execenv-meta-label">{t("ecp.sessions.label")}</span>
            {sessions.length === 0 ? (
              <span className="execenv-muted">{t("ecp.sessions.empty")}</span>
            ) : (
              <ul className="execenv-sessionlist">
                {sessions.map((session) => (
                  <li key={session.id}>
                    <code title={session.id}>{shortId(session.id)}</code>
                    <Badge tone={session.closed === true ? "neutral" : "info"}>
                      {t(sessionStateKey(session.state))}
                    </Badge>
                    <span className="execenv-muted">{session.adapter || "—"}</span>
                    <span className="execenv-muted">{formatLastSeen(session.last_active)}</span>
                    {session.close_reason !== undefined && session.close_reason !== "" && (
                      <span className="execenv-muted">
                        {t("ecp.sessions.closeReason")}: {session.close_reason}
                      </span>
                    )}
                  </li>
                ))}
              </ul>
            )}
          </div>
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

      {/* Активные Run на среде (§9.3) */}
      <div ref={(node) => { sectionRefs.current.runs = node; }}>
        <Card title={t("ecp.target.runs")} subtitle={t("ecp.target.runsSub", { count: activeRuns.length })}>
          {activeRuns.length === 0 ? (
            <p className="execenv-muted">{t("ecp.target.runsEmpty")}</p>
          ) : (
            <div className="execenv-runlist">
              {activeRuns.map((run) => (
                <RunRow
                  key={run.run_id}
                  run={run}
                  targetName={target.name}
                  actions={{
                    onOpenLive: (row) => onOpenLiveView?.(row.run_id),
                    onPause: (row) => onRunAction?.(row, "pause"),
                    onResume: (row) => onRunAction?.(row, "resume"),
                    onStop: (row) => onRunAction?.(row, "stop"),
                  }}
                />
              ))}
            </div>
          )}
        </Card>
      </div>

      {/* Активность среды (§9.4) */}
      <div ref={(node) => { sectionRefs.current.activity = node; }}>
        <Card title={t("ecp.target.activity")} subtitle={t("ecp.target.activitySub")}>
          {events.length === 0 ? (
            <p className="execenv-muted">{t("ecp.live.noSectionData")}</p>
          ) : (
            <ol className="execenv-activity">
              {events.map((event) => (
                <li key={event.event_id}>
                  <span className="execenv-muted">
                    {event.timestamp !== ""
                      ? new Date(event.timestamp).toLocaleString(locale, {
                          hour: "2-digit",
                          minute: "2-digit",
                          day: "numeric",
                          month: "short",
                        })
                      : "—"}
                  </span>
                  <code>{event.event_type}</code>
                  <span>{eventSummary(event)}</span>
                  {event.correlation.run_id !== undefined && event.correlation.run_id !== "" && (
                    <button
                      type="button"
                      className="execenv-link"
                      onClick={() => onOpenLiveView?.(event.correlation.run_id as string)}
                    >
                      {t("ecp.target.eventRun", { id: event.correlation.run_id })}
                    </button>
                  )}
                </li>
              ))}
            </ol>
          )}
        </Card>
      </div>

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
                  {/* Подключение (§2.2): метаданные, не секреты (§9). */}
                  {workspace.connection && (
                    <code className="execenv-muted">
                      {`${workspace.connection.user ? `${workspace.connection.user}@` : ""}${workspace.connection.host}${workspace.connection.port ? `:${workspace.connection.port}` : ""}`}
                    </code>
                  )}
                  {workspace.connection?.credential_ref && (
                    <code className="execenv-muted" title={t("execenv.sshCredentialRef")}>
                      {workspace.connection.credential_ref}
                    </code>
                  )}
                  {workspace.connection?.host_key_fingerprint && (
                    <code className="execenv-muted" title={t("execenv.sshHostKeyFingerprint")}>
                      {workspace.connection.host_key_fingerprint}
                    </code>
                  )}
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
                  ssh: workspaceDraft.ssh,
                });
                setWorkspaceDraft({ name: "", kind: "repository", root_path: "", ssh: emptySshDraft });
              }}
            >
              {t("execenv.addWorkspace")}
            </Button>
            {target.adapter === "ssh" && !hasConfiguredConnection && (
              <fieldset className="execenv-fieldset">
                <legend>{t("execenv.sshSettings")}</legend>
                <Input
                  label={t("execenv.sshHost")}
                  value={workspaceDraft.ssh.host}
                  onValueChange={(host) => setWorkspaceDraft((draft) => ({ ...draft, ssh: { ...draft.ssh, host } }))}
                />
                <Input
                  label={t("execenv.sshPort")}
                  value={workspaceDraft.ssh.port}
                  onValueChange={(port) => setWorkspaceDraft((draft) => ({ ...draft, ssh: { ...draft.ssh, port } }))}
                />
                <Input
                  label={t("execenv.sshUser")}
                  value={workspaceDraft.ssh.user}
                  onValueChange={(user) => setWorkspaceDraft((draft) => ({ ...draft, ssh: { ...draft.ssh, user } }))}
                />
                <Select
                  label={t("execenv.sshCredentialRef")}
                  value={workspaceDraft.ssh.credential_ref}
                  options={[
                    { value: "", label: t("execenv.credentialsSelect") },
                    ...secrets.filter((secret) => secret.has_value).map((secret) => ({ value: secret.name, label: secret.name })),
                  ]}
                  onValueChange={(credential_ref) => setWorkspaceDraft((draft) => ({ ...draft, ssh: { ...draft.ssh, credential_ref } }))}
                />
                <Input
                  label={t("execenv.sshHostKeyFingerprint")}
                  value={workspaceDraft.ssh.host_key_fingerprint}
                  onValueChange={(host_key_fingerprint) =>
                    setWorkspaceDraft((draft) => ({ ...draft, ssh: { ...draft.ssh, host_key_fingerprint } }))
                  }
                />
                <div className="execenv-probe-row">
                  <Button
                    size="sm"
                    variant="secondary"
                    disabled={probing || workspaceDraft.ssh.host.trim() === ""}
                    onClick={() => void fetchFingerprint()}
                  >
                    {probing ? t("execenv.fetchingFingerprint") : t("execenv.fetchFingerprint")}
                  </Button>
                  {probeError !== null && <span className="execenv-error">{probeError}</span>}
                </div>
                <p className="execenv-muted">{t("execenv.settingsNote")}</p>
              </fieldset>
            )}
            {target.adapter === "ssh" && hasConfiguredConnection && (
              <p className="execenv-muted">{t("execenv.connectionInherited")}</p>
            )}
          </div>
        )}
      </Card>

      <div ref={(node) => { sectionRefs.current.mandates = node; }}>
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
      </div>

      {/* Экстренное управление (§9.5): число затрагиваемых Run/сессий/операций.
          У отозванной среды управление скрыто (§3.5) — действий быть не может. */}
      {!revoked && (
        <Card title={t("ecp.target.emergency")} subtitle={t("ecp.target.emergencySub")}>
          <p className="execenv-muted">
            {t("ecp.target.emergencyPreview", {
              runs: activeRuns.length,
              sessions: activeSessions.length,
              operations: openOperations,
            })}
          </p>
          <div className="execenv-actions execenv-actions--bar">
            <Button
              size="sm"
              icon={<PauseIcon />}
              disabled={activeRuns.length === 0 || onPauseAll === undefined}
              onClick={() => onPauseAll?.()}
            >
              {t("ecp.target.pauseAll")}
            </Button>
            <Button
              size="sm"
              variant="danger"
              icon={<EmergencyIcon />}
              disabled={onEmergencyStop === undefined}
              onClick={() => onEmergencyStop?.()}
            >
              {t("ecp.action.emergencyStop")}
            </Button>
          </div>
          <p className="execenv-muted">{t("ecp.confirm.limitsNote")}</p>
        </Card>
      )}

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
