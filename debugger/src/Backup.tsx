import { useCallback, useEffect, useState } from 'react'
import { Button, Heading, InlineNotification, NumberInput, Stack, Tag, TextInput, Tile, Toggle } from '@carbon/react'
import { Add, Renew } from '@carbon/icons-react'
import AppModal from './Modal'
import {
  ApiError,
  workspaceApi,
  type BackupFile,
  type BackupSchedule,
  type BackupSize,
  type BackupStatus,
  type BackupSummary,
} from './workspaceApi'
import { whoami } from './kernelApi'
import { useT } from './i18n'

function message(error: unknown) {
  return error instanceof Error ? error.message : 'Request failed'
}

// 502/503/504 and network refusals are the kernel-down story: the global
// «kernel is restarting» overlay explains them. A redundant inline "HTTP 503"
// here is just noise and reads like the backup itself broke, so these are not
// surfaced as the page's own error — real backup failures (4xx/5xx with a
// message) still are.
function isTransport(f: unknown): boolean {
  if (f instanceof ApiError) return f.status === 502 || f.status === 503 || f.status === 504
  return true // non-ApiError: fetch/network failure
}

// mm:ss (or h:mm:ss) for the elapsed / ETA readout — a backup that «takes till
// morning» needs a human-scale clock, not raw seconds.
function fmtDur(totalSeconds: number): string {
  const s = Math.max(0, Math.round(totalSeconds))
  const h = Math.floor(s / 3600)
  const m = Math.floor((s % 3600) / 60)
  const sec = s % 60
  const pad = (n: number) => String(n).padStart(2, '0')
  return h > 0 ? `${h}:${pad(m)}:${pad(sec)}` : `${m}:${pad(sec)}`
}

// Locale-neutral byte size (KiB/MiB/GiB) — the unit is not translated.
function fmtBytes(n: number): string {
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  let v = n
  let i = 0
  while (v >= 1024 && i < units.length - 1) { v /= 1024; i++ }
  return `${i === 0 ? Math.round(v) : v.toFixed(1)} ${units[i]}`
}

function ProgressBar({ percent }: { percent: number }) {
  return (
    <div style={{ height: '8px', background: 'var(--tm-border)', borderRadius: '4px', overflow: 'hidden' }}>
      <div style={{ height: '100%', width: `${Math.min(100, Math.max(0, percent))}%`, background: 'var(--tm-teal)', transition: 'width .35s ease' }} />
    </div>
  )
}

function stateTag(state: string, t: (k: string) => string) {
  const type = state === 'done' ? 'green' : state === 'failed' ? 'red' : 'blue'
  return <Tag size="sm" type={type as 'green' | 'red' | 'blue'}>{t(`backup.state_${state}`)}</Tag>
}

// The in-flight job — a backup (byte progress) or a restore (relation progress).
function ActivePanel({ job, t }: { job: BackupStatus; t: (k: string, vars?: Record<string, string>) => string }) {
  return (
    <Tile style={{ padding: '1rem' }}>
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'baseline', marginBottom: '0.5rem' }}>
        <div style={{ display: 'flex', gap: '0.5rem', alignItems: 'center' }}>
          {stateTag(job.state, t)}
          <span style={{ fontFamily: 'var(--mono, monospace)', fontSize: '0.8rem', color: 'var(--tm-text-2)' }}>{job.id}</span>
        </div>
        <span style={{ fontSize: '0.85rem', fontWeight: 600 }}>{job.percent}%</span>
      </div>
      <ProgressBar percent={job.percent} />
      <div style={{ display: 'flex', flexWrap: 'wrap', gap: '1rem', marginTop: '0.65rem', fontSize: '0.78rem', color: 'var(--tm-text-2)' }}>
        <span>{t('backup.written')}: {job.files_done} / {job.total_relations}{job.bytes_written > 0 ? ` · ${fmtBytes(job.bytes_written)}` : ''}</span>
        <span>{t('backup.elapsed')}: {fmtDur(job.elapsed_seconds)}</span>
        {job.eta_seconds ? <span>{t('backup.eta')}: {fmtDur(job.eta_seconds)}</span> : null}
      </div>
      {job.error ? <InlineNotification kind="error" title={t('backup.state_failed')} subtitle={job.error} lowContrast hideCloseButton style={{ marginTop: '0.75rem' }} /> : null}
    </Tile>
  )
}

