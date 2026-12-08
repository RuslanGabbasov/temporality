import { useEffect, useMemo, useState, type RefObject } from 'react'
import { ChevronRight } from '@carbon/icons-react'
import { useT } from './i18n'
import { parseOutline, resolveHeadingEls, type OutlineHeading } from '@temporality/ui-core'

// Общая логика outline живёт в @temporality/ui-core; реэкспорт держит
// прежние имена модуля для потребителей и тестов.
export { parseOutline, type OutlineHeading } from '@temporality/ui-core'

/** The viewport offset under which a heading counts as "reached" — the app
 *  header plus a comfortable margin. */
const REACH_OFFSET = 130

/**
 * Notion-style section navigation for a rendered artifact body: a sticky
 * outline beside the text; a click scrolls the section into view, the current
 * section highlights as the page scrolls. Hidden when the document has fewer
 * than two headings — a single section gives nothing to jump to.
 */
export default function DocumentOutline({ content, rootRef }: {
  content: string
  rootRef: RefObject<HTMLElement | null>
}) {
  const t = useT()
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
    window.addEventListener('scroll', schedule, { passive: true })
    window.addEventListener('resize', schedule)
    return () => {
      window.removeEventListener('scroll', schedule)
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
    const rect = el.getBoundingClientRect()
    // jsdom reports a zero rect (no layout) — scrolling there is meaningless.
    if (rect.top === 0 && rect.bottom === 0) return
    window.scrollTo({ top: window.scrollY + rect.top - REACH_OFFSET + 20, behavior: 'smooth' })
  }

  const minLevel = Math.min(...outline.map((item) => item.level))

  return (
    <nav className={`artifact-outline${open ? '' : ' collapsed'}`} aria-label={t('artifacts.outline_title') ?? 'Contents'}>
      <button
        type="button"
        className="artifact-outline-title"
        onClick={() => setOpen((v) => !v)}
        title={t('artifacts.outline_toggle') ?? undefined}
      >
        {/* Collapsed, the nav shrinks to this chevron alone — the title text
            would force the column back open. The chevron points right while
            collapsed (expand hint) and down while the outline is open. */}
        {open && <span>{t('artifacts.outline_title') ?? 'Contents'}</span>}
        <ChevronRight size={12} style={{ transform: open ? 'rotate(90deg)' : 'none', transition: 'transform 120ms' }} />
      </button>
      {open && outline.map((item, index) => (
        <button
          key={`${item.id}:${index}`}
          type="button"
          className={`artifact-outline-item${activeId === item.id ? ' active' : ''}`}
          style={{ paddingLeft: `${0.3 + (item.level - minLevel) * 0.65}rem` }}
          title={item.text}
          onClick={() => jumpTo(index)}
        >
          {item.text}
        </button>
      ))}
    </nav>
  )
}
