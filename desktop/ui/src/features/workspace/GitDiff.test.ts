/**
 * Разбор diff рабочей копии (§8.3 ТЗ next-ux-refactoring2): unified diff от git
 * должен читаться как в редакторе — с номерами строк и подсветкой изменений.
 */

import { describe, expect, it } from "vitest";

import { parseUnifiedDiff } from "./GitDiff";

const SAMPLE = [
  "diff --git a/auth/session.ts b/auth/session.ts",
  "index 111..222 100644",
  "--- a/auth/session.ts",
  "+++ b/auth/session.ts",
  "@@ -42,4 +42,5 @@ export async function refreshSession(token: string) {",
  "   const payload = await decodeToken(token);",
  "-  if (payload.exp < Date.now() / 1000) {",
  "+  const isExpired = payload.exp < Date.now() / 1000;",
  "+  if (isExpired) {",
  "   return null;",
].join("\n");

describe("разбор unified diff", () => {
  it("отделяет изменения от контекста и считает номера строк", () => {
    const lines = parseUnifiedDiff(SAMPLE);
    const add = lines.filter((line) => line.kind === "add");
    const del = lines.filter((line) => line.kind === "del");
    const context = lines.filter((line) => line.kind === "context");

    expect(add.map((line) => line.text)).toEqual([
      "  const isExpired = payload.exp < Date.now() / 1000;",
      "  if (isExpired) {",
    ]);
    expect(del.map((line) => line.text)).toEqual(["  if (payload.exp < Date.now() / 1000) {"]);
    // Номера идут от заголовка hunk, отдельно для старой и новой версии.
    expect(del[0]!.oldNumber).toBe(43);
    expect(add[0]!.newNumber).toBe(43);
    expect(context[0]!.oldNumber).toBe(42);
  });

  it("не показывает служебные строки git", () => {
    const lines = parseUnifiedDiff(SAMPLE);
    expect(lines.some((line) => line.kind === "meta")).toBe(true);
    expect(lines.filter((line) => line.kind === "meta").every((line) => line.text.startsWith("diff") || line.text.startsWith("index") || line.text.startsWith("---") || line.text.startsWith("+++"))).toBe(true);
  });

  it("заголовок hunk сохраняется как ориентир", () => {
    const lines = parseUnifiedDiff(SAMPLE);
    const hunk = lines.find((line) => line.kind === "hunk");
    expect(hunk?.text).toContain("@@ -42,4 +42,5 @@");
  });

  it("пустой diff не роняет разбор", () => {
    expect(parseUnifiedDiff("")).toEqual([]);
  });
});
