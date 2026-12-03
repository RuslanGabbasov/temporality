import { describe, expect, it } from 'vitest'
import {
  buildTaskQuery, clockLabel, deadlineState, findFieldMeta, formatHM, groupInboxItems,
  groupTasksByParticipant, isDoneStatus, mergeTagCatalogs, normalizeDeadlineType,
  normalizePriority, normalizeStatus, nowLineTop, reviewSection, scheduledEndISO, shiftDateKey,
  shiftDeadline, sortActiveTasks, splitDoneTasks, timelineSlot, todayKey, weekDays,
  windowHours,
} from './helpers'
import type { InboxItem, InboxProposal, WorkTask } from '../kernelApi'
import { EMPTY_TASK_FILTERS } from './types'

describe('formatHM / clockLabel', () => {
  it('formats minutes as h:mm', () => {
    expect(formatHM(330)).toBe('5:30')
    expect(formatHM(0)).toBe('0:00')
    expect(formatHM(null)).toBe('0:00')
    expect(formatHM(45)).toBe('0:45')
  })

  it('renders UTC clock labels', () => {
    expect(clockLabel('2026-12-02T09:30:00Z')).toBe('09:30')
    expect(clockLabel(null)).toBe('')
    expect(clockLabel('not-a-date')).toBe('')
  })

  it('reads the clock in the display zone — the viewer zone wall time, not UTC', () => {
    // 04:00Z is 09:00 in Yekaterinburg (+05); an unknown zone falls back to UTC.
    expect(clockLabel('2026-12-02T04:00:00Z', 'Asia/Yekaterinburg')).toBe('09:00')
    expect(clockLabel('2026-12-02T09:30:00Z', 'Mars/Olympus')).toBe('09:30')
  })
})

describe('timelineSlot', () => {
  it('positions an interval inside the 09:00–18:00 window', () => {
    const slot = timelineSlot('2026-12-02T09:00:00Z', '2026-12-02T10:30:00Z')!
    expect(slot.top).toBe('0.00%')
    expect(slot.height).toBe('16.67%')
  })

  it('clamps out-of-window intervals and keeps degenerate ones visible', () => {
    const early = timelineSlot('2026-12-02T07:00:00Z', '2026-12-02T10:00:00Z')!
    expect(early.top).toBe('0.00%')
    const late = timelineSlot('2026-12-02T20:00:00Z', '2026-12-02T21:00:00Z')!
    expect(late.top).toBe('100.00%')
    const point = timelineSlot('2026-12-02T12:00:00Z', '2026-12-02T12:00:00Z')!
    expect(parseFloat(point.height)).toBeGreaterThan(0)
  })

  it('rejects missing or invalid times', () => {
    expect(timelineSlot(null, '2026-12-02T10:00:00Z')).toBeNull()
    expect(timelineSlot('x', 'y')).toBeNull()
  })

  it('lists the window hours 9..18', () => {
    expect(windowHours()).toEqual([9, 10, 11, 12, 13, 14, 15, 16, 17, 18])
  })

  it('positions in the display zone — 04:00Z is the window start in +05', () => {
    const slot = timelineSlot('2026-12-02T04:00:00Z', '2026-12-02T05:30:00Z', 'Asia/Yekaterinburg')!
    expect(slot.top).toBe('0.00%')
    expect(slot.height).toBe('16.67%')
    // Outside the +05 window even though it is inside the UTC one.
    const late = timelineSlot('2026-12-02T18:00:00Z', '2026-12-02T19:00:00Z', 'Asia/Yekaterinburg')!
    expect(late.top).toBe('100.00%')
  })
})

