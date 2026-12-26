/**
 * Тесты реестра маршрутов: заголовки разделов — i18n-ключи (nav.*),
 * локализуются через t() в обеих локалях (дефект «левое меню не локализовано»).
 */

import { describe, expect, it } from "vitest";

import { DEFAULT_ROUTE, ROUTES } from "./routes";
import { en } from "../i18n/en";
import { ru } from "../i18n/ru";
import { translate } from "../i18n";

const RU_TITLES: Record<string, string> = {
  repos: "Репозитории",
  workspaces: "Эпики и тикеты",
  agents: "Агенты",
  artifacts: "Артефакты",
  waiting: "Ждут меня",
  inbox: "Входящие",
  controlRoom: "Контроль исполнения",
  myday: "Мой день",
  calendar: "Календарь",
  cockpit: "Дашборд",
  execution: "Среды исполнения",
  settings: "Настройки",
};

const EN_TITLES: Record<string, string> = {
  repos: "Repositories",
  workspaces: "Epics & Tickets",
  agents: "Agents",
  artifacts: "Artifacts",
  waiting: "Waiting for Me",
  inbox: "Inbox",
  controlRoom: "Control Room",
  myday: "My Day",
  calendar: "Calendar",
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

  // §20: главная навигация начинается с репозиториев и эпиков с тикетами —
  // разработчик мыслит ими, а «Мой день»/«Календарь» (тайм-трекер менеджера)
  // ушли во вторичные поверхности, оставшись доступными.
  it("главная навигация построена вокруг репозиториев, эпиков и тикетов", () => {
    const main = ROUTES.filter((route) => route.kind === "main").map((route) => route.id);
    expect(main.slice(0, 2)).toEqual(["repos", "workspaces"]);
    expect(main).not.toContain("myday");
    expect(main).not.toContain("calendar");

    const secondary = ROUTES.filter((route) => route.kind === "secondary").map((route) => route.id);
    expect(secondary).toContain("myday");
    expect(secondary).toContain("calendar");
  });

  it("приложение открывается на репозиториях", () => {
    expect(DEFAULT_ROUTE).toBe("repos");
    expect(ROUTES.some((route) => route.id === DEFAULT_ROUTE)).toBe(true);
  });
});
