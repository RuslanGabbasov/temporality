/**
 * Контракт вёрстки рабочего места (§9, §14 ТЗ next-ux-refactoring2).
 *
 * Проверяется исходный CSS, а не отрисовка: так ловятся регрессии, из-за
 * которых интерфейс уже ломался — горизонтальная прокрутка рабочего
 * пространства, схлопнувшиеся точки-индикаторы и правила, потерянные при
 * перестановке файлов. Живая проверка в окне это не заменяет, но фиксирует
 * контракт.
 *
 * Файлы читаются с диска (node:fs): vitest по умолчанию не обрабатывает CSS, и
 * import.meta.glob("?raw") возвращал пустые строки — тест проходил вхолостую.
 */

import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import { fileURLToPath } from "node:url";

import { describe, expect, it } from "vitest";

const srcDir = fileURLToPath(new URL("..", import.meta.url));

function collectCss(dir: string, out: string[] = []): string[] {
  let entries: string[];
  try {
    entries = readdirSync(dir);
  } catch {
    return out;
  }
  for (const entry of entries) {
    const full = join(dir, entry);
    if (statSync(full).isDirectory()) collectCss(full, out);
    else if (entry.endsWith(".css")) out.push(full);
  }
  return out;
}

const cssFiles = new Map<string, string>();
for (const file of collectCss(srcDir)) cssFiles.set(relative(srcDir, file), readFileSync(file, "utf8"));

function ruleBody(selector: string): string {
  for (const content of cssFiles.values()) {
    const match = content.match(new RegExp(`^\\${selector}\\s*\\{([^}]*)\\}`, "m"));
    if (match !== null) return match[1];
  }
  return "";
}

