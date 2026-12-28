/**
 * Разбор вывода псевдотерминала (§8.4 ТЗ next-ux-refactoring2).
 *
 * Оболочка отдаёт текст с управляющими последовательностями: цвета, очистка
 * строки, возврат каретки. Показывать их как текст нельзя, а перерисовка
 * строки — обычное дело: так работают приглашения и индикаторы прогресса.
 */

import { describe, expect, it } from "vitest";

import { parseAnsi, plainText } from "./ansi";

const ESC = "\u001b";

describe("разбор вывода терминала", () => {
  it("обычный вывод со стандартными переводами строк", () => {
    const lines = parseAnsi("$ ls\r\nauth  src\r\nREADME.md\r\n");
    expect(plainText(lines)).toBe("$ ls\nauth  src\nREADME.md");
  });

  it("\\r\\n — это один перевод строки, а не перерисовка", () => {
    // На этом ломался первый вариант: возврат каретки стирал только что
    // напечатанное, и вывод терминала оказывался пустым.
    const lines = parseAnsi("привет\r\nмир\r\n");
    expect(plainText(lines)).toBe("привет\nмир");
  });

  it("одинокий возврат каретки перерисовывает строку", () => {
    // Так индикаторы прогресса обновляют строку на месте.
    const lines = parseAnsi("загрузка 10%\rзагрузка 90%");
    expect(plainText(lines)).toBe("загрузка 90%");
  });

  it("цвета ANSI превращаются в атрибуты, а не в мусор на экране", () => {
    const lines = parseAnsi(`${ESC}[32mуспех${ESC}[0m и ${ESC}[31mошибка${ESC}[0m`);
    const spans = lines[0]!.spans;
    expect(spans.map((span) => span.text).join("")).toBe("успех и ошибка");
    expect(spans[0]!.color).toBe("green");
    expect(spans[0]!.bold).toBeUndefined();
    expect(spans.find((span) => span.text === "ошибка")?.color).toBe("red");
    // Управляющие коды не попадают в текст.
    expect(plainText(lines)).not.toContain("[32m");
  });

  it("жирный и приглушённый текст сохраняются", () => {
    const lines = parseAnsi(`${ESC}[1mжирный${ESC}[22m обычный`);
    const spans = lines[0]!.spans;
    expect(spans[0]!.bold).toBe(true);
    expect(spans[1]!.bold).toBeUndefined();
  });

  it("нетекстовые последовательности не ломают вывод", () => {
    // Установка заголовка окна и очистка строки — частые спутники приглашения.
    const lines = parseAnsi(`${ESC}]0;заголовок\u0007приглашение${ESC}[Kготово`);
    expect(plainText(lines)).toBe("приглашениеготово");
  });

  it("пустой вывод — пустой список строк, а не одна пустая строка", () => {
    expect(parseAnsi("")).toEqual([]);
  });
});
