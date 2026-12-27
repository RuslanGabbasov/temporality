// @vitest-environment jsdom
/**
 * Активная рабочая сессия (§2.1): человек просто начинает работу — сессия
 * появляется сама и получает подобранное имя. Требование продукта: «ему
 * должно быть без разницы что там с чем связано, он просто начинает работу и
 * это сразу создает сессию предлагая подбирая к ней какое-то подходящее
 * название».
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import type { WorkSession } from "../../api/types";
import { setLocale } from "../../i18n";
import {
  ensureActiveWorkSession,
  getActiveSession,
  loadActiveSession,
  setActiveSession,
} from "./activeSession";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const client = new MockDesktopClient();

let root: Root;
let container: HTMLElement;

beforeEach(() => {
  setLocale("ru");
  setDesktopClient(client);
  globalThis.localStorage?.clear();
  setActiveSession(undefined);
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
  setActiveSession(undefined);
});

describe("активная рабочая сессия", () => {
  it("начало работы без активной сессии создаёт её с подобранным именем", async () => {
    expect(getActiveSession()).toBeUndefined();

    const session = await ensureActiveWorkSession({ firstText: "Подбери кандидата на владельца продукта" });

    expect(session, "сессия должна быть создана").toBeDefined();
    expect(session?.title).toBe("Подбери кандидата на владельца продукта");
    expect(getActiveSession()?.id).toBe(session?.id);
  });

  it("имя подбирается из агента, если работа начата с диалога", async () => {
    const session = await ensureActiveWorkSession({ agentName: "Delivery Operations" });
    expect(session?.title).toBe("Delivery Operations");
  });

  it("если сессия уже активна — новая не создаётся, работа продолжается в ней", async () => {
    const first = await ensureActiveWorkSession({ firstText: "Разбор очереди синхронизации" });
    const second = await ensureActiveWorkSession({ firstText: "Совсем другая работа" });

    expect(second?.id).toBe(first?.id);
    expect(getActiveSession()?.title).toBe("Разбор очереди синхронизации");
  });

  it("явное название человека важнее подобранного", async () => {
    const session = await ensureActiveWorkSession({
      explicitTitle: "Починить очередь",
      firstText: "что-то ещё",
    });
    expect(session?.title).toBe("Починить очередь");
  });

  it("при старте восстанавливается последняя сессия, а не пустота", async () => {
    await ensureActiveWorkSession({ firstText: "Утренняя работа" });
    setActiveSession(undefined);

    await loadActiveSession();

    const restored: WorkSession | undefined = getActiveSession();
    expect(restored, "активная сессия должна восстановиться").toBeDefined();
    expect(restored?.title).not.toBe("");
  });
});
