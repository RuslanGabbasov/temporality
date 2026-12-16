/**
 * Smoke-тесты Watch (docs/execution-control-plane.md §13.2–§13.4): форма
 * подписки (область, типы событий, важность, каналы, агрегация, срок) и экран
 * «Подписки». Рендер в строки — по образцу features/execution/TargetsScreen.test.tsx.
 */

import { describe, expect, it } from "vitest";
import { createElement } from "react";
import { renderToString } from "react-dom/server";

import { setLocale } from "../../i18n";
import { WatchFormFields } from "./WatchForm";
import { WatchesScreen } from "./WatchesScreen";
import { emptyWatchDraft } from "./model";

describe("WatchFormFields (§13.2)", () => {
  it("показывает все настройки подписки и подсказки каналов", () => {
    setLocale("ru");
    const html = renderToString(
      createElement(WatchFormFields, {
        draft: { ...emptyWatchDraft(), scope_type: "event_type", eventTypesText: "run.started" },
        onChange: () => undefined,
      }),
    );
    for (const label of [
      "Имя",
      "Область действия",
      "Объект или паттерн",
      "Типы событий",
      "Минимальная важность",
      "Каналы уведомлений",
      "Режим агрегации",
      "Срок действия",
      "Подписка активна",
    ]) {
      expect(html).toContain(label);
    }
    // §13.4: каналы доставки перечислены явно.
    for (const channel of ["Внутренние уведомления", "Matrix", "Desktop notifications"]) {
      expect(html).toContain(channel);
    }
    expect(html).toContain("пусто — все типы событий");
  });

  it("показывает ошибку валидации ключом словаря", () => {
    setLocale("en");
    const html = renderToString(
      createElement(WatchFormFields, {
        draft: emptyWatchDraft(),
        onChange: () => undefined,
        error: "ecp.watch.error.channels",
      }),
    );
    expect(html).toContain("Pick at least one delivery channel");
  });
});

describe("WatchesScreen (§13)", () => {
  it("рендерится с созданием подписки и честным состоянием загрузки", () => {
    setLocale("ru");
    const html = renderToString(createElement(WatchesScreen));
    expect(html).toContain("Создать подписку");
    expect(html).toContain("Подписки на события исполнения");
    expect(html).toContain("Загрузка");
  });
});
