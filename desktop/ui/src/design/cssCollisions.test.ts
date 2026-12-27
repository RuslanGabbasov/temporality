/**
 * Регрессии вёрстки, которые ловятся на уровне исходного CSS.
 *
 * 1. Коллизии имён классов. «Центр активности» использовал классы .activity-row
 *    и .activity-row__detail, уже определённые в agents.css (лента активности
 *    диалогов). При равной специфичности исход определяет порядок сборки CSS —
 *    карточка собиралась горизонтальной строкой по центру. Правило: класс
 *    верхнего уровня определяется только в одном CSS-файле; исключения —
 *    заданный список умышленных дублей.
 *
 * 2. Точки-индикаторы. Точка — flex-элемент рядом с подписью. Подпись в узком
 *    сайдбаре не помещается в строку, flex-строка переполняется, и при
 *    flex-shrink: 1 (умолчание) точка сжимается ПО ШИРИНЕ: 8×8 превращается
 *    в ~5×8 — «вытянутый кружок». Ошибка чинилась точечно в трёх местах и
 *    осталась в .connection-dot и .badge-dot, поэтому правило закреплено для
 *    всех точек разом.
 *
 * Файлы читаются с диска (node:fs), а не через import.meta.glob("?raw"):
 * vitest по умолчанию css: false и возвращает для CSS-файлов пустые строки,
 * из-за чего прежняя версия этого теста проходила вхолостую — не проверяла
 * ни одного файла.
 */

import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import { fileURLToPath } from "node:url";

import { describe, expect, it } from "vitest";

/** Умышленные дубли (определены одинаково в нескольких файлах). */
const ALLOWED = new Set([".chip", ".plain-list", ".vlist"]);

const srcDir = fileURLToPath(new URL("..", import.meta.url));
const uiCoreDir = fileURLToPath(new URL("../../../../packages/ui-core/src", import.meta.url));

/** Все стилевые файлы приложения и общей базы клиентов. */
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

// Ключ — путь от корня пакета, значение — текст CSS.
const cssFiles = new Map<string, string>();
for (const dir of [srcDir, uiCoreDir]) {
  for (const file of collectCss(dir)) {
    const label = dir === srcDir ? relative(srcDir, file) : `ui-core/${relative(uiCoreDir, file)}`;
    cssFiles.set(label, readFileSync(file, "utf8"));
  }
}

