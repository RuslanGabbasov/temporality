import { describe, expect, it } from "vitest";

import { diffLines, diffStats, hasChanges, splitLines } from "./artifactDiff";

describe("diffLines", () => {
  it("returns unchanged rows for identical texts", () => {
    const rows = diffLines("a\nb\nc", "a\nb\nc");
    expect(rows.every((r) => r.type === "same")).toBe(true);
    expect(rows).toHaveLength(3);
    expect(hasChanges(rows)).toBe(false);
  });

  it("detects pure insertions", () => {
    const rows = diffLines("a\nc", "a\nb\nc");
    expect(rows.map((r) => r.type)).toEqual(["same", "add", "same"]);
    expect(rows[1]).toMatchObject({ text: "b", rightLine: 2 });
    expect(diffStats(rows)).toEqual({ added: 1, removed: 0, unchanged: 2 });
  });

  it("detects pure deletions", () => {
    const rows = diffLines("a\nb\nc", "a\nc");
    expect(rows.map((r) => r.type)).toEqual(["same", "del", "same"]);
    expect(rows[1]).toMatchObject({ text: "b", leftLine: 2 });
  });

  it("represents a modification as del + add pair", () => {
    const rows = diffLines("line1\nold\nline3", "line1\nnew\nline3");
    const types = rows.map((r) => r.type);
    expect(types).toContain("del");
    expect(types).toContain("add");
    expect(hasChanges(rows)).toBe(true);
    const stats = diffStats(rows);
    expect(stats.added).toBe(1);
    expect(stats.removed).toBe(1);
    expect(stats.unchanged).toBe(2);
  });

  it("handles empty sides", () => {
    expect(diffLines("", "")).toEqual([]);
    const addAll = diffLines("", "x\ny");
    expect(addAll.map((r) => r.type)).toEqual(["add", "add"]);
    const delAll = diffLines("x\ny", "");
    expect(delAll.map((r) => r.type)).toEqual(["del", "del"]);
  });

  it("keeps line numbers for side-by-side view", () => {
    const rows = diffLines("a\nb", "a\nb\nc");
    const last = rows[rows.length - 1];
    expect(last).toMatchObject({ type: "add", rightLine: 3, text: "c" });
    expect(last.leftLine).toBeUndefined();
    expect(splitLines("a\nb")).toEqual(["a", "b"]);
  });
});
