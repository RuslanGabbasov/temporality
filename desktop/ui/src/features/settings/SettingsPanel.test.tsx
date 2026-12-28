// @vitest-environment jsdom
/**
 * Форма входа на сервер (§9.2 ТЗ next-ux-refactoring2).
 *
 * Регрессия: при пересборке рабочего места я оставил в настройках только адрес
 * сервера, и войти стало нельзя вовсе — приложение не подключалось к серверу.
 * Здесь проверяется, что вход есть, что он даёт понятный отказ и что пароль не
 * задерживается в интерфейсе.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { MockDesktopClient } from "../../api/mock";
import { setDesktopClient } from "../../api/client";
import { setLocale } from "../../i18n";
import { SettingsPanel } from "./SettingsPanel";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let client: MockDesktopClient;
let root: Root;
let container: HTMLElement;

beforeEach(() => {
  setLocale("ru");
  client = new MockDesktopClient();
  setDesktopClient(client);
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
});

async function settle(): Promise<void> {
  for (let i = 0; i < 8; i += 1) {
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 15));
    });
  }
}

async function render(): Promise<void> {
  await act(async () => {
    root.render(<SettingsPanel onClose={() => undefined} />);
  });
  await settle();
}

// Модальное окно живёт порталом в document.body, а не в контейнере теста.
function scope(): HTMLElement {
  return (document.querySelector(".modal, [role=\"dialog\"]") as HTMLElement | null) ?? container;
}

function text(): string {
  return scope().textContent ?? "";
}

function field(label: string): HTMLInputElement {
  const node = scope().querySelector(`input[aria-label="${label}"]`);
  if (node === null) throw new Error(`поле не найдено: ${label}`);
  return node as HTMLInputElement;
}

async function fill(label: string, value: string): Promise<void> {
  const input = field(label);
  await act(async () => {
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set;
    setter?.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await settle();
}

async function click(label: string): Promise<void> {
  const button = [...scope().querySelectorAll("button")].find(
    (el) => el.textContent?.trim() === label || el.getAttribute("aria-label") === label,
  ) as HTMLElement | undefined;
  if (button === undefined) throw new Error(`кнопка не найдена: ${label}`);
  await act(async () => {
    button.click();
  });
  await settle();
}

describe("вход на сервер в настройках (§9.2)", () => {
  it("показывает адрес сервера, поля входа и состояние", async () => {
    await render();
    expect(field("Адрес сервера")).not.toBeNull();
    expect(field("Логин")).not.toBeNull();
    expect(field("Пароль").type).toBe("password");
    expect(text()).toContain("Вход не выполнен");
  });

  it("неверные данные — понятный отказ, а не молчание", async () => {
    await render();
    await fill("Логин", "ruslan");
    await fill("Пароль", "wrong");
    await click("Войти");
    expect(text()).toContain("Сервер не принял логин и пароль");
    // Отказ объясняет, что могло быть не так: сервер отвечает одинаковым 401.
    expect(text()).toContain("SSO");
  });

  it("пустые поля не отправляются на сервер", async () => {
    await render();
    await click("Войти");
    expect(text()).toContain("Укажите логин и пароль");
  });

  it("успешный вход меняет состояние и очищает пароль", async () => {
    await render();
    await fill("Логин", "ruslan");
    await fill("Пароль", "секрет");
    await click("Войти");
    expect(text()).toContain("Вход выполнен: ruslan");
    expect(field("Пароль").value, "пароль не задерживается в интерфейсе").toBe("");
    // Одно состояние не сообщается дважды: итог действия и бейдж различаются.
    expect(text()).toContain("Соединение установлено");
  });

  it("вход по токену доступен как второй путь", async () => {
    await render();
    await click("Войти по токену");
    const tokenField = field("Токен доступа");
    expect(tokenField.type).toBe("password");
    await fill("Токен доступа", "tok-abc");
    await click("Сохранить токен");
    expect(text()).toContain("Токен сохранён");
    expect(tokenField.value, "токен не остаётся на экране").toBe("");
  });

  it("неверный адрес сервера называется ошибкой, а не сохраняется молча", async () => {
    await render();
    await fill("Адрес сервера", "не адрес");
    await click("Проверить связь");
    expect(text()).toContain("Адрес должен начинаться с http:// или https://");
  });
});
