/**
 * Форма регистрации среды (§3.1, §13.2) для server-типов: имя, тип, адаптер,
 * доверие; для ssh — параметры подключения в Settings среды (host, port, user,
 * credential_ref, host_key_fingerprint). Секреты не вводятся и не показываются
 * (§3.4): пароли и ключи хранит Credential Broker, в форме — только ссылки.
 */

import { useState } from "react";

import type {
  CreateExecutionTargetCommand,
  ExecutionTargetType,
  TargetTrustLevel,
} from "../../api/types";
import { Button, Input, Modal, Select } from "../../design";
import { useLocale } from "../../i18n";
import {
  buildCreateTargetCommand,
  emptySshDraft,
  type SshConnectionDraft,
  type TargetCreateDraft,
} from "./targetsModel";

const TARGET_TYPES: ExecutionTargetType[] = ["server", "vm", "container"];
const ADAPTERS = ["ssh", "connector", "native"] as const;
const TRUST_LEVELS: TargetTrustLevel[] = ["standard", "trusted", "untrusted"];

export interface TargetCreateFieldsProps {
  draft: TargetCreateDraft;
  onChange: (draft: TargetCreateDraft) => void;
  error?: string | null;
}

/** Поля формы (без Modal) — рендерятся и тестируются отдельно. */
export function TargetCreateFields({ draft, onChange, error }: TargetCreateFieldsProps) {
  const { t } = useLocale();
  const sshField = (key: keyof SshConnectionDraft, label: string) => (
    <Input
      label={label}
      value={draft.ssh[key]}
      onValueChange={(value) => onChange({ ...draft, ssh: { ...draft.ssh, [key]: value } })}
    />
  );

  return (
    <div className="execenv-form">
      <Input
        label={t("execenv.fieldName")}
        value={draft.name}
        onValueChange={(name) => onChange({ ...draft, name })}
      />
      <Select
        label={t("execenv.fieldType")}
        value={draft.type}
        options={TARGET_TYPES.map((value) => ({ value, label: t(`execenv.type.${value}`) }))}
        onValueChange={(value) => onChange({ ...draft, type: value as ExecutionTargetType })}
      />
      <Select
        label={t("execenv.fieldAdapter")}
        value={draft.adapter}
        options={ADAPTERS.map((value) => ({ value, label: t(`execenv.adapter.${value}`) }))}
        onValueChange={(adapter) => onChange({ ...draft, adapter })}
      />
      <Select
        label={t("execenv.fieldTrust")}
        value={draft.trust}
        options={TRUST_LEVELS.map((value) => ({ value, label: t(`execenv.trust.${value}`) }))}
        onValueChange={(value) => onChange({ ...draft, trust: value as TargetTrustLevel })}
      />

      {draft.adapter === "ssh" && (
        <fieldset className="execenv-fieldset">
          <legend>{t("execenv.sshSettings")}</legend>
          {sshField("host", t("execenv.sshHost"))}
          {sshField("port", t("execenv.sshPort"))}
          {sshField("user", t("execenv.sshUser"))}
          {sshField("credential_ref", t("execenv.sshCredentialRef"))}
          {sshField("host_key_fingerprint", t("execenv.sshHostKeyFingerprint"))}
          <p className="execenv-muted">{t("execenv.settingsNote")}</p>
        </fieldset>
      )}

      {error !== undefined && error !== null && <p className="execenv-error">{error}</p>}
    </div>
  );
}

export interface TargetCreateFormProps {
  open: boolean;
  error?: string | null;
  onSubmit: (cmd: CreateExecutionTargetCommand) => void;
  onClose: () => void;
}

export function TargetCreateForm({ open, error, onSubmit, onClose }: TargetCreateFormProps) {
  const { t } = useLocale();
  const [draft, setDraft] = useState<TargetCreateDraft>({
    name: "",
    type: "server",
    adapter: "ssh",
    trust: "standard",
    ssh: emptySshDraft,
  });

  const submit = () => {
    const cmd = buildCreateTargetCommand(draft);
    if (cmd === null) {
      return;
    }
    onSubmit(cmd);
    setDraft({ name: "", type: "server", adapter: "ssh", trust: "standard", ssh: emptySshDraft });
  };

  return (
    <Modal
      open={open}
      title={t("execenv.createTitle")}
      onClose={onClose}
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            {t("common.cancel")}
          </Button>
          <Button variant="primary" onClick={submit} disabled={draft.name.trim() === ""}>
            {t("execenv.createSubmit")}
          </Button>
        </>
      }
    >
      <TargetCreateFields draft={draft} onChange={setDraft} error={error} />
    </Modal>
  );
}
