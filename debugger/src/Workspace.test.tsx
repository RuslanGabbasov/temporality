import { describe, expect, it, vi } from 'vitest'
import { sendFileChip, formatStreamEvent, chatFragmentLine, normalizeRunStatus, runTraceUrl, sortConversationsByActivity, recoverDirectAnswers, readConversationMessageUpdates, resolveConversationAgent, presentationFromContent, planConversationHeal, applyMessageEdit, supersededTurnKeys } from './Workspace'
import { pluralT } from './i18n'
import { en } from './locales/en'
import { ru } from './locales/ru'

/** Mirror of the i18n t() implementation, backed by a locale bundle. */
function translator(messages: Record<string, string>) {
  return (key: string, vars?: Record<string, string>) => {
    let text = messages[key] ?? key
    if (vars) {
      Object.entries(vars).forEach(([k, v]) => { text = text.replace(`{{${k}}}`, v) })
    }
    return text
  }
}

const enT = translator(en)
const ruT = translator(ru)

describe('resolveConversationAgent', () => {
  const agents = [
    { id: 'agent-a', provider: 'openai', project_id: 'omni' },
    { id: 'agent-b', provider: undefined, project_id: 'omni' }, // provider-less: not runnable, skipped
    { id: 'agent-c', provider: 'anthropic', project_id: 'other' }, // foreign project
    { id: 'agent-d', provider: 'openai', project_id: undefined }, // shared
  ]

  it('keeps the conversation lead when one is bound', () => {
    expect(resolveConversationAgent('agent-a', 'agent-d', agents, 'omni')).toBe('agent-a')
  })

  it('legacy unbound chat falls back to the project default agent', () => {
    expect(resolveConversationAgent('', 'agent-d', agents, 'omni')).toBe('agent-d')
  })

  it('without a default picks the first runnable agent of the conversation project', () => {
    expect(resolveConversationAgent('', undefined, agents, 'omni')).toBe('agent-a')
    expect(resolveConversationAgent('', undefined, agents, 'other')).toBe('agent-c')
  })

  it('shared project-less agents serve conversations of any project', () => {
    expect(resolveConversationAgent('', undefined, [agents[3]], 'omni')).toBe('agent-d')
    expect(resolveConversationAgent('', undefined, [agents[1]], 'omni')).toBe('') // provider-less never resolves
  })

  it('empty everywhere stays empty — the send is refused, not silently misrouted', () => {
    expect(resolveConversationAgent('', undefined, [], 'omni')).toBe('')
    expect(resolveConversationAgent('', undefined, [agents[2]], 'omni')).toBe('')
  })
})

