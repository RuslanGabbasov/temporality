// @vitest-environment jsdom
/**
 * Окно наблюдения (§3.3, §8 ТЗ multi-window): компактная колонка из готовых
 * панелей — центра внимания и работы агентов, без отдельного механизма
 * мониторинга (§8.5) и без навигации главного окна.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import { MonitorWindow } from "./MonitorWindow";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const client = new MockDesktopClient();

let root: Root;
let container: HTMLElement;

beforeEach(() => {
  setLocale("ru");
  setDesktopClient(client);
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
  setDesktopClient(null);
});

async function settle(): Promise<void> {
  for (let i = 0; i < 6; i += 1) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 15));
    });
  }
}

describe("окно наблюдения (многооконность)", () => {
  it("колонка из готовых панелей: центр внимания и работа агентов", async () => {
    await act(async () => {
      root.render(<MonitorWindow />);
    });
    await settle();
    expect(container.querySelector(".monitor"), "корень окна наблюдения на месте").not.toBeNull();
    expect(container.querySelector(".attention"), "центр внимания собран").not.toBeNull();
    expect(container.querySelector(".runs"), "панель запусков собрана").not.toBeNull();
    // Навигации главного окна нет: только сводка (§13.4).
    expect(container.querySelector("nav")).toBeNull();
  });
});
