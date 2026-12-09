/**
 * Замечания к фрагментам документов (docs/artifact-lifecycle.md §7): модель и
 * подсветка фрагментов в отрендеренном документе. Привязка к тексту — версия +
 * офсеты + цитата (устойчивая к правкам копия фрагмента). Логика — эталон веба
 * (Artifacts.tsx): аннотации рендерятся как <mark class="artifact-ann"> поверх
 * текстовых узлов тела, повторно после каждой перерисовки markdown.
 */

/** Вердикт замечания к фрагменту. */
export type AnnotationKind = "comment" | "change" | "approve" | "reject";

export const ANNOTATION_KINDS: readonly AnnotationKind[] = ["comment", "change", "approve", "reject"];

/** Привязка замечания к фрагменту: метка подсветки и офсеты текста. */
export interface AnnotationAnchor {
  id: string;
  kind: string;
  start_offset: number;
  end_offset: number;
  comment?: string;
  replacement?: string;
}

/** Полная запись замечания (модель данных общая для клиентов). */
export interface AnnotationRecord extends AnnotationAnchor {
  version: number;
  quote: string;
  created_by?: string;
  created_at?: string;
}

// The rail groups by verdict weight: rejects first — they block the round —
// then change requests, comments, approvals last.
export function annotationKindPriority(kind: string): number {
  switch (kind) {
    case "reject":
      return 0;
    case "change":
      return 1;
    case "comment":
      return 2;
    default:
      return 3; // approve
  }
}

/** Офсет цитаты в тексте документа: первое вхождение quote после позиции
 *  from (как в веб-эталоне: from — длина текста до начала выделения). */
export function locateQuoteOffset(text: string, quote: string, from: number): number {
  return text.indexOf(quote, from);
}

// ── Fragment review highlights (docs/artifact-lifecycle.md §7) ─────────────
// Annotated ranges in the rendered body carry a persistent <mark> tinted by
// verdict kind: the document itself shows what reviewers flagged, the rail
// below is the index. The anchors are text offsets of the RENDERED document
// (the same coordinates the kernel stores at capture time), so the marks are
// re-wrapped after every render — markdown re-renders discard foreign DOM.

/** Обернуть фрагмент [start_offset, end_offset) текстового содержимого корня
 *  в метку <mark> — привязка замечания к исходному месту документа. */
export function highlightAnnotationRange(root: HTMLElement, item: AnnotationAnchor): void {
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
      // Hover hint right on the fragment: the note's substance without a
      // scroll to the rail (kind + replacement/comment, capped).
      const hint = [item.comment, item.replacement ? `→ ${item.replacement}` : ""].filter(Boolean).join(" · ");
      if (hint) wrap.title = hint.slice(0, 300);
      const sub = document.createRange();
      sub.setStart(textNode, from);
      sub.setEnd(textNode, to);
      try {
        sub.surroundContents(wrap);
      } catch {
        /* cross-node boundary — the segment stays unwrapped */
      }
    }
    cursor = nodeEnd;
  }
}

/** Снять все подсветки замечаний (повторное применение после рендера). */
export function stripAnnotationHighlights(root: HTMLElement | null): void {
  root?.querySelectorAll("mark.artifact-ann").forEach((mark) => {
    const parent = mark.parentNode;
    if (!parent) return;
    while (mark.firstChild) parent.insertBefore(mark.firstChild, mark);
    mark.remove();
    parent.normalize();
  });
}

/** Метка активного замечания — класс-подсветка поверх общих меток. */
export function setActiveAnnotationMarks(root: HTMLElement, activeId: string): void {
  root.querySelectorAll("mark.artifact-ann").forEach((mark) => {
    const html = mark as HTMLElement;
    html.classList.toggle("artifact-ann-active", Boolean(activeId) && html.dataset.annId === activeId);
  });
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

/** Навигация «от замечания к месту документа»: активная метка — якорь; когда
 *  её ещё нет (рендер не устоялся), фрагмент ищется по офсетам/цитате и
 *  выделяется диапазоном. Возвращает false, когда фрагмент не найден. */
export function focusAnnotationRange(root: HTMLElement, item: AnnotationAnchor & { quote?: string }): boolean {
  // The persistent <mark> is the anchor: when it exists (the render
  // settled), scroll to it — no native selection needed.
  const mark = findAnnotationMark(root, item.id);
  if (mark) {
    mark.scrollIntoView({ behavior: "smooth", block: "center" });
    return true;
  }
  let anchor: AnnotationAnchor = item;
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  let node: Node | null;
  let cursor = 0;
  let startNode: Node | null = null, endNode: Node | null = null, startLocal = 0, endLocal = 0;
  while ((node = walker.nextNode())) {
    const text = node.textContent ?? "";
    const length = text.length;
    if (anchor.start_offset >= 0 && !startNode && anchor.start_offset >= cursor && anchor.start_offset <= cursor + length) { startNode = node; startLocal = anchor.start_offset - cursor; }
    if (anchor.end_offset >= 0 && anchor.end_offset <= cursor + length && anchor.end_offset >= cursor) { endNode = node; endLocal = anchor.end_offset - cursor; break; }
    cursor += length;
  }
  if (!startNode || !endNode) {
    const exactQuote = item.quote ?? "";
    const allText = root.textContent ?? "";
    let occurrence = anchor.start_offset >= 0 && allText.slice(anchor.start_offset, anchor.start_offset + exactQuote.length) === exactQuote ? anchor.start_offset : -1;
    if (occurrence < 0) occurrence = allText.indexOf(exactQuote);
    if (occurrence < 0 || (occurrence !== anchor.start_offset && allText.indexOf(exactQuote, occurrence + 1) >= 0)) return false;
    anchor = { ...anchor, start_offset: occurrence, end_offset: occurrence + exactQuote.length };
    cursor = 0;
    const fallbackWalker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    while ((node = fallbackWalker.nextNode())) {
      const length = node.textContent?.length ?? 0;
      if (!startNode && anchor.start_offset >= cursor && anchor.start_offset <= cursor + length) { startNode = node; startLocal = anchor.start_offset - cursor; }
      if (anchor.end_offset >= cursor && anchor.end_offset <= cursor + length) { endNode = node; endLocal = anchor.end_offset - cursor; break; }
      cursor += length;
    }
  }
  if (!startNode || !endNode) return false;
  const range = document.createRange();
  range.setStart(startNode, startLocal);
  range.setEnd(endNode, endLocal);
  const rect = range.getBoundingClientRect();
  window.scrollTo({ top: window.scrollY + rect.top - 120, behavior: "smooth" });
  const selection = window.getSelection();
  selection?.removeAllRanges();
  selection?.addRange(range);
  return true;
}
