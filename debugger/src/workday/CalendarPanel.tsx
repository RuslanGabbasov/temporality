import { useCallback, useEffect, useState } from 'react'
import { Add, CheckmarkOutline, Edit, Renew, Settings, TrashCan } from '@carbon/icons-react'
import {
  deleteWorkCalendar, syncWorkCalendar, updateWorkCalendar, whoami, workCalendars,
  type WorkspaceCalendar,
} from '../kernelApi'
import { useConfirm } from '../ConfirmDialog'
import { useT } from '../i18n'
import CalendarDialog from './CalendarDialog'
import { checkboxStyle, cardStyle, linkStyle, mutedStyle, sectionHeadStyle, sectionIconStyle } from './styles'

// Панель «Календарь» (ТЗ §8.5): a collapsible section in «Мой день» with the
// calendar connections — provider chip, enabled toggle, last sync + error
// (danger color), «Синхронизировать» (busy state), edit (the add/edit dialog
// prefilled) and delete with the shared confirm dialog. Mutations refetch the
// list and nudge the workday aggregate (the events feed the timeline).

const PROVIDER_LABEL_KEY: Record<string, string> = {
  caldav: 'workday.cal_provider_caldav',
  ews: 'workday.cal_provider_ews',
  ics: 'workday.cal_provider_ics',
}

/** «1 дек. 2026, 10:00» is Intl-noisy in tests and mixed locales — the row
 *  shows the compact UTC stamp the timeline already uses. */
function stampLabel(iso: string | null | undefined): string {
  return (iso ?? '').slice(0, 16).replace('T', ' ')
}

