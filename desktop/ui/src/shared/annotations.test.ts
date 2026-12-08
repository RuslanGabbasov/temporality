// @vitest-environment jsdom
/**
 * Привязка замечаний к фрагментам (§6.4): офсеты + цитата, метки в
 * отрендеренном документе, навигация по меткам.
 */

import { describe, expect, it } from "vitest";

import {
  annotationKindPriority,
  findAnnotationMark,
  locateQuoteOffset,
  stripAnnotationHighlights,
  wrapAnnotationRange,
} from "./annotations";

describe("locateQuoteOffset", () => {
  it("находит цитату после позиции выделения (как в веб-эталоне)", () => {
    const text = "раз два раз три";
    expect(locateQuoteOffset(text, "раз", 0)).toBe(0);
    expect(locateQuoteOffset(text, "раз", 1)).toBe(8);
  });
});

describe("annotationKindPriority", () => {
  it("отказы и правки важнее согласований", () => {
    expect(annotationKindPriority("reject")).toBeLessThan(annotationKindPriority("change"));
    expect(annotationKindPriority("change")).toBeLessThan(annotationKindPriority("comment"));
    expect(annotationKindPriority("comment")).toBeLessThan(annotationKindPriority("approve"));
  });
});

describe("метки фрагментов", () => {
  function body(html: string): HTMLElement {
    const root = document.createElement("div");
    root.innerHTML = html;
    document.body.append(root);
    return root;
  }

  it("фрагмент оборачивается в метку с привязкой и подсказкой", () => {
    const root = body("<p>первый второй третий</p>");
    wrapAnnotationRange(root, {
      id: "ann-1",
      kind: "comment",
      start_offset: 7,
      end_offset: 13,
      comment: "уточнить",
    });
    const mark = root.querySelector("mark.artifact-ann");
    expect(mark?.textContent).toBe("второй");
    expect(mark?.getAttribute("data-ann-id")).toBe("ann-1");
    expect(mark?.getAttribute("title")).toBe("уточнить");
    expect(root.textContent).toBe("первый второй третий"); // текст не искажён
  });

  it("метка находится по id и снимается без потери текста", () => {
    const root = body("<p>раз два три</p>");
    wrapAnnotationRange(root, { id: "a.b", kind: "change", start_offset: 4, end_offset: 7 });
    const mark = findAnnotationMark(root, "a.b");
    expect(mark).not.toBeNull();
    stripAnnotationHighlights(root);
    expect(root.querySelector("mark.artifact-ann")).toBeNull();
    expect(root.textContent).toBe("раз два три");
    expect(findAnnotationMark(root, "a.b")).toBeNull();
  });

  it("офсеты вне текста не роняют документ", () => {
    const root = body("<p>коротко</p>");
    wrapAnnotationRange(root, { id: "x", kind: "comment", start_offset: 100, end_offset: 120 });
    expect(root.querySelector("mark.artifact-ann")).toBeNull();
  });
});
