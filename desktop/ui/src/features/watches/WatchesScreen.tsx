/**
 * Экран «Подписки» (docs/execution-control-plane.md §13.1–§13.4): CRUD подписок
 * Watch — имя, область действия (§13.1), типы событий, минимальная важность
 * (§12.2), каналы доставки (§13.4), агрегация, срок действия и активность.
 * Self-scope: показываются только подписки пользователя. Данные — серверные
 * (§2.5); управляющие действия — иконками.
 */

import { useCallback, useState } from "react";

import type { EcpWatch } from "../../api/ecpTypes";
import {
  createWatch,
  deleteWatch,
  ecpErrorMessage,
  listWatches,
  updateWatch,
} from "../../api/ecpApi";
import { useAsync, useReloadOnEvents } from "../../app/useAsync";
import { Badge, Button, EmptyState, Spinner, Toggle } from "../../design";
import { useLocale } from "../../i18n";
import { ConfirmDialog } from "../../shared/ConfirmDialog";

import { BellIcon, PencilIcon, PlusIcon, TrashIcon } from "../alerts/icons";
import {
  AGGREGATION_KEYS,
  CHANNEL_KEYS,
  SCOPE_KEYS,
  SEVERITY_KEYS,
  buildCreateDraft,
  buildUpdateDraft,
  isExpired,
  watchToDraft,
  type WatchDraft,
} from "./model";
import { WatchForm } from "./WatchForm";
import "./watches.css";

/** События, обновляющие список подписок (§4.4). */
function isWatchEvent(type: string): boolean {
  return type.startsWith("watch.");
}

export { WatchForm, WatchFormFields } from "./WatchForm";
export * from "./model";

