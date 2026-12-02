import { useCallback, useState, type ReactNode } from 'react'
import { Add, CheckmarkOutline } from '@carbon/icons-react'
import { createWorkInbox, createWorkTask, type InboxItem, type WorkTask } from '../kernelApi'
import { useT } from '../i18n'
import { inputStyle, linkStyle, mutedStyle } from './styles'

// QuickAdd (ТЗ §9.1): one line, no form page. Enter/«Добавить» sends the text
// to the inbox for the async supervisor proposal; «Создать как есть» creates
// a ready task directly — instant, no model in the loop. The header row's
// trailing slot carries the «Обзор дня» action and the notifications bell.

export default function QuickAdd({ onInboxAdded, onTaskCreated, trailing }: {
  onInboxAdded?: (item: InboxItem) => void
  onTaskCreated?: (task: WorkTask) => void
  trailing?: ReactNode
}) {
  const t = useT()
  const [text, setText] = useState('')
  const [busy, setBusy] = useState<'inbox' | 'task' | ''>('')

  const submit = useCallback(async (mode: 'inbox' | 'task') => {
    const value = text.trim()
    if (!value || busy) return
    setBusy(mode)
    try {
      if (mode === 'inbox') {
        const { item } = await createWorkInbox({ text: value })
        onInboxAdded?.(item)
      } else {
        const { task } = await createWorkTask({ title: value, status: 'ready' })
        onTaskCreated?.(task)
      }
      setText('')
    } catch {
      // The input keeps the text — a lost capture is the worst outcome.
    } finally {
      setBusy('')
    }
  }, [text, busy, onInboxAdded, onTaskCreated])

  return (
    <div style={{ display: 'flex', gap: '0.35rem', alignItems: 'center', marginBottom: '0.6rem' }}>
      <input
        value={text}
        onChange={(e) => setText(e.target.value)}
        onKeyDown={(e) => { if (e.key === 'Enter') void submit('inbox') }}
        placeholder={t('workday.quickadd_ph')}
        aria-label={t('workday.quickadd_ph')}
        style={{ ...inputStyle, flex: 1, minWidth: 0 }}
      />
      <button
        type="button"
        disabled={busy !== '' || !text.trim()}
        onClick={() => void submit('inbox')}
        style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}
      >
        {busy === 'inbox' ? <span className="spinner spinner-sm" /> : <Add size={14} />}
        {t('workday.quickadd_add')}
      </button>
      <button
        type="button"
        disabled={busy !== '' || !text.trim()}
        onClick={() => void submit('task')}
        title={t('workday.quickadd_direct_hint')}
        style={{ ...linkStyle, color: 'var(--tm-text-2)', display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}
      >
        <CheckmarkOutline size={13} />
        {t('workday.quickadd_direct')}
      </button>
      <span style={mutedStyle}>{t('workday.quickadd_hint')}</span>
      {trailing}
    </div>
  )
}
