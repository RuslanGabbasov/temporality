/**
 * Общая логика документов (ui-core): outline, mermaid-сегменты, нормализация
 * таблиц в цитатах, ссылки на артефакты и якоря (§6.2/§6.3 плана UX).
 */

import { describe, expect, it } from "vitest";

import {
  isInternalHref,
  normalizeBlockquoteTable,
  parseArtifactRef,
  parseOutline,
  splitMermaidSegments,
} from "@temporality/ui-core";

describe("parseOutline", () => {
  it("строит структуру по заголовкам и дедуплицирует slug'и", () => {
    const outline = parseOutline("# Введение\n\n## Установка\n\n## Установка\n\nТекст");
    expect(outline).toEqual([
      { level: 1, text: "Введение", id: "введение" },
      { level: 2, text: "Установка", id: "установка" },
      { level: 2, text: "Установка", id: "установка-2" },
    ]);
  });

  it("код-блоки заголовков не дают, setext работает только после абзаца", () => {
    const outline = parseOutline("```\n# не заголовок\n```\n\nАбзац\n===\n\n| A |\n|---|\n");
    expect(outline).toEqual([{ level: 1, text: "Абзац", id: "абзац" }]);
  });
});

describe("splitMermaidSegments", () => {
  it("выделяет диаграммы и оставляет markdown между ними", () => {
    const segments = splitMermaidSegments("до\n\n```mermaid\ngraph TD; A-->B\n```\n\nпосле");
    expect(segments).toEqual([
      { kind: "markdown", text: "до\n\n" },
      { kind: "mermaid", chart: "graph TD; A-->B\n" },
      { kind: "markdown", text: "\n\nпосле" },
    ]);
    expect(splitMermaidSegments("без диаграмм")).toEqual([{ kind: "markdown", text: "без диаграмм" }]);
  });
});

describe("normalizeBlockquoteTable", () => {
  it("вставляет пустую строку между цитатой и таблицей", () => {
    expect(normalizeBlockquoteTable("> цитата\n| A |\n|---|")).toBe("> цитата\n\n| A |\n|---|");
    expect(normalizeBlockquoteTable("обычный текст\n| A |")).toBe("обычный текст\n| A |");
  });
});

describe("ссылки документа", () => {
  it("artifact:<id> разбирается в id, мусор — нет", () => {
    expect(parseArtifactRef("artifact:a-1")).toBe("a-1");
    expect(parseArtifactRef("artifact://a-1")).toBe("a-1");
    expect(parseArtifactRef("https://example.com")).toBeNull();
    expect(parseArtifactRef(undefined)).toBeNull();
  });

  it("якорные ссылки распознаются как внутридокументальные", () => {
    expect(isInternalHref("#setup")).toBe(true);
    expect(isInternalHref("artifact:a-1")).toBe(false);
  });
});
