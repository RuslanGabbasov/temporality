import { useEffect, useRef, useState } from 'react'
import { Button } from '@carbon/react'
import { retryEmbeddings, buildSandbox, setupStatus, type ReadinessCheck } from './kernelApi'
import { useSandboxBuild, SandboxBuildProgress } from './useSandboxBuild'
import { useT } from './i18n'

// Tool readiness banner (docs/onboarding-readiness): unset configuration that
// silently degrades tools, surfaced before anyone wonders why a tool 'does
// not work'. Each not-configured check carries an optional machine-readable
// `action` from the kernel — the repair button next to the fix text, so a new
// admin repairs the installation right here instead of hunting through
// settings. Older kernels send no action: the banner then renders the fix
// text exactly as before.

const navigate = (path: string) => { window.history.pushState(null, '', path); window.dispatchEvent(new PopStateEvent('popstate')) }

interface Props {
  checks: ReadinessCheck[]
  /** Re-read /v1/setup/readiness into the caller's state — a repaired check
   *  disappears from the banner without a page reload. */
  onRepaired: () => Promise<void> | void
}

export default function ReadinessBanner({ checks, onRepaired }: Props) {
  const t = useT()
  const broken = checks.filter((check) => !check.configured)
  const [rechecking, setRechecking] = useState(false)
  const [recheckError, setRecheckError] = useState('')
  if (broken.length === 0) return null

  const recheck = async () => {
    setRechecking(true)
    setRecheckError('')
    try {
      await onRepaired()
    } catch (e) {
      setRecheckError(e instanceof Error ? e.message : String(e))
    } finally {
      setRechecking(false)
    }
  }

  return (
    <div style={{ border: '1px solid var(--tm-amber)', borderRadius: '6px', padding: '0.6rem 0.75rem', marginBottom: '1rem', fontSize: '0.78rem' }}>
      <div style={{ display: 'flex', alignItems: 'baseline', gap: '0.75rem', marginBottom: '0.35rem' }}>
        <span style={{ fontWeight: 600 }}>⚠ {t('dashboard.readiness_title')}</span>
        <Button
          kind="ghost"
          size="sm"
          disabled={rechecking}
          onClick={() => void recheck()}
          style={{ marginLeft: 'auto', minHeight: '1.5rem', paddingTop: 0, paddingBottom: 0 }}
        >
          {rechecking ? t('dashboard.readiness_rechecking') : t('dashboard.readiness_recheck')}
        </Button>
      </div>
      {recheckError && <div style={{ color: 'var(--tm-danger)', fontSize: '0.72rem', marginBottom: '0.3rem' }}>{recheckError}</div>}
      <div style={{ display: 'grid', gap: '0.45rem' }}>
        {broken.map((check) => (
          <ReadinessRow key={check.key} check={check} onRepaired={onRepaired} onRecheck={() => void recheck()} />
        ))}
      </div>
    </div>
  )
}

function ReadinessRow({ check, onRepaired, onRecheck }: { check: ReadinessCheck; onRepaired: () => void; onRecheck: () => void }) {
  const t = useT()
  return (
    <div>
      <strong>{check.key}</strong>
      <span style={{ color: 'var(--tm-text-3)' }}> — {t('dashboard.readiness_used_by')}: {(check.used_by ?? []).join(', ')}</span>
      {check.fix && <div style={{ color: 'var(--tm-text-3)', fontSize: '0.72rem' }}>→ {check.fix}</div>}
      {check.detail && <div style={{ color: 'var(--tm-text-3)', fontSize: '0.72rem', overflowWrap: 'anywhere' }}>{check.detail}</div>}
      <div style={{ marginTop: '0.35rem' }}>
        <ReadinessAction check={check} onRepaired={onRepaired} onRecheck={onRecheck} />
      </div>
    </div>
  )
}

function ReadinessAction({ check, onRepaired, onRecheck }: { check: ReadinessCheck; onRepaired: () => void; onRecheck: () => void }) {
  const t = useT()
  const action = check.action
  // The kernel names the action; without one the row stays a plain hint —
  // except journal_auth, whose detail line says the kernel re-resolves the
  // token every minute, so a re-check button is the honest action there.
  if (!action) {
    return check.key === 'journal_auth'
      ? <Button kind="tertiary" size="sm" onClick={onRecheck}>{t('dashboard.readiness_recheck')}</Button>
      : null
  }
  switch (action.type) {
    case 'build_sandbox':
      return <BuildSandboxFix onRepaired={onRepaired} />
    case 'retry_embeddings':
      return <RetryEmbeddingsFix onRepaired={onRepaired} />
    case 'navigate':
      return <Button kind="tertiary" size="sm" onClick={() => navigate(action.path)}>{t('dashboard.readiness_open_settings')}</Button>
    case 'recheck':
      return <Button kind="tertiary" size="sm" onClick={onRecheck}>{t('dashboard.readiness_recheck')}</Button>
    default:
      return null
  }
}

