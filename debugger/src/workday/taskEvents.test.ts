import { describe, expect, it } from 'vitest'
import { eventActor, taskEventText, type TaskEventCtx } from './taskEvents'
import type { WorkTaskEvent } from '../kernelApi'

// The history rows are human text: kinds and payloads localize through the
// workday.ev_* / workday.fld_* / workday.status_* vocabularies, user ids
// resolve to names, unknown kinds degrade to raw kind + JSON (never a crash,
// never a half-translated i18n key). The fake t maps known keys and returns
// the key itself — the same fallback the real i18n uses.

const RU: Record<string, string> = {
  'workday.actor_system': 'система',
  'workday.ev_task_created': 'Создана',
  'workday.ev_task_completed': 'Завершена',
  'workday.ev_task_status_changed': 'Статус',
  'workday.ev_task_participant_added': 'Участник добавлен',
  'workday.ev_task_delegated': 'Делегирована',
  'workday.ev_to_human': 'человеку',
  'workday.ev_to_agent': 'агенту',
  'workday.ev_unblocked_by': 'после задачи',
  'workday.ev_task_updated': 'Изменена',
  'workday.ev_task_dependency_created': 'Зависимость',
  'workday.status_ready': 'отобрана',
  'workday.status_in_progress': 'в работе',
  'workday.role_contributor': 'исполнитель',
  'workday.dep_depends_on': 'зависит от',
  'workday.fld_tags': 'метки',
}

const ctx: TaskEventCtx = {
  t: (key) => RU[key] ?? key,
  users: [{ id: 'user-anna', name: 'Анна' }],
  locale: 'ru',
}

function ev(kind: string, payload: unknown, actor = 'user-anna'): WorkTaskEvent {
  return { id: 'e1', kind, actor, payload, created_at: '2026-12-03T08:56:03Z' }
}

describe('taskEventText', () => {
  it('localizes participant_added and resolves the user to a name', () => {
    const text = taskEventText(ev('task.participant_added', { role: 'contributor', user_id: 'user-anna' }), ctx)
    expect(text.label).toBe('Участник добавлен')
    expect(text.detail).toBe('Анна — исполнитель')
    expect(text.detail).not.toContain('user-anna')
  })

  it('localizes status transitions via the status vocabulary', () => {
    const text = taskEventText(ev('task.status_changed', { from: 'ready', to: 'in_progress' }, 'system'), ctx)
    expect(text.label).toBe('Статус')
    expect(text.detail).toBe('отобрана → в работе')
    expect(eventActor('system', ctx)).toBe('система')
  })

  it('keeps raw values it cannot translate instead of an i18n key', () => {
    const text = taskEventText(ev('task.status_changed', { from: 'mystery', to: '' }), ctx)
    expect(text.detail).toBe('mystery → —')
  })

  it('formats deadline transitions as short dates, «—» when removed', () => {
    const text = taskEventText(ev('task.deadline_changed', { from: '2026-12-05T18:00:00Z', to: null }), ctx)
    expect(text.detail).toMatch(/^05\.12 → —$/)
  })

  it('localizes task.updated field lists', () => {
    const text = taskEventText(ev('task.updated', { fields: ['tags', 'mystery_field'] }), ctx)
    expect(text.label).toBe('Изменена')
    expect(text.detail).toBe('метки, mystery_field')
  })

  it('splits delegation into human and agent variants', () => {
    expect(taskEventText(ev('task.delegated', { kind: 'human', user_id: 'user-anna' }), ctx).detail).toBe('человеку: Анна')
    expect(taskEventText(ev('task.delegated', { kind: 'agent', agent_id: 'agent-7' }), ctx).detail).toBe('агенту: agent-7')
  })

  it('shows bare facts without payload noise', () => {
    expect(taskEventText(ev('task.completed', {}), ctx)).toEqual({ label: 'Завершена' })
    expect(taskEventText(ev('task.created', { title: 'Подготовить отчёт' }), ctx).detail).toBe('Подготовить отчёт')
    expect(taskEventText(ev('task.unblocked', { unblocked_by: 'task-9' }), ctx).detail).toBe('после задачи task-9')
    expect(taskEventText(ev('task.dependency_created', { kind: 'depends_on', linked_task_id: 'task-2' }), ctx).detail)
      .toBe('зависит от — task-2')
  })

  it('falls back to the raw kind and JSON for unknown kinds', () => {
    const text = taskEventText(ev('task.weird_kind', { weird: true }), ctx)
    expect(text.label).toBe('task.weird_kind')
    expect(text.detail).toBe('{"weird":true}')
  })

  it('resolves actors: known names, system, unknown ids stay raw', () => {
    expect(eventActor('user-anna', ctx)).toBe('Анна')
    expect(eventActor('system', ctx)).toBe('система')
    expect(eventActor('user-ghost', ctx)).toBe('user-ghost')
  })
})
