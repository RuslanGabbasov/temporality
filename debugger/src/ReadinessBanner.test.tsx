// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import ReadinessBanner from './ReadinessBanner'
import { I18nProvider } from './i18n'
import type { ReadinessCheck } from './kernelApi'
import { retryEmbeddings, buildSandbox } from './kernelApi'

vi.mock('./kernelApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./kernelApi')>()
  return {
    ...actual,
    retryEmbeddings: vi.fn(async () => ({ started: true, status: { model: 'm', ready: false } })),
    buildSandbox: vi.fn(async () => ({ started: true })),
    // The sandbox fix probes setup status to decide between a build button
    // and the "pinned by env" hint.
    setupStatus: vi.fn(async () => ({ sandbox: { configured: false, image: '', available: false, pinned_by_env: false } })),
    // The build tracker polls this; an idle answer keeps the button idle.
    buildSandboxStatus: vi.fn(async () => ({})),
  }
})

const judgeOff: ReadinessCheck = {
  key: 'judge_model',
  configured: false,
  used_by: ['skill_propose (fallback)'],
  fix: 'Agents → Quality settings → pick a judge model',
  action: { type: 'navigate', path: '/supervisor-model' },
}
const embeddingsOff: ReadinessCheck = {
  key: 'embeddings',
  configured: false,
  used_by: ['semantic hints'],
  fix: 'Press «Retry load» in this banner',
  detail: 'hub unreachable: 401 unauthorized',
  action: { type: 'retry_embeddings' },
}
const sandboxOff: ReadinessCheck = {
  key: 'sandbox_image',
  configured: false,
  used_by: ['run_command'],
  fix: 'Press «Build image» in this banner',
  action: { type: 'build_sandbox' },
}
const journalOff: ReadinessCheck = {
  key: 'journal_auth',
  configured: false,
  used_by: ['operations panel'],
  action: { type: 'recheck' },
}

let root: Root | undefined
let container: HTMLElement | undefined

async function mount(checks: ReadinessCheck[], onRepaired = vi.fn()) {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root!.render(
      <I18nProvider>
        <ReadinessBanner checks={checks} onRepaired={onRepaired} />
      </I18nProvider>,
    )
  })
  await settle()
  return onRepaired
}

async function settle() {
  for (let i = 0; i < 5; i++) {
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
  }
}

beforeAll(() => {
  ;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true
  localStorage.setItem('temporality_locale', 'en')
})

afterEach(() => {
  act(() => root?.unmount())
  container?.remove()
  vi.mocked(retryEmbeddings).mockClear()
  vi.mocked(buildSandbox).mockClear()
  // The retry fix schedules a delayed readiness refresh — drop pending timers
  // so one test's timeout cannot fire inside the next.
  vi.useRealTimers()
})

describe('ReadinessBanner repair actions', () => {
  it('renders nothing when every check is configured', async () => {
    await mount([{ key: 'sandbox_image', configured: true }])
    expect(container!.textContent).toBe('')
  })

  it('offers a repair button per action type and the fix text as fallback', async () => {
    await mount([judgeOff, embeddingsOff, sandboxOff, journalOff])
    const text = container!.textContent ?? ''
    expect(text).toContain('judge_model')
    expect(text).toContain('Open settings')
    expect(text).toContain('Retry load')
    expect(text).toContain('Build image')
    expect(text).toContain('Re-check')
    // The embeddings detail (the real load failure) must be visible — the fix
    // text explicitly points at it.
    expect(text).toContain('hub unreachable: 401 unauthorized')
  })

  it('keeps the plain fix text for a kernel without actions', async () => {
    const legacy: ReadinessCheck = { key: 'sandbox_image', configured: false, used_by: ['run_command'], fix: 'Run the sandbox build in onboarding' }
    await mount([legacy])
    const text = container!.textContent ?? ''
    expect(text).toContain('Run the sandbox build in onboarding')
    expect(text).not.toContain('Build image')
  })

  it('retries the embeddings load through the banner button', async () => {
    const onRepaired = await mount([embeddingsOff])
    const button = [...container!.querySelectorAll('button')].find((b) => b.textContent?.includes('Retry load'))!
    expect(button).toBeTruthy()
    await act(async () => { button.click() })
    await settle()
    expect(retryEmbeddings).toHaveBeenCalledOnce()
    expect(container!.textContent).toContain('Load restarted')
    expect(onRepaired).not.toHaveBeenCalled() // not ready yet — no premature refresh
  })

  it('starts the sandbox build through the banner button', async () => {
    await mount([sandboxOff])
    const button = [...container!.querySelectorAll('button')].find((b) => b.textContent?.includes('Build image'))!
    expect(button).toBeTruthy()
    await act(async () => { button.click() })
    await settle()
    expect(buildSandbox).toHaveBeenCalledOnce()
  })

  it('navigates to the repair settings page for judge_model', async () => {
    const pushState = vi.spyOn(window.history, 'pushState')
    await mount([judgeOff])
    const button = [...container!.querySelectorAll('button')].find((b) => b.textContent?.includes('Open settings'))!
    await act(async () => { button.click() })
    expect(pushState).toHaveBeenCalledWith(null, '', '/supervisor-model')
    pushState.mockRestore()
  })
})