function BackupRow({ file, onDownload, onRestore, t }: { file: BackupFile; onDownload: (id: string) => void; onRestore: (f: BackupFile) => void; t: (k: string) => string }) {
  return (
    <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', padding: '0.65rem 0.25rem', borderTop: '1px solid var(--tm-border)' }}>
      <div>
        <div style={{ fontFamily: 'var(--mono, monospace)', fontSize: '0.82rem' }}>{file.id}</div>
        <div style={{ fontSize: '0.75rem', color: 'var(--tm-text-3)' }}>{new Date(file.created_at).toLocaleString()} · {file.size_pretty}</div>
      </div>
      <div style={{ display: 'flex', gap: '0.35rem' }}>
        <Button size="sm" kind="ghost" onClick={() => onDownload(file.id)}>{t('backup.download')}</Button>
        <Button size="sm" kind="danger" onClick={() => onRestore(file)}>{t('backup.restore')}</Button>
      </div>
    </div>
  )
}

export default function Backup() {
  const t = useT()
  const [canAdmin, setCanAdmin] = useState(false)
  const [checked, setChecked] = useState(false)
  const [size, setSize] = useState<BackupSize | null>(null)
  const [summary, setSummary] = useState<BackupSummary | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  // Restore confirmation modal: the operator must type the backup id.
  const [restoreTarget, setRestoreTarget] = useState<BackupFile | null>(null)
  const [confirmText, setConfirmText] = useState('')

  // Auto-backup schedule.
  const [sched, setSched] = useState<BackupSchedule | null>(null)
  const [schedDraft, setSchedDraft] = useState({ enabled: false, time: '03:00', retention: '14' })
  const [schedBusy, setSchedBusy] = useState(false)
  const [schedSaved, setSchedSaved] = useState(false)

  // Real backup failures show inline; transport failures (kernel restarting)
  // are the overlay's story and must not paint a stale banner here.
  const report = useCallback((f: unknown) => {
    if (!isTransport(f)) setError(message(f))
  }, [])

  useEffect(() => {
    let alive = true
    void whoami().then((w) => {
      if (!alive) return
      setCanAdmin(w.role === 'admin')
      setChecked(true)
    }).catch(() => setChecked(true))
    return () => { alive = false }
  }, [])

  const loadSize = useCallback(async () => {
    try { setSize(await workspaceApi.backupSize()); setError('') } catch (f) { report(f) }
  }, [report])
  const loadList = useCallback(async () => {
    try { setSummary(await workspaceApi.backupList()); setError('') } catch (f) { report(f) }
  }, [report])
  const loadSchedule = useCallback(async () => {
    try {
      const s = await workspaceApi.getBackupSchedule()
      setSched(s)
      setSchedDraft({ enabled: s.enabled, time: s.time || '03:00', retention: String(s.retention) })
      setError('')
    } catch (f) { report(f) }
  }, [report])

  useEffect(() => {
    if (!canAdmin) return
    void loadSize()
    void loadList()
    void loadSchedule()
  }, [canAdmin, loadSize, loadList, loadSchedule])

  // Live progress: while a job runs, poll the summary at a short interval.
  const active = summary?.active ?? null
  useEffect(() => {
    if (!active) return
    const timer = window.setInterval(() => { void loadList() }, 700)
    return () => window.clearInterval(timer)
  }, [active, loadList])

  const run = async () => {
    setBusy(true)
    setError('')
    try {
      await workspaceApi.startBackup()
      await loadList()
    } catch (f) { report(f) }
    finally { setBusy(false) }
  }

  const doRestore = async () => {
    if (!restoreTarget) return
    setBusy(true)
    setError('')
    try {
      await workspaceApi.restoreBackup(restoreTarget.id, confirmText.trim())
      setRestoreTarget(null)
      setConfirmText('')
      await loadList()
    } catch (f) { report(f) }
    finally { setBusy(false) }
  }

  const saveSchedule = async () => {
    setSchedBusy(true)
    setSchedSaved(false)
    setError('')
    try {
      const s = await workspaceApi.setBackupSchedule({
        enabled: schedDraft.enabled,
        time: schedDraft.time.trim(),
        retention: Number(schedDraft.retention) || 14,
      })
      setSched(s)
      setSchedSaved(true)
    } catch (f) { report(f) }
    finally { setSchedBusy(false) }
  }

  const download = async (id: string) => {
    setError('')
    try {
      const blob = await workspaceApi.downloadBackup(id)
      const url = URL.createObjectURL(blob)
      const link = document.createElement('a')
      link.href = url
      link.download = `${id}.tar.gz`
      link.click()
      URL.revokeObjectURL(url)
    } catch (f) { report(f) }
  }

  if (checked && !canAdmin) {
    return (
      <div style={{ padding: '1rem' }}>
        <InlineNotification kind="error" title={t('backup.title')} subtitle={t('backup.no_permission')} lowContrast hideCloseButton />
      </div>
    )
  }

  const backups = summary?.backups ?? []

  return (
    <div data-learn="page.backup" style={{ padding: '1rem', maxWidth: '860px' }}>
      <Stack gap={4}>
        <div>
          <Heading style={{ fontSize: '1.35rem', marginBottom: '0.25rem' }}>{t('backup.title')}</Heading>
          <p style={{ color: 'var(--tm-text-3)', fontSize: '0.85rem', margin: 0 }}>{t('backup.subtitle')}</p>
        </div>

        {error ? <InlineNotification kind="error" title={t('backup.title')} subtitle={error} lowContrast hideCloseButton /> : null}

        {size && (
          <Tile style={{ padding: '1rem' }}>
            <div style={{ display: 'grid', gridTemplateColumns: 'repeat(3, minmax(0,1fr))', gap: '1rem' }}>
              <div>
                <div style={{ fontSize: '0.72rem', textTransform: 'uppercase', letterSpacing: '0.05em', color: 'var(--tm-text-3)' }}>{t('backup.size_database')}</div>
                <div style={{ fontSize: '1.25rem', fontWeight: 600 }}>{size.database_pretty}</div>
              </div>
              <div>
                <div style={{ fontSize: '0.72rem', textTransform: 'uppercase', letterSpacing: '0.05em', color: 'var(--tm-text-3)' }}>{t('backup.size_dump')}</div>
                <div style={{ fontSize: '1.25rem', fontWeight: 600 }}>{size.logical_pretty}</div>
              </div>
              <div>
                <div style={{ fontSize: '0.72rem', textTransform: 'uppercase', letterSpacing: '0.05em', color: 'var(--tm-text-3)' }}>{t('backup.size_relations')}</div>
                <div style={{ fontSize: '1.25rem', fontWeight: 600 }}>{size.relations}</div>
              </div>
            </div>
            <p style={{ fontSize: '0.72rem', color: 'var(--tm-text-3)', margin: '0.75rem 0 0' }}>{t('backup.size_hint')}</p>
            {size.top.length > 0 && (
              <div style={{ marginTop: '1rem' }}>
                <div style={{ fontSize: '0.72rem', textTransform: 'uppercase', letterSpacing: '0.05em', color: 'var(--tm-text-3)', marginBottom: '0.35rem' }}>{t('backup.top_tables')}</div>
                {size.top.map((r) => (
                  <div key={r.relation} style={{ display: 'flex', justifyContent: 'space-between', fontSize: '0.78rem', padding: '0.15rem 0', borderTop: '1px dashed var(--tm-border)' }}>
                    <span style={{ fontFamily: 'var(--mono, monospace)' }}>{r.relation}</span>
                    <span style={{ color: 'var(--tm-text-2)' }}>{r.pretty}</span>
                  </div>
                ))}
              </div>
            )}
          </Tile>
        )}

        <div style={{ display: 'flex', gap: '0.5rem', alignItems: 'center' }}>
          <Button renderIcon={Add} disabled={busy || !!active} onClick={() => void run()}>
            {active ? t('backup.running') : t('backup.run')}
          </Button>
          <Button kind="ghost" renderIcon={Renew} disabled={busy} onClick={() => { void loadSize(); void loadList(); void loadSchedule() }}>{t('backup.refresh')}</Button>
        </div>

        {active && <ActivePanel job={active} t={t} />}

        <div>
          <Heading style={{ fontSize: '1.05rem', marginBottom: '0.25rem' }}>{t('backup.backups')}</Heading>
          {backups.length === 0
            ? <p style={{ color: 'var(--tm-text-3)', fontSize: '0.82rem' }}>{t('backup.empty')}</p>
            : backups.map((f) => <BackupRow key={f.id} file={f} onDownload={(id) => void download(id)} onRestore={(b) => { setRestoreTarget(b); setConfirmText('') }} t={t} />)}
        </div>

        <Tile style={{ padding: '1rem' }}>
          <Heading style={{ fontSize: '1.05rem', marginBottom: '0.25rem' }}>{t('backup.schedule_title')}</Heading>
          <p style={{ color: 'var(--tm-text-3)', fontSize: '0.78rem', margin: '0 0 0.75rem' }}>{t('backup.schedule_hint')}</p>
          <Toggle
            id="backup-sched-enable"
            labelText={t('backup.schedule_enable')}
            toggled={schedDraft.enabled}
            onToggle={(v: boolean) => { setSchedSaved(false); setSchedDraft({ ...schedDraft, enabled: v }) }}
          />
          {schedDraft.enabled && (
            <div style={{ display: 'flex', gap: '1rem', alignItems: 'flex-end', margin: '0.75rem 0', flexWrap: 'wrap' }}>
              <div style={{ width: '160px' }}>
                <TextInput id="backup-sched-time" labelText={t('backup.schedule_time')} value={schedDraft.time} onChange={(e: React.ChangeEvent<HTMLInputElement>) => { setSchedSaved(false); setSchedDraft({ ...schedDraft, time: e.target.value }) }} placeholder="03:00" />
              </div>
              <div style={{ width: '160px' }}>
                <NumberInput id="backup-sched-keep" label={t('backup.schedule_retention')} value={Number(schedDraft.retention) || 14} min={1} onChange={(_e: unknown, data: { value?: number | string }) => { setSchedSaved(false); setSchedDraft({ ...schedDraft, retention: String(data.value ?? 14) }) }} />
              </div>
            </div>
          )}
          <div style={{ display: 'flex', gap: '0.5rem', alignItems: 'center' }}>
            <Button disabled={schedBusy} onClick={() => void saveSchedule()}>{t('backup.schedule_save')}</Button>
            {schedSaved && <Tag type="green" size="sm">{t('backup.schedule_saved')}</Tag>}
            {sched && !sched.enabled && <span style={{ fontSize: '0.75rem', color: 'var(--tm-text-3)' }}>{t('backup.schedule_off')}</span>}
          </div>
        </Tile>
      </Stack>

      {restoreTarget && (
        <AppModal onClose={() => { setRestoreTarget(null); setConfirmText('') }} panelStyle={{ width: '520px' }}>
          <Heading style={{ fontSize: '1.05rem', marginBottom: '0.75rem' }}>{t('backup.restore_title')}</Heading>
          <InlineNotification kind="warning" title={t('backup.restore_warning_title')} subtitle={t('backup.restore_warning')} lowContrast hideCloseButton />
          <p style={{ fontSize: '0.82rem', color: 'var(--tm-text-2)', margin: '0.75rem 0' }}>
            {t('backup.restore_confirm_hint', { id: restoreTarget.id })}
          </p>
          <TextInput
            id="restore-confirm"
            labelText={t('backup.restore_confirm_label')}
            value={confirmText}
            onChange={(e: React.ChangeEvent<HTMLInputElement>) => setConfirmText(e.target.value)}
            placeholder={restoreTarget.id}
          />
          <div style={{ display: 'flex', justifyContent: 'flex-end', gap: '0.5rem', marginTop: '1rem' }}>
            <Button kind="secondary" onClick={() => { setRestoreTarget(null); setConfirmText('') }}>{t('backup.cancel')}</Button>
            <Button kind="danger" disabled={confirmText.trim() !== restoreTarget.id || busy} onClick={() => void doRestore()}>{t('backup.restore_action')}</Button>
          </div>
        </AppModal>
      )}
    </div>
  )
}
