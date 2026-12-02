import { useCallback, useEffect, useState, type ReactNode } from 'react'
import { ChevronDown, ChevronRight, MessageQueue } from '@carbon/icons-react'
import { workInbox, type InboxItem, type WorkTask } from '../kernelApi'
import { useT } from '../i18n'
import { groupInboxItems } from './helpers'
import InboxItemCard from './InboxItemCard'
import { cardStyle, emptyLineCardStyle, emptyLineLabelStyle, linkStyle, mutedStyle, sectionHeadStyle, sectionIconStyle } from './styles'
import { SkeletonLines } from '../Skeleton'

// Inbox (ТЗ §3.3): the single stream of supervisor proposals. Items with a
// group_key collapse into one collapsible group per key (one discussion —
// one batch of decisions); the rest are a flat list of open items.
// A `split:` group (redesign §4.3) is ONE message the supervisor broke into
// several commitments: the header names the count and shows the original
// text once; every row below is one proposal.

const SPLIT_PREFIX = 'split:'

function GroupHeader({ title, count, open, onToggle, children }: {
  title: ReactNode
  count: number
  open: boolean
  onToggle: () => void
  children?: ReactNode
}) {
  return (
    <div>
      <button
        type="button"
        onClick={onToggle}
        aria-expanded={open}
        style={{ background: 'none', border: 'none', padding: '0.1rem 0', cursor: 'pointer', display: 'flex', alignItems: 'center', gap: '0.3rem', color: 'var(--tm-text-2)', fontSize: '0.76rem', textTransform: 'uppercase', letterSpacing: '0.04em', width: '100%', textAlign: 'left' }}
      >
        {open ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
        {title}
        <span style={{ color: 'var(--tm-text-2)', textTransform: 'none', letterSpacing: 0 }}>{count}</span>
      </button>
      {open && children}
    </div>
  )
}

/** The original message of a split group: one line, click to expand. */
function SplitOriginal({ text }: { text: string }) {
  const t = useT()
  const [expanded, setExpanded] = useState(false)
  return (
    <div style={{ margin: '0.15rem 0 0.1rem 1.1rem', fontSize: '0.78rem' }}>
      <div style={{ ...mutedStyle, marginBottom: '0.1rem', fontSize: '0.68rem', textTransform: 'uppercase', letterSpacing: '0.04em' }}>{t('workday.inbox_split_original')}</div>
      <div
        onClick={() => setExpanded((prev) => !prev)}
        style={{ ...mutedStyle, cursor: 'pointer', whiteSpace: expanded ? 'pre-wrap' : 'nowrap', overflow: expanded ? 'visible' : 'hidden', textOverflow: 'ellipsis' }}
        title={expanded ? undefined : text}
      >
        {text}
      </div>
    </div>
  )
}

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

  const renderItem = (item: InboxItem, hideText: boolean) => (
    <InboxItemCard key={item.id} item={item} hideText={hideText} highlight={item.id === highlightItemID} onChanged={() => void load()} onTaskCreated={onTaskCreated} onOpenTask={onOpenTask} />
  )

  return (
    <>
      {!loading && items.length === 0 && !error ? (
        // Cheap empty state: ONE compact line, no tall card, no icon.
        <section style={emptyLineCardStyle} data-testid="inbox-empty">
          <span style={emptyLineLabelStyle}>{t('workday.inbox_title')}</span>
          <span style={mutedStyle}>{t('workday.inbox_empty')}</span>
          <span style={{ flex: 1 }} />
          <button type="button" onClick={() => void load()} style={{ ...linkStyle, color: 'var(--tm-text-3)' }}>
            {t('common.refresh')}
          </button>
        </section>
      ) : (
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

          {groups.map((group) => {
            const open = openGroups[group.key] ?? true
            const isSplit = group.key.startsWith(SPLIT_PREFIX)
            const toggle = () => setOpenGroups((prev) => ({ ...prev, [group.key]: !open }))
            if (!isSplit) {
              return (
                <div key={group.key} style={{ marginBottom: '0.45rem' }}>
                  <GroupHeader title={group.key} count={group.items.length} open={open} onToggle={toggle} />
                  {open && group.items.map((item) => renderItem(item, false))}
                </div>
              )
            }
            // The root carries the original message; siblings repeat it only as
            // their intent link, so the header shows it once and the rows start
            // with their proposals.
            const root = group.items.find((item) => item.source_kind !== 'split') ?? group.items[0]
            const ordered = [root, ...group.items.filter((item) => item.id !== root.id)]
            return (
              <div key={group.key} data-testid="inbox-split" style={{ marginBottom: '0.45rem' }}>
                <GroupHeader title={t('workday.inbox_split_n', { n: String(group.items.length) })} count={group.items.length} open={open} onToggle={toggle} />
                {open && <SplitOriginal text={root.text} />}
                {open && ordered.map((item) => renderItem(item, true))}
              </div>
            )
          })}

          {flat.map((item) => renderItem(item, false))}
        </section>
      )}
    </>
  )
}