describe('nowLineTop', () => {
  const now = (iso: string) => new Date(iso)

  it('maps «now» onto the 09:00–18:00 UTC window', () => {
    expect(nowLineTop(now('2026-12-02T09:00:00Z'), '2026-12-02')).toBe(0)
    expect(nowLineTop(now('2026-12-02T13:30:00Z'), '2026-12-02')).toBe(50)
    expect(nowLineTop(now('2026-12-02T18:00:00Z'), '2026-12-02')).toBe(100)
  })

  it('hides the line outside the window and on another day', () => {
    expect(nowLineTop(now('2026-12-02T08:00:00Z'), '2026-12-02')).toBeNull()
    expect(nowLineTop(now('2026-12-02T18:30:00Z'), '2026-12-02')).toBeNull()
    expect(nowLineTop(now('2026-12-03T12:00:00Z'), '2026-12-02')).toBeNull()
  })

  it('follows the display zone — 04:10Z is 09:10 in +05 on the zoned day', () => {
    expect(nowLineTop(now('2026-12-02T04:10:00Z'), '2026-12-02', 'Asia/Yekaterinburg')).toBeCloseTo(1.85, 1)
    // 13:00Z = 18:00 +05 — the window's end even though «UTC 13:00» maps to 45%.
    expect(nowLineTop(now('2026-12-02T13:00:00Z'), '2026-12-02', 'Asia/Yekaterinburg')).toBeCloseTo(100, 1)
    // Late-evening UTC is already the next day in +05 — the line hides.
    expect(nowLineTop(now('2026-12-02T19:00:00Z'), '2026-12-02', 'Asia/Yekaterinburg')).toBeNull()
  })
})

describe('vocabulary normalizers', () => {
  it('folds unknown values to the safe defaults', () => {
    expect(normalizeStatus('weird')).toBe('inbox')
    expect(normalizeStatus('IN_PROGRESS')).toBe('in_progress')
    expect(normalizePriority('')).toBe('medium')
    expect(normalizePriority('HIGH')).toBe('high')
    expect(normalizeDeadlineType(undefined)).toBe('none')
    expect(normalizeDeadlineType('target')).toBe('target')
  })

  it('knows which statuses are finished', () => {
    expect(isDoneStatus('done')).toBe(true)
    expect(isDoneStatus('cancelled')).toBe(true)
    expect(isDoneStatus('archived')).toBe(true)
    expect(isDoneStatus('ready')).toBe(false)
  })
})

describe('deadline helpers', () => {
  it('classifies deadlines against today', () => {
    expect(deadlineState('2026-12-01T18:00:00Z', false, '2026-12-02')).toBe('overdue')
    expect(deadlineState('2026-12-02T18:00:00Z', false, '2026-12-02')).toBe('today')
    expect(deadlineState('2026-12-05T18:00:00Z', false, '2026-12-02')).toBe('future')
    expect(deadlineState('2026-12-01T18:00:00Z', true, '2026-12-02')).toBeNull()
    expect(deadlineState(null, false, '2026-12-02')).toBeNull()
  })

  it('timestamps read their day in the zone; a bare date IS the day', () => {
    // 20:00Z on 03.12 is already 01:00 on 04.12 in +05 — past «today» 03.12 it is future.
    expect(deadlineState('2026-12-03T20:00:00Z', false, '2026-12-04', 'Asia/Yekaterinburg')).toBe('today')
    expect(deadlineState('2026-12-03T20:00:00Z', false, '2026-12-03', 'Asia/Yekaterinburg')).toBe('future')
    // Date-only keys never shift — converting them would move the day.
    expect(deadlineState('2026-12-04', false, '2026-12-04', 'Asia/Yekaterinburg')).toBe('today')
  })

  it('postpones by 24h and never invents a deadline', () => {
    expect(shiftDeadline('2026-12-05T18:00:00Z')).toBe('2026-12-06T18:00:00.000Z')
    expect(shiftDeadline(null)).toBeNull()
    expect(shiftDeadline('garbage')).toBeNull()
  })

  it('computes scheduled_end from date + clock + minutes', () => {
    expect(scheduledEndISO('2026-12-02', '09:30', 60)).toBe('2026-12-02T10:30:00.000Z')
    expect(scheduledEndISO('2026-12-02', '09:30', 0)).toBeNull()
    expect(scheduledEndISO('2026-12-02', '', 60)).toBe('2026-12-02T10:00:00.000Z')
  })

  it('reads the start clock in the zone — 09:30 +05 starts at 04:30Z', () => {
    expect(scheduledEndISO('2026-12-02', '09:30', 60, 'Asia/Yekaterinburg')).toBe('2026-12-02T05:30:00.000Z')
    expect(scheduledEndISO('2026-12-02', '25:00', 60, 'Asia/Yekaterinburg')).toBeNull()
  })

  it('builds the local day key', () => {
    expect(todayKey(new Date(2026, 11, 2, 23, 59))).toBe('2026-12-02')
  })
})

