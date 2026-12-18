/**
 * Расшифровка ответа HITL-решения (describeDecisionResponse): JSON полномочий
 * мандат-карточки → человекочитаемый текст; plain-text ответы и нераспознанное
 * проходят как есть — фолбэк всегда сырая строка.
 */

import { describe, expect, it } from "vitest";

import { describeDecisionResponse } from "./decisionResponse";

/** RU-словарь chat.decision.* — как в debugger/src/locales/ru.ts. */
const ru: Record<string, string> = {
  "chat.decision.approve": "Одобрено",
  "chat.decision.reject": "Отклонено",
  "chat.decision.narrow": "Мандат сужен",
  "chat.decision.request_changes": "Запрошены изменения",
  "chat.decision.ask_agent": "Передано агенту",
  "chat.decision.grant_scoped_permission": "Мандат выдан",
  "chat.decision.revoke_permission": "Мандат отозван",
  "chat.decision.defer": "Отложено",
  "chat.decision.mandate_active": "активен",
  "chat.decision.mandate_revoked": "отозван",
  "chat.decision.mandate_none": "без мандата",
  "chat.decision.mandate_not_supported": "мандаты не поддерживаются",
};
const t = (key: string) => ru[key] ?? key;

describe("describeDecisionResponse", () => {
  it("JSON мандат-карточки → «Мандат выдан (активен) · id»", () => {
    expect(
      describeDecisionResponse(
        '{"decision":"grant_scoped_permission","granted_mandate_id":"mandate-req-1","mandate_status":"active"}',
        t,
      ),
    ).toBe("Мандат выдан (активен) · mandate-req-1");
  });

  it("комментарий решения идёт после тире", () => {
    expect(
      describeDecisionResponse(
        '{"decision":"grant_scoped_permission","mandate_status":"active","reason":"разрешаю деплой"}',
        t,
      ),
    ).toBe("Мандат выдан (активен) — разрешаю деплой");
  });

  it("revoke без дубля статуса «отозван»", () => {
    expect(
      describeDecisionResponse(
        '{"decision":"revoke_permission","mandate_status":"revoked","revoked_mandate_id":"mandate-req-2"}',
        t,
      ),
    ).toBe("Мандат отозван · mandate-req-2");
  });

  it("свободный текст ответа проходит как есть", () => {
    expect(describeDecisionResponse("yes, deploy", t)).toBe("yes, deploy");
    // Plain-text не трансформируется вовсе — даже пробелы и переводы строк.
    expect(describeDecisionResponse("  многословный\nответ  ", t)).toBe("  многословный\nответ  ");
    expect(describeDecisionResponse("", t)).toBe("");
  });

  it("битый JSON и неизвестное решение — сырая строка", () => {
    expect(describeDecisionResponse("{not json", t)).toBe("{not json");
    expect(
      describeDecisionResponse('{"decision":"deploy_now","mandate_status":"active"}', t),
    ).toBe('{"decision":"deploy_now","mandate_status":"active"}');
  });

  it("отсутствующий перевод — фолбэк на сырую строку, не на ключ", () => {
    expect(
      describeDecisionResponse('{"decision":"approve","mandate_status":"active"}', () => "chat.decision.approve"),
    ).toBe('{"decision":"approve","mandate_status":"active"}');
  });
});