describe('readConversationMessageUpdates', () => {
  const human = (sequence: number) => ({ id: `server-${sequence}`, source_message_id: `client-${sequence}`, sequence, sender_type: 'human', status: 'completed', content: { text: 'Question' } })
  const cursor = () => ({ afterSequence: 0, parentSourceIDs: new Map<string, string>() })

  it('paginates once, then polls after the last sequence and restores a response to an earlier parent', async () => {
    const state = cursor()
    const read = vi.fn()
      .mockResolvedValueOnce({ messages: Array.from({ length: 100 }, (_, i) => human(i + 1)) })
      .mockResolvedValueOnce({ messages: [human(101)] })
      .mockResolvedValueOnce({ messages: [{ id: 'answer', parent_message_id: 'server-1', sequence: 102, sender_type: 'agent', source: 'workspace_chat_response', status: 'persisted', content: { text: 'Answer' } }] })
      .mockResolvedValueOnce({ messages: [] })
    expect(await readConversationMessageUpdates(state, read)).toHaveLength(101)
    const updates = await readConversationMessageUpdates(state, read)
    const local = [{ id: 'client-1', role: 'user' as const, content: 'Question', timestamp: new Date() }]
    expect(recoverDirectAnswers(local, updates, state.parentSourceIDs).map(m => m.id)).toEqual(['client-1', 'answer'])
    expect(await readConversationMessageUpdates(state, read)).toEqual([])
    expect(read.mock.calls).toEqual([[0, 100], [100, 100], [101, 100], [102, 100]])
    expect(state.afterSequence).toBe(102)
  })

  it('does not advance the cursor or aliases when a later page fails, allowing a complete retry', async () => {
    const state = cursor()
    const firstPage = { messages: Array.from({ length: 100 }, (_, i) => human(i + 1)) }
    const read = vi.fn().mockResolvedValueOnce(firstPage).mockRejectedValueOnce(new Error('network error'))
    await expect(readConversationMessageUpdates(state, read)).rejects.toThrow('network error')
    expect(state.afterSequence).toBe(0)
    expect(state.parentSourceIDs.size).toBe(0)
    read.mockResolvedValueOnce(firstPage).mockResolvedValueOnce({ messages: [] })
    expect(await readConversationMessageUpdates(state, read)).toHaveLength(100)
    expect(read.mock.calls).toEqual([[0, 100], [100, 100], [0, 100], [100, 100]])
  })

  it('keeps independent cursors when switching conversations', async () => {
    const first = cursor()
    const second = cursor()
    const read = vi.fn().mockResolvedValueOnce({ messages: [human(7)] })
      .mockResolvedValueOnce({ messages: [human(3)] }).mockResolvedValueOnce({ messages: [] })
    await readConversationMessageUpdates(first, read)
    await readConversationMessageUpdates(second, read)
    await readConversationMessageUpdates(first, read)
    expect(read.mock.calls).toEqual([[0, 100], [0, 100], [7, 100]])
    expect(second.afterSequence).toBe(3)
  })
})

describe('recoverDirectAnswers', () => {
  const user = { id: 'client-id', role: 'user' as const, content: 'A / B / C?', timestamp: new Date('2026-12-01T10:00:00Z'), sendError: 'not found' }
  const durable = [
    { id: 'server-id', source_message_id: user.id, sequence: 1, sender_type: 'human', status: 'completed', content: { text: user.content } },
    { id: 'answer-id', parent_message_id: 'server-id', sequence: 2, sender_type: 'agent', source: 'workspace_chat_response', status: 'persisted', content: { text: 'Choose A, B or C.' }, created_at: '2026-12-01T10:00:05Z' },
  ]

  it('restores an answer missing from a stale transcript using the parent source ID', () => {
    const later = { ...user, id: 'later-id', content: 'B' }
    const restored = recoverDirectAnswers([user, later], durable)
    expect(restored.map(m => m.id)).toEqual(['client-id', 'answer-id', 'later-id'])
    expect(restored[0].sendError).toBeUndefined()
    expect(restored[1].content).toBe('Choose A, B or C.')
    expect(restored[1].status).toBe('completed')
    expect(user.sendError).toBe('not found')
    expect(recoverDirectAnswers(restored, durable)).toBe(restored)
  })

  it('replaces an orphaned direct spinner instead of duplicating the answer', () => {
    const placeholder = { id: 'placeholder', role: 'assistant' as const, content: '', timestamp: new Date(), status: 'running' as const }
    const restored = recoverDirectAnswers([user, placeholder], durable)
    expect(restored.map(m => m.id)).toEqual(['client-id', 'answer-id'])
  })

  it('lands the answer BEFORE a task card — the card reads after the answer', () => {
    const card = { id: 'card', role: 'assistant' as const, content: '', timestamp: new Date(), status: 'running' as const, runId: 'run-9' }
    const restored = recoverDirectAnswers([user, card], durable)
    expect(restored.map(m => m.id)).toEqual(['client-id', 'answer-id', 'card'])
  })

  it('lands the durable answer as plain content — the dispatch card is retired', () => {
    const withMetadata = [...durable, { id: 'answer-2', parent_message_id: 'server-id', sequence: 3, sender_type: 'agent', source: 'workspace_chat_response', status: 'persisted', content: { text: 'Нужна настоящая работа.' }, created_at: '2026-12-01T10:02:00Z', metadata: { dispatch_task: 'Проверить прокси dev1' } }]
    const restored = recoverDirectAnswers([user], withMetadata)
    const answered = restored.find(m => m.id === 'answer-2')
    expect(answered?.content).toBe('Нужна настоящая работа.')
    // Legacy dispatch metadata never becomes a card (§12.5) — the Lead
    // launches work itself through start_background_task.
    expect(answered && 'dispatchTask' in answered).toBe(false)
  })

  it('keeps task runs, local messages and unrelated responses intact', () => {
    const run = { id: 'run', role: 'assistant' as const, content: 'Working', timestamp: new Date(), status: 'running' as const, runId: 'run-1' }
    const original = [user, run]
    expect(recoverDirectAnswers(original, durable.slice(1))).toBe(original)
    expect(recoverDirectAnswers(original, durable.map(m => ({ ...m, source: 'workspace_chat' })))).toBe(original)
    expect(recoverDirectAnswers(original, durable).find(m => m.id === run.id)).toBe(run)
  })
})

