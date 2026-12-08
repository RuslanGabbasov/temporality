/**
 * Статусы операций (ui-core): активность показывается только для известных
 * «в полёте» состояний (§9/§9.3 плана UX).
 */

import { describe, expect, it } from "vitest";

import { AGENT_ACTIVE_STATUSES, AGENT_STATUS_TONE } from "@temporality/ui-core";

describe("AGENT_ACTIVE_STATUSES", () => {
  it("операция активна, пока она работает или ждёт ответа", () => {
    expect(AGENT_ACTIVE_STATUSES.has("running")).toBe(true);
    expect(AGENT_ACTIVE_STATUSES.has("waiting")).toBe(true);
  });

  it("завершённые, сбойные и неизвестные статусы не активны", () => {
    for (const status of ["idle", "blocked", "failed", "completed", "", "зомби"]) {
      expect(AGENT_ACTIVE_STATUSES.has(status)).toBe(false);
    }
  });

  it("словарь тонов покрывает те же статусы, что и активность", () => {
    for (const status of AGENT_ACTIVE_STATUSES) {
      expect(AGENT_STATUS_TONE[status]).toBeDefined();
    }
  });
});