describe("css рабочего места", () => {
  it("исходный css действительно прочитан (тест не проходит вхолостую)", () => {
    expect(cssFiles.size, "css-файлы не найдены").toBeGreaterThan(5);
    const workspace = cssFiles.get("features/workspace/workspace.css") ?? "";
    expect(workspace.length, "workspace.css пуст").toBeGreaterThan(2000);
    expect(workspace, "каркас рабочего места объявлен").toContain(".workbench");
  });

  it("рабочее пространство не прокручивается горизонтально", () => {
    const main = ruleBody(".workbench__main");
    expect(main, ".workbench__main должен быть объявлен").not.toBe("");
    expect(main, "горизонталь обрезается, а не прокручивается").toMatch(/overflow\s*:\s*hidden/);
    expect(main, "колонка не растягивается содержимым").toMatch(/min-width\s*:\s*0/);
  });

  it("каждый класс верхнего уровня определён не более чем в одном файле", () => {
    const owners = new Map<string, string>();
    const duplicates: string[] = [];
    for (const [file, content] of cssFiles) {
      const classes = [...content.matchAll(/^[.]([a-z][a-z0-9_-]*)/gm)].map((m) => `.${m[1]}`);
      for (const cls of new Set(classes)) {
        const prev = owners.get(cls);
        if (prev !== undefined && prev !== file) duplicates.push(`${cls} -> ${prev}, ${file}`);
        else owners.set(cls, file);
      }
    }
    expect(duplicates, `дубли классов: ${duplicates.join("; ")}`).toEqual([]);
  });

  it("точки-индикаторы не сжимаются", () => {
    const dots: Array<{ selector: string; body: string }> = [];
    for (const content of cssFiles.values()) {
      for (const match of content.matchAll(/^([.][a-z0-9_-]*dot[a-z0-9_-]*)\s*\{([^}]*)\}/gim)) {
        dots.push({ selector: match[1], body: match[2] });
      }
    }
    expect(dots.length, "точки-индикаторы должны быть в стилях").toBeGreaterThan(2);
    const unprotected = dots
      .filter((rule) => /(^|[;\s])(width|height)\s*:/.test(rule.body))
      .filter((rule) => !/flex\s*:\s*0\s*0\s*auto/.test(rule.body) && !/flex-shrink\s*:\s*0/.test(rule.body))
      .map((rule) => rule.selector);
    expect(unprotected, "точка без запрета сжатия превратится в овал").toEqual([]);
  });

  it("каждая переменная цвета объявлена: var(--нет-такого) молча обнуляет свойство", () => {
    const declared = new Set<string>();
    for (const content of cssFiles.values()) {
      for (const match of content.matchAll(/^\s*(--[a-z0-9-]+)\s*:/gm)) declared.add(match[1]);
    }
    const unknown: string[] = [];
    for (const [file, content] of cssFiles) {
      for (const match of content.matchAll(/var\((--[a-z0-9-]+)\s*(,)?/g)) {
        // Запасное значение делает неизвестную переменную безобидной.
        if (match[2] !== undefined || declared.has(match[1])) continue;
        unknown.push(`${file}: ${match[1]}`);
      }
    }
    expect([...new Set(unknown)], "цвета мимо палитры").toEqual([]);
  });

  it("узкое окно скрывает второстепенное, а не сжимает всё", () => {
    const workspace = cssFiles.get("features/workspace/workspace.css") ?? "";
    expect(workspace, "брейкпоинт узкого окна объявлен").toContain("@media (max-width: 1180px)");
    const narrow = workspace.slice(workspace.indexOf("@media (max-width: 1180px)"));
    expect(narrow, "просмотр изменений уходит во вкладку, а не жмётся").toMatch(
      /\.ws__split-main[\s\S]{0,60}display\s*:\s*none/,
    );
  });

  it("обзор занимает всю ширину, а не сжимается по содержимому влево", () => {
    // «Слиплось всё слева»: рабочее тело — flex-строка, и обзор без растяжения
    // занимал только ширину своего содержимого, оставляя пол-экрана пустым.
    const overview = ruleBody(".overview");
    expect(overview, ".overview должен быть объявлен").not.toBe("");
    expect(overview, "обзор растягивается на всю ширину").toMatch(/flex\s*:\s*1/);
    expect(overview, "и не растягивается содержимым").toMatch(/min-width\s*:\s*0/);
  });

  it("имя файла в изменениях стоит рядом со своим статусом, а не у правого края", () => {
    const item = ruleBody(".changes__file-item");
    expect(item, ".changes__file-item должен быть объявлен").not.toBe("");
    expect(item, "space-between разносил точку статуса и имя файла по краям строки").not.toMatch(
      /justify-content\s*:\s*space-between/,
    );
    const name = ruleBody(".changes__file-name");
    expect(name, "имя занимает свободное место и обрезается, а не выталкивается").toMatch(/flex\s*:\s*1/);
    expect(name).toMatch(/min-width\s*:\s*0/);
  });

  it("длинное название работы занимает одну строку, а не две", () => {
    const title = ruleBody(".ws__rename h1");
    expect(title, ".ws__rename h1 должен быть объявлен").not.toBe("");
    expect(title, "название обрезается многоточием").toMatch(/text-overflow\s*:\s*ellipsis/);
    expect(title, "и не переносится на вторую строку").toMatch(/white-space\s*:\s*nowrap/);
  });

  it("счётчик файлов в изменениях не наезжает на заголовок потоков", () => {
    const head = ruleBody(".changes__streams-head");
    expect(head, ".changes__streams-head должен быть объявлен").not.toBe("");
    expect(head, "счётчик живёт под заголовком, а не в той же строке").toMatch(
      /flex-direction\s*:\s*column/,
    );
  });

  it("диалог держит высоту окна и прокручивается, а не уходит за нижнюю границу", () => {
    // «Диалоги не скроллятся, а просто уходят за нижнюю границу»: у контейнера
    // вкладки не было своего правила, и чат рос по содержимому.
    const dialog = ruleBody(".ws__dialog");
    expect(dialog, ".ws__dialog должен быть объявлен").not.toBe("");
    expect(dialog, "занимает рабочее место целиком").toMatch(/flex\s*:\s*1/);
    expect(dialog, "и не растягивается содержимым").toMatch(/min-height\s*:\s*0/);
    expect(dialog).toMatch(/min-width\s*:\s*0/);

    const chat = ruleBody(".chat");
    expect(chat, ".chat должен быть объявлен").not.toBe("");
    expect(chat, "чат заполняет контейнер вкладки").toMatch(/flex\s*:\s*1/);
    expect(chat).toMatch(/min-height\s*:\s*0/);

    const feed = ruleBody(".chat__feed");
    expect(feed, "лента прокручивается сама, а не растёт").toMatch(/overflow-y\s*:\s*auto/);
    expect(feed).toMatch(/min-height\s*:\s*0/);
  });

  it("терминал занимает весь блок без внутренней рамки и тени", () => {
    // «Лишние декоративные элементы в виде границы и тени… просто терминал в
    // границах всего этого блока». wterm сам рисует скруглённую карточку с
    // тенью — внутри блока это оформление поверх очерченного места.
    const wterm = ruleBody(".term__wterm.wterm");
    expect(wterm, ".term__wterm.wterm должен быть объявлен").not.toBe("");
    expect(wterm, "тени нет").toMatch(/box-shadow\s*:\s*none/);
    expect(wterm, "скругления нет").toMatch(/border-radius\s*:\s*0/);
    expect(wterm, "границы нет").toMatch(/border\s*:\s*none/);

    const workspace = cssFiles.get("features/workspace/workspace.css") ?? "";
    expect(workspace, "строка про горячие клавиши убрана — она только занимала место").not.toContain(".term__hint");
  });

  it("diff забирает высоту и прокручивается, а не распирает вкладку изменений", () => {
    // «Слиплось и не скроллится»: правило прокрутки висело на .changes__diff,
    // которого в разметке нет — diff рисуется как .gitdiff. Без своего
    // ограничения он рос по содержимому, схлопывал список файлов в полоску и
    // уходил за нижнюю границу блока.
    const diff = ruleBody(".gitdiff");
    expect(diff, ".gitdiff должен быть объявлен").not.toBe("");
    expect(diff, "diff занимает оставшуюся высоту").toMatch(/flex\s*:\s*1/);
    expect(diff, "и не растягивается содержимым").toMatch(/min-height\s*:\s*0/);
    expect(diff, "длинный diff прокручивается").toMatch(/overflow\s*:\s*auto/);

    const files = ruleBody(".changes__files");
    expect(files, ".changes__files должен быть объявлен").not.toBe("");
    expect(files, "список файлов не сжимается в полоску").toMatch(/flex\s*:\s*0\s*0\s*auto/);
  });

  it("заголовок потоков и список потоков не слипаются", () => {
    const head = ruleBody(".changes__streams-head");
    expect(head, ".changes__streams-head должен быть объявлен").not.toBe("");
    expect(head, "между заголовком и счётчиком есть воздух").toMatch(/gap\s*:\s*[4-9]px/);
    expect(head, "до списка потоков есть отступ").toMatch(/margin-bottom\s*:\s*[1-9]/);
  });

  it("колонки изменений отступают от рамки карточки, а не прилипают к ней", () => {
    // «Отступы у левой колонки так и отсутствуют»: текст начинался в
    // миллиметре от границы карточки, сверху отступа не было вовсе.
    const split = ruleBody(".changes__split");
    expect(split, ".changes__split должен быть объявлен").not.toBe("");
    expect(split, "у блока есть внутренний отступ со всех сторон").toMatch(
      /padding\s*:\s*\d+px/,
    );
  });

  it("пометки в строке файла переносятся, а не обрезаются краем колонки", () => {
    const item = ruleBody(".changes__file-item");
    expect(item, ".changes__file-item должен быть объявлен").not.toBe("");
    expect(item, "строка файла переносит пометки на следующую строку").toMatch(
      /flex-wrap\s*:\s*wrap/,
    );
    const uncertain = ruleBody(".changes__file-uncertain");
    expect(uncertain, "пометка о неподтверждённом авторстве не вылезает за колонку").toMatch(
      /max-width\s*:\s*100%/,
    );
  });
});
