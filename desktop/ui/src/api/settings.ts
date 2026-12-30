/**
 * Безопасное частичное обновление настроек приложения.
 *
 * Rust-команда `update_settings` принимает полный `AppSettings`, а не patch:
 * передача одного `server_url` раньше ломала вход с ошибкой `missing field theme`.
 * Поэтому каждый вызов сначала читает текущие настройки и отправляет объединённый
 * объект, не сбрасывая тему, язык и остальные пользовательские параметры.
 */

import { getDesktopClient } from "./client";
import type { AppSettings } from "./types";

export async function updateAppSettings(patch: Partial<AppSettings>): Promise<AppSettings> {
  const client = getDesktopClient();
  const current = await client.invoke<AppSettings>("get_settings");
  const settings: AppSettings = { ...current, ...patch };
  return client.invoke<AppSettings>("update_settings", { settings });
}
