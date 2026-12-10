import { readFileSync } from "fs";
import { describe, expect, it } from "vitest";

/**
 * Контракт стилей унифицированного рендера: jsdom не считает цвета, поэтому
 * контракт проверяется по исходникам CSS. Регрессия «пустых блоков без
 * текста» в «Содержании» — прозрачные кнопки тонули в пролёте широких
 * таблиц; контракт фиксирует: подписи пунктов цветут явным `color` на
 * чистом фоне, рельс непрозрачен, широкие таблицы обрезаются скроллом.
 */

function readCss(candidates: string[]): string {
  for (const candidate of candidates) {
    try {
      return readFileSync(candidate, "utf8");
    } catch {
      /* следующий cwd */
    }
  }
  return "";
}

const skin = readCss(["src/shared/artifactRender.css", "desktop/ui/src/shared/artifactRender.css"]);
const agents = readCss(["src/features/agents/agents.css", "desktop/ui/src/features/agents/agents.css"]);
const markdownSkin = readCss(["src/design/markdown.css", "desktop/ui/src/design/markdown.css"]);
const shared = readCss([
  "../../packages/ui-core/src/presentation/presentation.css",
  "../packages/ui-core/src/presentation/presentation.css",
  "packages/ui-core/src/presentation/presentation.css",
]);

function rule(css: string, selector: string): string {
  const escaped = selector.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  return css.match(new RegExp(`${escaped}\\s*\\{[^}]*\\}`))?.[0] ?? "";
}

describe("стили artifact-рендера (контракт)", () => {
  it("пункты «Содержания» — плоские кнопки с явным цветом подписи", () => {
    expect(skin.length).toBeGreaterThan(1000);
    for (const selector of [".artifact-outline-title", ".artifact-outline-item"]) {
      const block = rule(skin, selector);
      expect(block, selector).not.toBe("");
      // Никакой нативной заливки кнопки («пустые блоки»): только явный фон.
      expect(block).toContain("appearance: none");
      expect(block).toContain("background: none");
      // Подпись цветётся явно — не наследуется от заливки.
      expect(block).toContain("color: var(--color-text-muted)");
      // Пункты не сжимаются flex-колонкой рельса (потолок 70vh): иначе
      // длинное «Содержание» втискивается в слайвы («мелким шрифтом цвета
      // фона») вместо скролла — у overflow:hidden нулевой минимум.
      expect(block).toContain("flex-shrink: 0");
    }
  });

  it("рельс «Содержания» непрозрачен — контент документа не топит подписи", () => {
    const block = rule(skin, ".artifact-outline");
    expect(block).not.toBe("");
    expect(block).toContain("background: var(--color-surface)");
  });

  it("широкие таблицы обрезаются скроллом внутри блока (artifact-table-wrap)", () => {
    const block = rule(shared, ".artifact-table-wrap");
    expect(block).not.toBe("");
    expect(block).toContain("overflow-x: auto");
    expect(block).toContain("max-width: 100%");
  });

  it("тело документа замкнуто по горизонтали — ничто не выпирает на рельс", () => {
    // Регрессия «пустых блоков без текста»: пролёты длинных токенов/чипов
    // поверх рельса топили подписи «Содержания».
    const doc = rule(agents, ".artifact-viewer__doc");
    expect(doc).not.toBe("");
    expect(doc).toContain("overflow-x: clip");
    // Длинные токены переносятся, а не растягивают колонку.
    expect(rule(markdownSkin, ".markdown")).toContain("overflow-wrap: anywhere");
    // Чипы упоминаний не разрываются (как в вебе), но сжимаются в колонке.
    const chip = rule(skin, "a.artifact-mention");
    expect(chip).toContain("max-width: 100%");
    expect(chip).toContain("text-overflow: ellipsis");
  });

  it("списки тянутся на высоту колонки и прокручиваются внутри себя", () => {
    const base = rule(agents, ".artifact-list");
    expect(base).not.toBe("");
    expect(base).not.toContain("70vh");
    expect(base).toContain("overflow-y: auto");
    // Список диалогов — без потолка высоты: рабочая область получает всё
    // окно (раньше переписка теряла высоту из-за лимитов 70vh/50vh).
    const threads = rule(agents, ".thread-list");
    expect(threads).not.toContain("70vh");
    expect(threads).toContain("min-height: 0");
    expect(threads).toContain("overflow-y: auto");
    // Раздел «Артефакты»: список занимает высоту окна (скролл — из базового
    // правила выше) и прилипает при прокрутке документа.
    const full = rule(agents, ".artifacts-screen .artifact-list");
    expect(full).not.toBe("");
    expect(full).toContain("height: calc(100dvh");
    expect(full).toContain("position: sticky");
    // Свёрнутый рельс высоту окна не тянет.
    expect(rule(agents, ".artifacts-screen .artifact-list--collapsed")).toContain("height: auto");
  });

  it("лента переписки занимает высоту между заголовком и композером", () => {
    const chat = rule(agents, ".dialog-messages");
    expect(chat).not.toBe("");
    expect(chat).not.toContain("50vh");
    expect(chat).toContain("flex: 1");
    expect(chat).toContain("overflow-y: auto");
  });
});
