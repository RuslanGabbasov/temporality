import { useCallback, useEffect, useRef, useState } from 'react'
import { Notification } from '@carbon/icons-react'
import { workNotifications, type WorkNotification } from '../kernelApi'
import { useI18n } from '../i18n'
import { Chip } from './Chips'
import { linkStyle, mutedStyle } from './styles'

// Уведомления (ТЗ §7.5): the derived 7-day feed behind a bell in the WorkDay
// header. The contract has no read-state server-side («без read-состояния;
// бейдж — количество»), so «unread» is derived from session-level seen ids —
// opening the dropdown marks the visible notifications seen.

function kindLabelKey(kind: string): string {
  return `workday.notif_kind_${kind}`
}

export default function NotificationsBell({ onOpenTask, onOpenItem }: {
  onOpenTask?: (taskID: string) => void
  onOpenItem?: (itemID: string) => void
}) {
  const { t, locale } = useI18n()
  const [items, setItems] = useState<WorkNotification[]>([])
  const [open, setOpen] = useState(false)
  const [seen, setSeen] = useState<Set<string>>(new Set())
  const wrapRef = useRef<HTMLDivElement | null>(null)

  useEffect(() => {
    let alive = true
    workNotifications()
      .then((page) => { if (alive) setItems(page.notifications ?? []) })
      .catch(() => {})
    return () => { alive = false }
  }, [])

  useEffect(() => {
    if (!open) return
    const onDocClick = (e: MouseEvent) => {
      if (wrapRef.current && !wrapRef.current.contains(e.target as Node)) setOpen(false)
    }
    document.addEventListener('click', onDocClick)
    return () => document.removeEventListener('click', onDocClick)
  }, [open])

  const unread = items.filter((n) => !seen.has(n.id))

  const toggle = useCallback(() => {
    setOpen((prev) => {
      const next = !prev
      // Opening the dropdown is «seen» for everything currently listed.
      if (next) setSeen(new Set(items.map((n) => n.id)))
      return next
    })
  }, [items])

  const openTarget = useCallback((n: WorkNotification) => {
    setOpen(false)
    if (n.task_id) onOpenTask?.(n.task_id)
    else if (n.item_id) onOpenItem?.(n.item_id)
  }, [onOpenTask, onOpenItem])

  return (
    <div ref={wrapRef} style={{ position: 'relative', display: 'inline-flex' }}>
      <button
        type="button"
        data-testid="notif-bell"
        aria-label={t('workday.notif_title')}
        title={t('workday.notif_title')}
        onClick={toggle}
        style={{ ...linkStyle, color: 'var(--tm-text-2)', position: 'relative', display: 'inline-flex', alignItems: 'center', padding: '0.15rem' }}
      >
        <Notification size={16} />
        {unread.length > 0 && (
          <span
            data-testid="notif-badge"
            style={{ position: 'absolute', top: -4, right: -6, background: 'var(--tm-danger)', color: 'var(--tm-white)', borderRadius: 999, fontSize: '0.6rem', fontWeight: 700, minWidth: '1rem', height: '1rem', display: 'inline-flex', alignItems: 'center', justifyContent: 'center', padding: '0 0.22rem' }}
          >
            {unread.length}
          </span>
        )}
      </button>

      {open && (
        <div data-testid="notif-list" style={{ position: 'absolute', top: 'calc(100% + 6px)', right: 0, zIndex: 40, width: '20rem', maxWidth: '80vw', maxHeight: '22rem', overflowY: 'auto', background: 'var(--tm-elevated)', border: '1px solid var(--tm-border)', borderRadius: 8, boxShadow: '0 8px 24px rgba(0,0,0,.3)', padding: '0.45rem 0.6rem' }}>
          <div style={{ ...mutedStyle, textTransform: 'uppercase', letterSpacing: '0.04em', marginBottom: '0.25rem' }}>{t('workday.notif_title')}</div>
          {items.length === 0 && <div style={mutedStyle}>{t('workday.notif_empty')}</div>}
          {items.map((n) => (
            <button
              key={n.id}
              type="button"
              data-testid="notif-row"
              onClick={() => openTarget(n)}
              style={{ display: 'block', width: '100%', textAlign: 'left', background: 'none', border: 'none', borderBottom: '1px solid var(--tm-border)', padding: '0.35rem 0', cursor: 'pointer', color: 'var(--tm-text)' }}
            >
              <div style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', flexWrap: 'wrap' }}>
                <Chip tone="muted">{t(kindLabelKey(n.kind))}</Chip>
                <span style={{ fontSize: '0.8rem', fontWeight: 600, flex: 1, minWidth: 0 }}>{n.title}</span>
                <span style={{ ...mutedStyle, flexShrink: 0 }}>{new Date(n.created_at).toLocaleString(locale)}</span>
              </div>
              {n.text && <div style={{ ...mutedStyle, marginTop: '0.1rem' }}>{n.text}</div>}
            </button>
          ))}
        </div>
      )}
    </div>
  )
}
