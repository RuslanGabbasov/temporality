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
})
