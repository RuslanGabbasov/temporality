/**
 * Учётные данные Credential Broker (docs/unified-execution-enviroment.md §9).
 *
 * Секреты вводятся ОДИН раз при создании (или при смене значения) и хранятся
 * зашифрованно на сервере; интерфейс никогда не отображает и не запрашивает
 * обратно сохранённое значение (§9.1) — только метаданные и признак наличия.
 * Среды исполнения ссылаются на учётную запись по имени (credential_ref).
 */

import { useCallback, useEffect, useState } from "react";

import {
  createSecret,
  deleteSecret,
  listSecrets,
  setSecretValue,
  type SecretRow,
} from "../../api/secretsApi";
import { Badge, Button, EmptyState, Input, Modal } from "../../design";
import { useLocale } from "../../i18n";

function errorMessage(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

export interface SecretCreateFieldsProps {
  name: string;
  description: string;
  value: string;
  onChange: (next: { name: string; description: string; value: string }) => void;
  error?: string | null;
}

/** Поля создания учётной записи (без Modal) — рендерятся и тестируются отдельно. */
export function SecretCreateFields({ name, description, value, onChange, error }: SecretCreateFieldsProps) {
  const { t } = useLocale();
  return (
    <div className="execenv-form">
      <Input
        label={t("execenv.credentialsName")}
        value={name}
        onValueChange={(next) => onChange({ name: next, description, value })}
        autoComplete="off"
      />
      <Input
        label={t("execenv.credentialsDescription")}
        value={description}
        onValueChange={(next) => onChange({ name, description: next, value })}
      />
      <label className="execenv-secret-label">
        {t("execenv.credentialsValue")}
        <textarea
          className="execenv-secret-value"
          value={value}
          onChange={(event) => onChange({ name, description, value: event.target.value })}
          rows={4}
          autoComplete="off"
          spellCheck={false}
        />
      </label>
      <p className="execenv-muted">{t("execenv.credentialsValueNote")}</p>
      {error !== undefined && error !== null && <p className="execenv-error">{error}</p>}
    </div>
  );
}

export interface SecretCreateDialogProps {
  open: boolean;
  error?: string | null;
  onSubmit: (args: { name: string; description?: string; value: string }) => void;
  onClose: () => void;
}

/** Диалог создания учётной записи: значение вводится один раз, write-only. */
export function SecretCreateDialog({ open, error, onSubmit, onClose }: SecretCreateDialogProps) {
  const { t } = useLocale();
  const [draft, setDraft] = useState({ name: "", description: "", value: "" });

  const submit = () => {
    const name = draft.name.trim();
    if (name === "" || draft.value === "") {
      return;
    }
    onSubmit({ name, description: draft.description.trim() || undefined, value: draft.value });
    setDraft({ name: "", description: "", value: "" });
  };

  return (
    <Modal
      open={open}
      title={t("execenv.credentialsCreate")}
      onClose={onClose}
      footer={
        <>
          <Button variant="ghost" onClick={onClose}>
            {t("common.cancel")}
          </Button>
          <Button variant="primary" onClick={submit} disabled={draft.name.trim() === "" || draft.value === ""}>
            {t("execenv.credentialsCreate")}
          </Button>
        </>
      }
    >
      <SecretCreateFields
        name={draft.name}
        description={draft.description}
        value={draft.value}
        onChange={setDraft}
        error={error}
      />
    </Modal>
  );
}

export interface CredentialsPanelProps {
  /** Обновлённый список — для обновления внешних селекторов (credential_ref). */
  onSecretsChanged?: (secrets: SecretRow[]) => void;
}

/** Раздел «Учётные данные»: список метаданных и действия. */
export function CredentialsPanel({ onSecretsChanged }: CredentialsPanelProps) {
  const { t } = useLocale();
  const [secrets, setSecrets] = useState<SecretRow[]>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [creating, setCreating] = useState(false);
  const [createError, setCreateError] = useState<string | null>(null);
  const [rotate, setRotate] = useState<SecretRow | null>(null);
  const [rotateValue, setRotateValue] = useState("");
  const [remove, setRemove] = useState<SecretRow | null>(null);

  const refresh = useCallback(async () => {
    setLoading(true);
    try {
      const rows = await listSecrets();
      setSecrets(rows);
      setError(null);
      onSecretsChanged?.(rows);
    } catch (cause) {
      setError(errorMessage(cause));
    } finally {
      setLoading(false);
    }
    // onSecretsChanged — колбэк вызывающей стороны; зависимость от него
    // пересоздала бы цикл обновления.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  const handleCreate = async (args: { name: string; description?: string; value: string }) => {
    try {
      await createSecret(args);
      setCreating(false);
      setCreateError(null);
      await refresh();
    } catch (cause) {
      setCreateError(errorMessage(cause));
    }
  };

  const handleRotate = async () => {
    if (rotate === null || rotateValue === "") {
      return;
    }
    try {
      await setSecretValue(rotate.id, rotateValue);
      setRotate(null);
      setRotateValue("");
      await refresh();
    } catch (cause) {
      setError(errorMessage(cause));
    }
  };

  const handleDelete = async () => {
    if (remove === null) {
      return;
    }
    try {
      await deleteSecret(remove.id);
      setRemove(null);
      await refresh();
    } catch (cause) {
      setError(errorMessage(cause));
    }
  };

  return (
    <section className="execenv-credentials">
      <div className="execenv-credentials-head">
        <h3>{t("execenv.credentialsTitle")}</h3>
        <Button variant="secondary" onClick={() => setCreating(true)}>
          {t("execenv.credentialsAdd")}
        </Button>
      </div>
      <p className="execenv-muted">{t("execenv.credentialsIntro")}</p>
      {error !== null && <p className="execenv-error">{error}</p>}
      {secrets.length === 0 ? (
        <EmptyState title={t("execenv.credentialsEmpty")} description={t("execenv.credentialsEmptyHint")} />
      ) : (
        <ul className="execenv-credentials-list">
          {secrets.map((secret) => (
            <li key={secret.id} className="execenv-credentials-row">
              <div className="execenv-credentials-meta">
                <span className="execenv-credentials-name">{secret.name}</span>
                <Badge tone={secret.provider === "builtin" ? "info" : "neutral"}>
                  {t(secret.provider === "env" ? "execenv.credentialsProviderEnv" : "execenv.credentialsProviderBuiltin")}
                </Badge>
                <Badge tone={secret.has_value ? "success" : "warning"}>
                  {t(secret.has_value ? "execenv.credentialsValueStored" : "execenv.credentialsNoValue")}
                </Badge>
                {secret.description !== undefined && secret.description !== "" && (
                  <span className="execenv-muted">{secret.description}</span>
                )}
              </div>
              <div className="execenv-credentials-actions">
                <Button variant="ghost" onClick={() => { setRotate(secret); setRotateValue(""); }}>
                  {t("execenv.credentialsRotate")}
                </Button>
                <Button variant="danger" onClick={() => setRemove(secret)}>
                  {t("common.delete")}
                </Button>
              </div>
            </li>
          ))}
        </ul>
      )}
      {loading && <p className="execenv-muted">{t("common.loading")}</p>}

      <SecretCreateDialog
        open={creating}
        error={createError}
        onSubmit={handleCreate}
        onClose={() => { setCreating(false); setCreateError(null); }}
      />

      <Modal
        open={rotate !== null}
        title={t("execenv.credentialsRotate")}
        onClose={() => setRotate(null)}
        footer={
          <>
            <Button variant="ghost" onClick={() => setRotate(null)}>
              {t("common.cancel")}
            </Button>
            <Button variant="primary" onClick={handleRotate} disabled={rotateValue === ""}>
              {t("execenv.credentialsSaveValue")}
            </Button>
          </>
        }
      >
        <div className="execenv-form">
          <p className="execenv-muted">{t("execenv.credentialsRotateHint")}</p>
          <label className="execenv-secret-label">
            {t("execenv.credentialsValue")}
            <textarea
              className="execenv-secret-value"
              value={rotateValue}
              onChange={(event) => setRotateValue(event.target.value)}
              rows={4}
              autoComplete="off"
              spellCheck={false}
            />
          </label>
        </div>
      </Modal>

      <Modal
        open={remove !== null}
        title={t("execenv.credentialsDeleteConfirm")}
        onClose={() => setRemove(null)}
        footer={
          <>
            <Button variant="ghost" onClick={() => setRemove(null)}>
              {t("common.cancel")}
            </Button>
            <Button variant="danger" onClick={handleDelete}>
              {t("common.delete")}
            </Button>
          </>
        }
      >
        <p>{t("execenv.credentialsDeleteWarning")}</p>
      </Modal>
    </section>
  );
}