function inboxItem(id: string, groupKey: string): InboxItem {
  return {
    id, user_id: 'u1', text: id, classification: 'task', state: 'proposal_ready',
    source_kind: 'note', source_ref: '', source_title: '', group_key: groupKey,
    proposal: null, applied_task_id: '', error: '',
    created_at: '2026-12-01T10:00:00Z', updated_at: '2026-12-01T10:00:00Z', decided_at: null,
  }
}

describe('groupInboxItems', () => {
  it('groups by group_key and keeps ungrouped items flat', () => {
    const { groups, flat } = groupInboxItems([
      inboxItem('a', 'meeting-1'),
      inboxItem('b', ''),
      inboxItem('c', 'meeting-1'),
      inboxItem('d', ''),
    ])
    expect(groups.map((g) => g.key)).toEqual(['meeting-1'])
    expect(groups[0].items.map((i) => i.id)).toEqual(['a', 'c'])
    expect(flat.map((i) => i.id)).toEqual(['b', 'd'])
  })

  it('survives an empty feed', () => {
    expect(groupInboxItems(null)).toEqual({ groups: [], flat: [] })
  })
})

describe('findFieldMeta / buildTaskQuery', () => {
  it('finds the provenance record by field name', () => {
    const proposal: InboxProposal = {
      task: { title: 'x' },
      fields: [{ field: 'deadline', value: '…', source: 'user', confidence: 'high', justification: 'j', needs_confirmation: false }],
      links: { project_id: '', project_reason: '', saga_id: '', saga_reason: '', duplicates: [], participants: [] },
      question: '',
      clarifications: [],
    }
    expect(findFieldMeta(proposal, 'deadline')?.source).toBe('user')
    expect(findFieldMeta(proposal, 'title')).toBeUndefined()
    expect(findFieldMeta(null, 'title')).toBeUndefined()
  })

  it('maps filters to the tasks query', () => {
    expect(buildTaskQuery(EMPTY_TASK_FILTERS)).toEqual({ limit: 50, offset: 0 })
    const query = buildTaskQuery({ statuses: ['ready', 'blocked'], quick: 'overdue', project: 'p1', q: '  база  ', tags: [], participant: '', group: '' }, 10, 20)
    expect(query).toEqual({ limit: 10, offset: 20, status: 'ready,blocked', due: 'overdue', project: 'p1', q: 'база' })
  })

  it('joins tags with commas for the AND filter and passes the participant', () => {
    const query = buildTaskQuery({ ...EMPTY_TASK_FILTERS, tags: ['a', 'b'], participant: 'u1' })
    expect(query.tag).toBe('a,b')
    expect(query.participant).toBe('u1')
  })
})

function workTaskRow(id: string, ownerID: string, ownerName = ''): WorkTask {
  return {
    id, title: id, description: '', intent: '', status: 'ready', priority: 'medium',
    owner_id: ownerID, owner_name: ownerName, created_by: ownerID,
    deadline: null, deadline_type: 'none', scheduled_start: null, scheduled_end: null,
    estimated_minutes: null, actual_minutes: null, project_id: '', saga_id: '', parent_task_id: '',
    tags: [], context_refs: [], source_refs: [], expectation: null, delegation: null, sort: 0,
    created_at: '2026-12-01T10:00:00Z', updated_at: '2026-12-01T10:00:00Z', completed_at: null,
  }
}

describe('week grid keys', () => {
  it('lists Mon..Sun of the containing week', () => {
    expect(weekDays('2026-12-02')).toEqual([
      '2026-11-30', '2026-12-01', '2026-12-02', '2026-12-03',
      '2026-12-04', '2026-12-05', '2026-12-06',
    ])
    // A Sunday belongs to the ending week, not the next one.
    expect(weekDays('2026-12-06')[0]).toBe('2026-11-30')
    expect(weekDays('garbage')).toEqual([])
  })

  it('shifts day keys by whole days', () => {
    expect(shiftDateKey('2026-12-02', 1)).toBe('2026-12-03')
    expect(shiftDateKey('2026-12-02', 7)).toBe('2026-12-09')
    expect(shiftDateKey('2026-12-02', -7)).toBe('2026-11-25')
    expect(shiftDateKey('bad', 1)).toBe('bad')
  })
})

