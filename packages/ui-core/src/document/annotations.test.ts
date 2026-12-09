// @vitest-environment jsdom
// Подсветка замечаний в отрендеренном теле (docs/artifact-lifecycle.md §7):
// метки <mark class="artifact-ann"> вешаются на текстовые узлы по офсетам,
// снимаются и перенавешиваются после каждого рендера, активная метка
// помечается классом, навигация ищет метку без CSS.escape (jsdom).
import { describe, expect, it } from 'vitest'
import {
  annotationKindPriority,
  findAnnotationMark,
  focusAnnotationRange,
  highlightAnnotationRange,
  locateQuoteOffset,
  setActiveAnnotationMarks,
  stripAnnotationHighlights,
} from './annotations'

describe('locateQuoteOffset', () => {
  it('находит цитату после позиции выделения (как в веб-эталоне)', () => {
    const text = 'раз два раз три'
    expect(locateQuoteOffset(text, 'раз', 0)).toBe(0)
    expect(locateQuoteOffset(text, 'раз', 1)).toBe(8)
  })
})

describe('annotationKindPriority', () => {
  it('отказы и правки важнее согласований', () => {
    expect(annotationKindPriority('reject')).toBeLessThan(annotationKindPriority('change'))
    expect(annotationKindPriority('change')).toBeLessThan(annotationKindPriority('comment'))
    expect(annotationKindPriority('comment')).toBeLessThan(annotationKindPriority('approve'))
  })
})

function body(): HTMLElement {
  const root = document.createElement('div')
  root.innerHTML = '<p>Первый абзац с текстом для выделения.</p><p>Второй абзац.</p>'
  document.body.appendChild(root)
  return root
}

describe('highlightAnnotationRange', () => {
  it('wraps the annotated text offsets into a mark with kind and hint', () => {
    const root = body()
    highlightAnnotationRange(root, { id: 'n1', kind: 'comment', start_offset: 0, end_offset: 6, comment: 'уточнить' })
    const mark = root.querySelector('mark.artifact-ann') as HTMLElement
    expect(mark.textContent).toBe('Первый')
    expect(mark.dataset.kind).toBe('comment')
    expect(mark.dataset.annId).toBe('n1')
    expect(mark.title).toBe('уточнить')
  })

  it('stays silent for out-of-range offsets and survives a double pass', () => {
    const root = body()
    highlightAnnotationRange(root, { id: 'n1', kind: 'comment', start_offset: -1, end_offset: -1 })
    expect(root.querySelector('mark.artifact-ann')).toBeNull()
    // Повторное применение поверх старых меток не удваивает обёртку.
    const item = { id: 'n1', kind: 'change', start_offset: 0, end_offset: 6, replacement: 'Новый' }
    highlightAnnotationRange(root, item)
    stripAnnotationHighlights(root)
    highlightAnnotationRange(root, item)
    expect(root.querySelectorAll('mark.artifact-ann')).toHaveLength(1)
    expect(root.textContent).toContain('Первый абзац с текстом для выделения.')
  })
})

describe('strip/find/active', () => {
  it('strips marks back into plain text and normalizes nodes', () => {
    const root = body()
    const text = root.textContent
    highlightAnnotationRange(root, { id: 'n1', kind: 'comment', start_offset: 0, end_offset: 6 })
    stripAnnotationHighlights(root)
    expect(root.querySelector('mark.artifact-ann')).toBeNull()
    expect(root.textContent).toBe(text)
  })

  it('finds a mark by id without CSS.escape and toggles the active class', () => {
    const root = body()
    highlightAnnotationRange(root, { id: "n'1", kind: 'reject', start_offset: 0, end_offset: 6 })
    highlightAnnotationRange(root, { id: 'n2', kind: 'comment', start_offset: 7, end_offset: 12 })
    const mark = findAnnotationMark(root, "n'1")
    expect(mark?.dataset.annId).toBe("n'1")
    setActiveAnnotationMarks(root, 'n2')
    expect(findAnnotationMark(root, 'n2')?.classList.contains('artifact-ann-active')).toBe(true)
    expect(mark?.classList.contains('artifact-ann-active')).toBe(false)
    setActiveAnnotationMarks(root, '')
    expect(root.querySelector('.artifact-ann-active')).toBeNull()
  })
})

describe('focusAnnotationRange', () => {
  it('scrolls to the persistent mark when it exists', () => {
    const root = body()
    highlightAnnotationRange(root, { id: 'n1', kind: 'comment', start_offset: 0, end_offset: 6 })
    const mark = findAnnotationMark(root, 'n1')!
    const scrolled: ScrollIntoViewOptions[] = []
    mark.scrollIntoView = ((options?: boolean | ScrollIntoViewOptions) => { scrolled.push(options as ScrollIntoViewOptions) }) as typeof mark.scrollIntoView
    expect(focusAnnotationRange(root, { id: 'n1', kind: 'comment', start_offset: 0, end_offset: 6 })).toBe(true)
    expect(scrolled).toHaveLength(1)
  })

  it('returns false when neither mark nor quote can be located', () => {
    const root = body()
    expect(focusAnnotationRange(root, { id: 'missing', kind: 'comment', start_offset: -1, end_offset: -1, quote: 'нет такого' })).toBe(false)
  })
})
