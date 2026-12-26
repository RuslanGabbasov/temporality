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
