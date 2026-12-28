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
});
