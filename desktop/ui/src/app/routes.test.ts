/**
 * Тесты реестра маршрутов: заголовки разделов — i18n-ключи (nav.*),
 * локализуются через t() в обеих локалях (дефект «левое меню не локализовано»).
 */

import { describe, expect, it } from "vitest";

import { ROUTES } from "./routes";
import { en } from "../i18n/en";
import { ru } from "../i18n/ru";
import { translate } from "../i18n";

const RU_TITLES: Record<string, string> = {
  myday: "Мой день",
  calendar: "Календарь",
  inbox: "Входящие",
  workspaces: "Пространства",
  agents: "Агенты",
  waiting: "Ждут меня",
  artifacts: "Артефакты",
  controlRoom: "Контроль исполнения",
  cockpit: "Дашборд",
  execution: "Среды исполнения",
  settings: "Настройки",
};

const EN_TITLES: Record<string, string> = {
  myday: "My Day",
  calendar: "Calendar",
  inbox: "Inbox",
  workspaces: "Workspaces",
  agents: "Agents",
  waiting: "Waiting for Me",
  artifacts: "Artifacts",
  controlRoom: "Control Room",
  cockpit: "Dashboard",
  execution: "Execution Envs",
  settings: "Settings",
};

describe("ROUTES titles", () => {
  it("каждый раздел переводится в ru и en", () => {
    for (const route of ROUTES) {
      expect(translate("ru", route.titleKey), route.id).toBe(RU_TITLES[route.id]);
      expect(translate("en", route.titleKey), route.id).toBe(EN_TITLES[route.id]);
    }
  });

  it("ключи заголовков есть в обоих словарях", () => {
    for (const route of ROUTES) {
      expect(route.titleKey in ru, route.titleKey).toBe(true);
      expect(route.titleKey in en, route.titleKey).toBe(true);
    }
  });
});
