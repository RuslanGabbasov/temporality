/**
 * Чистые решения панели консоли: какие строки считать ошибками, когда
 * следовать за хвостом и как разэкранировать журнальную копию. Контракт
 * самой модели (лимиты, фреймы, снапшот) — в consoleStream.test.ts.
 */

import { describe, expect, it } from "vitest";

import { shouldAutoScroll, unescapeOnce } from "./console";

describe("чистые решения панели", () => {
  it("shouldAutoScroll следует за хвостом только в пределах порога", () => {
    expect(shouldAutoScroll(0)).toBe(true);
    expect(shouldAutoScroll(24)).toBe(true);
    expect(shouldAutoScroll(25)).toBe(false);
    expect(shouldAutoScroll(400)).toBe(false);
  });

  it("unescapeOnce разэкранирует один раз и не ломает битый вход", () => {
    expect(unescapeOnce("line\\nnext")).toBe("line\nnext");
    expect(unescapeOnce("без кавычек")).toBe("без кавычек");
    expect(unescapeOnce("\\")).toBe("\\");
  });
});
