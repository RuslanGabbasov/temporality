import { describe, expect, it } from "vitest";

import { filterMentionOptions, insertMention, mentionTokenAt } from "./mentions";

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
});