export function WatchesScreen() {
  const { t, locale } = useLocale();
  const [version, setVersion] = useState(0);
  const [formOpen, setFormOpen] = useState(false);
  const [editing, setEditing] = useState<EcpWatch | null>(null);
  const [deleting, setDeleting] = useState<EcpWatch | null>(null);
  const [formError, setFormError] = useState<string | null>(null);
  const [status, setStatus] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const reload = useCallback(() => setVersion((value) => value + 1), []);
  useReloadOnEvents(reload, isWatchEvent);

  const dataState = useAsync(() => listWatches(), [version]);
  const watches = dataState.data ?? [];

  const openCreate = () => {
    setEditing(null);
    setFormError(null);
    setFormOpen(true);
  };

  const openEdit = (watch: EcpWatch) => {
    setEditing(watch);
    setFormError(null);
    setFormOpen(true);
  };

  const submitForm = (draft: WatchDraft) => {
    setBusy(true);
    setFormError(null);
    const request =
      editing === null
        ? createWatch(buildCreateDraft(draft))
        : updateWatch(editing.id, buildUpdateDraft(draft, editing));
    request
      .then(() => {
        setBusy(false);
        setFormOpen(false);
        setStatus(t(editing === null ? "ecp.watch.created" : "ecp.watch.updated"));
        reload();
      })
      .catch((failure: unknown) => {
        setBusy(false);
        setFormError(ecpErrorMessage(failure));
      });
  };

  const toggleEnabled = (watch: EcpWatch) => {
    setBusy(true);
    setError(null);
    updateWatch(watch.id, { enabled: !(watch.enabled !== false) })
      .then(() => {
        setBusy(false);
        setStatus(t("ecp.watch.updated"));
        reload();
      })
      .catch((failure: unknown) => {
        setBusy(false);
        setError(ecpErrorMessage(failure));
      });
  };

  const confirmDelete = () => {
    const watch = deleting;
    if (watch === null) return;
    setBusy(true);
    setError(null);
    deleteWatch(watch.id)
      .then(() => {
        setBusy(false);
        setStatus(t("ecp.watch.deleted"));
        reload();
      })
      .catch((failure: unknown) => {
        setBusy(false);
        setError(ecpErrorMessage(failure));
      });
  };

  return (
    <div className="screen ecp-watches-screen">
      <div className="screen-subtitle">{t("ecp.watch.subtitle")}</div>

      <div className="ecp-toolbar">
        <Button size="sm" icon={<PlusIcon />} onClick={openCreate}>
          {t("ecp.watch.create")}
        </Button>
      </div>

      {status !== null && <p className="ecp-status">{status}</p>}
      {error !== null && <p className="ecp-status ecp-status--error">{error}</p>}
      {dataState.error !== undefined && (
        <div className="ecp-status ecp-status--error">{t("ecp.loadError", { error: dataState.error })}</div>
      )}

      {dataState.loading && dataState.data === undefined ? (
        <Spinner label={t("ecp.loading")} />
      ) : watches.length === 0 ? (
        <EmptyState title={t("ecp.watch.empty")} description={t("ecp.watch.emptyDesc")} />
      ) : (
        <div className="ecp-groups">
          {watches.map((watch) => {
            const expired = isExpired(watch);
            return (
              <article key={watch.id} className="ecp-row ecp-watch">
                <header className="ecp-row__header">
                  <span className="ecp-row__title ecp-watch__title">
                    <BellIcon /> {watch.name}
                  </span>
                  <span className="ecp-row__badges">
                    <Badge tone="info">{t(SCOPE_KEYS[watch.scope_type] ?? "ecp.watch.scope.risk")}</Badge>
                    <Badge tone={watch.enabled !== false ? "success" : "neutral"}>
                      {watch.enabled !== false
                        ? t("ecp.watch.field.enabled")
                        : t("ecp.alerts.status.expired")}
                    </Badge>
                    {expired && <Badge tone="warning">{t("ecp.watch.expired")}</Badge>}
                  </span>
                  <span className="ecp-row__actions">
                    <Button
                      size="sm"
                      variant="ghost"
                      icon={<PencilIcon />}
                      aria-label={t("ecp.watch.editTitle")}
                      title={t("ecp.watch.editTitle")}
                      onClick={() => openEdit(watch)}
                    />
                    <Button
                      size="sm"
                      variant="ghost"
                      icon={<TrashIcon />}
                      aria-label={t("ecp.watch.delete")}
                      title={t("ecp.watch.delete")}
                      onClick={() => setDeleting(watch)}
                    />
                  </span>
                </header>
                <dl className="ecp-row__meta">
                  <div className="ecp-meta-field">
                    <dt>{t("ecp.watch.field.scopeRef")}</dt>
                    <dd>{watch.scope_ref ? <code>{watch.scope_ref}</code> : "—"}</dd>
                  </div>
                  <div className="ecp-meta-field">
                    <dt>{t("ecp.watch.field.eventTypes")}</dt>
                    <dd>
                      {(watch.event_types ?? []).length > 0
                        ? watch.event_types.join(", ")
                        : t("ecp.watch.eventTypesAll")}
                    </dd>
                  </div>
                  <div className="ecp-meta-field">
                    <dt>{t("ecp.watch.field.minSeverity")}</dt>
                    <dd>
                      <Badge tone="neutral">{t(SEVERITY_KEYS[watch.min_severity] ?? "ecp.alerts.severity.informational")}</Badge>
                    </dd>
                  </div>
                  <div className="ecp-meta-field">
                    <dt>{t("ecp.watch.field.channels")}</dt>
                    <dd>
                      {(watch.channels ?? []).map((channel) => (
                        <Badge key={channel} tone="neutral">
                          {t(CHANNEL_KEYS[channel] ?? "ecp.watch.channel.in_app")}
                        </Badge>
                      ))}
                    </dd>
                  </div>
                  <div className="ecp-meta-field">
                    <dt>{t("ecp.watch.field.aggregation")}</dt>
                    <dd>{t(AGGREGATION_KEYS[watch.aggregation] ?? "ecp.watch.aggregation.immediate")}</dd>
                  </div>
                  <div className="ecp-meta-field">
                    <dt>{t("ecp.watch.field.expiresAt")}</dt>
                    <dd>
                      {watch.expires_at
                        ? new Date(watch.expires_at).toLocaleString(locale, {
                            hour: "2-digit",
                            minute: "2-digit",
                            day: "numeric",
                            month: "short",
                          })
                        : t("ecp.watch.expiresNever")}
                    </dd>
                  </div>
                </dl>
                <Toggle
                  checked={watch.enabled !== false}
                  label={t("ecp.watch.field.enabled")}
                  disabled={busy}
                  onChange={() => toggleEnabled(watch)}
                />
              </article>
            );
          })}
        </div>
      )}

      {formOpen && (
        <WatchForm
          key={editing?.id ?? "new"}
          open={formOpen}
          initial={editing === null ? null : watchToDraft(editing)}
          error={formError}
          onSubmit={submitForm}
          onClose={() => setFormOpen(false)}
        />
      )}

      <ConfirmDialog
        open={deleting !== null}
        title={t("ecp.watch.deleteTitle")}
        description={t("ecp.watch.deleteConfirm", { name: deleting?.name ?? "" })}
        confirmLabel={t("ecp.watch.delete")}
        onConfirm={confirmDelete}
        onClose={() => setDeleting(null)}
      />
    </div>
  );
}
