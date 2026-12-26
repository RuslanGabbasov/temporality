/**
 * Регрессия вёрстки «Центра активности»: его карточка использовала классы
 * .activity-row и .activity-row__detail, уже определённые в agents.css
 * (лента активности диалогов). При равной специфичности исход определяет
 * порядок сборки CSS — карточка собиралась горизонтальной строкой по центру.
 *
 * Правило: класс верхнего уровня определяется только в одном CSS-файле;
 * исключения — заданный список умышленных дублей.
 */

/// <reference types="vite/client" />

import { describe, expect, it } from "vitest";

/** Умышленные дубли (определены одинаково в нескольких файлах). */
const ALLOWED = new Set([".chip", ".plain-list", ".vlist"]);

// Сырое содержимое всех стилевых файлов: ключ — путь, значение — текст CSS.
const cssFiles = import.meta.glob<string>("../**/*.css", {
  query: "?raw",
  eager: true,
  import: "default",
});

describe("css class collisions", () => {
  it("класс верхнего уровня определяется не более чем в одном css-файле", () => {
    const owners = new Map<string, string>();
    const duplicates = new Map<string, string[]>();

    for (const [file, content] of Object.entries(cssFiles)) {
      // Селекторы в начале строки: .foo, .foo__bar, .foo--mod (без отступа).
      const classes = [...content.matchAll(/^[.]([a-z][a-z0-9_-]*)/gm)].map((m) => `.${m[1]}`);
      for (const cls of new Set(classes)) {
        const prev = owners.get(cls);
        if (prev !== undefined && prev !== file) {
          duplicates.set(cls, [prev, file]);
        } else {
          owners.set(cls, file);
        }
      }
    }

    const unexpected = [...duplicates.keys()].filter((cls) => !ALLOWED.has(cls));
    const detail = [...duplicates.entries()]
      .map(([cls, files]) => `${cls} -> ${files.join(", ")}`)
      .join("; ");
    expect(unexpected, `дубли классов: ${detail}`).toEqual([]);
  });
});
