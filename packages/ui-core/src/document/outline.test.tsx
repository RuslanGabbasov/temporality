// @vitest-environment jsdom
// Outline документа (эталон — DocumentOutline веба): список заголовков рядом
// с телом, переход к разделу, сворачивание по заголовку, якоря для
// внутридокументальных ссылок, отсутствие для документов без разделов.
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { OutlineTree } from './outline'

// React 19 требует явной отметки тестового окружения для act(...).
;(globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const DOC = [
  '# Intro',
  'lead paragraph',
  '',
  '```bash',
  '# not a heading',
  '```',
  '',
  '## Setup',
  'text',
  '',
  '### Details',
  'more text',
  '',
  '## Wrap-up',
  'final',
].join('\n')

let root: Root
let container: HTMLElement
let bodyRoot: HTMLElement
let scroller: HTMLElement | null

function mount(content: string) {
  container = document.createElement('div')
  document.body.appendChild(container)
  bodyRoot = document.createElement('div')
  bodyRoot.className = 'artifact-body'
  bodyRoot.innerHTML = content
    .split('\n')
    .map((line) => (line.startsWith('#') ? `<h${Math.min(line.split(' ')[0].length, 6)}>${line.replace(/^#+\s*/, '')}</h${Math.min(line.split(' ')[0].length, 6)}>` : `<p>${line}</p>`))
    .join('')
  document.body.appendChild(bodyRoot)
  root = createRoot(container)
  const bodyRef = { current: bodyRoot }
  act(() => {
    root.render(
      <OutlineTree content={content} rootRef={bodyRef} title="Contents" toggleHint="Toggle" Icon={() => <svg data-icon="chevron" />} />,
    )
  })
}

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
  bodyRoot?.remove()
  scroller?.remove()
  scroller = null
})

describe('OutlineTree', () => {
  it('lists the headings beside the body, skipping code fences', () => {
    mount(DOC)
    const items = [...container.querySelectorAll('.artifact-outline-item')]
    expect(items.map((el) => el.textContent)).toEqual(['Intro', 'Setup', 'Details', 'Wrap-up'])
    expect(items.map((el) => el.textContent).join('\n')).not.toContain('not a heading')
  })

  it('scrolls to the section on click', () => {
    mount(DOC)
    const heading = bodyRoot.querySelector('h2') as HTMLElement
    expect(heading?.textContent).toContain('Setup')
    vi.spyOn(heading, 'getBoundingClientRect').mockReturnValue({ top: 500, bottom: 560, width: 100, height: 60, left: 0, right: 100, x: 0, y: 500, toJSON: () => '' } as DOMRect)
    const scrollTo = vi.fn()
    window.scrollTo = scrollTo as typeof window.scrollTo
    const setup = [...container.querySelectorAll<HTMLElement>('.artifact-outline-item')]
      .find((el) => el.textContent === 'Setup')!
    act(() => { setup.click() })
    expect(scrollTo).toHaveBeenCalledOnce()
    // window.scrollY (0) + heading top (500) − the header offset + margin.
    expect(scrollTo).toHaveBeenCalledWith({ top: 390, behavior: 'smooth' })
  })

  it('прокручивает скролл-контейнер клиента, а не окно (модалка/панель)', () => {
    mount(DOC)
    // Тело внутри собственного скролл-контейнера (как в десктоп-панели):
    // window.scrollTo там ничего не делает — скроллится контейнер.
    scroller = document.createElement('div')
    scroller.style.overflowY = 'auto'
    document.body.appendChild(scroller)
    scroller.appendChild(bodyRoot)
    Object.defineProperty(scroller, 'clientHeight', { value: 400 })
    Object.defineProperty(scroller, 'scrollHeight', { value: 2000 })
    Object.defineProperty(scroller, 'scrollTop', { value: 200, writable: true })
    scroller.getBoundingClientRect = () =>
      ({ top: 40, bottom: 440, left: 0, right: 800, width: 800, height: 400, x: 0, y: 40, toJSON: () => '' }) as DOMRect
    const heading = bodyRoot.querySelector('h2') as HTMLElement
    vi.spyOn(heading, 'getBoundingClientRect').mockReturnValue({ top: 500, bottom: 560, width: 100, height: 60, left: 0, right: 100, x: 0, y: 500, toJSON: () => '' } as DOMRect)
    const windowScroll = vi.fn()
    window.scrollTo = windowScroll as typeof window.scrollTo
    const containerScroll = vi.fn()
    scroller.scrollTo = containerScroll as typeof scroller.scrollTo
    const setup = [...container.querySelectorAll<HTMLElement>('.artifact-outline-item')]
      .find((el) => el.textContent === 'Setup')!
    act(() => { setup.click() })
    expect(containerScroll).toHaveBeenCalledOnce()
    // Посадка с веб-отступом: scrollTop (200) + top (500) − кромка контейнера
    // (40) − REACH_OFFSET (130) + 20.
    expect(containerScroll).toHaveBeenCalledWith({ top: 550, behavior: 'smooth' })
    expect(windowScroll).not.toHaveBeenCalled()
  })

  it('collapses and expands on the title click', () => {
    mount(DOC)
    const title = container.querySelector('.artifact-outline-title') as HTMLButtonElement
    expect(title).toBeTruthy()
    act(() => { title.click() })
    expect(container.querySelectorAll('.artifact-outline-item').length).toBe(0)
    expect(container.querySelector('.artifact-outline')?.classList.contains('collapsed')).toBe(true)
    act(() => { title.click() })
    expect(container.querySelectorAll('.artifact-outline-item').length).toBe(4)
  })

  it('stays hidden for documents without sections', () => {
    mount('Just a paragraph, no sections.')
    expect(container.querySelector('.artifact-outline')).toBeNull()
  })

  it('lands the outline slugs on the rendered headings as anchors', () => {
    mount(DOC)
    expect(bodyRoot.querySelector('h2')?.id).toBe('setup')
    expect(bodyRoot.querySelector('h3')?.id).toBe('details')
  })

  it('подписи не пустеют для заголовков из кода/ссылок/форматирования', () => {
    // Регрессия «пустых блоков»: заголовки, целиком состоящие из инлайн-кода,
    // ссылки или выделения, обязаны дать читаемую подпись.
    const doc = [
      '## `Кодовый заголовок`',
      '',
      'текст',
      '',
      '## [Ссылочный заголовок](https://example.com/x)',
      '',
      'текст',
      '',
      '## **Жирный заголовок**',
      '',
      'текст',
      '',
      '## `ext-bots-api/omni-bots` — статус',
      '',
      'текст',
    ].join('\n')
    mount(doc)
    const labels = [...container.querySelectorAll('.artifact-outline-item')].map((el) => el.textContent ?? '')
    expect(labels).toEqual(['Кодовый заголовок', 'Ссылочный заголовок', 'Жирный заголовок', 'ext-bots-api/omni-bots — статус'])
    for (const label of labels) expect(label.trim()).not.toBe('')
  })

  it('пустая подпись заменяется якорем-слагом, а не пустым блоком', () => {
    // Заголовок из невидимых символов (zero-width) — parseOutline оставляет
    // только невидимый текст; кнопка обязана показывать якорь.
    const doc = ['## \u200b', '', 'текст', '', '## Обычный', '', 'текст'].join('\n')
    mount(doc)
    const labels = [...container.querySelectorAll('.artifact-outline-item')].map((el) => el.textContent ?? '')
    expect(labels).toHaveLength(2)
    for (const label of labels) expect(label.trim()).not.toBe('')
    expect(labels[0]).toBe('section')
    expect(labels[1]).toBe('Обычный')
  })
})
