// @vitest-environment jsdom
/**
 * Удаление рабочей сессии: действие необратимо и общее для всей команды, и
 * человек должен знать это до нажатия, а не после.
 */

import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { WorkSession } from "../../api/types";
import { setLocale } from "../../i18n";
import { DeleteSessionDialog } from "./DeleteSessionDialog";

;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let container: HTMLElement;

const session = {
  id: "wsess-sync",
  title: "Переработка архитектуры синхронизации",
  created_at: "2026-12-20T10:00:00Z",
  updated_at: "2026-12-20T10:00:00Z",
  links: [],
} as unknown as WorkSession;

beforeEach(() => {
  setLocale("ru");
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
  document.body.innerHTML = "";
});

interface DialogProps {
  dialogCount?: number;
  busy?: boolean;
  error?: string;
  onConfirm?: () => void;
  onCancel?: () => void;
}

async function render(props: DialogProps = {}): Promise<void> {
  await act(async () => {
    root.render(
      <DeleteSessionDialog
        session={session}
        dialogCount={props.dialogCount}
        busy={props.busy}
        error={props.error}
        onConfirm={props.onConfirm ?? (() => undefined)}
        onCancel={props.onCancel ?? (() => undefined)}
      />,
    );
  });
}

// Modal живёт порталом в document.body, а не внутри контейнера.
function dialog(): HTMLElement {
  const node = document.body.querySelector('[role="dialog"]');
  if (node === null) throw new Error("диалог подтверждения не открыт");
  return node as HTMLElement;
}

function deleteButton(): HTMLButtonElement {
  const node = [...dialog().querySelectorAll("button")].find(
    (button) => button.textContent?.trim() === "Удалить сессию",
  );
  if (node === undefined) throw new Error("кнопка удаления не найдена");
  return node as HTMLButtonElement;
}

function confirmInput(): HTMLInputElement {
  return dialog().querySelector(".del-session__input") as HTMLInputElement;
}

async function type(value: string): Promise<void> {
  const input = confirmInput();
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set?.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

describe("подтверждение удаления сессии", () => {
  it("говорит, что удаление необратимо и общее для команды", async () => {
    await render();
    const text = dialog().textContent ?? "";
    expect(text).toContain("Переработка архитектуры синхронизации");
    expect(text).toContain("Отменить это действие нельзя");
    expect(text, "сессия исчезает и у других участников").toContain("у всей команды");
    expect(text, "диалоги и запуски остаются — так и сказано").toContain("Запуски агентов и изменения кода не удаляются");
  });

  it("кнопка удаления недоступна, пока не введено точное название", async () => {
    const onConfirm = vi.fn();
    await render({ onConfirm });
    expect(deleteButton().disabled).toBe(true);

    await type("Переработка");
    expect(deleteButton().disabled, "частичного названия недостаточно").toBe(true);

    await type("другая сессия");
    expect(deleteButton().disabled, "чужое название не подтверждает удаление").toBe(true);

    await type("Переработка архитектуры синхронизации");
    expect(deleteButton().disabled).toBe(false);
    await act(async () => deleteButton().click());
    expect(onConfirm).toHaveBeenCalledTimes(1);
  });

  it("Enter подтверждает только точное название и только когда не идёт удаление", async () => {
    const onConfirm = vi.fn();
    await render({ onConfirm });
    const input = confirmInput();

    await type("Переработка");
    await act(async () => input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
    expect(onConfirm).not.toHaveBeenCalled();

    await type("  Переработка архитектуры синхронизации  ");
    await act(async () => input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
    expect(onConfirm).toHaveBeenCalledTimes(1);
  });

  it("пока удаление идёт, повторно нажать нельзя", async () => {
    const onConfirm = vi.fn();
    await render({ onConfirm, busy: true });
    await type("Переработка архитектуры синхронизации");
    expect(deleteButton().disabled).toBe(true);
    await act(async () => deleteButton().click());
    expect(onConfirm).not.toHaveBeenCalled();
  });

  it("называет число связанных диалогов, а при их отсутствии молчит о них", async () => {
    await render({ dialogCount: 2 });
    expect(dialog().textContent).toContain("Связанных диалогов: 2");

    await render({ dialogCount: 0 });
    expect(dialog().textContent).not.toContain("Связанных диалогов");
  });

  it("ошибка удаления видна в самом диалоге, а не за ним", async () => {
    await render({ error: "forbidden: нужна роль writer" });
    const alert = dialog().querySelector('[role="alert"]');
    expect(alert?.textContent).toContain("Не удалось удалить сессию: forbidden: нужна роль writer");
  });

  it("«Отмена» закрывает диалог, ничего не удаляя", async () => {
    const onCancel = vi.fn();
    const onConfirm = vi.fn();
    await render({ onCancel, onConfirm });
    const cancel = [...dialog().querySelectorAll("button")].find((button) => button.textContent?.trim() === "Отмена");
    await act(async () => cancel?.click());
    expect(onCancel).toHaveBeenCalledTimes(1);
    expect(onConfirm).not.toHaveBeenCalled();
  });
});
