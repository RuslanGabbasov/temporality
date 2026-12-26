import { describe, expect, it } from "vitest";

import { filterMentionOptions, insertMention, mentionInsertText, mentionTokenAt } from "./mentions";

describe("mentionTokenAt", () => {
  it("finds the trailing mention token", () => {
    expect(mentionTokenAt("посмотри @rep")).toEqual({ start: 9, query: "rep" });
    expect(mentionTokenAt("@")).toEqual({ start: 0, query: "" });
  });

  it("ignores mentions that are not at the caret tail", () => {
    expect(mentionTokenAt("@old текст")).toBeNull();
    expect(mentionTokenAt("почта user@example.com")).toBeNull();
    expect(mentionTokenAt("без упоминаний")).toBeNull();
  });
});

describe("filterMentionOptions", () => {
  const options = [
    { value: "art-1", label: "Отчёт по продажам", sub: "artifact", rank: 1 },
    { value: "agent-1", label: "Ревьюер", sub: "agent", rank: 0 },
    { value: "task-1", label: "Собрать отчёт", rank: 2 },
  ];

  it("filters by label, value and sub", () => {
    expect(filterMentionOptions(options, "отч").map((o) => o.value)).toEqual(["art-1", "task-1"]);
    expect(filterMentionOptions(options, "agent").map((o) => o.value)).toEqual(["agent-1"]);
    expect(filterMentionOptions(options, "art-1").map((o) => o.value)).toEqual(["art-1"]);
  });

  it("sorts by rank then label", () => {
    expect(filterMentionOptions(options, "").map((o) => o.value)).toEqual(["agent-1", "art-1", "task-1"]);
  });

  it("matches the mention kind as well as label, value and sub", () => {
    const folder = [{ value: "folder", label: "Рабочая папка", sub: "@folder:<путь>", kind: "folder", insert: "@folder:", rank: 0 }];
    expect(filterMentionOptions(folder, "folder").map((o) => o.value)).toEqual(["folder"]);
    expect(filterMentionOptions(folder, "раб").map((o) => o.value)).toEqual(["folder"]);
  });
});

describe("mentionInsertText", () => {
  it("inserts the canonical @kind:id form the kernel resolves", () => {
    expect(mentionInsertText({ value: "art-1", label: "Отчёт", kind: "artifact" })).toBe("@artifact:art-1 ");
  });

  it("falls back to the plain label when no kind is known", () => {
    expect(mentionInsertText({ value: "art-1", label: "Отчёт" })).toBe("@Отчёт ");
  });

  it("inserts a scaffold verbatim so the path is typed by hand", () => {
    expect(mentionInsertText({ value: "folder", label: "Рабочая папка", kind: "folder", insert: "@folder:" })).toBe("@folder:");
  });
});

describe("insertMention", () => {
  it("replaces the token and places the caret after the insertion", () => {
    const text = "сделай @rep";
    const token = mentionTokenAt(text)!;
    const result = insertMention(text, token, { value: "art-1", label: "Отчёт по продажам" });
    expect(result.text).toBe("сделай @Отчёт по продажам ");
    expect(result.caret).toBe(result.text.length);
  });

  it("keeps text after the caret untouched", () => {
    const text = "x @ab";
    const token = mentionTokenAt(text)!;
    const result = insertMention(text, token, { value: "a", label: "Alpha" });
    expect(result.text).toBe("x @Alpha ");
  });

  it("inserts a canonical reference and a folder scaffold", () => {
    const canonical = insertMention("посмотри @отч", mentionTokenAt("посмотри @отч")!, {
      value: "art-1",
      label: "Отчёт по продажам",
      kind: "artifact",
    });
    expect(canonical.text).toBe("посмотри @artifact:art-1 ");

    const scaffold = insertMention("работай @folder", mentionTokenAt("работай @folder")!, {
      value: "folder",
      label: "Рабочая папка",
      kind: "folder",
      insert: "@folder:",
    });
    expect(scaffold.text).toBe("работай @folder:");
    expect(scaffold.caret).toBe("работай @folder:".length);
  });

  it("treats a typed path as one token", () => {
    expect(mentionTokenAt("работай @folder:src/backend")).toEqual({ start: 8, query: "folder:src/backend" });
    expect(mentionTokenAt("@folder:~/Projects/foo")).toEqual({ start: 0, query: "folder:~/Projects/foo" });
  });
});
