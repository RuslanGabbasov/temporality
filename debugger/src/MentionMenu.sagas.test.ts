import { beforeEach, describe, expect, it, vi } from 'vitest'
import { observationApi } from './observationApi'
import { loadSagaOptions } from './MentionMenu'

// The @-mention menu offers only LIVE sagas (docs/sagas.md §8): a
// merged-into-another saga is a redirect row the UI keeps out of every list,
// and a deleted one is a tombstone — the kernel resolves only live sagas, so
// the picker must never insert a dead reference. The fold is the kernel's own
// (kernel/agent/sagatools.go liveSagas): compared by event timestamps, a
// re-registration after a delete or merge revives the saga.

vi.mock('./observationApi', () => ({
  observationApi: {
    events: vi.fn(async () => ({ events: [], count: 0 })),
    knowledge: vi.fn(async () => ({ knowledge: [] })),
  },
}))

const MINUTE = 60 * 1000
const at = (minutes: number) => new Date(Date.parse('2026-12-01T12:00:00Z') + minutes * MINUTE).toISOString()

const ev = (type: string, when: string, data: Record<string, unknown>) => ({ type, occurred_at: when, data })

function feed(events: unknown[]) {
  vi.mocked(observationApi.events).mockResolvedValue({ events, count: events.length } as never)
}

beforeEach(() => {
  vi.mocked(observationApi.events).mockReset()
  vi.mocked(observationApi.events).mockResolvedValue({ events: [], count: 0 } as never)
})

describe('loadSagaOptions', () => {
  it('drops sagas merged into another one — the target stays', async () => {
    feed([
      ev('saga.registered', at(0), { saga_id: 'saga-target', title: 'Целевая' }),
      ev('saga.registered', at(1), { saga_id: 'saga-source', title: 'Слитая' }),
      ev('saga.merged', at(2), { saga_id: 'saga-target', source_saga_ids: ['saga-source'] }),
    ])
    const options = await loadSagaOptions('omni')
    expect(options.map((o) => o.id)).toEqual(['saga-target'])
  })

  it('drops deleted sagas', async () => {
    feed([
      ev('saga.registered', at(0), { saga_id: 'saga-gone', title: 'Удалённая' }),
      ev('saga.deleted', at(1), { saga_id: 'saga-gone' }),
    ])
    expect(await loadSagaOptions('omni')).toEqual([])
  })

  it('keeps historical sagas — only merged/deleted rows are retracted', async () => {
    feed([
      ev('saga.registered', at(0), { saga_id: 'saga-old', title: 'Давняя' }),
    ])
    expect((await loadSagaOptions('omni')).map((o) => o.id)).toEqual(['saga-old'])
  })

  it('resurrects a saga re-registered after a delete or a merge', async () => {
    feed([
      ev('saga.registered', at(0), { saga_id: 'saga-back', title: 'Вернулась' }),
      ev('saga.deleted', at(1), { saga_id: 'saga-back' }),
      ev('saga.registered', at(2), { saga_id: 'saga-back', title: 'Вернулась' }),
      ev('saga.registered', at(0), { saga_id: 'saga-reborn', title: 'Снова живая' }),
      ev('saga.merged', at(1), { saga_id: 'saga-target', source_saga_ids: ['saga-reborn'] }),
      ev('saga.registered', at(2), { saga_id: 'saga-reborn', title: 'Снова живая' }),
    ])
    expect((await loadSagaOptions('omni')).map((o) => o.id).sort()).toEqual(['saga-back', 'saga-reborn'])
  })

  it('a rename does not resurrect a deleted saga and the latest rename wins the title', async () => {
    feed([
      ev('saga.registered', at(0), { saga_id: 'saga-stay-dead', title: 'Была' }),
      ev('saga.deleted', at(1), { saga_id: 'saga-stay-dead' }),
      ev('saga.renamed', at(2), { saga_id: 'saga-stay-dead', title: 'Переименована' }),
      ev('saga.registered', at(0), { saga_id: 'saga-renamed', title: 'Старое имя' }),
      ev('saga.renamed', at(1), { saga_id: 'saga-renamed', title: 'Промежуточное' }),
      ev('saga.renamed', at(2), { saga_id: 'saga-renamed', title: 'Новое имя' }),
    ])
    const options = await loadSagaOptions('omni')
    expect(options.map((o) => o.id)).toEqual(['saga-renamed'])
    expect(options[0].title).toBe('Новое имя')
  })
})
