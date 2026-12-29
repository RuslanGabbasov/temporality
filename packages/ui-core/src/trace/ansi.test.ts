/**
 * ANSI-разбор вывода консоли — общий для web и desktop. Здесь закрепляется
 * то, на что опираются оба клиента: палитра, жирность, вырезание всего, что
 * не цвет (курсор, OSC), и посчитанные 256-цветный/truecolor.
 */

import { describe, expect, it } from "vitest";

import { ANSI_HEX, ansiSegmentColor, parseAnsiSegments, stripAnsi, xterm256Color } from "./ansi";

const ESC = String.fromCharCode(27);
const BEL = String.fromCharCode(7);

describe("parseAnsiSegments", () => {
  it("SGR-цвета становятся сегментами, сброс — новым состоянием", () => {
    const segments = parseAnsiSegments(`${ESC}[31mfail${ESC}[0m ok`);
    expect(segments).toEqual([
      { text: "fail", color: "red", rgb: undefined, bold: undefined },
      { text: " ok", color: undefined, rgb: undefined, bold: undefined },
    ]);
  });

  it("жирность и цвет снимаются независимо", () => {
    const segments = parseAnsiSegments(`${ESC}[1;32mgreen bold${ESC}[22mplain green${ESC}[39mdefault`);
    expect(segments).toEqual([
      { text: "green bold", color: "green", rgb: undefined, bold: true },
      { text: "plain green", color: "green", rgb: undefined, bold: undefined },
      { text: "default", color: undefined, rgb: undefined, bold: undefined },
    ]);
  });

  it("движение курсора и OSC-полезные нагрузки вырезаются целиком", () => {
    // Печатаемый текст остаётся со своими пробелами; OSC-гиперссылка склеивает
    // свой якорь с соседями — так и значит «вырезать».
    expect(stripAnsi(`a${ESC}[2K${ESC}[1G b c`)).toBe("a b c");
    expect(stripAnsi(`x${ESC}]8;;https://y${BEL}z${ESC}]8;;${BEL} w`)).toBe("xz w");
  });

  it("яркие цвета живут в своих записях палитры", () => {
    expect(parseAnsiSegments(`${ESC}[91mhot`)[0]?.color).toBe("brightRed");
  });

  it("обычный текст цвета не получает", () => {
    expect(stripAnsi("plain output")).toBe("plain output");
    expect(parseAnsiSegments("plain output")).toEqual([
      { text: "plain output", color: undefined, rgb: undefined, bold: undefined },
    ]);
  });

  it("256-цветный режим приходит посчитанным rgb", () => {
    const segments = parseAnsiSegments(`${ESC}[38;5;196mкрасный${ESC}[0m`);
    expect(segments[0]?.rgb).toBe("#ff0000");
    expect(segments[0]?.color).toBeUndefined();
  });

  it("truecolor приходит как есть", () => {
    const segments = parseAnsiSegments(`${ESC}[38;2;255;128;0m оранжевый`);
    expect(segments[0]?.rgb).toBe("#ff8000");
  });

  it("оборванная последовательность не съедает следующую", () => {
    // Без финального байта параметры недописанного кода лежат до самого ESC:
    // их нельзя принимать за параметры следующего — иначе цвет теряется.
    const segments = parseAnsiSegments(`${ESC}[48;2;10;20;30${ESC}[31mok`);
    expect(segments).toEqual([
      { text: "ok", color: "red", rgb: undefined, bold: undefined },
    ]);
  });

  it("фоновые коды не превращаются в цвет текста", () => {
    // 48;2;r;g;b поглощается целиком, иначе его компоненты читались бы как
    // отдельные коды и красили текст мусором.
    const segments = parseAnsiSegments(`${ESC}[48;2;10;20;30${ESC}[31mok`);
    expect(segments).toEqual([
      { text: "ok", color: "red", rgb: undefined, bold: undefined },
    ]);
  });

  it("обрезанная на краю буфера последовательность не доезжает мусором", () => {
    expect(stripAnsi(`ok${ESC}[3`)).toBe("ok");
  });
});

describe("xterm256Color", () => {
  it("16 базовых берутся из палитры, куб — арифметикой", () => {
    expect(xterm256Color(1)).toBe(ANSI_HEX.red);
    expect(xterm256Color(196)).toBe("#ff0000");
    expect(xterm256Color(16)).toBe("#000000");
  });

  it("шкала серого считается по формуле, а не таблицей", () => {
    expect(xterm256Color(232)).toBe("#080808");
    expect(xterm256Color(255)).toBe("#eeeeee");
  });
});

describe("ansiSegmentColor", () => {
  it("rgb важнее, иначе — палитра по имени", () => {
    expect(ansiSegmentColor({ text: "", rgb: "#123456" })).toBe("#123456");
    expect(ansiSegmentColor({ text: "", color: "green" })).toBe(ANSI_HEX.green);
    expect(ansiSegmentColor({ text: "" })).toBeUndefined();
  });
});
