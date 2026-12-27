// @vitest-environment jsdom
/**
 * Индикатор синхронизации в подвале сайдбара (§16.3): число «Ожидает
 * синхронизации» обязано объяснять себя и быть управляемым. Раньше это было
 * просто растущее число без пояснений и без способа отправить изменения.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { setLocale } from "../i18n";
import { Sidebar } from "./Sidebar";
import type { ConnectionView } from "./connection";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const baseView: ConnectionView = {
  phase: "connected",
  label: "На связи",
  tone: "success",
  queuedMutations: 0,
  reconnectAttempts: 0,
  protocolVersion: "temporality.desktop/1",
  rejectedMutations: 0,
};

let root: Root;
let container: HTMLElement;

beforeEach(() => {
  setLocale("ru");
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
});

function render(view: ConnectionView, props: { onSyncNow?: () => void; syncing?: boolean } = {}): void {
  act(() => {
    root.render(
      <Sidebar
        active="repos"
        onNavigate={() => {}}
        projects={[]}
        connection={view}
        onSyncNow={props.onSyncNow}
        syncing={props.syncing}
      />,
    );
  });
}

function text(): string {
  return container.textContent ?? "";
}

describe("Sidebar sync indicator", () => {
  it("при пустой очереди блока синхронизации нет", () => {
    render(baseView);
    expect(text()).not.toContain("Синхронизировать");
  });

  it("объясняет очередь и даёт отправить изменения сейчас", () => {
    const onSyncNow = vi.fn();
    render({ ...baseView, phase: "degraded", tone: "warning", label: "Ожидает синхронизации (19)", queuedMutations: 19 }, { onSyncNow });
    expect(text()).toContain("Ожидает синхронизации (19)");
    expect(text()).toContain("ждут отправки на сервер");

    const button = [...container.querySelectorAll("button")].find((el) => el.textContent?.includes("Синхронизировать"));
    expect(button).toBeDefined();
    act(() => {
      (button as HTMLElement).click();
    });
    expect(onSyncNow).toHaveBeenCalledTimes(1);
  });

  it("показывает отказ сервера с причиной вместо молчаливой потери правки", () => {
    render({
      ...baseView,
      phase: "degraded",
      tone: "danger",
      label: "Сервер не принял изменений: 2",
      rejectedMutations: 2,
      syncError: "некорректный запрос: project is required",
    });
    expect(text()).toContain("Сервер не принял изменений: 2");
    expect(text()).toContain("повтор не поможет");
    expect(text()).toContain("project is required");
  });

  it("на время отправки кнопка занята", () => {
    render({ ...baseView, queuedMutations: 3, phase: "degraded", tone: "warning", label: "Ожидает синхронизации (3)" }, { syncing: true });
    const button = [...container.querySelectorAll("button")].find((el) => el.textContent?.includes("Синхронизируем"));
    expect(button).toBeDefined();
    expect((button as HTMLButtonElement).disabled).toBe(true);
  });
});

/**
 * Навигация (§6.1–§6.3 ТЗ next-ux-refactoring): «Свести постоянную навигацию
 * к минимуму: Рабочие сессии. Центр активности. Поиск / командная палитра… Не
 * размещать в основном Sidebar все существующие функциональные разделы».
 * §18: «Второстепенные функции не перегружают постоянную навигацию».
 */
describe("постоянная навигация сведена к минимуму (§6.1)", () => {
  function renderSidebar(props: Partial<Parameters<typeof Sidebar>[0]> = {}): void {
    act(() => {
      root.render(
        <Sidebar
          active="sessions"
          onNavigate={props.onNavigate ?? (() => {})}
          projects={[]}
          connection={baseView}
          onOpenSession={props.onOpenSession}
          sessionsListVisible={props.sessionsListVisible}
          newInboxItems={props.newInboxItems}
          onOpenQuickPanel={() => {}}
        />,
      );
    });
  }

  it("в сайдбаре постоянно видны только сессии, центр активности и поиск", () => {
    renderSidebar();
    const nav = container.querySelector(".sidebar") as HTMLElement;
    const visible = [...nav.querySelectorAll(".nav-item .nav-item-title")].map((el) => el.textContent ?? "");
    expect(visible).toContain("Сессии");
    expect(visible).toContain("Центр активности");
    // Девять второстепенных разделов больше не висят в постоянной навигации.
    for (const secondary of ["Артефакты", "Репозитории", "Календарь", "Мой день", "Контроль исполнения"]) {
      expect(visible, `${secondary} не должен быть в постоянной навигации`).not.toContain(secondary);
    }
    // Настройки §6.1 разрешает держать в нижней области — они там.
    expect(visible).toContain("Настройки");
  });

  it("вторичные разделы доступны из дополнительного меню — ничего не удалено", () => {
    const navigated: string[] = [];
    renderSidebar({ onNavigate: (id) => navigated.push(id) });
    const more = [...container.querySelectorAll("button")].find((el) => el.textContent?.includes("Ещё"));
    expect(more, "кнопка дополнительного меню должна быть").toBeDefined();
    expect(more?.getAttribute("aria-expanded")).toBe("false");

    act(() => {
      (more as HTMLElement).click();
    });
    const menu = container.querySelector(".sidebar-more__menu") as HTMLElement;
    expect(menu, "меню раскрывается").not.toBeNull();
    const items = [...menu.querySelectorAll(".nav-item-title")].map((el) => el.textContent ?? "");
    expect(items).toContain("Репозитории");
    expect(items).toContain("Артефакты");
    expect(items).toContain("Календарь");

    act(() => {
      (menu.querySelector("button") as HTMLElement).click();
    });
    expect(navigated.length, "переход из меню работает").toBe(1);
    expect(container.querySelector(".sidebar-more__menu"), "меню закрывается после перехода").toBeNull();
  });

  it("сигналы скрытых разделов не теряются (§2.4, §12.3)", () => {
    renderSidebar({ newInboxItems: 5 });
    const more = [...container.querySelectorAll("button")].find((el) => el.textContent?.includes("Ещё"));
    expect(more?.textContent, "счётчик новых входящих собран на кнопке меню").toContain("5");
  });

  it("переключатель сессий не дублирует открытый список сессий (§6.3)", () => {
    renderSidebar({ sessionsListVisible: true, onOpenSession: () => {} });
    expect(container.querySelector(".session-switcher"), "на списке сессий переключатель не нужен").toBeNull();

    renderSidebar({ sessionsListVisible: false, onOpenSession: () => {} });
    expect(container.querySelector(".session-switcher"), "вне списка переключатель на месте").not.toBeNull();
  });
});