describe('runTraceUrl', () => {
  it('points at the run\'s trace view; project and run id are URL-encoded', () => {
    expect(runTraceUrl('omni', 'abc-123')).toBe('/agents?project=omni&run=abc-123&view=trace')
    expect(runTraceUrl('a b', 'x/y')).toBe('/agents?project=a%20b&run=x%2Fy&view=trace')
  })

  it('the chat trace link is localized in both bundles', () => {
    expect(en['chat.trace']).toBeDefined()
    expect(ru['chat.trace']).toBeDefined()
    expect(en['chat.trace_title']).toBeDefined()
    expect(ru['chat.trace_title']).toBeDefined()
  })

  it('the not-delivered plate is localized in both bundles', () => {
    for (const key of ['chat.send_failed', 'chat.send_retry', 'chat.send_retry_title', 'chat.send_dismiss_title']) {
      expect(en[key], key).toBeDefined()
      expect(ru[key], key).toBeDefined()
    }
  })

  it('the message edit is localized in both bundles', () => {
    for (const key of ['chat.edit', 'chat.edit_message', 'chat.edit_label', 'chat.edit_hint', 'chat.edit_save', 'chat.edit_saving', 'chat.edit_cancel']) {
      expect(en[key], key).toBeDefined()
      expect(ru[key], key).toBeDefined()
    }
  })
})

describe('applyMessageEdit', () => {
  const user = { id: 'client-id', role: 'user' as const, content: 'old question', timestamp: new Date(), sendError: 'boom' }
  const answer = { id: 'answer-id', role: 'assistant' as const, content: 'old answer', timestamp: new Date(), status: 'completed' as const }
  const later = { id: 'later', role: 'user' as const, content: 'later question', timestamp: new Date() }

  it('rewrites the edited line and cuts everything after it — the server superseded that tail', () => {
    const edited = applyMessageEdit([user, answer, later], 0, 'new question')
    expect(edited).toHaveLength(1)
    expect(edited[0]).toMatchObject({ id: 'client-id', content: 'new question' })
    expect(edited[0].sendError).toBeUndefined()
    // The originals are untouched: the local transcript is immutable state.
    expect(user.content).toBe('old question')
    expect(user.sendError).toBe('boom')
  })

  it('keeps the earlier lines and no placeholder — the caller mounts one for the observer', () => {
    const edited = applyMessageEdit([user, answer, later], 2, 'fixed')
    expect(edited.map(m => m.id)).toEqual(['client-id', 'answer-id', 'later'])
    expect(edited[2].content).toBe('fixed')
    expect(edited.some(m => m.role === 'assistant' && m.status === 'running')).toBe(false)
  })

  it('refuses an assistant line and an out-of-range index instead of corrupting the transcript', () => {
    const messages = [user, answer]
    expect(applyMessageEdit(messages, 1, 'x')).toBe(messages)
    expect(applyMessageEdit(messages, 2, 'x')).toBe(messages)
    expect(applyMessageEdit(messages, -1, 'x')).toBe(messages)
  })
})

