// @vitest-environment jsdom
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { workspaceApi } from './workspaceApi'
import { observationApi } from './observationApi'
import { cacheGet, cacheSet } from './tabCache'
import { loadMentionRegistry } from './MentionMenu'
import type { MentionOption } from './mentions'

// The @-mention registry rides the tabCache pattern: pages remount on every
// tab switch and a full registry fetch takes seconds — the cached registry
// paints instantly, the network refresh folds in as merged batches (fresh rows
// win) and the merged result stamps the cache. A source that fails the refresh
// keeps its cached rows.

vi.mock('./workspaceApi', () => ({
  workspaceApi: {
    listArtifacts: vi.fn(async () => ({ artifacts: [] })),
    listSkills: vi.fn(async () => ({ skills: [] })),
    listTeams: vi.fn(async () => ({ teams: [] })),
    listAllAgents: vi.fn(async () => ({ agents: [] })),
    listTasks: vi.fn(async () => ({ tasks: [] })),
  },
}))
vi.mock('./observationApi', () => ({
  observationApi: {
    events: vi.fn(async () => ({ events: [], count: 0 })),
    knowledge: vi.fn(async () => ({ knowledge: [] })),
  },
}))

const option = (kind: MentionOption['kind'], id: string, title: string): MentionOption => ({ kind, id, title })

beforeEach(() => {
  // tabCache memoizes reads in module memory — always overwrite via cacheSet.
  vi.mocked(workspaceApi.listArtifacts).mockResolvedValue({ artifacts: [] } as never)
  vi.mocked(workspaceApi.listSkills).mockResolvedValue({ skills: [] } as never)
  vi.mocked(workspaceApi.listTeams).mockResolvedValue({ teams: [] } as never)
  vi.mocked(workspaceApi.listAllAgents).mockResolvedValue({ agents: [] } as never)
  vi.mocked(workspaceApi.listTasks).mockResolvedValue({ tasks: [] } as never)
  vi.mocked(observationApi.events).mockResolvedValue({ events: [], count: 0 } as never)
  vi.mocked(observationApi.knowledge).mockResolvedValue({ knowledge: [] } as never)
})

describe('loadMentionRegistry', () => {
  it('paints the cached registry first and lets fresh rows win', async () => {
    cacheSet('mention-registry:cached', [
      option('skill', 'deploy-skill', 'Cached skill title'),
      option('task', 'task-1', 'Cached task title'),
      option('artifact', 'gone-artifact', 'Only in cache'),
    ])
    vi.mocked(workspaceApi.listSkills).mockResolvedValue({ skills: [{ id: 'deploy-skill', name: 'Fresh skill title' }] } as never)
    vi.mocked(workspaceApi.listTasks).mockResolvedValue({ tasks: [{ id: 'task-1', title: 'Fresh task title' }] } as never)

    const batches: MentionOption[][] = []
    await loadMentionRegistry('cached', (batch) => batches.push(batch))

    // The first paint is the cache — long before any fetch could land.
    expect(batches[0]).toEqual([
      option('skill', 'deploy-skill', 'Cached skill title'),
      option('task', 'task-1', 'Cached task title'),
      option('artifact', 'gone-artifact', 'Only in cache'),
    ])
    // The refresh folds in: fresh titles win, untouched cache rows survive,
    // the merged list keeps the menu's title order.
    expect(cacheGet<MentionOption[]>('mention-registry:cached')).toEqual([
      option('skill', 'deploy-skill', 'Fresh skill title'),
      option('task', 'task-1', 'Fresh task title'),
      option('artifact', 'gone-artifact', 'Only in cache'),
    ])
  })

  it('keeps cached rows of a source that failed the refresh', async () => {
    cacheSet('mention-registry:flaky', [option('artifact', 'runbook', 'Cached runbook')])
    vi.mocked(workspaceApi.listArtifacts).mockRejectedValue(new Error('boom'))
    vi.mocked(workspaceApi.listSkills).mockResolvedValue({ skills: [{ id: 'review-skill', name: 'Review' }] } as never)

    await loadMentionRegistry('flaky', () => {})

    expect(cacheGet<MentionOption[]>('mention-registry:flaky')).toEqual([
      option('artifact', 'runbook', 'Cached runbook'),
      option('skill', 'review-skill', 'Review'),
    ])
  })

  it('starts empty and stamps the cache with the first successful load', async () => {
    vi.mocked(workspaceApi.listTeams).mockResolvedValue({ teams: [{ id: 'core-team', name: 'Core' }] } as never)

    const batches: MentionOption[][] = []
    await loadMentionRegistry('cold', (batch) => batches.push(batch))

    expect(batches).toHaveLength(1) // no cache hit — only the network batch
    expect(cacheGet<MentionOption[]>('mention-registry:cold')).toEqual([option('team', 'core-team', 'Core')])
  })
})
