// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { I18nProvider } from './i18n'
import { RunReviewDialog } from './RunReviewDialog'
import { createEvolutionProposal, reviewRun, type RunReview } from './kernelApi'
import { workspaceApi } from './workspaceApi'

// «Изучить и предложить улучшения» (docs/agent-evolution.md §6.3): the
// dialog reports the supervisor's review per lever and saves each lever
// through its own existing endpoint — a wrong source tag or a missing
// provenance field would land the proposal in the wrong inbox.

// Carbon's TextArea measures itself with ResizeObserver, which jsdom lacks.
class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
;(window as unknown as { ResizeObserver: unknown }).ResizeObserver = ResizeObserverStub
;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

vi.mock('./kernelApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./kernelApi')>()
  return {
    ...actual,
    reviewRun: vi.fn(),
    createEvolutionProposal: vi.fn(),
  }
})

vi.mock('./workspaceApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./workspaceApi')>()
  return {
    ...actual,
    workspaceApi: {
      ...actual.workspaceApi,
      getAgent: vi.fn(),
      listSkills: vi.fn(),
      getSkill: vi.fn(),
      proposeSkillVersion: vi.fn(),
    },
  }
})

const mocked = vi.mocked

const fullReview: RunReview = {
  run_id: 'run-1', agent_id: 'coder', outcome: 'failed: tool_error',
  summary: 'Agent re-read the same file three times and never ran the tests.',
  agent: {
    problem: 'No rule tells the agent to run tests before declaring done.',
    change: 'Add a completion check that tests were run.',
    effect: 'The agent will not report success on untested code.',
    change_summary: 'Adds a completion check: tests must have been run.',
    constraints: ['never force-push'],
    completion: ['tests were run and passed'],
  },
  skills: [{
    skill_id: 'tdd', observed_problem: 'Step 3 is skipped in practice.', proposed_change: 'Make step 3 mandatory.',
    expected_effect: 'Red-green is actually followed.', markdown: '# TDD\n\n## Procedure\n1. Write a failing test.',
  }],
  findings: [{
    title: 'Re-read the same file', what: 'read_file a.go three times.', where: 'steps 3, 5, 7',
    likely_cause: 'The first read output was truncated.', severity: 'medium', fix: 'Raise the read cap.', evidence: ['← read_file ok package a'],
  }],
}

let root: Root
let container: HTMLElement

beforeEach(async () => {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})

afterEach(async () => {
  await act(async () => root.unmount())
  container.remove()
  vi.clearAllMocks()
})

const click = async (el: Element | null | undefined) => {
  if (!el) throw new Error('element not found')
  await act(async () => { el.dispatchEvent(new MouseEvent('click', { bubbles: true })) })
}

const buttonByText = (text: string) =>
  [...container.querySelectorAll('button')].find((b) => b.textContent?.includes(text) ?? null)

const tabByText = (text: string) =>
  [...container.querySelectorAll('[role="tab"]')].find((b) => b.textContent?.includes(text) ?? null)

describe('RunReviewDialog', () => {
  it('opens on the tab with content and saves the agent proposal with supervisor provenance', async () => {
    mocked(reviewRun).mockResolvedValue(fullReview)
    mocked(workspaceApi.getAgent).mockResolvedValue({ definition: { constraints: ['never force-push'], completion: [] } } as never)
    mocked(workspaceApi.listSkills).mockResolvedValue({ skills: [{ id: 'tdd', name: 'TDD' }] } as never)
    mocked(createEvolutionProposal).mockResolvedValue({ id: 7 } as never)

    await act(async () => root.render(<I18nProvider><RunReviewDialog agentId="coder" runId="run-1" project="omni" onClose={() => {}} /></I18nProvider>))
    await click(buttonByText('Study the run'))
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })

    // The agent tab has content, so it is the one that opens.
    expect(tabByText('For the agent')?.getAttribute('aria-selected')).toBe('true')
    expect(container.textContent).toContain('Adds a completion check')
    // The diff is drawn against the current lists: the kept constraint is
    // plain, the new completion check is marked as added.
    expect(container.textContent).toContain('never force-push')
    expect(container.textContent).toContain('tests were run and passed')

    await click(buttonByText('Save as agent proposal'))
    expect(createEvolutionProposal).toHaveBeenCalledWith('coder', expect.objectContaining({
      problem: fullReview.agent.problem,
      source: 'supervisor',
      evidence: ['run:run-1'],
      context: { run_id: 'run-1', project: 'omni' },
      definition: { constraints: fullReview.agent.constraints, completion: fullReview.agent.completion },
    }))
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
    expect(container.textContent).toContain('Proposal saved')
  })

  it('saves a skill change as a draft version with the stored manifest and run provenance', async () => {
    mocked(reviewRun).mockResolvedValue(fullReview)
    mocked(workspaceApi.getAgent).mockResolvedValue({ definition: {} } as never)
    mocked(workspaceApi.listSkills).mockResolvedValue({ skills: [] } as never)
    mocked(workspaceApi.getSkill).mockResolvedValue({ manifest: { id: 'tdd', version: '1.0.0', name: 'TDD' } } as never)
    mocked(workspaceApi.proposeSkillVersion).mockResolvedValue({ version: '1.0.1', status: 'draft' } as never)

    await act(async () => root.render(<I18nProvider><RunReviewDialog agentId="coder" runId="run-1" onClose={() => {}} /></I18nProvider>))
    await click(buttonByText('Study the run'))
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
    await click(tabByText('For skills'))
    expect(container.textContent).toContain('Make step 3 mandatory.')

    await click(buttonByText('Save as draft version'))
    expect(workspaceApi.proposeSkillVersion).toHaveBeenCalledWith('tdd', expect.objectContaining({
      markdown: fullReview.skills[0].markdown,
      manifest: { id: 'tdd', version: '1.0.0', name: 'TDD' },
      origin: 'agent-proposal',
      source_runs: ['run-1'],
      observed_problem: fullReview.skills[0].observed_problem,
    }))
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
    expect(container.textContent).toContain('Draft version saved')
  })

  it('falls through to findings when there is nothing to change and explains an empty tab', async () => {
    mocked(reviewRun).mockResolvedValue({ ...fullReview, agent: { problem: '', change: '', effect: '', change_summary: '', constraints: [], completion: [] }, skills: [] })
    mocked(workspaceApi.getAgent).mockResolvedValue({ definition: {} } as never)
    mocked(workspaceApi.listSkills).mockResolvedValue({ skills: [] } as never)

    await act(async () => root.render(<I18nProvider><RunReviewDialog agentId="coder" runId="run-1" onClose={() => {}} /></I18nProvider>))
    await click(buttonByText('Study the run'))
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })

    // Nothing to change anywhere except findings: that tab opens.
    expect(tabByText('General findings')?.getAttribute('aria-selected')).toBe('true')
    expect(container.textContent).toContain('Re-read the same file')
    expect(container.textContent).toContain('The first read output was truncated.')

    await click(tabByText('For the agent'))
    expect(container.textContent).toContain('found no definition change')
    expect(buttonByText('Save as agent proposal')).toBeUndefined()
  })

  it('surfaces a failed review instead of an empty report', async () => {
    mocked(reviewRun).mockRejectedValue(new Error('model unavailable'))
    await act(async () => root.render(<I18nProvider><RunReviewDialog agentId="coder" runId="run-1" onClose={() => {}} /></I18nProvider>))
    await click(buttonByText('Study the run'))
    await act(async () => { await new Promise((r) => setTimeout(r, 0)) })
    expect(container.textContent).toContain('model unavailable')
  })
})