describe('supersededTurnKeys', () => {
  const user = (id: string) => ({ id, role: 'user' as const, content: id, timestamp: new Date() })
  const placeholder = (id: string) => ({ id, role: 'assistant' as const, content: '', timestamp: new Date(), status: 'running' as const })

  it('returns the edited message\'s own key plus every placeholder cut off after it', () => {
    const messages = [user('a'), placeholder('p1'), user('b'), placeholder('p2'), user('c')]
    // Editing «a» cuts off p1 (its own turn) and p2 (b's turn): both polls must stop.
    expect(supersededTurnKeys('conv', messages, 1, 'a').sort()).toEqual(['conv:a', 'conv:b'])
    // Editing «b» keeps [a, p1, b]: p1 survives, only p2 is cut off.
    expect(supersededTurnKeys('conv', messages, 3, 'b')).toEqual(['conv:b'])
  })

  it('addresses the turn by the durable id when the client id differs', () => {
    const legacy = { ...user('client-uuid'), durableId: 'msg-server' }
    expect(supersededTurnKeys('conv', [legacy, placeholder('p')], 1, 'msg-server')).toEqual(['conv:msg-server'])
  })

  it('leaves run bubbles and completed answers alone', () => {
    const run = { id: 'run', role: 'assistant' as const, content: '', timestamp: new Date(), status: 'running' as const, runId: 'run-1' }
    const done = { id: 'done', role: 'assistant' as const, content: 'ok', timestamp: new Date(), status: 'completed' as const }
    expect(supersededTurnKeys('conv', [user('a'), done, run], 1, 'a')).toEqual(['conv:a'])
  })

  it('without the edited key only the cut-off placeholders count', () => {
    expect(supersededTurnKeys('conv', [user('a'), placeholder('p')], 1)).toEqual(['conv:a'])
    expect(supersededTurnKeys('conv', [user('a'), placeholder('p')], 2)).toEqual([])
  })
})

describe('pluralT', () => {
  it('picks Russian one/few/many forms', () => {
    expect(pluralT(ruT, 'ru', 'chat.stream.turns_n', 1)).toBe('1 ход')
    expect(pluralT(ruT, 'ru', 'chat.stream.turns_n', 2)).toBe('2 хода')
    expect(pluralT(ruT, 'ru', 'chat.stream.turns_n', 5)).toBe('5 ходов')
    expect(pluralT(ruT, 'ru', 'chat.stream.turns_n', 11)).toBe('11 ходов')
    expect(pluralT(ruT, 'ru', 'chat.stream.turns_n', 21)).toBe('21 ход')
  })

  it('picks English singular/plural', () => {
    expect(pluralT(enT, 'en', 'chat.stream.turns_n', 1)).toBe('1 turn')
    expect(pluralT(enT, 'en', 'chat.stream.turns_n', 3)).toBe('3 turns')
  })
})

