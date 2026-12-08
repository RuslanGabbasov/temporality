/**
 * Содержательное сравнение версий (§6.6): блоки смысла вместо строк —
 * переработанный абзац читается как одно изменение с пояснением «что
 * изменилось», а не как лавина строк.
 */

import { describe, expect, it } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";

import { RichDiff } from "./RichDiff";

function render(oldText: string, newText: string, format: "markdown" | "text" = "markdown"): string {
  return renderToStaticMarkup(<RichDiff oldText={oldText} newText={newText} format={format} />);
}

describe("RichDiff", () => {
  it("показывает добавленные и удалённые блоки со счётчиками", () => {
    const html = render("первый блок\n\nстарый блок", "первый блок\n\nновый блок\n\nещё блок");
    const text = html.replace(/<[^>]*>/g, " ");
    expect(text).toContain("+1"); // добавлено
    expect(text).toContain("−0"); // удалено
    expect(html).toContain("rich-diff__panel--add");
  });

  it("изменённый блок получает пару «до/после» и словесное пояснение", () => {
    const html = render("Это короткий абзац текста.", "Это немного другой абзац текста.");
    const text = html.replace(/<[^>]*>/g, " ");
    expect(html).toContain("rich-diff__panel--del");
    expect(html).toContain("rich-diff__panel--add");
    expect(html).toContain("rich-diff__words"); // что именно изменилось
    expect(text).toContain("~1");
  });

  it("идентичные версии честно сообщают об отсутствии изменений", () => {
    const html = render("одинаково", "одинаково");
    const text = html.replace(/<[^>]*>/g, " ");
    expect(text).toContain("0");
  });
});