export default function CalendarPanel({ onChanged, bare = false }: { onChanged?: () => void; bare?: boolean }) {
  const t = useT()
  const { confirmDialog, dialog } = useConfirm()
  const [open, setOpen] = useState(bare)
  const [calendars, setCalendars] = useState<WorkspaceCalendar[]>([])
  const [loaded, setLoaded] = useState(false)
  const [error, setError] = useState('')
  const [busyId, setBusyId] = useState('')
  const [dialogCal, setDialogCal] = useState<{ cal: WorkspaceCalendar | null } | null>(null)
  // Calendar POST/PATCH/DELETE/sync are writer-level server-side; the test
  // connection probe stays reader-accessible. Rows render read-only below.
  const [identity, setIdentity] = useState<{ role: string } | null>(null)
  useEffect(() => { void whoami().then(setIdentity).catch(() => setIdentity(null)) }, [])
  const canWrite = identity !== null && ['writer', 'operator', 'admin'].includes(identity.role ?? '')

  const load = useCallback(async () => {
    try {
      const page = await workCalendars()
      setCalendars(page.calendars ?? [])
      setError('')
      setLoaded(true)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
  }, [])

  // Lazy: only when the section is expanded (a collapsed panel stays silent).
  useEffect(() => {
    if (open && !loaded) void load()
  }, [open, loaded, load])

  const mergeRow = useCallback((id: string, patch: Partial<WorkspaceCalendar>) => {
    setCalendars((prev) => prev.map((row) => (row.id === id ? { ...row, ...patch } : row)))
  }, [])

  const toggleEnabled = useCallback(async (cal: WorkspaceCalendar) => {
    setBusyId(cal.id)
    try {
      const res = await updateWorkCalendar(cal.id, { enabled: !cal.enabled })
      mergeRow(cal.id, res.calendar ?? { enabled: !cal.enabled })
      onChanged?.()
    } catch {
      // The toggle snaps back — nothing changed server-side.
    } finally {
      setBusyId('')
    }
  }, [mergeRow, onChanged])

  const sync = useCallback(async (cal: WorkspaceCalendar) => {
    setBusyId(cal.id)
    try {
      const res = await syncWorkCalendar(cal.id)
      mergeRow(cal.id, res.calendar ?? {})
      onChanged?.()
    } catch {
      // Keep the last known sync state; the error surface is the row itself.
    } finally {
      setBusyId('')
    }
  }, [mergeRow, onChanged])

  const remove = useCallback(async (cal: WorkspaceCalendar) => {
    const ok = await confirmDialog({
      title: t('workday.cal_delete_confirm', { name: cal.name }),
      danger: true,
      confirmLabel: t('workday.cal_delete'),
    })
    if (!ok) return
    try {
      await deleteWorkCalendar(cal.id)
      await load()
      onChanged?.()
    } catch {
      // The row stays visible — a failed delete is not silent.
    }
  }, [confirmDialog, t, load, onChanged])

  const onDialogSaved = useCallback(() => {
    setDialogCal(null)
    void load()
    onChanged?.()
  }, [load, onChanged])

  const body = (
    <div data-testid="calendar-panel-body">
      {error && (
        <div style={{ ...mutedStyle, color: 'var(--tm-danger)' }}>
          {t('workday.error')}: {error}
        </div>
      )}
      {!error && loaded && calendars.length === 0 && (
        <div style={mutedStyle}>{t('workday.calendar_empty')}</div>
      )}
      {calendars.map((cal) => (
            <div
              key={cal.id}
              data-testid={`calendar-row-${cal.id}`}
              style={{ display: 'flex', alignItems: 'center', gap: '0.55rem', flexWrap: 'wrap', padding: '0.35rem 0', borderBottom: '1px solid var(--tm-border)', fontSize: '0.8rem' }}
            >
              <button
                type="button"
                data-testid={`calendar-toggle-enabled-${cal.id}`}
                title={t('workday.cal_enabled_hint')}
                onClick={() => void toggleEnabled(cal)}
                disabled={!canWrite}
                style={{ ...checkboxStyle(cal.enabled !== false), opacity: canWrite ? 1 : 0.5, cursor: canWrite ? 'pointer' : 'default' }}
              >
                {cal.enabled !== false && <CheckmarkOutline size={11} />}
              </button>
              <span data-testid={`calendar-provider-${cal.id}`} style={{ flexShrink: 0 }}>
                <span style={{ fontSize: '0.66rem', fontWeight: 600, border: '1px solid var(--tm-border)', borderRadius: 999, padding: '0.05rem 0.5rem', whiteSpace: 'nowrap' }}>
                  {t(PROVIDER_LABEL_KEY[cal.provider] ?? 'workday.cal_provider_caldav')}
                </span>
              </span>
              <span style={{ fontWeight: 600 }}>{cal.name}</span>
              <span style={mutedStyle} title={cal.url}>{cal.url}</span>
              <span style={{ flex: 1 }} />
              <span style={mutedStyle}>
                {t('workday.cal_last_sync')}: {cal.last_sync_at ? stampLabel(cal.last_sync_at) : t('workday.cal_last_sync_never')}
              </span>
              {cal.last_sync_error && (
                <span data-testid={`calendar-error-${cal.id}`} style={{ color: 'var(--tm-danger)', fontSize: '0.76rem' }} title={cal.last_sync_error}>
                  {cal.last_sync_error}
                </span>
              )}
              {canWrite && (
                <button
                  type="button"
                  data-testid={`calendar-sync-${cal.id}`}
                  disabled={busyId !== ''}
                  title={t('workday.cal_sync_hint')}
                  onClick={() => void sync(cal)}
                  style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}
                >
                  {busyId === cal.id ? <span className="spinner spinner-sm" /> : <Renew size={13} />}
                  {t('workday.cal_sync')}
                </button>
              )}
              {canWrite && (
                <button
                  type="button"
                  data-testid={`calendar-edit-${cal.id}`}
                  onClick={() => setDialogCal({ cal })}
                  style={{ ...linkStyle, color: 'var(--tm-text-2)', display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}
                >
                  <Edit size={13} />
                  {t('workday.cal_edit')}
                </button>
              )}
              {canWrite && (
                <button
                  type="button"
                  data-testid={`calendar-delete-${cal.id}`}
                  onClick={() => void remove(cal)}
                  style={{ ...linkStyle, color: 'var(--tm-danger)', display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}
                >
                  <TrashCan size={13} />
                  {t('workday.cal_delete')}
                </button>
              )}
            </div>
          ))}
          <div style={{ marginTop: '0.35rem' }}>
            {canWrite && (
              <button
                type="button"
                data-testid="calendar-add"
                onClick={() => setDialogCal({ cal: null })}
                style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}
              >
                <Add size={13} />
                {t('workday.calendar_add')}
              </button>
            )}
          </div>
        </div>
  )

  return (
    <section style={bare ? undefined : cardStyle} data-testid="calendar-panel">
      {!bare && (
        <div style={sectionHeadStyle}>
          <button
            type="button"
            data-testid="calendar-toggle"
            onClick={() => setOpen((prev) => !prev)}
            title={t('workday.calendar_open_hint')}
            style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.4rem', fontSize: '0.82rem', fontWeight: 600, textTransform: 'uppercase', letterSpacing: '0.04em', color: 'var(--tm-text-3)' }}
          >
            <Settings size={15} style={sectionIconStyle} />
            {t('workday.calendar_title')}
            <span aria-hidden="true">{open ? '▾' : '▸'}</span>
          </button>
        </div>
      )}
      {open && body}

      {dialogCal && (
        <CalendarDialog
          calendar={dialogCal.cal}
          onClose={() => setDialogCal(null)}
          onSaved={onDialogSaved}
        />
      )}
      {dialog}
    </section>
  )
}