describe('mergeTagCatalogs', () => {
  it('dedupes, sums counts and sorts most-used first', () => {
    expect(mergeTagCatalogs(
      [{ tag: 'perf', count: 2 }, { tag: 'x', count: 0 }],
      [{ tag: 'perf', count: 1 }, { tag: 'kb', count: 5 }],
    )).toEqual([
      { tag: 'kb', count: 5 },
      { tag: 'perf', count: 3 },
      { tag: 'x', count: 0 },
    ])
  })

  it('survives empty sources and blank rows', () => {
    expect(mergeTagCatalogs(undefined, null, [], [{ tag: ' ', count: 1 }])).toEqual([])
  })
})

describe('groupTasksByParticipant', () => {
  it('groups rows under participant headers in first-seen order', () => {
    const groups = groupTasksByParticipant([
      workTaskRow('t1', 'u2', 'Bob'),
      workTaskRow('t2', 'u1', 'Ann'),
      workTaskRow('t3', 'u2', 'Bob'),
    ])
    expect(groups.map((g) => g.user_id)).toEqual(['u2', 'u1'])
    expect(groups[0].tasks.map((t) => t.id)).toEqual(['t1', 't3'])
    expect(groups[0].name).toBe('Bob')
  })

  it('puts the owner group first when the viewer is known', () => {
    const groups = groupTasksByParticipant([
      workTaskRow('t1', 'u2', 'Bob'),
      workTaskRow('t2', 'u1', 'Ann'),
      workTaskRow('t3', 'u2', 'Bob'),
    ], 'u1')
    expect(groups.map((g) => g.user_id)).toEqual(['u1', 'u2'])
  })
})

describe('reviewSection', () => {
  it('normalizes row lists, bare counts and absence', () => {
    expect(reviewSection([{ task_id: 't1', title: 'Done thing', status: 'done' }, { title: 'No id' }])).toEqual({
      count: 2,
      items: [
        { task_id: 't1', title: 'Done thing', status: 'done', reason: undefined },
        { task_id: '', title: 'No id', status: undefined, reason: undefined },
      ],
    })
    expect(reviewSection(3)).toEqual({ count: 3, items: [] })
    expect(reviewSection(undefined)).toEqual({ count: 0, items: [] })
    expect(reviewSection('junk')).toEqual({ count: 0, items: [] })
  })
})

describe('WorkTask shape sanity', () => {
  it('never crashes deadlineState on a plain task', () => {
    const task = { deadline: null, status: 'ready' } as unknown as WorkTask
    expect(deadlineState(task.deadline, isDoneStatus(task.status), '2026-12-02')).toBeNull()
  })
})

describe('task folding & sorting («Задачи»)', () => {
  const task = (id: string, status: string, deadline: string | null = null, priority = 'medium'): WorkTask =>
    ({ id, title: id, status, deadline, priority }) as unknown as WorkTask

  it('splits completed (done / cancelled / archived) from active work', () => {
    const { active, done } = splitDoneTasks([
      task('a', 'ready'), task('b', 'done'), task('c', 'cancelled'), task('d', 'archived'), task('e', 'in_progress'),
    ])
    expect(active.map((t) => t.id)).toEqual(['a', 'e'])
    expect(done.map((t) => t.id)).toEqual(['b', 'c', 'd'])
    expect(splitDoneTasks(null)).toEqual({ active: [], done: [] })
  })

  it('sorts actives by status order, then deadline, then priority', () => {
    const sorted = sortActiveTasks([
      task('inbox-1', 'inbox'),
      task('ready-late', 'ready', '2026-12-10T18:00:00Z'),
      task('progress', 'in_progress'),
      task('ready-soon', 'ready', '2026-12-03T18:00:00Z'),
      task('ready-undated-low', 'ready', null, 'low'),
      task('ready-undated-critical', 'ready', null, 'critical'),
      task('blocked', 'blocked'),
      task('waiting', 'waiting'),
      task('scheduled', 'scheduled'),
      task('review', 'review'),
      task('proposed', 'proposed'),
    ])
    expect(sorted.map((t) => t.id)).toEqual([
      'progress',
      'ready-soon', 'ready-late', 'ready-undated-critical', 'ready-undated-low',
      'scheduled', 'waiting', 'blocked', 'review', 'inbox-1', 'proposed',
    ])
  })
})
