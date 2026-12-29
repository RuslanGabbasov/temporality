/**
 * Контракт иконок в исходниках: в разметке интерфейса нет значков вместо
 * svg-иконок.
 *
 * Проверка идёт по исходникам, а не по отрисовке: так ловится возврат эмоджи
 * в любой компонент, а не только в те, что покрыты тестами. Файлы читаются с
 * диска — в jsdom-окружении import.meta.url не file-URL, поэтому контракт
 * живёт отдельно от тестов самих иконок (как cssContract и buttonsTheme).
 */

import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import { fileURLToPath } from "node:url";

import { describe, expect, it } from "vitest";

const srcDir = fileURLToPath(new URL("..", import.meta.url));

function collectTsx(dir: string, out: string[] = []): string[] {
  for (const entry of readdirSync(dir)) {
    const full = join(dir, entry);
    if (statSync(full).isDirectory()) collectTsx(full, out);
    else if (entry.endsWith(".tsx") && !entry.includes(".test.")) out.push(full);
  }
  return out;
}

// Значки, которыми раньше рисовались иконки. Стрелки ↑/↓ сюда не входят: они
// законно живут в тексте подсказок про клавиатуру.
const GLYPHS = "✕＋⚙⌄⌃▾▸✓🗑🖥✳✎📄×";

describe("в интерфейсе нет значков вместо иконок", () => {
  it("исходники действительно прочитаны (тест не проходит вхолостую)", () => {
    expect(collectTsx(srcDir).length, "tsx-файлы не найдены").toBeGreaterThan(20);
  });

  it("ни один компонент не рисует иконку символом шрифта", () => {
    const offenders: string[] = [];
    for (const file of collectTsx(srcDir)) {
      const lines = readFileSync(file, "utf8").split("\n");
      lines.forEach((line, index) => {
        // Значок как содержимое элемента: >✕< — это и была иконка.
        if (new RegExp(`>\\s*[${GLYPHS}]\\s*<`).test(line)) {
          offenders.push(`${relative(srcDir, file)}:${index + 1}: ${line.trim().slice(0, 80)}`);
        }
      });
    }
    expect(offenders, `значки вместо svg-иконок: ${offenders.join("; ")}`).toEqual([]);
  });

  it("иконки действительно используются в разметке", () => {
    let uses = 0;
    for (const file of collectTsx(srcDir)) {
      uses += (readFileSync(file, "utf8").match(/<Icon\b/g) ?? []).length;
    }
    expect(uses, "иконки должны применяться в интерфейсе").toBeGreaterThan(8);
  });
});
