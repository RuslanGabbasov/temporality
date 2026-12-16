/**
 * Smoke-тест «Мой компьютер» (§13.1): тумблер доступности своей машины,
 * подпись состояния Connector и подсказка «доступность ≠ доступ».
 */

import { beforeEach, describe, expect, it } from "vitest";
import { createElement } from "react";
import { renderToString } from "react-dom/server";

import type { ExecutionTarget } from "../../api/types";
import { setLocale } from "../../i18n";
import { MyWorkstationView } from "./MyWorkstation";

const workstation: ExecutionTarget = {
  id: "ws-node-1",
  owner_id: "u1",
  name: "MacBook Pro",
  type: "workstation",
  adapter: "connector",
  trust_level: "standard",
  enabled: true,
  capabilities: ["shell.exec"],
  node_id: "node-1",
  registered_at: "2026-12-01T10:00:00Z",
  updated_at: "2026-12-02T09:00:00Z",
  connection_state: "online",
  workspaces_count: 1,
};

function render(props: Partial<Parameters<typeof MyWorkstationView>[0]> = {}): string {
  return renderToString(
    createElement(MyWorkstationView, {
      onToggle: () => {},
      ...props,
    }),
  );
}

beforeEach(() => {
  setLocale("ru");
});

describe("MyWorkstationView (§13.1)", () => {
  it("тумблер доступности с подсказкой и состоянием Connector", () => {
    const html = render({ target: workstation, lastSeenAt: "2026-12-16T08:30:00Z" });
    expect(html).toContain("Разрешить использование моего компьютера для выполнения моих задач в Temporality");
    expect(html).toContain("Доступность ≠ доступ: для каждой задачи требуется мандат.");
    expect(html).toContain("Connector");
    expect(html).toContain("Доступна");
    expect(html).toContain("последняя активность:");
    expect(html).not.toContain("type=\"password\"");
  });

  it("без workstation-среды — подсказка про Desktop Connector", () => {
    expect(render({})).toContain("Рабочая станция ещё не зарегистрирована");
  });

  it("отозванная машина: тумблер недоступен, виден отзыв", () => {
    const html = render({
      target: { ...workstation, revoked_at: "2026-12-10T10:00:00Z", connection_state: "revoked" },
    });
    expect(html).toContain("Регистрация машины отозвана.");
    expect(html).toContain("Отозвана");
  });

  it("ошибка загрузки показывается текстом", () => {
    expect(render({ error: "offline" })).toContain("Не удалось загрузить состояние машины");
  });
});
