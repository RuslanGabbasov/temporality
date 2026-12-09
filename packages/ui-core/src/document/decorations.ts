/**
 * Декорации тела артефакта поверх отрендеренного markdown: подсветка
 * замечаний (./annotations.ts) и mention-чипы (./links.ts). Порядок важен —
 * метки замечаний владеют текстовыми офсетами, поэтому чипы обёртываются
 * последними (только оборачивают текст, никогда не перепечатывают).
 * Эталон — эффект apply в Artifacts.tsx веба.
 */

import { useEffect, useRef, type RefObject } from "react";
import {
  highlightAnnotationRange,
  setActiveAnnotationMarks,
  stripAnnotationHighlights,
  type AnnotationAnchor,
} from "./annotations";
import { linkifyArtifactMentions, stripArtifactMentions } from "./links";

/**
 * Перерисовывает декорации после каждого рендера тела. Mermaid и
 * presentation-блоки гидрируются асинхронно — второй проход ловит сдвиг
 * раскладки, который они вызывают. Текст тела (`content`) — триггер
 * повторного применения: markdown-рендер сбрасывает чужой DOM.
 *
 * Смена активного замечания метки НЕ переносит — только класс-подсветка:
 * перенос уничтожал бы метку в момент клика (якорь попапа пропадал до
 * повторного прохода).
 */
export function useArtifactBodyDecorations({ enabled, rootRef, content, marks, activeId }: {
  enabled: boolean
  rootRef: RefObject<HTMLElement | null>
  /** Тело документа: меняется — декорации применяются заново. */
  content: string
  marks: readonly AnnotationAnchor[]
  activeId?: string
}): void {
  const activeIdRef = useRef(activeId)
  activeIdRef.current = activeId

  useEffect(() => {
    const root = rootRef.current
    if (!root || !enabled) return
    const apply = () => {
      // Mentions re-wrap first-and-last: the anchors must not survive into
      // the annotation offset math (they wrap, never retype text).
      stripArtifactMentions(root)
      stripAnnotationHighlights(root)
      for (const item of marks) highlightAnnotationRange(root, item)
      // Mention chips go in last — after the annotation marks — so the
      // annotation ranges never split across them.
      linkifyArtifactMentions(root)
      setActiveAnnotationMarks(root, activeIdRef.current ?? "")
    }
    const first = window.setTimeout(apply, 60)
    const second = window.setTimeout(apply, 700)
    return () => {
      window.clearTimeout(first)
      window.clearTimeout(second)
      stripAnnotationHighlights(root)
      stripArtifactMentions(root)
    }
  }, [enabled, rootRef, content, marks])

  // Активное замечание — класс поверх уже нанесённых меток (включая метки,
  // появившиеся отложенным проходом apply).
  useEffect(() => {
    const root = rootRef.current
    if (!root || !enabled) return
    setActiveAnnotationMarks(root, activeId ?? "")
  }, [enabled, rootRef, content, marks, activeId])
}