describe('formatStreamEvent', () => {
  it('renders the compact per-turn model line: tokens, latency, elapsed', () => {
    expect(formatStreamEvent('model.completed', { data: { turn: 2, total_tokens: 1248, latency_ms: 23300, elapsed_s: 755 } }, ruT, 'ru'))
      .toBe('+12м 35с Ход 2 · 1.2k ток · 23.3с')
    expect(formatStreamEvent('model.completed', { data: { turn: 2, total_tokens: 980, latency_ms: 4200 } }, enT, 'en'))
      .toBe('Turn 2 · 980 tok · 4.2s')
  })

  it('adds the live-measured thinking time when reasoning deltas were seen', () => {
    expect(formatStreamEvent('model.completed', { data: { turn: 3, total_tokens: 2100, latency_ms: 14000, thinking_s: 6.38, elapsed_s: 20 } }, ruT, 'ru'))
      .toBe('+20с Ход 3 · 💭 6.4с · 2.1k ток · 14.0с')
    expect(formatStreamEvent('model.completed', { data: { turn: 3, total_tokens: 2100, latency_ms: 14000, thinking_s: 6.38 } }, enT, 'en'))
      .toBe('Turn 3 · 💭 6.4s · 2.1k tok · 14.0s')
  })

  it('keeps silent recovery markers and knowledge lines', () => {
    expect(formatStreamEvent('model.attempt', { data: { turn: 3, attempt: 2, reason: 'stream_timeout' } }, ruT, 'ru'))
      .toBe('Провайдер молчит до первого токена — повтор на новом соединении (попытка 2)')
    expect(formatStreamEvent('knowledge.proposed', { data: { proposition: 'x'.repeat(80) } }, ruT, 'ru'))
      .toBe('Усвоено: ' + 'x'.repeat(60))
  })

  it('shows lasting milestones and blocked attempts, not policy chatter', () => {
    // A blocked tool is a failed attempt: the observer must see why nothing
    // happened after the ⚙ line.
    expect(formatStreamEvent('tool.blocked', { data: { reason: 'approval_timeout' } }, ruT, 'ru'))
      .toBe('⚠ действие не выполнено: истекло одобрение')
    expect(formatStreamEvent('tool.blocked', { data: { reason: 'approval_rejected' } }, enT, 'en'))
      .toBe('⚠ action not run: rejected by a human')
    // The run produced lasting documents: created, submitted, resolved.
    expect(formatStreamEvent('artifact.authored', { data: { title: 'Смета' } }, ruT, 'ru'))
      .toBe('📝 создан артефакт: Смета')
    expect(formatStreamEvent('artifact.submitted', { data: { artifact_id: 'smeta' } }, enT, 'en'))
      .toBe('📝 submitted for review: smeta')
    expect(formatStreamEvent('artifact.review.approved', { data: { title: 'Смета' } }, ruT, 'ru'))
      .toBe('✅ артефакт одобрен: Смета')
    // A skill proposal is the reusable twin of knowledge.proposed.
    expect(formatStreamEvent('skill.proposed', { data: { skill_name: 'deploy-check' } }, ruT, 'ru'))
      .toBe('🧩 предложен навык: deploy-check')
    // The supervisor's verdict on an uncertain step carries the note.
    expect(formatStreamEvent('operation.reconciled', { data: { effect: 'occurred', note: 'go build ok' } }, ruT, 'ru'))
      .toBe('🔍 шаг: подтверждён супервизором — выполнялся — go build ok')

  })

  it('explains blocking agent waits and async collaboration mail', () => {
    expect(formatStreamEvent('agent.asked', { data: { to_agent: 'reviewer', payload: 'check the diff please' } }, ruT, 'ru'))
      .toBe('🤝 запрашивает reviewer — ждёт ответа: check the diff please')
    expect(formatStreamEvent('agent.ask_expired', { data: { timeout_seconds: 300 } }, enT, 'en'))
      .toBe('⏱ no answer — the ask expired (300s)')
    expect(formatStreamEvent('agent.message.received', { data: { type: 'ask', from_agent: 'coder' } }, ruT, 'ru'))
      .toBe('📨 запрос от coder')
    expect(formatStreamEvent('agent.message.received', { data: { type: 'note', from_agent: 'lead' } }, enT, 'en'))
      .toBe('📨 message from lead')
    expect(formatStreamEvent('agent.answer.received', { data: { from_agent: 'reviewer' } }, enT, 'en'))
      .toBe('📨 answer received from reviewer')
    expect(formatStreamEvent('agent.replied', { data: {} }, ruT, 'ru'))
      .toBe('↩ ответ отправлен')
    expect(formatStreamEvent('agent.followup_started', { data: {} }, enT, 'en'))
      .toBe('▶ follow-up run started to answer')
  })

  it('turn.completed and tool.completed are silent in the compact trace', () => {
    expect(formatStreamEvent('turn.completed', { data: { turn: 1, tool_calls: 3 } }, enT, 'en')).toBeNull()
    expect(formatStreamEvent('tool.completed', { data: { name: 'run_command' } }, enT, 'en')).toBeNull()
  })

  it('tool.started shows what the call is doing; failures are visible', () => {
    const args = JSON.stringify({ command: ['go', 'test', './...'] })
    expect(formatStreamEvent('tool.started', { data: { tool: 'run_command', arguments: args, elapsed_s: 61 } }, ruT, 'ru'))
      .toBe('+1м 1с ⚙ run_command: go test ./...')
    expect(formatStreamEvent('tool.started', { data: { tool: 'read_file', arguments: JSON.stringify({ path: '/workspace/report.md' }) } }, enT, 'en'))
      .toBe('⚙ read_file: /workspace/report.md')
    expect(formatStreamEvent('tool.failed', { data: { tool: 'run_command', error: 'exit_code=1 build failed' } }, ruT, 'ru'))
      .toBe('⚙ run_command ✗ exit_code=1 build failed')
  })

  it('localizes silent-recovery markers for a stalled provider', () => {
    expect(formatStreamEvent('model.attempt', { data: { turn: 3, attempt: 2, reason: 'stream_timeout' } }, ruT, 'ru'))
      .toBe('Провайдер молчит до первого токена — повтор на новом соединении (попытка 2)')
    expect(formatStreamEvent('model.attempt', { data: { turn: 3, attempt: 2, reason: 'stream_timeout' } }, enT, 'en'))
      .toBe('Provider silent before the first token — retrying on a fresh connection (attempt 2)')

    expect(formatStreamEvent('model.attempt', { data: { turn: 3, attempt: 1, reason: 'stream_fallback' } }, ruT, 'ru'))
      .toBe('Стрим оборвался — повтор без потоковой передачи (попытка 1)')
    expect(formatStreamEvent('model.attempt', { data: { turn: 3, attempt: 1, reason: 'stream_fallback' } }, enT, 'en'))
      .toBe('Stream broke — retrying without streaming (attempt 1)')

    expect(formatStreamEvent('model.attempt', { data: { turn: 3, attempt: 4, reason: 'activity_retry' } }, ruT, 'ru'))
      .toBe('Повтор вызова модели (попытка 4)')
    expect(formatStreamEvent('model.attempt', { data: { turn: 3, attempt: 4, reason: 'activity_retry' } }, enT, 'en'))
      .toBe('Retrying the model call (attempt 4)')
  })

  it('returns null for unknown events', () => {
    expect(formatStreamEvent('mystery', { data: {} }, enT, 'en')).toBeNull()
  })

  it('formats HITL question events in both locales', () => {
    expect(formatStreamEvent('human.requested', { data: { question: 'Deploy to prod?\nExtra context' } }, ruT, 'ru'))
      .toBe('❓ Deploy to prod? Extra context')
    expect(formatStreamEvent('human.requested', { data: { question: 'x'.repeat(120) } }, enT, 'en'))
      .toBe(`❓ ${'x'.repeat(97)}…`)
    expect(formatStreamEvent('human.reasked', { data: { policy: 'escalate' } }, enT, 'en'))
      .toBe('↻ Question re-asked (escalate)')
    expect(formatStreamEvent('human.answered', { data: { response: 'yes, deploy' } }, ruT, 'ru'))
      .toBe('✓ Отвечено: yes, deploy')
    // JSON решения мандат-карточки показывается человекочитаемо, не сырым JSON.
    expect(
      formatStreamEvent(
        'human.answered',
        { data: { response: '{"decision":"grant_scoped_permission","granted_mandate_id":"mandate-req-1","mandate_status":"active"}' } },
        ruT,
        'ru',
      ),
    ).toBe('✓ Отвечено: Мандат выдан (активен) · mandate-req-1')
    expect(formatStreamEvent('human.cancelled', { data: {} }, enT, 'en'))
      .toBe('✗ Question cancelled')
    expect(formatStreamEvent('human.timed_out', { data: { timeout_policy: 'fallback' } }, ruT, 'ru'))
      .toBe('⏱ Время ожидания истекло')
    expect(formatStreamEvent('human.rejected', { data: {} }, enT, 'en'))
      .toBe('⚠ Question not deliverable')
  })
})