/** sandbox_image repair: runs the same build the onboarding wizard runs
 *  (kernel builds the embedded Dockerfile through the host Docker), shows the
 *  live progress, and re-reads readiness when the slot reports done. */
function BuildSandboxFix({ onRepaired }: { onRepaired: () => void }) {
  const t = useT()
  const buildTracker = useSandboxBuild()
  const [starting, setStarting] = useState(false)
  const [error, setError] = useState('')
  // KERNEL_SANDBOX_IMAGE pinned in the env: the build endpoint can only ever
  // answer 409 — render the hint instead of a button that is guaranteed to fail.
  const [pinned, setPinned] = useState<boolean | null>(null)
  useEffect(() => {
    let alive = true
    void setupStatus().then((s) => { if (alive) setPinned(Boolean(s.sandbox?.pinned_by_env)) }).catch(() => { if (alive) setPinned(false) })
    return () => { alive = false }
  }, [])
  // Fire the repair refresh exactly once per finished build — the tracker's
  // status object is replaced on every poll.
  const notified = useRef(false)
  useEffect(() => {
    if (buildTracker.status?.done && !notified.current) {
      notified.current = true
      onRepaired()
    }
  }, [buildTracker.status?.done, onRepaired])

  if (pinned) return <span style={{ color: 'var(--tm-text-3)', fontSize: '0.72rem' }}>{t('onboarding.sandbox_pinned_hint')}</span>
  if (buildTracker.status?.done) return <span style={{ color: 'var(--tm-teal)', fontSize: '0.72rem' }}>✓ {t('onboarding.sandbox_ready')}</span>

  const start = async () => {
    setError('')
    setStarting(true)
    try {
      // The POST answers 202 at once and the build itself outlives the
      // request — the status poll below is the source of truth (same
      // contract as the onboarding wizard).
      const post = buildSandbox()
      buildTracker.start(() => post)
      await post
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e)
      if (msg.includes('already running')) {
        // Another build already owns the slot (another tab, a rerun) —
        // attach the tracker to it instead of failing the click.
        buildTracker.start(async () => {})
      } else if (msg.startsWith('403')) {
        setError(t('dashboard.readiness_forbidden'))
      } else {
        setError(msg)
      }
    } finally {
      setStarting(false)
    }
  }

  return (
    <div>
      <Button kind="tertiary" size="sm" disabled={starting || buildTracker.busy} onClick={() => void start()}>
        {buildTracker.busy || starting ? t('onboarding.sandbox_building') : t('onboarding.sandbox_build')}
      </Button>
      {(buildTracker.busy || buildTracker.status?.failed) && <SandboxBuildProgress status={buildTracker.status} />}
      {error && <div style={{ color: 'var(--tm-danger)', fontSize: '0.72rem', marginTop: '0.25rem' }}>{error}</div>}
    </div>
  )
}

/** embeddings repair: skips the automatic backoff — the load itself may still
 *  take minutes (Hub download), so the button reports the restart and the
 *  dashboard's own 30s refresh flips the banner when the model lands. */
function RetryEmbeddingsFix({ onRepaired }: { onRepaired: () => void }) {
  const t = useT()
  const [phase, setPhase] = useState<'idle' | 'busy' | 'started' | 'ready'>('idle')
  const [error, setError] = useState('')

  const retry = async () => {
    setError('')
    setPhase('busy')
    try {
      const result = await retryEmbeddings()
      if (result.status?.ready) {
        setPhase('ready')
        onRepaired()
      } else {
        setPhase('started')
        setTimeout(onRepaired, 3000)
      }
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e)
      setError(msg.startsWith('403') ? t('dashboard.readiness_forbidden') : msg)
      setPhase('idle')
    }
  }

  if (phase === 'ready') return <span style={{ color: 'var(--tm-teal)', fontSize: '0.72rem' }}>✓ {t('dashboard.readiness_retry_ready')}</span>
  return (
    <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', flexWrap: 'wrap' }}>
      <Button kind="tertiary" size="sm" disabled={phase === 'busy'} onClick={() => void retry()}>
        {phase === 'busy' ? t('dashboard.readiness_retrying') : t('dashboard.readiness_retry_embeddings')}
      </Button>
      {phase === 'started' && <span style={{ color: 'var(--tm-text-3)', fontSize: '0.72rem' }}>{t('dashboard.readiness_retry_started')}</span>}
      {error && <span style={{ color: 'var(--tm-danger)', fontSize: '0.72rem' }}>{error}</span>}
    </div>
  )
}
