/**
 * Форма регистрации среды (§3.1, §13.2) для server-типов: имя, тип, адаптер,
 * доверие; для ssh — параметры подключения в Settings среды (host, port, user,
 * credential_ref, host_key_fingerprint). Секреты вводятся один раз в разделе
 * «Учётные данные» (Credential Broker, §9) и хранятся зашифрованно; здесь —
 * только ссылка на учётную запись (§3.4).
 */

import { useEffect, useState } from "react";

import { createSecret, listSecrets, type SecretRow } from "../../api/secretsApi";
import { probeSshHostKey } from "./targetsApi";
import type {
  CreateExecutionTargetCommand,
  ExecutionTargetType,
  TargetTrustLevel,
} from "../../api/types";
import { Button, Input, Modal, Select } from "../../design";
import { useLocale } from "../../i18n";
import type { MessageKey } from "../../i18n";
import { SecretCreateDialog } from "./CredentialsPanel";
import {
  buildCreateTargetCommand,
  emptySshDraft,
  type SshConnectionDraft,
  type TargetCreateDraft,
} from "./targetsModel";

const TARGET_TYPES: ExecutionTargetType[] = ["server", "vm", "container"];
// Значение адаптера — словарь ядра (workspace.AdapterDesktopConnector =
// "desktop-connector"); подпись остаётся короткой (execenv.adapter.connector).
const ADAPTERS: { value: string; label: MessageKey }[] = [
  { value: "ssh", label: "execenv.adapter.ssh" },
  { value: "desktop-connector", label: "execenv.adapter.connector" },
  { value: "native", label: "execenv.adapter.native" },
];
const TRUST_LEVELS: TargetTrustLevel[] = ["standard", "trusted", "untrusted"];

export interface TargetCreateFieldsProps {
  draft: TargetCreateDraft;
  onChange: (draft: TargetCreateDraft) => void;
  error?: string | null;
  /** Учётные данные Credential Broker для выбора credential_ref (§9). */
  secrets?: SecretRow[];
  /** «Создать новую учётную запись» из формы (открывает диалог создания). */
  onRequestCreateSecret?: () => void;
}

/** Поля формы (без Modal) — рендерятся и тестируются отдельно. */
export function TargetCreateFields({ draft, onChange, error, secrets, onRequestCreateSecret }: TargetCreateFieldsProps) {
  const { t } = useLocale();
  const [probing, setProbing] = useState(false);
  const [probeError, setProbeError] = useState<string | null>(null);

  // Отпечаток host key (§15.1): проба рукопожатия без аутентификации —
  // значение заполняет поле пиннинга, пиннинг остаётся обязательным.
  const fetchFingerprint = async () => {
    const host = draft.ssh.host.trim();
    if (host === "") {
      setProbeError(t("execenv.hostRequired"));
      return;
    }
    setProbing(true);
    setProbeError(null);
    try {
      const fingerprint = await probeSshHostKey(host, Number(draft.ssh.port.trim()) || 22);
      onChange({ ...draft, ssh: { ...draft.ssh, host_key_fingerprint: fingerprint } });
    } catch (cause) {
      setProbeError(cause instanceof Error ? cause.message : String(cause));
    } finally {
      setProbing(false);
    }
  };
  const sshField = (key: keyof SshConnectionDraft, label: string) => (
    <Input
      label={label}
      value={draft.ssh[key]}
      onValueChange={(value) => onChange({ ...draft, ssh: { ...draft.ssh, [key]: value } })}
    />
  );
  // Выбор credential_ref: учётные записи Credential Broker с записанным
  // значением + создание новой на месте. Введённая ранее ссылка сохраняется
  // вариантом списка.
  const credentialOptions = (secrets ?? [])
    .filter((secret) => secret.has_value)
    .map((secret) => ({ value: secret.name, label: secret.name }));
  const current = draft.ssh.credential_ref;
  if (current !== "" && !credentialOptions.some((option) => option.value === current)) {
    credentialOptions.unshift({ value: current, label: current });
  }
  const CREATE_OPTION = "__create_credential__";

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
        options={ADAPTERS.map((adapter) => ({ value: adapter.value, label: t(adapter.label) }))}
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
          <Select
            label={t("execenv.sshCredentialRef")}
            value={current}
            options={[
              { value: "", label: t("execenv.credentialsSelect") },
              ...credentialOptions,
              { value: CREATE_OPTION, label: t("execenv.credentialsCreateOption") },
            ]}
            onValueChange={(value) => {
              if (value === CREATE_OPTION) {
                onRequestCreateSecret?.();
                return;
              }
              onChange({ ...draft, ssh: { ...draft.ssh, credential_ref: value } });
            }}
          />
          {sshField("host_key_fingerprint", t("execenv.sshHostKeyFingerprint"))}
          <div className="execenv-probe-row">
            <Button
              size="sm"
              variant="secondary"
              disabled={probing || draft.ssh.host.trim() === ""}
              onClick={() => void fetchFingerprint()}
            >
              {probing ? t("execenv.fetchingFingerprint") : t("execenv.fetchFingerprint")}
            </Button>
            {probeError !== null && <span className="execenv-error">{probeError}</span>}
          </div>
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
  const [secrets, setSecrets] = useState<SecretRow[]>([]);
  const [creatingSecret, setCreatingSecret] = useState(false);
  const [secretError, setSecretError] = useState<string | null>(null);

  // Список учётных данных — для выбора credential_ref (§9).
  useEffect(() => {
    if (!open) {
      return;
    }
    void listSecrets()
      .then(setSecrets)
      .catch(() => setSecrets([]));
  }, [open]);

  const handleCreateSecret = async (args: { name: string; description?: string; value: string }) => {
    try {
      const created = await createSecret(args);
      setCreatingSecret(false);
      setSecretError(null);
      setSecrets((rows) => [...rows.filter((row) => row.id !== created.id), created]);
      setDraft((current) => ({ ...current, ssh: { ...current.ssh, credential_ref: created.name } }));
    } catch (cause) {
      setSecretError(cause instanceof Error ? cause.message : String(cause));
    }
  };

  const submit = () => {
    const cmd = buildCreateTargetCommand(draft);
    if (cmd === null) {
      return;
    }
    onSubmit(cmd);
    setDraft({ name: "", type: "server", adapter: "ssh", trust: "standard", ssh: emptySshDraft });
  };

  return (
    <>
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
        <TargetCreateFields
          draft={draft}
          onChange={setDraft}
          error={error}
          secrets={secrets}
          onRequestCreateSecret={() => setCreatingSecret(true)}
        />
      </Modal>
      <SecretCreateDialog
        open={creatingSecret}
        error={secretError}
        onSubmit={handleCreateSecret}
        onClose={() => { setCreatingSecret(false); setSecretError(null); }}
      />
    </>
  );
}