describe('normalizeRunStatus', () => {
  it('maps Temporal "canceled" onto the canonical "cancelled"', () => {
    expect(normalizeRunStatus('canceled')).toBe('cancelled')
    expect(normalizeRunStatus('cancelled')).toBe('cancelled')
    expect(normalizeRunStatus('completed')).toBe('completed')
    expect(normalizeRunStatus(undefined)).toBe('')
  })
})

describe('chatFragmentLine', () => {
  it('marks intermediate answers as fragment lines; short elapsed gets no prefix', () => {
    const line = chatFragmentLine(3, 'Checking the build status', ruT, 'ru')
    expect(line.fragment).toBe(true)
    expect(line.text).toBe('✎ Checking the build status')
  })

  it('prefixes long elapsed like the trace lines do', () => {
    expect(chatFragmentLine(61, 'Промежуточный вывод', ruT, 'ru').text).toBe('+1м 1с ✎ Промежуточный вывод')
  })

  it('caps the text beyond what the two-line CSS clamp will ever show', () => {
    const line = chatFragmentLine(undefined, 'x'.repeat(500), enT, 'en')
    expect(line.text).toBe(`✎ ${'x'.repeat(237)}…`)
    expect(line.fragment).toBe(true)
  })
})

describe('sendFileChip', () => {
  it('extracts path and name from a send_file start (the started event carries arguments)', () => {
    expect(sendFileChip({ tool: 'send_file', arguments: JSON.stringify({ path: '/workspace/27.1/oneslide/preview.png', note: 'x' }) }))
      .toEqual({ path: '/workspace/27.1/oneslide/preview.png', name: 'preview.png' })
  })

  it('returns null for other tools and unparseable shapes', () => {
    expect(sendFileChip({ tool: 'run_command', arguments: '{"path":"/x"}' })).toBeNull()
    expect(sendFileChip({ tool: 'send_file', arguments: '{broken' })).toBeNull()
    expect(sendFileChip({ tool: 'send_file', arguments: '{"note":"no path"}' })).toBeNull()
    expect(sendFileChip({})).toBeNull()
  })
})

