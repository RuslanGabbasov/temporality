/**
 * Форма подписки Watch (docs/execution-control-plane.md §13.2): компактная, по
 * образцу `TargetCreateForm` — имя, область действия (§13.1), типы событий,
 * минимальная важность (§12.2), каналы доставки (§13.4), режим агрегации,
 * срок действия и активность. Ошибки валидации — ключи i18n из модели.
 */

import { useState } from "react";

import { Button, Input, Modal, Select, Toggle } from "../../design";
import { useLocale, type MessageKey } from "../../i18n";

import {
  AGGREGATION_KEYS,
  CHANNEL_KEYS,
  SCOPE_KEYS,
  SEVERITY_KEYS,
  WATCH_AGGREGATIONS,
  WATCH_CHANNELS,
  WATCH_SCOPE_TYPES,
  WATCH_SEVERITIES,
  emptyWatchDraft,
  validateWatchDraft,
  type WatchDraft,
} from "./model";

export interface WatchFormFieldsProps {
  draft: WatchDraft;
  onChange: (draft: WatchDraft) => void;
  /** Ключ сообщения об ошибке валидации (§13.2). */
  error?: string | null;
}

/** Поля формы (без Modal) — рендерятся и тестируются отдельно. */
export function WatchFormFields({ draft, onChange, error }: WatchFormFieldsProps) {
  const { t } = useLocale();
  return (
    <div className="ecp-watch-form">
      <Input
        label={t("ecp.watch.field.name")}
        value={draft.name}
        onValueChange={(name) => onChange({ ...draft, name })}
      />
      <Select
        label={t("ecp.watch.field.scopeType")}
        value={draft.scope_type}
        options={WATCH_SCOPE_TYPES.map((value) => ({ value, label: t(SCOPE_KEYS[value]) }))}
        onValueChange={(scope_type) => onChange({ ...draft, scope_type })}
      />
      <Input
        label={t("ecp.watch.field.scopeRef")}
        value={draft.scope_ref}
        hint={t("ecp.watch.hint.scopeRef")}
        onValueChange={(scope_ref) => onChange({ ...draft, scope_ref })}
      />
      <Input
        label={t("ecp.watch.field.eventTypes")}
        value={draft.eventTypesText}
        hint={t("ecp.watch.hint.eventTypes")}
        onValueChange={(eventTypesText) => onChange({ ...draft, eventTypesText })}
      />
      <Select
        label={t("ecp.watch.field.minSeverity")}
        value={draft.min_severity}
        options={WATCH_SEVERITIES.map((value) => ({ value, label: t(SEVERITY_KEYS[value]) }))}
        onValueChange={(min_severity) => onChange({ ...draft, min_severity })}
      />
      <fieldset className="ecp-watch-form__set">
        <legend>{t("ecp.watch.field.channels")}</legend>
        {WATCH_CHANNELS.map((channel) => (
          <Toggle
            key={channel}
            checked={draft.channels.includes(channel)}
            label={t(CHANNEL_KEYS[channel])}
            onChange={(checked) =>
              onChange({
                ...draft,
                channels: checked
                  ? [...draft.channels, channel]
                  : draft.channels.filter((value) => value !== channel),
              })
            }
          />
        ))}
        <p className="ecp-muted">{t("ecp.watch.hint.channels")}</p>
      </fieldset>
      <Select
        label={t("ecp.watch.field.aggregation")}
        value={draft.aggregation}
        options={WATCH_AGGREGATIONS.map((value) => ({ value, label: t(AGGREGATION_KEYS[value]) }))}
        onValueChange={(aggregation) => onChange({ ...draft, aggregation })}
      />
      <Input
        label={t("ecp.watch.field.expiresAt")}
        type="datetime-local"
        value={draft.expiresAt}
        hint={t("ecp.watch.hint.expiresAt")}
        onValueChange={(expiresAt) => onChange({ ...draft, expiresAt })}
      />
      <Toggle
        checked={draft.enabled}
        label={t("ecp.watch.field.enabled")}
        onChange={(enabled) => onChange({ ...draft, enabled })}
      />
      {error !== undefined && error !== null && (
        <p className="ecp-status ecp-status--error">{t(error as MessageKey)}</p>
      )}
    </div>
  );
}

export interface WatchFormProps {
  open: boolean;
  /** Редактируемая подписка; `null` — создание (§13.2). */
  initial?: WatchDraft | null;
  error?: string | null;
  onSubmit: (draft: WatchDraft) => void;
  onClose: () => void;
}

export function WatchForm({ open, initial, error, onSubmit, onClose }: WatchFormProps) {
  const { t } = useLocale();
  const [draft, setDraft] = useState<WatchDraft>(initial ?? emptyWatchDraft());
  const [validation, setValidation] = useState<string | null>(null);

  const submit = () => {
    const problem = validateWatchDraft(draft);
    setValidation(problem);
    if (problem !== null) return;
    onSubmit(draft);
  };

  return (
    <Modal
      open={open}
      title={initial == null ? t("ecp.watch.createTitle") : t("ecp.watch.editTitle")}
      onClose={onClose}
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            {t("common.cancel")}
          </Button>
          <Button variant="primary" onClick={submit} disabled={draft.name.trim() === ""}>
            {t("ecp.watch.save")}
          </Button>
        </>
      }
    >
      <WatchFormFields draft={draft} onChange={setDraft} error={validation ?? error} />
    </Modal>
  );
}
