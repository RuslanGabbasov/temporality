/**
 * Outline документа (навигация по разделам, эталон — DocumentOutline веба):
 * липкий список заголовков рядом с телом — переход к разделу, подсветка
 * текущего при прокрутке, якоря для внутридокументальных ссылок. Логика
 * (parseOutline/resolveHeadingEls — ./segments.ts) и поведение общие для
 * клиентов; иконка и подписи инжектируются платформой.
 */

import { useEffect, useMemo, useState, type ComponentType, type ReactNode, type RefObject } from 'react'
import { parseOutline, resolveHeadingEls, type OutlineHeading } from './segments'

/** The viewport offset under which a heading counts as "reached" — the app
 *  header plus a comfortable margin. */
const REACH_OFFSET = 130

// Стиль шеврона — узкая структура, а не CSSProperties: типы react/csstype у
// пакета и приложений живут в разных копиях, широкий тип ломает слот.
export interface OutlineIconProps {
  size?: number
  style?: { transform?: string; transition?: string }
}

export interface OutlineTreeProps {
  content: string
  rootRef: RefObject<HTMLElement | null>
  /** Заголовок навигации (web: t('artifacts.outline_title')). */
  title: string
  /** Подсказка сворачивания (web: t('artifacts.outline_toggle')). */
  toggleHint?: string
  /** Иконка-шеврон; получает size/rotate-стиль веб-эталона. */
  Icon?: ComponentType<OutlineIconProps>
  /** Переход к заголовку; по умолчанию — общая посадка с веб-отступом
   *  REACH_OFFSET в ближайший скролл-контейнер (окно — как в вебе). */
  onJump?: (el: HTMLElement) => void
}

/** Ближайший скроллящийся предок (панель/модалка клиента); null — страница
 *  скроллится окном (веб). В jsdom раскладки нет — всегда окно. */
function scrollParentOf(el: HTMLElement): HTMLElement | null {
  let node: HTMLElement | null = el.parentElement
  while (node !== null) {
    const style = getComputedStyle(node)
    const scrolls = style.overflowY === 'auto' || style.overflowY === 'scroll' || style.overflowY === 'overlay'
    if (scrolls && node.clientHeight > 0 && node.scrollHeight > node.clientHeight) return node
    node = node.parentElement
  }
  return null
}

// Посадка веба: заголовок встаёт под верхней кромкой скролл-порта
// (REACH_OFFSET − 20). Математика одна для окна и для контейнера клиента —
// window.scrollTo ничего не делает внутри собственного скролла десктопа.
function jumpToHeading(el: HTMLElement): void {
  const rect = el.getBoundingClientRect()
  // jsdom reports a zero rect (no layout) — scrolling there is meaningless.
  if (rect.top === 0 && rect.bottom === 0) return
  const scroller = scrollParentOf(el)
  if (scroller === null) {
    window.scrollTo({ top: window.scrollY + rect.top - REACH_OFFSET + 20, behavior: 'smooth' })
    return
  }
  scroller.scrollTo({
    top: scroller.scrollTop + rect.top - scroller.getBoundingClientRect().top - REACH_OFFSET + 20,
    behavior: 'smooth',
  })
}

/**
 * Notion-style section navigation for a rendered artifact body: a sticky
 * outline beside the text; a click scrolls the section into view, the current
 * section highlights as the page scrolls. Hidden when the document has fewer
 * than two headings — a single section gives nothing to jump to.
 */
export function OutlineTree({ content, rootRef, title, toggleHint, Icon, onJump }: OutlineTreeProps): ReactNode {
  const outline = useMemo(() => parseOutline(content), [content])
  const [activeId, setActiveId] = useState('')
  const [open, setOpen] = useState(true)

  // Anchor ids for in-document links («See [Setup](#setup)»): the outline's
  // deduplicated slugs land on the rendered headings, GitHub-style. Runs
  // before the < 2 headings guard — a single-section doc still has anchors.
  useEffect(() => {
    const root = rootRef.current
    if (!root || outline.length === 0) return
    const els = resolveHeadingEls(root, outline)
    els.forEach((el, i) => {
      const item = outline[i]
      if (el && item && el.id !== item.id) el.id = item.id
    })
  }, [outline, rootRef])

  // Highlight the section the reader is in: the last heading above the
  // viewport line. rAF-throttled — scroll fires per frame at most.
  useEffect(() => {
    if (outline.length < 2) return
    const root = rootRef.current
    if (!root) return
    let frame = 0
    const update = () => {
      frame = 0
      const els = resolveHeadingEls(root, outline)
      let current = ''
      for (let i = 0; i < els.length; i++) {
        const el = els[i]
        if (!el) continue
        if (el.getBoundingClientRect().top <= REACH_OFFSET) current = outline[i].id
      }
      setActiveId(current || (outline.find((_, i) => els[i])?.id ?? ''))
    }
    const schedule = () => { if (!frame) frame = requestAnimationFrame(update) }
    update()
    // capture: прокрутка контейнера клиента (модалка, панель) не всплывает —
    // ловим её на пути вниз; окно (веб) ловится тем же слушателем.
    window.addEventListener('scroll', schedule, { passive: true, capture: true })
    window.addEventListener('resize', schedule)
    return () => {
      window.removeEventListener('scroll', schedule, { capture: true })
      window.removeEventListener('resize', schedule)
      if (frame) cancelAnimationFrame(frame)
    }
  }, [outline, rootRef])

  if (outline.length < 2) return null

  const jumpTo = (index: number) => {
    const root = rootRef.current
    if (!root) return
    const el = resolveHeadingEls(root, outline)[index]
    if (!el) return
    setActiveId(outline[index].id)
    if (onJump) {
      onJump(el)
      return
    }
    jumpToHeading(el)
  }

  const minLevel = Math.min(...outline.map((item) => item.level))

  // Подпись пункта не бывает пустой: текст из заголовка (инлайн-код/ссылки/
  // форматирование уже сняты parseOutline), а если извлечение оставило только
  // невидимые символы (пробелы, zero-width) — остаётся slug-якорь.
  const labelOf = (item: OutlineHeading): string =>
    item.text.replace(/[\s\u200b\u200c\u200d\ufeff]/g, "") !== "" ? item.text : item.id

  return (
    <nav className={`artifact-outline${open ? '' : ' collapsed'}`} aria-label={title}>
      <button
        type="button"
        className="artifact-outline-title"
        onClick={() => setOpen((v) => !v)}
        title={toggleHint}
      >
        {/* Collapsed, the nav shrinks to this chevron alone — the title text
            would force the column back open. The chevron points right while
            collapsed (expand hint) and down while the outline is open. */}
        {open && <span>{title}</span>}
        {Icon && <Icon size={12} style={{ transform: open ? 'rotate(90deg)' : 'none', transition: 'transform 120ms' }} />}
      </button>
      {open && outline.map((item, index) => (
        <button
          key={`${item.id}:${index}`}
          type="button"
          className={`artifact-outline-item${activeId === item.id ? ' active' : ''}`}
          style={{ paddingLeft: `${0.3 + (item.level - minLevel) * 0.65}rem` }}
          title={labelOf(item)}
          onClick={() => jumpTo(index)}
        >
          {labelOf(item)}
        </button>
      ))}
    </nav>
  )
}

export { parseOutline, resolveHeadingEls } from './segments'
export type { OutlineHeading } from './segments'