// Quota queue: the run waits for a slot — the chat line must say so instead
// of claiming the run started.
describe('formatStreamEvent run.queued', () => {
  it('renders the queue state in the active locale', () => {
    const ruLine = formatStreamEvent('run.queued', { data: {} }, translator(ru) as any, 'ru')
    const enLine = formatStreamEvent('run.queued', { data: {} }, translator(en) as any, 'en')
    expect(ruLine).toContain('очереди')
    expect(enLine).toContain('Queued')
    expect(ruLine).not.toMatch(/run\.queued/)
  })
})

// Sidebar order: the conversation that spoke last floats up — recency is the
// last message, not the creation date.
describe('sortConversationsByActivity', () => {
  const conv = (id: string, created: string, last?: string) => ({
    id,
    createdAt: new Date(created),
    messages: last ? [{ timestamp: new Date(last) }] : [],
  })

  it('orders by the last message, not by creation', () => {
    const sorted = sortConversationsByActivity([
      conv('old-but-speaking', '2026-10-01T10:00:00Z', '2026-11-03T12:00:00Z'),
      conv('fresh-but-silent', '2026-11-03T11:00:00Z'),
      conv('quiet-yesterday', '2026-10-20T10:00:00Z', '2026-11-02T09:00:00Z'),
    ])
    // The old chat that spoke a minute ago leads; the chat created today but
    // never spoken in competes by creation (above yesterday's conversation).
    expect(sorted.map((c) => c.id)).toEqual(['old-but-speaking', 'fresh-but-silent', 'quiet-yesterday'])
  })

  it('an empty conversation competes by its creation time', () => {
    const sorted = sortConversationsByActivity([
      conv('empty-monday', '2026-11-03T08:00:00Z'),
      conv('empty-friday', '2026-10-31T08:00:00Z'),
    ])
    expect(sorted.map((c) => c.id)).toEqual(['empty-monday', 'empty-friday'])
  })
})

