/**
 * Разбор тела вызова инструмента — общий для web и desktop: что перед нами —
 * JSON, документ или консоль, — и как строки консоли получают цвет и смысл.
 */

import { describe, expect, it } from "vitest";

import { classifyOutput, consoleRole, exitCodeOf, parseConsoleLines, prettyJson } from "./toolOutput";

const ESC = String.fromCharCode(27);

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
    expect(parseConsoleLines("exit_code=0\nok").map((line) => line.role)).toEqual(["success", "success"]);

    const failed = parseConsoleLines("error: local tool failed: exit_code=1\nhead: нет файла");
    expect(failed[0]?.role).toBe("error");

    expect(parseConsoleLines("exit_code=2")[0]?.role).toBe("error");
  });

  it("ANSI-цвет живёт в сегментах строки, а не остаётся escape-последовательностью", () => {
    const [line] = parseConsoleLines(`${ESC}[32mзелёный${ESC}[0m`);
    expect(line?.text).toBe("зелёный");
    expect(line?.segments[0]?.color).toBe("green");
  });

  it("цвет одного фрагмента не перетекает на соседний", () => {
    const [line] = parseConsoleLines(`${ESC}[31mкрасный${ESC}[0m обычный`);
    expect(line?.segments.map((segment) => segment.color)).toEqual(["red", undefined]);
  });

  it("убирает хвостовую пустую строку вывода команды", () => {
    expect(parseConsoleLines("ok\n").map((line) => line.text)).toEqual(["ok"]);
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

  it("символ табуляции и возврата каретки не ломают разбор", () => {
    const lines = parseConsoleLines("а\r\nб\tв");
    expect(lines.map((line) => line.text)).toEqual(["а", "б\tв"]);
  });
});
