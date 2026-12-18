/**
 * Человекочитаемая расшифровка ответа HITL-решения (строка `response`
 * события human.answered). Сервер для карточек полномочий пишет сюда JSON
 * (`{"decision":…,"mandate_status":…,"granted_mandate_id":…}` — main.go
 * approval-роут, desktop_hitl.go), и в чате он выглядел как сырой JSON.
 * Plain-text ответы и нераспознанный JSON проходят без изменений: фолбэк —
 * всегда исходная строка.
 */

import type { TranslateFn } from "../format";

/** Решения пользователя (§8.4) — зеркало desktopHitlDecisionKinds ядра. */
const DECISION_KINDS: ReadonlySet<string> = new Set([
  "approve",
  "reject",
  "narrow",
  "request_changes",
  "ask_agent",
  "grant_scoped_permission",
  "revoke_permission",
  "defer",
]);

/** Статус мандата после решения — desktopMandateOutcome.Status ядра. */
const MANDATE_STATUSES: ReadonlySet<string> = new Set([
  "active",
  "revoked",
  "none",
  "not_supported",
]);

/** Идентификаторы мандата — после «·», как есть (не режем). */
const ID_KEYS = ["granted_mandate_id", "revoked_mandate_id"] as const;

/** Свободный текст решения — первый непустой, после « — ». */
const FREE_TEXT_KEYS = ["response", "reason", "comment", "mandate_note"] as const;

const FREE_TEXT_CAP = 80;

/** One line: whitespace squashed, hard-capped with an ellipsis. */
function oneLine(text: string, cap: number): string {
  const squashed = text.replace(/\s+/g, " ").trim();
  return squashed.length > cap ? squashed.slice(0, cap - 1) + "…" : squashed;
}

/**
 * Ответ HITL → человекочитаемый текст: JSON решения полномочий становится
 * локализованной фразой («Мандат выдан (активен) · mandate-req-… — разрешаю
 * деплой»), обычные текстовые ответы остаются как были. Неизвестное решение,
 * битый JSON или отсутствующий перевод — фолбэк на сырую строку.
 */
export function describeDecisionResponse(response: string, t: TranslateFn): string {
  const raw = response || "";
  const trimmed = raw.trim();
  // Plain-text ответы не трогаем вовсе — меняем только JSON решений.
  if (!trimmed || !trimmed.startsWith("{")) return raw;
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    return raw;
  }
  if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) return raw;
  const fields = parsed as Record<string, unknown>;
  const decision = typeof fields.decision === "string" ? fields.decision.trim() : "";
  if (!DECISION_KINDS.has(decision)) return raw;
  const labelKey = `chat.decision.${decision}`;
  const label = t(labelKey);
  if (label === labelKey) return raw; // перевод не подключён — сырая строка лучше ключа
  let text = label;
  const status = typeof fields.mandate_status === "string" ? fields.mandate_status : "";
  // revoke_permission уже говорит «отозван» — статус рядом был бы дублем.
  if (status && MANDATE_STATUSES.has(status) && decision !== "revoke_permission") {
    const statusKey = `chat.decision.mandate_${status}`;
    const statusLabel = t(statusKey);
    if (statusLabel !== statusKey) text += ` (${statusLabel})`;
  }
  for (const key of ID_KEYS) {
    const id = fields[key];
    if (typeof id === "string" && id.trim()) text += ` · ${id.trim()}`;
  }
  for (const key of FREE_TEXT_KEYS) {
    const note = fields[key];
    if (typeof note === "string" && note.trim()) {
      text += ` — ${oneLine(note, FREE_TEXT_CAP)}`;
      break;
    }
  }
  return text;
}
