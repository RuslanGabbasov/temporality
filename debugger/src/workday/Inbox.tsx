import { useCallback, useEffect, useState } from 'react'
import { ChevronDown, ChevronRight, MessageQueue } from '@carbon/icons-react'
import { workInbox, type InboxItem, type WorkTask } from '../kernelApi'
import { useT } from '../i18n'
import { groupInboxItems } from './helpers'
import InboxItemCard from './InboxItemCard'
import { cardStyle, linkStyle, mutedStyle, sectionHeadStyle, sectionIconStyle } from './styles'
import { SkeletonLines } from '../Skeleton'

// Inbox (ТЗ §3.3): the single stream of supervisor proposals. Items with a
// group_key collapse into one collapsible group per key (one discussion —
// one batch of decisions); the rest are a flat list of open items.

export default function Inbox({ refreshSignal = 0, highlightItemID = '', onTaskCreated, onOpenTask }: {
  refreshSignal?: number
  /** Deep-link highlight (notification links) — scrolls the item into view. */
  highlightItemID?: string
  onTaskCreated?: (task: WorkTask) => void
  onOpenTask?: (taskID: string) => void
}) {
  const t = useT()
  const [items, setItems] = useState<InboxItem[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [openGroups, setOpenGroups] = useState<Record<string, boolean>>({})

  const load = useCallback(async () => {
    try {
      const page = await workInbox('open')
      setItems(page.items ?? [])
      setError('')
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setLoading(false)
    }
  }, [])

  useEffect(() => {
    setLoading(true)
    void load()
  }, [load, refreshSignal])

  const { groups, flat } = groupInboxItems(items)

  return (
    <section style={cardStyle}>
      <div style={sectionHeadStyle}>
        <MessageQueue size={15} style={sectionIconStyle} />
        {t('workday.inbox_title')}
        {items.length > 0 && <span style={{ color: 'var(--tm-text-2)', fontSize: '0.75rem' }}>{items.length}</span>}
        <span style={{ flex: 1 }} />
        <button type="button" onClick={() => void load()} style={{ ...linkStyle, color: 'var(--tm-text-3)' }}>
          {t('common.refresh')}
        </button>
      </div>

      {error && <div style={{ ...mutedStyle, color: 'var(--tm-danger)' }}>{t('common.error')}: {error}</div>}
      {loading && <SkeletonLines lines={3} />}

      {!loading && items.length === 0 && !error && <div style={mutedStyle}>{t('workday.inbox_empty')}</div>}

      {groups.map((group) => {
        const open = openGroups[group.key] ?? true
        return (
          <div key={group.key} style={{ marginBottom: '0.45rem' }}>
            <button
              type="button"
              onClick={() => setOpenGroups((prev) => ({ ...prev, [group.key]: !open }))}
              style={{ background: 'none', border: 'none', padding: '0.1rem 0', cursor: 'pointer', display: 'flex', alignItems: 'center', gap: '0.3rem', color: 'var(--tm-text-3)', fontSize: '0.7rem', textTransform: 'uppercase', letterSpacing: '0.04em', width: '100%' }}
            >
              {open ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
              {group.key}
              <span style={{ color: 'var(--tm-text-2)' }}>{group.items.length}</span>
            </button>
            {open && group.items.map((item) => (
              <InboxItemCard key={item.id} item={item} highlight={item.id === highlightItemID} onChanged={() => void load()} onTaskCreated={onTaskCreated} onOpenTask={onOpenTask} />
            ))}
          </div>
        )
      })}

      {flat.map((item) => (
        <InboxItemCard key={item.id} item={item} highlight={item.id === highlightItemID} onChanged={() => void load()} onTaskCreated={onTaskCreated} onOpenTask={onOpenTask} />
      ))}
    </section>
  )
}
