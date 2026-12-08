/**
 * Меню замечания к выделенному фрагменту (§6.4 плана UX): контроллер
 * попапа по выделению текста (notion-модель) — порт эталона
 * `debugger/src/useFragmentNoteMenu.ts`: открытие на живом выделении,
 * закрытие при свёртывании/уходе из документа, черновик «прилипает» к
 * фрагменту, Escape/внешний клик отменяют.
 */

import { useCallback, useEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";

import type { AnnotationKind } from "./annotations";

/** Состояние выделения: координаты попапа (viewport), цитата и её офсеты.
 *  `below` опускает попап под выделение, когда сверху нет места; `seq`
 *  растёт на каждое новое выделение (отличить новый якорь от сдвига). */
export interface FragmentNoteMenu {
  x: number;
  y: number;
  below: boolean;
  quote: string;
  start: number;
  end: number;
  seq: number;
}

export interface FragmentNoteDraft {
  quote: string;
  kind: AnnotationKind;
  comment: string;
  replacement: string;
}

/** Viewport-прямоугольник диапазона. jsdom без getBoundingClientRect —
 *  нулевой rect: попап открывается, позиция важна только в браузере. */
function rangeRect(range: Range): { top: number; bottom: number; left: number; width: number } {
  if (typeof range.getBoundingClientRect === "function") {
    const rect = range.getBoundingClientRect();
    return { top: rect.top, bottom: rect.bottom, left: rect.left, width: rect.width };
  }
  return { top: 0, bottom: 0, left: 0, width: 0 };
}

export function useFragmentNoteMenu({
  enabled,
  rootRef,
  insideSelectors = ".doc-note-menu, .doc-note-editor",
}: {
  enabled: boolean;
  rootRef: React.RefObject<HTMLElement | null>;
  /** Свои попапы: свёртывание выделения при вводе в них — не отмена. */
  insideSelectors?: string;
}) {
  const [menu, setMenu] = useState<FragmentNoteMenu | null>(null);
  const [draft, setDraft] = useState<FragmentNoteDraft | null>(null);
  const anchorRef = useRef<Range | null>(null);
  const draftOpenRef = useRef(false);
  draftOpenRef.current = draft !== null;

  const close = useCallback(() => {
    flushSync(() => {
      anchorRef.current = null;
      setMenu(null);
      setDraft(null);
    });
  }, []);

  const sync = useCallback(() => {
    const root = rootRef.current;
    if (!root || !enabled) {
      if (!draftOpenRef.current) close();
      return;
    }
    const selection = window.getSelection();
    if (!selection || selection.isCollapsed || selection.rangeCount === 0) {
      // Клик вне текста (или сжатое до нуля выделение): меню и черновик
      // отбрасываются. Каретка в попапе (автофокус поля) — не отмена.
      const active = document.activeElement as HTMLElement | null;
      if (active?.closest?.(insideSelectors)) return;
      close();
      return;
    }
    const range = selection.getRangeAt(0);
    if (!root.contains(range.commonAncestorContainer)) {
      close();
      return;
    }
    const quote = range.toString().trim();
    if (!quote) {
      close();
      return;
    }
    const prefix = document.createRange();
    prefix.selectNodeContents(root);
    prefix.setEnd(range.startContainer, range.startOffset);
    const start = (root.textContent ?? "").indexOf(quote, prefix.toString().length);
    if (start < 0) {
      close();
      return;
    }
    anchorRef.current = range.cloneRange();
    const rect = rangeRect(range);
    const below = rect.top < 120;
    flushSync(() => {
      setMenu((prev) => ({
        x: Math.min(Math.max(90, rect.left + rect.width / 2), window.innerWidth - 90),
        y: below ? rect.bottom + 10 : rect.top - 10,
        below,
        quote,
        start,
        end: start + quote.length,
        seq: (prev?.seq ?? 0) + (prev && prev.start === start && prev.end === start + quote.length ? 0 : 1),
      }));
      // Новое выделение сбрасывает черновик: предыдущий был для другого фрагмента.
      setDraft(null);
    });
  }, [enabled, rootRef, close, insideSelectors]);

  useEffect(() => {
    document.addEventListener("selectionchange", sync);
    return () => document.removeEventListener("selectionchange", sync);
  }, [sync]);

  // Прокрутка: голое меню исчезает (якорь ушёл из вьюпорта); черновик
  // остаётся приклеенным к фрагменту. Ресайз — по той же правде.
  const menuOpen = menu !== null;
  useEffect(() => {
    if (!menuOpen) return;
    const onScroll = () => {
      if (!draftOpenRef.current) {
        close();
        return;
      }
      const anchor = anchorRef.current;
      if (!anchor) {
        close();
        return;
      }
      try {
        const rect = rangeRect(anchor);
        if (rect.top === 0 && rect.bottom === 0) {
          close();
          return;
        }
        const below = rect.top < 120;
        flushSync(() => {
          setMenu((prev) =>
            prev
              ? {
                  ...prev,
                  x: Math.min(Math.max(90, rect.left + rect.width / 2), window.innerWidth - 90),
                  y: below ? rect.bottom + 10 : rect.top - 10,
                  below,
                }
              : prev,
          );
        });
      } catch {
        close();
      }
    };
    window.addEventListener("scroll", onScroll, true);
    window.addEventListener("resize", onScroll);
    return () => {
      window.removeEventListener("scroll", onScroll, true);
      window.removeEventListener("resize", onScroll);
    };
  }, [menuOpen, close]);

  useEffect(() => {
    if (!menuOpen) return;
    const onKey = (event: KeyboardEvent) => {
      if (event.key === "Escape") close();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [menuOpen, close]);

  return { menu, draft, setDraft, close, anchorRef };
}
