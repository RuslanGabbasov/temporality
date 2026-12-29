/**
 * «Итоговый ответ модели рендерится без поддержки markdown. Развернутое
 * содержание вызовов тулов показывается в основном плейнтекстом json или не
 * раскрашенным ответом консоли. Хотелось бы современной консольной красоты.»
 *
 * Проверяется разбор вызова инструмента: что перед нами — JSON, документ или
 * консоль, — и как строки консоли получают свой цвет и смысл.
 */

import { describe, expect, it } from "vitest";

import {
  classifyOutput,
  consoleRole,
  exitCodeOf,
  parseConsoleOutput,
  prettyJson,
  stripAnsi,
} from "./toolOutput";

describe("что перед нами: JSON, документ или консоль", () => {
  it("узнаёт объектный и массивный JSON, даже минифицированный", () => {
    expect(classifyOutput('{"a":1,"b":[true,null,"x"]}')).toBe("json");
    expect(classifyOutput('[{"id":"ws-1","enabled":true}]')).toBe("json");
    expect(classifyOutput('  {"a":1}  ')).toBe("json");
  });

  it("не считает JSON обычный вывод, который начинается со скобки", () => {
    expect(classifyOutput("[ 1, 2 — не массив")).toBe("console");
    expect(classifyOutput("{не json")).toBe("console");
  });

  it("узнаёт документ по разметке, а обычный вывод — нет", () => {
    expect(classifyOutput("# Заголовок\n\nтекст")).toBe("markdown");
    expect(classifyOutput("Готово: **всё** сделано")).toBe("markdown");
    expect(classifyOutput("exit_code=0\ntotal 136\ndrwxr-xr-x 3 user staff 96 .")).toBe("console");
    expect(classifyOutput("ok")).toBe("console");
    expect(classifyOutput("")).toBe("console");
  });

  it("минифицированный JSON получает отступы", () => {
    expect(prettyJson('{"a":1,"b":[1,2]}')).toBe('{\n  "a": 1,\n  "b": [\n    1,\n    2\n  ]\n}');
    expect(prettyJson("не json")).toBe("не json");
  });
});

describe("консольный вывод", () => {
  it("разбирает строки и красит код выхода и ошибки", () => {
    const lines = parseConsoleOutput("exit_code=0\nok");
    expect(lines.map((line) => line.role)).toEqual(["success", "success"]);

    const failed = parseConsoleOutput("error: local tool failed: exit_code=1\nhead: нет файла");
    expect(failed[0]!.role).toBe("error");

    const exitFailed = parseConsoleOutput("exit_code=2");
    expect(exitFailed[0]!.role).toBe("error");
  });

  it("снимает ANSI-последовательности и запоминает цвет", () => {
    const { text, color, bold } = stripAnsi("\u001b[31;1mошибка\u001b[0m");
    expect(text).toBe("ошибка");
    expect(color).toBe("red");
    expect(bold).toBe(true);

    const plain = stripAnsi("обычная строка");
    expect(plain.text).toBe("обычная строка");
    expect(plain.color).toBeUndefined();
  });

  it("ANSI-цвет попадает в строку, а не остаётся escape-последовательностью", () => {
    const lines = parseConsoleOutput("\u001b[32mзелёный\u001b[0m");
    expect(lines[0]!.text).toBe("зелёный");
    expect(lines[0]!.color).toBe("green");
  });

  it("убирает хвостовую пустую строку вывода команды", () => {
    expect(parseConsoleOutput("ok\n").map((line) => line.text)).toEqual(["ok"]);
  });

  it("достаёт код выхода из вывода", () => {
    expect(exitCodeOf("exit_code=0\ntotal 136")).toBe(0);
    expect(exitCodeOf("error: failed\nexit_code=1\n")).toBe(1);
    // Код выхода внутри сообщения об ошибке — так отвечает локальный тул.
    expect(exitCodeOf("error: local tool failed: exit_code=1\nhead: нет файла")).toBe(1);
    expect(exitCodeOf("без кода выхода")).toBeUndefined();
  });

  it("строка-разделитель не выдаёт себя за содержание", () => {
    expect(consoleRole("------")).toBe("dim");
    expect(consoleRole("нормальная строка")).toBe("normal");
  });
});