// Direct turns never publish through the kernel: their Presentation IR lives
// inline in the answer as a ```presentation fence. The renderer falls back to
// extracting it — the pin keeps the fence parser strict: only a terminated
// fence parses (a stream mid-write must not), and broken JSON renders nothing.
describe('presentationFromContent', () => {
  const ir = { id: 'p1', title: 'Plan', content: [{ id: 'c1', type: 'markdown' }] }

  it('parses a terminated presentation fence', () => {
    const content = `Ответ агента.\n\n\`\`\`presentation\n${JSON.stringify(ir)}\n\`\`\`\n\nХвост текста.`
    expect(presentationFromContent(content)).toEqual(ir)
  })

  it('ignores an unterminated fence (stream mid-write)', () => {
    const content = `Ответ агента.\n\n\`\`\`presentation\n${JSON.stringify(ir)}`
    expect(presentationFromContent(content)).toBeUndefined()
  })

  it('returns nothing on broken JSON inside the fence', () => {
    const content = '```presentation\n{not json}\n```'
    expect(presentationFromContent(content)).toBeUndefined()
  })

  it('ignores foreign fences', () => {
    const content = '```json\n{"id":"p1"}\n```'
    expect(presentationFromContent(content)).toBeUndefined()
  })
})

describe('planConversationHeal', () => {
  // A tab switched away mid-dispatch: the run + its conversation-task link
  // landed on the server, the restored copy has no bubble. The heal mounts
  // the missing bubble AFTER the turn's answer to the origin question — the
  // card reads after «запустил задачу», never between the question and the
  // answer. The DISPATCH_TASK card is retired (§12.5), so there is no card
  // to clear or to mount after.
  const transcript = [
    { id: 'q1', role: 'user' },
    { id: 'r1', role: 'assistant' },
  ]

  it('mounts the missing running run after the answer to the origin question', () => {
    const plan = planConversationHeal(transcript, [
      { task_id: 't1', run_id: 'run-1', status: 'active', origin_message_id: 'q1' },
    ])
    expect(plan.mount).toEqual([{ runId: 'run-1', afterMessageId: 'r1' }])
  })

  it('stacks a new card after the cards already mounted for the same turn', () => {
    const withCard = [
      { id: 'q1', role: 'user' },
      { id: 'r1', role: 'assistant' },
      { id: 'b1', role: 'assistant', runId: 'run-1' },
    ]
    const plan = planConversationHeal(withCard, [
      { task_id: 't2', run_id: 'run-2', status: 'active', origin_message_id: 'q1' },
    ])
    expect(plan.mount).toEqual([{ runId: 'run-2', afterMessageId: 'b1' }])
  })

  it('skips runs whose bubble already exists and terminal runs entirely', () => {
    const healed = [
      { id: 'q1', role: 'user' },
      { id: 'b1', role: 'assistant', runId: 'run-1' },
    ]
    const live = planConversationHeal(healed, [
      { task_id: 't1', run_id: 'run-1', status: 'active', origin_message_id: 'q1' },
    ])
    expect(live.mount).toEqual([])
    const done = planConversationHeal(transcript, [
      { task_id: 't1', run_id: 'run-1', status: 'completed', origin_message_id: 'q1' },
    ])
    expect(done.mount).toEqual([])
  })

  it('starting mounts too; unknown origins append at the end', () => {
    const starting = planConversationHeal(transcript, [
      { task_id: 't1', run_id: 'run-1', status: 'starting', origin_message_id: 'q1' },
    ])
    expect(starting.mount).toEqual([{ runId: 'run-1', afterMessageId: 'r1' }])
    const orphan = planConversationHeal(transcript, [
      { task_id: 't3', run_id: 'run-3', status: 'active' },
    ])
    expect(orphan.mount).toEqual([{ runId: 'run-3', afterMessageId: undefined }])
  })
})
