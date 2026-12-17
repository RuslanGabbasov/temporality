/**
 * Учётные данные Credential Broker (docs/unified-execution-enviroment.md §9):
 * метаданные, создание, запись значения, удаление.
 *
 * Значения секретов write-only (§9.1): передаются серверу один раз и никогда
 * не возвращаются клиенту — типы намеренно не содержат поля значения.
 */

import { getDesktopClient } from "./client";

/** Метаданные секрета (без значения — сервер его не отдаёт). */
export interface SecretRow {
  id: string;
  name: string;
  /** builtin — значение хранит сервер; env — внешний источник. */
  provider: string;
  external_ref?: string;
  description?: string;
  /** Есть ли записанное значение (само значение недоступно клиенту). */
  has_value: boolean;
}

export interface SecretCreateArgs {
  name: string;
  description?: string;
  /** Значение — только на запись; сервер его запоминает и не возвращает. */
  value?: string;
}

/** Идентификаторы шлюзуются в обеих формах — как принято в ui/api. */
function withSecretId(secretId: string): Record<string, unknown> {
  return { secretId, secret_id: secretId };
}

/** Список учётных данных (только метаданные). */
export async function listSecrets(): Promise<SecretRow[]> {
  const rows = await getDesktopClient().invoke<SecretRow[] | null>("list_secrets");
  return rows ?? [];
}

/** Создать учётную запись (provider=builtin, значение — write-only). */
export async function createSecret(args: SecretCreateArgs): Promise<SecretRow> {
  return getDesktopClient().invoke<SecretRow>("create_secret", { args });
}

/** Записать или сменить значение секрета. */
export async function setSecretValue(secretId: string, value: string): Promise<void> {
  await getDesktopClient().invoke<void>("set_secret_value", { ...withSecretId(secretId), value });
}

/** Удалить учётную запись. */
export async function deleteSecret(secretId: string): Promise<void> {
  await getDesktopClient().invoke<void>("delete_secret", withSecretId(secretId));
}
