import { describe, expect, it } from 'vitest'
import { parseNaturalDate, parseSmartInput, similarTasks, suggestTokens, tokenAtCaret, describeDay } from './smartInput'

// Today is a Wednesday (2026-12-02 is ISO 3).
const TODAY = '2026-12-02'

describe('parseSmartInput', () => {
  it('plain text is the title', () => {
    const d = parseSmartInput('подготовить отчёт по аудитору', TODAY)
    expect(d.title).toBe('Подготовить отчёт по аудитору')
    expect(d.tags).toEqual([])
    expect(d.deadline).toBeNull()
    expect(d.priority).toBeNull()
  })

  it('tags, priority, duration and a relative date come out of one line', () => {
    const d = parseSmartInput('Подготовить отчёт #финансы #q4 !high завтра 2ч', TODAY)
    expect(d.title).toBe('Подготовить отчёт')
    expect(d.tags).toEqual(['финансы', 'q4'])
    expect(d.priority).toBe('high')
    expect(d.minutes).toBe(120)
    expect(d.deadline?.slice(0, 10)).toBe('2026-12-03')
    expect(d.deadlineType).toBe('target')
  })

  it('project via @, minutes via 45мин', () => {
    const d = parseSmartInput('Позвонить клиенту @sales 45мин', TODAY)
    expect(d.title).toBe('Позвонить клиенту')
    expect(d.project).toBe('sales')
    expect(d.minutes).toBe(45)
  })

  it('working folder via @folder:path is a folder, never a project', () => {
    const d = parseSmartInput('Поправить тесты @folder:src/backend', TODAY)
    expect(d.title).toBe('Поправить тесты')
    expect(d.folder).toBe('src/backend')
    expect(d.project).toBeNull()
  })

  it('folder paths may be absolute or home-relative', () => {
    expect(parseSmartInput('Отчёт @folder:~/Projects/foo', TODAY).folder).toBe('~/Projects/foo')
    expect(parseSmartInput('Отчёт @folder:/Users/me/proj.', TODAY).folder).toBe('/Users/me/proj')
    expect(parseSmartInput('Отчёт @folder:', TODAY).folder).toBeNull()
  })

  it('a project and a folder can ride the same line', () => {
    const d = parseSmartInput('Отчёт @sales @folder:src/backend завтра', TODAY)
    expect(d.project).toBe('sales')
    expect(d.folder).toBe('src/backend')
    expect(d.deadline?.slice(0, 10)).toBe('2026-12-03')
    expect(d.title).toBe('Отчёт')
  })

  it('«!!» means high and unknown «!word» keeps the word', () => {
    expect(parseSmartInput('Сделать !!', TODAY).priority).toBe('high')
    const d = parseSmartInput('Сделать !срочно', TODAY)
    expect(d.priority).toBe('high')
    expect(d.title).toBe('Сделать')
  })

  it('clock applies to the date, the lone «в» is dropped', () => {
    const d = parseSmartInput('Созвон завтра в 15:30', TODAY)
    expect(d.title).toBe('Созвон')
    expect(d.deadline).toBe('2026-12-03T15:30:00.000Z')
  })

  it('clock alone (no date) does not invent a deadline', () => {
    const d = parseSmartInput('Созвон 15:00', TODAY)
    expect(d.deadline).toBeNull()
    expect(d.title).toBe('Созвон')
  })

  it('«в пятницу» is the next Friday, «через 3 дня» is +3', () => {
    expect(parseSmartInput('Ревью в пятницу', TODAY).deadline?.slice(0, 10)).toBe('2026-12-04')
    expect(parseSmartInput('Ревью через 3 дня', TODAY).deadline?.slice(0, 10)).toBe('2026-12-05')
    expect(parseSmartInput('Ревью послезавтра', TODAY).deadline?.slice(0, 10)).toBe('2026-12-04')
  })

  it('«25 дек» and «25.12» resolve to December 25', () => {
    expect(parseSmartInput('Отгрузка 25 дек', TODAY).deadline?.slice(0, 10)).toBe('2026-12-25')
    expect(parseSmartInput('Отгрузка 25.12', TODAY).deadline?.slice(0, 10)).toBe('2026-12-25')
  })

  it('a past date is kept but flagged', () => {
    const d = parseSmartInput('Оплатить 1 дек', TODAY)
    expect(d.deadline?.slice(0, 10)).toBe('2026-12-01')
    expect(d.warnings).toContain('past')
  })

  it('english aliases work too', () => {
    const d = parseSmartInput('Ship report #finance !low tomorrow 90m', TODAY)
    expect(d.tags).toEqual(['finance'])
    expect(d.priority).toBe('low')
    expect(d.minutes).toBe(90)
    expect(d.deadline?.slice(0, 10)).toBe('2026-12-03')
  })

  it('trailing punctuation is trimmed and the title is capitalised', () => {
    expect(parseSmartInput('сделать вещи, завтра.', TODAY).title).toBe('Сделать вещи')
  })
})

describe('parseNaturalDate', () => {
  it('returns null for non-dates', () => {
    expect(parseNaturalDate('отчёт', TODAY)).toBeNull()
    expect(parseNaturalDate('', TODAY)).toBeNull()
  })
  it('today / tomorrow / weekday / numeric', () => {
    expect(parseNaturalDate('сегодня', TODAY)?.kind).toBe('today')
    expect(parseNaturalDate('завтра', TODAY)?.day).toBe('2026-12-03')
    expect(parseNaturalDate('понедельник', TODAY)?.day).toBe('2026-12-07')
    expect(parseNaturalDate('воскресенье', TODAY)?.day).toBe('2026-12-06')
    expect(parseNaturalDate('friday', TODAY)?.day).toBe('2026-12-04')
    expect(parseNaturalDate('31.12.2026', TODAY)?.day).toBe('2026-12-31')
  })
})

describe('describeDay', () => {
  it('names near days and formats far ones', () => {
    expect(describeDay('2026-12-02', TODAY, 'ru')).toBe('сегодня')
    expect(describeDay('2026-12-03', TODAY, 'ru')).toBe('завтра')
    expect(describeDay('2026-12-25', TODAY, 'ru')).toMatch(/25/)
    expect(describeDay('2026-12-03', TODAY, 'en')).toBe('tomorrow')
  })
})

describe('suggestTokens / tokenAtCaret', () => {
  const tags = ['финансы', 'формирование', 'q4']
  const projects = [{ id: 'sales', name: 'Sales' }]
  it('completes # @ ! prefixes', () => {
    expect(suggestTokens('#ф', tags, projects, ['high'])).toEqual(['#финансы', '#формирование'])
    expect(suggestTokens('@s', tags, projects, ['high'])).toEqual(['@Sales'])
    expect(suggestTokens('!', tags, projects, ['high', 'low'])).toEqual(['!high', '!low'])
    expect(suggestTokens('#z', tags, projects, [])).toEqual([])
  })
  it('finds the token under the caret', () => {
    expect(tokenAtCaret('Сделать #фин', 13)).toEqual({ start: 9, token: '#фин' })
    expect(tokenAtCaret('Сделать ', 8)).toBeNull()
  })
})

describe('similarTasks', () => {
  const tasks = [
    { id: '1', title: 'Подготовить отчёт по аудитору', status: 'ready' },
    { id: '2', title: 'Купить молоко', status: 'ready' },
  ]
  it('finds a near duplicate and ignores unrelated', () => {
    expect(similarTasks('Подготовить отчёт по аудитору за ноябрь', tasks).map((x) => x.id)).toEqual(['1'])
    expect(similarTasks('Помыть машину', tasks)).toEqual([])
  })
})