describe("css class collisions", () => {
  it("исходный css действительно прочитан (тест не проходит вхолостую)", () => {
    // Страховка от повтора истории с import.meta.glob("?raw"): если файлы
    // перестанут читаться, тест обязан упасть, а не «позеленеть».
    expect(cssFiles.size, "css-файлы не найдены").toBeGreaterThan(15);
    const layout = cssFiles.get("design/layout.css") ?? "";
    expect(layout.length, "design/layout.css пуст").toBeGreaterThan(1000);
    expect(layout, ".connection-indicator должен быть в layout.css").toContain(".connection-indicator");
  });

  it("класс верхнего уровня определяется не более чем в одном css-файле", () => {
    const owners = new Map<string, string>();
    const duplicates = new Map<string, string[]>();

    for (const [file, content] of cssFiles) {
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

describe("точки-индикаторы не сжимаются", () => {
  /** Правила вида `.<что-то>dot { … }`, объявленные в начале строки. */
  function dotRules(): Array<{ selector: string; body: string; file: string }> {
    const rules: Array<{ selector: string; body: string; file: string }> = [];
    for (const [file, content] of cssFiles) {
      for (const match of content.matchAll(/^([.][a-z0-9_-]*dot[a-z0-9_-]*)\s*\{([^}]*)\}/gim)) {
        rules.push({ selector: match[1], body: match[2], file });
      }
    }
    return rules;
  }

  it("у каждой точки задан flex-shrink: 0 (или flex: none)", () => {
    const dots = dotRules().filter((rule) => {
      // Интересуют сами точки — квадратные элементы с заданными размерами;
      // обёртки вроде .badge--dot сюда не попадают.
      return /(^|[;\s])(width|height)\s*:/.test(rule.body) && !rule.selector.includes("--");
    });
    expect(dots.length, "точки-индикаторы должны находиться в css").toBeGreaterThan(4);

    const unprotected = dots
      .filter((rule) => !/flex-shrink\s*:\s*0/.test(rule.body) && !/flex\s*:\s*none/.test(rule.body))
      .map((rule) => `${rule.selector} (${rule.file})`);
    expect(unprotected, "точка без flex-shrink: 0 сожмётся в вытянутый овал").toEqual([]);
  });

  it("точка в индикаторе синхронизации стоит по первой строке подписи", () => {
    // Подпись в сайдбаре переносится на две строки: при align-items: center
    // точка повисала между строками («не на одной оси вертикально»).
    const layout = cssFiles.get("design/layout.css") ?? "";
    const indicator = layout.match(/^\.connection-indicator\s*\{([^}]*)\}/m)?.[1] ?? "";
    expect(indicator, ".connection-indicator должен быть объявлен").not.toBe("");
    expect(indicator, "выравнивание по первой строке").toMatch(/align-items\s*:\s*flex-start/);

    const dot = layout.match(/^\.connection-dot\s*\{([^}]*)\}/m)?.[1] ?? "";
    expect(dot, "центровка точки по первой строке").toMatch(/margin-top\s*:/);
  });
});

/**
 * Регрессия вёрстки «изуродованный зелёный кружок слева от «Выполнение (5)»».
 *
 * Спиннер .chat-tool-spin жил внутри .work-group__mark, а тот не был
 * flex-контейнером. Спиннер оставался inline-элементом, а width/height на
 * inline НЕ действуют — вместо кружка 8×8 рисовалась полоска высотой в
 * строку. В .chat-tool-state тот же спиннер выглядел правильно только потому,
 * что там родитель inline-flex. Правило: элемент с заданными размерами и
 * скруглением обязан быть блочным, если он не flex-элемент.
 */
describe("индикаторы с заданными размерами — блочные", () => {
  /** Тело правила по селектору в начале строки. */
  function ruleBody(selector: string): string {
    for (const [, content] of cssFiles) {
      const match = content.match(new RegExp(`^\\${selector}\\s*\\{([^}]*)\\}`, "m"));
      if (match !== null) return match[1];
    }
    return "";
  }

  it("у спиннера задан display: block — иначе width/height игнорируются", () => {
    const spin = ruleBody(".chat-tool-spin");
    expect(spin, ".chat-tool-spin должен быть объявлен").not.toBe("");
    expect(spin, "без display: block спиннер рисуется полоской, а не кружком").toMatch(
      /display\s*:\s*(block|inline-block|flex)/,
    );
  });

  it("знак состояния группы — центрированная рамка фиксированного размера", () => {
    const mark = ruleBody(".work-group__mark");
    expect(mark, ".work-group__mark должен быть объявлен").not.toBe("");
    expect(mark, "гибкая рамка центрирует и глиф ✓, и спиннер").toMatch(/display\s*:\s*flex/);
    expect(mark, "без явной высоты знак снова растянется").toMatch(/height\s*:/);
  });

  it("шеврон заголовка группы не микроскопический", () => {
    const chevron = ruleBody(".work-group__chevron");
    expect(chevron, ".work-group__chevron должен быть объявлен").not.toBe("");
    expect(chevron, "11px muted — тот самый микроскопический шеврон").not.toMatch(
      /font-size\s*:\s*var\(--text-xs\)/,
    );
  });
});

/**
 * Регрессия вёрстки «слиплись контролы пространств и проектов».
 *
 * Переключатель сессии встал выше переключателя проекта, а у проекта
 * оставался верхний отрицательный отступ −8px, которым он раньше поджимался
 * под бренд. Он полностью съедал нижний отступ сессии в 8px, и между
 * контролами не оставалось зазора.
 */
describe("контролы сайдбара не слипаются", () => {
  function ruleBody(selector: string): string {
    for (const [, content] of cssFiles) {
      const match = content.match(new RegExp(`^\\${selector}\\s*\\{([^}]*)\\}`, "m"));
      if (match !== null) return match[1];
    }
    return "";
  }

  /** Вертикальные составляющие shorthand margin в пикселях (приближённо). */
  function verticalMargins(body: string): { top: number; bottom: number } {
    const shorthand = body.match(/margin\s*:\s*([^;]+);/)?.[1] ?? "";
    if (shorthand === "") return { top: 0, bottom: 0 };
    const parts = shorthand.split(/\s+/).filter((part) => part !== "");
    const px = (value: string): number => {
      if (value.includes("calc(-1")) return -8;
      const space = value.match(/var\(--space-(\d)\)/);
      if (space !== null) return Number(space[1]) * 4;
      return 0;
    };
    // 1 значение — все стороны; 2 — верх/низ и лево/право; 3 — верх, бока, низ.
    if (parts.length === 1) return { top: px(parts[0]), bottom: px(parts[0]) };
    if (parts.length === 2) return { top: px(parts[0]), bottom: px(parts[0]) };
    return { top: px(parts[0]), bottom: px(parts[2]) };
  }

  it("у переключателя проекта нет отрицательного верхнего отступа", () => {
    const project = ruleBody(".project-switcher");
    expect(project, ".project-switcher должен быть объявлен").not.toBe("");
    expect(verticalMargins(project).top, "отрицательный верх схлопнет зазор с сессией").toBeGreaterThanOrEqual(0);
  });

  it("между сессией и проектом остаётся заметный зазор", () => {
    const session = ruleBody(".session-switcher");
    const project = ruleBody(".project-switcher");
    expect(session, ".session-switcher должен быть объявлен").not.toBe("");
    const sessionBottom = verticalMargins(session).bottom;
    const projectTop = verticalMargins(project).top;
    expect(sessionBottom + projectTop, "контролы обязаны разделяться, а не слипаться").toBeGreaterThan(0);
  });
});

/**
 * Адаптация к размерам окна (§12.4 ТЗ next-ux-refactoring): «При уменьшении
 * ширины скрывать второстепенные области, а не сжимать все панели до
 * нечитаемого состояния. Не допускать горизонтальной прокрутки основного
 * рабочего пространства».
 *
 * Правила живут в CSS, поэтому проверка здесь — на исходнике: она ловит
 * потерю брейкпоинтов и снятие запрета горизонтальной прокрутки. Живую
 * проверку в окне это не заменяет (см. §18 ТЗ), но регрессию фиксирует.
 */
describe("размеры окна (§12.4)", () => {
  const layout = cssFiles.get("design/layout.css") ?? "";

  it("основное рабочее пространство не прокручивается горизонтально", () => {
    const content = layout.match(/^\.app-content\s*\{([^}]*)\}/m)?.[1] ?? "";
    expect(content, ".app-content должен быть объявлен").not.toBe("");
    expect(content, "горизонтальная прокрутка рабочего пространства запрещена").toMatch(
      /overflow-x\s*:\s*(clip|hidden)/,
    );
    const screen = layout.match(/^\.screen\s*\{([^}]*)\}/m)?.[1] ?? "";
    expect(screen, ".screen должен быть объявлен").not.toBe("");
    expect(screen, "экран не шире своей колонки").toMatch(/max-width\s*:\s*100%/);
  });

  it("узкое окно скрывает второстепенные области, а не сжимает всё", () => {
    expect(layout, "брейкпоинт узкого окна").toContain("@media (max-width: 1180px)");
    const narrow = layout.slice(layout.indexOf("@media (max-width: 1180px)"));
    expect(narrow, "вторичные разделы уходят из навигации в узком окне").toMatch(
      /\.sidebar-group--secondary[\s\S]{0,80}display\s*:\s*none/,
    );
  });

  it("очень узкое окно оставляет работу и способ её сменить", () => {
    expect(layout, "брейкпоинт очень узкого окна").toContain("@media (max-width: 860px)");
    const veryNarrow = layout.slice(layout.indexOf("@media (max-width: 860px)"));
    expect(veryNarrow, "переключатель проекта уступает место сессии").toMatch(
      /\.project-switcher[\s\S]{0,80}display\s*:\s*none/,
    );
    // Сессия — главный способ сменить работу, она не прячется никогда.
    expect(veryNarrow, "переключатель сессии не скрывается").not.toMatch(
      /\.session-switcher[\s\S]{0,80}display\s*:\s*none/,
    );
  });

  it("широкий монитор не растягивает строки на всю ширину (§12.5)", () => {
    expect(layout, "брейкпоинт широкого монитора").toContain("@media (min-width: 1700px)");
    const wide = layout.slice(layout.indexOf("@media (min-width: 1700px)"));
    expect(wide, "ширина рабочего содержимого ограничена").toMatch(/max-width\s*:\s*\d+px/);
  });

  it("рабочее пространство сессии перестраивается, а не сжимается", () => {
    const sessions = cssFiles.get("features/sessions/sessions.css") ?? "";
    expect(sessions, "брейкпоинт сессии").toContain("@media (max-width: 1180px)");
    const narrow = sessions.slice(sessions.indexOf("@media (max-width: 1180px)"));
    expect(narrow, "подробности сессии идут в одну колонку").toMatch(
      /grid-template-columns\s*:\s*1fr/,
    );
    expect(narrow, "меню диалогов не шире экрана").toMatch(/max-width\s*:\s*calc\(100vw/);
  });
});
