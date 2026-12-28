import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { describe, expect, it } from "vitest";

/**
 * Контракт главных действий и тем (docs/DESIGN.md §3, §12): jsdom не считает
 * цвета, поэтому контракт проверяется по исходникам CSS. Тёмная тема десктопа
 * когда-то красила primary-кнопки системным зелёным (pale mint), тогда как
 * веб-эталон в тёмной теме даёт главным действиям тёплый янтарь — регрессия
 * «зелёные главные действия в тёмной теме» зафиксирована здесь.
 */

// Пути считаются от самого файла, а не от текущего каталога запуска: раньше
// тест молча зависел от cwd и падал, когда vitest запускали из подкаталога.
const designDir = fileURLToPath(new URL(".", import.meta.url));
const tokens = readFileSync(`${designDir}tokens.css`, "utf8");
const components = readFileSync(`${designDir}components.css`, "utf8");

function rule(css: string, selector: string): string {
  const escaped = selector.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  return css.match(new RegExp(`${escaped}\\s*\\{[^}]*\\}`))?.[0] ?? "";
}

describe("главные действия по темам (контракт)", () => {
  it("светлая тема — forest/teal с тёплым светлым текстом (§12)", () => {
    expect(tokens.length).toBeGreaterThan(1000);
    // Базовый :root и явная светлая тема дают одинаковые значения.
    expect(tokens.split("--color-action: #2a6b63;").length - 1).toBe(2);
    expect(tokens.split("--color-action-fg: #f7f5f0;").length - 1).toBe(2);
  });

  it("тёмная тема — тёплый янтарь с чернильным текстом (§3, веб-эталон)", () => {
    // Медиа-блок prefers-color-scheme и явный data-theme='dark' — оба.
    expect(tokens.split("--color-action: #e09b5a;").length - 1).toBe(2);
    expect(tokens.split("--color-action-fg: #0f1f1d;").length - 1).toBe(2);
  });

  it(".btn--primary читает поток «действие», а не системный акцент", () => {
    const block = rule(components, ".btn--primary");
    expect(block, ".btn--primary").not.toBe("");
    expect(block).toContain("var(--color-action");
    expect(block).toContain("var(--color-action-fg");
    expect(block).not.toContain("background: var(--color-accent)");
  });

  it("системные состояния остаются зелёными (brand principle)", () => {
    // Активные состояния, тумблеры и навигация — зелёный «несёт систему»;
    // янтарь зарезервирован за действиями и событиями.
    expect(rule(components, ".toggle--on")).toContain("var(--color-accent)");
  });

  it("опасное действие заливкой читается: контраст подписи не ниже 4.5:1 в обеих темах", () => {
    // Регрессия: заливка брала семантический --color-danger (#b96b61), а
    // текст --color-on-accent — в светлой теме это 3.6:1, и подпись
    // «Удалить сессию» плохо читалась. Цвета сверяются по формуле WCAG.
    const block = rule(components, ".btn--danger");
    expect(block).toContain("var(--color-danger-fill)");
    expect(block).toContain("var(--color-danger-fill-fg)");

    const values = (name: string): string[] =>
      [...tokens.matchAll(new RegExp(`${name}\\s*:\\s*(#[0-9a-f]{6})`, "gi"))].map((m) => m[1].toLowerCase());
    const luminance = (hex: string): number => {
      const channels = [1, 3, 5].map((i) => {
        const v = parseInt(hex.slice(i, i + 2), 16) / 255;
        return v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4;
      });
      return 0.2126 * channels[0] + 0.7152 * channels[1] + 0.0722 * channels[2];
    };
    const contrast = (a: string, b: string): number => {
      const [high, low] = [luminance(a), luminance(b)].sort((x, y) => y - x);
      return (high + 0.05) / (low + 0.05);
    };

    const fills = values("--color-danger-fill");
    const texts = values("--color-danger-fill-fg");
    // Две светлые декларации (:root и data-theme=light) и две тёмные.
    expect(fills).toHaveLength(4);
    expect(texts).toHaveLength(4);
    const pairs = [
      [fills[0], texts[0]],
      [fills[1], texts[1]],
      [fills[2], texts[2]],
      [fills[3], texts[3]],
    ];
    for (const [fill, text] of pairs) {
      expect(contrast(fill, text), `контраст ${fill} / ${text}`).toBeGreaterThanOrEqual(4.5);
    }
  });

  it("недоступное опасное действие не выцветает полупрозрачностью", () => {
    // opacity: 0.55 на заливке давал 1.4:1 в светлой теме.
    const block = rule(components, ".btn--danger:disabled");
    expect(block).toContain("opacity: 1");
    expect(block).toContain("var(--color-surface-2)");
    expect(block).toContain("var(--color-text-muted)");
    expect(block, "красная плашка с красным текстом — 3.1:1, её нет").not.toContain("var(--color-danger)");
  });
});
