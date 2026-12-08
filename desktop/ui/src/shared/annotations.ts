/**
 * Замечания к фрагментам документов (§6.4 плана UX): привязка к тексту —
 * версия + офсеты + цитата (устойчивая к правкам копия фрагмента), подсветка
 * фрагментов в отрендеренном документе. Логика — эталон веба
 * (useFragmentNoteMenu / Artifacts); чистые функции — vitest.
 */

export type AnnotationKind = "comment" | "change" | "approve" | "reject";

export const ANNOTATION_KINDS: readonly AnnotationKind[] = ["comment", "change", "approve", "reject"];

export interface AnnotationAnchor {
  id: string;
  kind: string;
  start_offset: number;
  end_offset: number;
  comment?: string;
  replacement?: string;
}

/** Порядок в списке: сначала отказы и правки, согласования — в конце. */
export function annotationKindPriority(kind: string): number {
  switch (kind) {
    case "reject":
      return 0;
    case "change":
      return 1;
    case "comment":
      return 2;
    default:
      return 3;
  }
}

/** Офсет цитаты в тексте документа: первое вхождение quote после позиции
 *  from (как в веб-эталоне: from — длина текста до начала выделения). */
export function locateQuoteOffset(text: string, quote: string, from: number): number {
  return text.indexOf(quote, from);
}

/** Обернуть фрагмент [start_offset, end_offset) текстового содержимого корня
 *  в метку <mark> — привязка замечания к исходному месту документа. */
export function wrapAnnotationRange(root: HTMLElement, item: AnnotationAnchor): void {
  if (item.start_offset < 0 || item.end_offset < 0) return;
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  let node: Node | null;
  let cursor = 0;
  while ((node = walker.nextNode())) {
    const text = node.textContent ?? "";
    const nodeEnd = cursor + text.length;
    if (nodeEnd <= item.start_offset) {
      cursor = nodeEnd;
      continue;
    }
    if (cursor >= item.end_offset) break;
    const from = Math.max(item.start_offset, cursor) - cursor;
    const to = Math.min(item.end_offset, nodeEnd) - cursor;
    if (to > from) {
      const textNode = node as Text;
      const wrap = document.createElement("mark");
      wrap.className = "artifact-ann";
      wrap.dataset.kind = item.kind;
      wrap.dataset.annId = item.id;
      // Подсказка прямо на фрагменте: суть замечания без прокрутки к списку.
      const hint = [item.comment, item.replacement ? `→ ${item.replacement}` : ""].filter(Boolean).join(" · ");
      if (hint) wrap.title = hint.slice(0, 300);
      const sub = document.createRange();
      sub.setStart(textNode, from);
      sub.setEnd(textNode, to);
      try {
        sub.surroundContents(wrap);
      } catch {
        /* граница между узлами — сегмент остаётся без метки */
      }
    }
    cursor = nodeEnd;
  }
}

/** Снять все подсветки замечаний (повторное применение после рендера). */
export function stripAnnotationHighlights(root: HTMLElement): void {
  for (const mark of Array.from(root.querySelectorAll("mark.artifact-ann"))) {
    const parent = mark.parentNode;
    if (!parent) continue;
    while (mark.firstChild) parent.insertBefore(mark.firstChild, mark);
    parent.removeChild(mark);
    parent.normalize();
  }
}

/** Метка замечания — цель навигации «от замечания к месту документа». */
export function findAnnotationMark(root: HTMLElement, id: string): HTMLElement | null {
  // Поиск перебором, а не селектором: CSS.escape недоступен в части
  // окружений (jsdom), а id — произвольная строка сервера.
  for (const mark of Array.from(root.querySelectorAll("mark.artifact-ann"))) {
    if ((mark as HTMLElement).dataset.annId === id) return mark as HTMLElement;
  }
  return null;
}
