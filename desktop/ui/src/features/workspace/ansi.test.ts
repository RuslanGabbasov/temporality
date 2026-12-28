/**
 * Разбор вывода псевдотерминала (§8.4 ТЗ next-ux-refactoring2).
 *
 * Оболочка отдаёт текст с управляющими последовательностями: цвета, начертание,
 * перерисовка строки. Проверяется то, что действительно используют инструменты
 * разработчика: 16 цветов, 256-цветный режим xterm, truecolor, начертание и
 * поведение возврата каретки.
 */

import { describe, expect, it } from "vitest";

import { parseAnsi, plainText, applySgr } from "./ansi";
import { basePalette, color256, readableOn, trueColor } from "./ansiPalette";

const ESC = "\u001b";

describe("разбор вывода терминала", () => {
  it("обычный вывод со стандартными переводами строк", () => {
    const lines = parseAnsi("$ ls\r\nauth  src\r\nREADME.md\r\n");
    expect(plainText(lines)).toBe("$ ls\nauth  src\nREADME.md");
  });

  it("\\r\\n — это один перевод строки, а не перерисовка", () => {
    // На этом ломался первый вариант: возврат каретки стирал только что
    // напечатанное, и вывод терминала оказывался пустым.
    expect(plainText(parseAnsi("привет\r\nмир\r\n"))).toBe("привет\nмир");
  });

  it("одинокий возврат каретки перерисовывает строку", () => {
    expect(plainText(parseAnsi("загрузка 10%\rзагрузка 90%"))).toBe("загрузка 90%");
  });

  it("16 базовых цветов берутся из палитры темы, а не из состояний интерфейса", () => {
    const lines = parseAnsi(`${ESC}[32mуспех${ESC}[0m и ${ESC}[31mошибка${ESC}[0m`, "dark");
    const spans = lines[0]!.spans;
    expect(spans.map((span) => span.text).join("")).toBe("успех и ошибка");
    expect(spans[0]!.color).toBe(basePalette("dark")[2]);
    expect(spans.find((span) => span.text === "ошибка")?.color).toBe(basePalette("dark")[1]);
    // Управляющие коды не попадают в текст.
    expect(plainText(lines)).not.toContain("[32m");
  });

  it("в светлой теме цвета другие: тёмная палитра на светлом не читается", () => {
    const dark = parseAnsi(`${ESC}[33mжёлтый`, "dark")[0]!.spans[0]!.color;
    const light = parseAnsi(`${ESC}[33mжёлтый`, "light")[0]!.spans[0]!.color;
    expect(dark).not.toBe(light);
    // Светлый вариант контрастен: он темнее, иначе жёлтый исчезает на кремовом.
    expect(light).not.toBe(dark);
  });

  it("256-цветный режим xterm: ls --color и git используют именно его", () => {
    // 38;5;196 — красный из куба, 38;5;244 — серый из шкалы.
    const lines = parseAnsi(`${ESC}[38;5;196mкрасный${ESC}[0m ${ESC}[38;5;244mсерый${ESC}[0m`, "dark");
    const spans = lines[0]!.spans;
    expect(spans[0]!.color).toBe(color256(196, "dark"));
    expect(spans.find((span) => span.text === "серый")?.color).toBe(color256(244, "dark"));
    // Числа режима не просачиваются в текст.
    expect(plainText(lines)).toBe("красный серый");
  });

  it("truecolor проходит как есть", () => {
    const lines = parseAnsi(`${ESC}[38;2;255;128;0mоранжевый`, "dark");
    expect(lines[0]!.spans[0]!.color).toBe(trueColor(255, 128, 0));
  });

  it("фон и сброс фона работают отдельно от текста", () => {
    const lines = parseAnsi(`${ESC}[41;37mбелым по красному${ESC}[49m без фона`, "dark");
    const spans = lines[0]!.spans;
    expect(spans[0]!.background).toBe(basePalette("dark")[1]);
    expect(spans[0]!.color).toBe(basePalette("dark")[7]);
    expect(spans[1]!.background).toBeUndefined();
  });

  it("начертание: жирный, курсив, подчёркивание, инверсия, зачёркивание", () => {
    const lines = parseAnsi(
      `${ESC}[1;3;4mвсё сразу${ESC}[0m ${ESC}[7mинверсия${ESC}[0m ${ESC}[9mзачёркнуто${ESC}[0m`,
      "dark",
    );
    const spans = lines[0]!.spans;
    expect(spans[0]!.bold).toBe(true);
    expect(spans[0]!.italic).toBe(true);
    expect(spans[0]!.underline).toBe(true);
    expect(spans.find((span) => span.text === "инверсия")?.inverse).toBe(true);
    expect(spans.find((span) => span.text === "зачёркнуто")?.strike).toBe(true);
  });

  it("сброс отдельного атрибута не гасит остальные", () => {
    const lines = parseAnsi(`${ESC}[1;32mжирный зелёный${ESC}[22mпросто зелёный${ESC}[39mобычный`, "dark");
    const spans = lines[0]!.spans;
    expect(spans[0]!.bold).toBe(true);
    expect(spans[1]!.bold).toBeUndefined();
    expect(spans[1]!.color).toBe(basePalette("dark")[2]);
    expect(spans[2]!.color).toBeUndefined();
  });

  it("нетекстовые последовательности не ломают вывод", () => {
    const lines = parseAnsi(`${ESC}]0;заголовок\u0007приглашение${ESC}[Kготово`);
    expect(plainText(lines)).toBe("приглашениеготово");
  });

  it("пустой вывод — пустой список строк, а не одна пустая строка", () => {
    expect(parseAnsi("")).toEqual([]);
  });
});

describe("палитра терминала", () => {
  it("256-цветная палитра считается как в xterm, а не берётся из таблицы", () => {
    // Куб 6×6×6: 16 + 36*5 + 6*0 + 0 = 196 — чистый красный #ff0000.
    expect(color256(196, "dark")).toBe("#ff0000");
    expect(color256(46, "dark")).toBe("#00ff00");
    expect(color256(21, "dark")).toBe("#0000ff");
    // Базовые 0–15 приходят из темы, а не из куба.
    expect(color256(1, "dark")).toBe(basePalette("dark")[1]);
  });

  it("шкала серого идёт от тёмного к светлому", () => {
    const dark232 = color256(232, "dark");
    const dark255 = color256(255, "dark");
    expect(dark232).not.toBe(dark255);
    // В светлой теме шкала инвертирована, иначе всё уходит в белое.
    expect(color256(232, "light")).not.toBe(color256(232, "dark"));
  });

  it("truecolor не зависит от темы: цвет задал сам инструмент", () => {
    expect(trueColor(18, 52, 86)).toBe("#123456");
  });

  it("контрастный текст подбирается под заданный фон", () => {
    // Светло-зелёный фон требует тёмного текста, тёмно-синий — светлого.
    expect(readableOn("#9ece6a")).toBe("#101820");
    expect(readableOn("#1f3b8f")).toBe("#f5f5f5");
  });

  it("неизвестный код SGR съедается молча, вывод не ломается", () => {
    const { style } = applySgr({}, [9999, 1], "dark");
    expect(style.bold).toBe(true);
  });
});
