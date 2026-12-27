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
  sessions: "Сессии",
  activity: "Центр активности",
  repos: "Репозитории",
  workspaces: "Эпики и тикеты",
  agents: "Агенты",
  artifacts: "Артефакты",
  inbox: "Входящие",
  controlRoom: "Контроль исполнения",
  myday: "Мой день",
  calendar: "Календарь",
  execution: "Среды исполнения",
  settings: "Настройки",
};

const EN_TITLES: Record<string, string> = {
  sessions: "Work sessions",
  activity: "Activity center",
  repos: "Repositories",
  workspaces: "Epics & Tickets",
  agents: "Agents",
  artifacts: "Artifacts",
  inbox: "Inbox",
  controlRoom: "Control Room",
  myday: "My Day",
  calendar: "Calendar",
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

  // Переработка Desktop (docs/worksession-improvments.md §3.1, §11.1): главная
  // страница — рабочие сессии, а не каталог репозиториев и не «Мой день».
  it("главная страница — рабочие сессии", () => {
    const main = ROUTES.filter((route) => route.kind === "main").map((route) => route.id);
    expect(main[0]).toBe("sessions");
    expect(DEFAULT_ROUTE).toBe("sessions");
  });

  // §11.2: репозитории — часть контекста работы, а не основная единица
  // навигации; каталог переехал во вторичные поверхности, оставшись доступным.
  it("репозитории ушли во вторичные поверхности", () => {
    const main = ROUTES.filter((route) => route.kind === "main").map((route) => route.id);
    const secondary = ROUTES.filter((route) => route.kind === "secondary").map((route) => route.id);
    expect(main).not.toContain("repos");
    expect(secondary).toContain("repos");
  });

  // Личный тайм-трекер менеджера по-прежнему доступен, но не задаёт тон.
  it("«Мой день» и «Календарь» остаются вторичными", () => {
    const secondary = ROUTES.filter((route) => route.kind === "secondary").map((route) => route.id);
    expect(secondary).toContain("myday");
    expect(secondary).toContain("calendar");
  });

  // §6.1 нового ТЗ (docs/next-ux-refactoring.md): постоянная навигация сведена к
  // минимуму — рабочие сессии, центр активности и поиск/палитра. Остальные
  // разделы открываются из контекста, палитры и поиска (§6.2), а не висят в
  // постоянном Sidebar.
  it("главная навигация сведена к минимуму (§6.1)", () => {
    const main = ROUTES.filter((route) => route.kind === "main").map((route) => route.id);
    expect(main).toEqual(["sessions", "activity"]);
  });

  it("агенты, артефакты и входящие ушли во вторичные поверхности (§6.2)", () => {
    const main = ROUTES.filter((route) => route.kind === "main").map((route) => route.id);
    const secondary = ROUTES.filter((route) => route.kind === "secondary").map((route) => route.id);
    for (const id of ["agents", "artifacts", "inbox"]) {
      expect(main, `${id} не должен быть в основной навигации`).not.toContain(id);
      expect(secondary, `${id} остаётся доступным во вторичных поверхностях`).toContain(id);
    }
  });

  // Центр активности не вложен в сессию и доступен из любого места (§4.2).
  it("центр активности — глобальный раздел главной навигации", () => {
    const main = ROUTES.filter((route) => route.kind === "main").map((route) => route.id);
    expect(main).toContain("activity");
    // Он на втором месте после сессий, а не внутри них — доступен отовсюду.
    expect(main[1]).toBe("activity");
  });

  // §13 ТЗ: нет дублирующих индикаторов одного состояния. «Ждут меня» был
  // вторым экраном той же очереди, что и центр активности, «Дашборд» —
  // панелью мониторинга из всех экранов сразу; оба убраны.
  it("очередь «Ждут меня» не дублирует центр активности", () => {
    const ids = ROUTES.map((route) => route.id);
    expect(ids).not.toContain("waiting");
    expect(ids).toContain("activity");
  });

  it("«Дашборд» убран: панель мониторинга из всех экранов запрещена §9.1", () => {
    const ids = ROUTES.map((route) => route.id);
    expect(ids).not.toContain("cockpit");
  });
});
