import { useCallback, useEffect, useMemo, useState } from 'react'
import {
  dashboardBrief,
  type UserBrief, type UserBriefRun,
} from '../kernelApi'
import { useI18n } from '../i18n'
import {
  formatCost, formatStamp, formatTokens,
  runLabel,
} from './gtd'
import WorkDay from '../workday/WorkDay'
import {
  ArrowRight, Calendar, CheckmarkOutline,
  Education, InProgress, Renew, Warning,
} from '@carbon/icons-react'

// «Мой день» — the personal landing tab (docs/system-dashboard.md): the
// supervisor's brief plus the live fact sections (approvals with direct
// artifact links, runs, learning, month tiles). The former TickTick-lite
// todo board is replaced by the Personal Work OS areas (workday/*): QuickAdd,
// Фокус дня (with the brief narrative bullets on top), План дня, Inbox,
// Ожидания and Задачи. All lists render from the kernel-collected facts;
// only the narrative bullets are written by the model.

function navigate(path: string) {
  window.history.pushState(null, '', path)
  window.dispatchEvent(new PopStateEvent('popstate'))
}

const cardStyle: React.CSSProperties = {
  border: '1px solid var(--tm-border)',
  borderRadius: '8px',
  padding: '0.9rem 1rem',
  marginBottom: '0.8rem',
  background: 'var(--tm-surface)',
}
const sectionTitleStyle: React.CSSProperties = {
  fontSize: '0.82rem',
  fontWeight: 600,
  textTransform: 'uppercase',
  letterSpacing: '0.04em',
  color: 'var(--tm-text-3)',
  marginBottom: '0.45rem',
}
const sectionHeadStyle: React.CSSProperties = {
  ...sectionTitleStyle,
  display: 'flex',
  alignItems: 'center',
  gap: '0.4rem',
}
const sectionIconStyle: React.CSSProperties = { color: 'var(--tm-teal, #4fbdba)', flexShrink: 0 }
const rowStyle: React.CSSProperties = {
  display: 'flex',
  justifyContent: 'space-between',
  alignItems: 'baseline',
  gap: '0.5rem',
  padding: '0.28rem 0',
  fontSize: '0.84rem',
}
const linkStyle: React.CSSProperties = {
  color: 'var(--tm-teal, #4fbdba)',
  cursor: 'pointer',
  background: 'none',
  border: 'none',
  padding: 0,
  fontSize: '0.78rem',
}
const badgeStyle = (danger: boolean): React.CSSProperties => ({
  background: danger ? 'var(--tm-danger)' : 'var(--tm-raised)',
  color: danger ? '#fff' : 'var(--tm-text-2)',
  borderRadius: 999,
  fontSize: '0.68rem',
  fontWeight: 600,
  padding: '0.05rem 0.5rem',
})
const tileStyle: React.CSSProperties = {
  flex: 1,
  minWidth: '5.5rem',
  border: '1px solid var(--tm-border)',
  borderRadius: 8,
  padding: '0.5rem 0.6rem',
  background: 'var(--tm-raised)',
}

function RunRow({ run, locale, showStatus }: { run: UserBriefRun; locale: string; showStatus?: boolean }) {
  const failed = run.status === 'failed'
  return (
    <div style={{ ...rowStyle, color: failed ? 'var(--tm-danger)' : undefined }}>
      <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
        <button
          type="button"
          style={{ ...linkStyle, color: failed ? 'var(--tm-danger)' : 'var(--tm-text)' }}
          onClick={() => navigate(`/agents?project=${encodeURIComponent(run.project ?? '')}&run=${encodeURIComponent(run.run_id)}`)}
          title={run.error ?? run.run_id}
        >
          {runLabel(run)}
        </button>
        {showStatus && <span style={{ marginLeft: '0.4rem', fontSize: '0.7rem', color: 'var(--tm-text-3)' }}>{run.status}</span>}
      </span>
      <span style={{ fontSize: '0.72rem', color: 'var(--tm-text-3)', flexShrink: 0 }}>{formatStamp(run.at, locale)}</span>
    </div>
  )
}

export default function PersonalBrief() {
  const { t, locale } = useI18n()
  const [brief, setBrief] = useState<UserBrief | null>(null)
  const [error, setError] = useState('')
  const [loading, setLoading] = useState(true)
  const [refreshing, setRefreshing] = useState(false)

  const loadBrief = useCallback(async (refresh?: boolean) => {
    if (refresh) setRefreshing(true)
    else setLoading(true)
    try {
      const page = await dashboardBrief(refresh)
      setBrief(page.brief)
      setError('')
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setLoading(false)
      setRefreshing(false)
    }
  }, [])

  useEffect(() => { void loadBrief() }, [loadBrief])

  const dayTitle = useMemo(() => {
    if (!brief?.day) return ''
    const d = new Date(brief.day + 'T00:00:00Z')
    return Number.isNaN(d.getTime()) ? brief.day : new Intl.DateTimeFormat(locale, { weekday: 'long', day: 'numeric', month: 'long' }).format(d)
  }, [brief?.day, locale])

  const learning = brief?.learning
  const metrics = brief?.metrics
  const approvalCount = brief?.approvals?.length ?? 0
  const failedCount = brief?.failed?.length ?? 0

  return (
    <div>
      <div style={{ display: 'flex', alignItems: 'baseline', gap: '0.6rem', marginBottom: '0.9rem', flexWrap: 'wrap' }}>
        {dayTitle && <span style={{ color: 'var(--tm-text-2)', fontSize: '0.95rem', textTransform: 'capitalize' }}>{dayTitle}</span>}
        {brief && (
          <span style={{ fontSize: '0.7rem', color: 'var(--tm-text-3)' }}>
            {brief.source === 'model' ? t('myday.source_model') : t('myday.source_fallback')}
          </span>
        )}
        <span style={{ flex: 1 }} />
        <button type="button" style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }} disabled={refreshing} onClick={() => void loadBrief(true)}>
          <Renew size={13} /> {refreshing || loading ? t('common.loading') : t('myday.refresh')}
        </button>
      </div>

      {error && (
        <div style={{ ...cardStyle, borderColor: 'var(--tm-danger)', color: 'var(--tm-danger)', fontSize: '0.82rem' }}>
          {t('myday.error')}: {error}
        </div>
      )}

      {/* The Personal Work OS areas (replacing the old todo board): the brief
          narrative bullets feed Фокус дня («passed in» — rendered on top of the
          focus items, exactly as the old summary card). */}
      <WorkDay summary={brief?.summary} />

      {/* The fact sections, rendering as today. */}
      <div style={{ display: 'grid', gridTemplateColumns: 'minmax(0, 2fr) minmax(300px, 1fr)', gap: '1rem', alignItems: 'start' }}>
        {/* Left column: what the brief points at. */}
        <div style={{ minWidth: 0 }}>
          <section style={cardStyle}>
            <div style={sectionHeadStyle}>
              <CheckmarkOutline size={15} style={sectionIconStyle} />
              {t('myday.approvals')}
              {approvalCount > 0 && <span style={badgeStyle(false)}>{approvalCount}</span>}
            </div>
            {approvalCount === 0 && <div style={{ color: 'var(--tm-text-3)', fontSize: '0.82rem' }}>{t('myday.approvals_empty')}</div>}
            {(brief?.approvals ?? []).slice(0, 6).map((a) => (
              <div key={a.review_id} style={{ ...rowStyle, alignItems: 'center' }}>
                <span style={{ overflow: 'hidden', minWidth: 0 }}>
                  <button
                    type="button"
                    style={{ ...linkStyle, color: 'var(--tm-text)', fontSize: '0.84rem' }}
                    onClick={() => navigate(`/artifacts?id=${encodeURIComponent(a.artifact_id)}`)}
                    title={t('myday.approvals_open_artifact')}
                  >
                    {a.artifact_title}
                  </button>
                  {(a.origin_user || a.mode) && (
                    <span style={{ marginLeft: '0.45rem', fontSize: '0.7rem', color: 'var(--tm-text-3)' }}>
                      {[a.origin_user, a.mode].filter(Boolean).join(' · ')}
                    </span>
                  )}
                </span>
                <span style={{ fontSize: '0.72rem', color: 'var(--tm-text-3)', flexShrink: 0 }}>{formatStamp(a.requested_at, locale)}</span>
              </div>
            ))}
            {approvalCount > 6 && <div style={{ fontSize: '0.74rem', color: 'var(--tm-text-3)' }}>+{approvalCount - 6}</div>}
            <button type="button" style={{ ...linkStyle, marginTop: '0.35rem', display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }} onClick={() => navigate('/artifacts')}>
              {t('myday.approvals_open')} <ArrowRight size={13} />
            </button>
          </section>

          <section style={cardStyle}>
            <div style={sectionHeadStyle}>
              <Renew size={15} style={sectionIconStyle} />
              {t('myday.runs')}
            </div>
            <div style={{ fontSize: '0.8rem', fontWeight: 600, color: 'var(--tm-text-2)', margin: '0.3rem 0 0.15rem', display: 'flex', alignItems: 'center', gap: '0.35rem' }}>
              <InProgress size={14} />
              {t('myday.runs_running')} {(brief?.running?.length ?? 0) > 0 && <span style={badgeStyle(false)}>{brief!.running.length}</span>}
            </div>
            {(brief?.running?.length ?? 0) === 0 && <div style={{ color: 'var(--tm-text-3)', fontSize: '0.8rem' }}>{t('myday.runs_empty')}</div>}
            {(brief?.running ?? []).map((r) => <RunRow key={r.run_id} run={r} locale={locale} />)}

            {failedCount > 0 && (
              <>
                <div style={{ fontSize: '0.8rem', fontWeight: 600, color: 'var(--tm-danger)', margin: '0.5rem 0 0.15rem', display: 'flex', alignItems: 'center', gap: '0.35rem' }}>
                  <Warning size={14} />
                  {t('myday.runs_failed')} <span style={badgeStyle(true)}>{failedCount}</span>
                </div>
                {brief!.failed.map((r) => <RunRow key={r.run_id} run={r} locale={locale} />)}
              </>
            )}

            <div style={{ fontSize: '0.8rem', fontWeight: 600, color: 'var(--tm-text-2)', margin: '0.5rem 0 0.15rem' }}>{t('myday.runs_recent')}</div>
            {(brief?.recent?.length ?? 0) === 0 && <div style={{ color: 'var(--tm-text-3)', fontSize: '0.8rem' }}>{t('myday.runs_empty')}</div>}
            {(brief?.recent ?? []).map((r) => <RunRow key={r.run_id} run={r} locale={locale} showStatus />)}
          </section>
        </div>

        {/* Right column: learning and spend. */}
        <div style={{ minWidth: 0 }}>
          <section style={cardStyle}>
            <div style={sectionHeadStyle}>
              <Education size={15} style={sectionIconStyle} />
              {t('myday.learning')}
            </div>
            {learning?.active ? (
              <>
                <div style={{ fontSize: '0.84rem' }}>
                  {t('myday.learning_progress', { done: String(learning.done), total: String(learning.total) })}
                </div>
                <div style={{ ...meterTrackStyle, margin: '0.4rem 0' }}>
                  <div style={{ ...meterFillStyle, width: `${learning.total > 0 ? Math.round((100 * learning.done) / learning.total) : 0}%` }} />
                </div>
                {learning.next_id && <div style={{ fontSize: '0.78rem', color: 'var(--tm-text-3)' }}>{t('myday.learning_next')}: {learning.next_id}</div>}
              </>
            ) : (
              <div style={{ color: 'var(--tm-text-3)', fontSize: '0.82rem' }}>{t('myday.learning_empty')}</div>
            )}
            <button type="button" style={{ ...linkStyle, marginTop: '0.35rem', display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }} onClick={() => navigate('/learning')}>
              {t('myday.learning_open')} <ArrowRight size={13} />
            </button>
          </section>

          <section style={cardStyle}>
            <div style={sectionHeadStyle}>
              <Calendar size={15} style={sectionIconStyle} />
              {t('myday.metrics', { month: metrics?.month ?? '' })}
            </div>
            {metrics ? (
              <div style={{ display: 'flex', gap: '0.5rem', flexWrap: 'wrap' }}>
                <div style={tileStyle}>
                  <div style={{ fontSize: '1.05rem', fontWeight: 600 }}>{metrics.runs}</div>
                  <div style={{ fontSize: '0.68rem', color: 'var(--tm-text-3)' }}>{t('myday.tile_runs')}</div>
                </div>
                <div style={tileStyle}>
                  <div style={{ fontSize: '1.05rem', fontWeight: 600, color: metrics.failed_runs > 0 ? 'var(--tm-danger)' : undefined }}>
                    {metrics.runs > 0 ? `${Math.max(0, Math.round((100 * (metrics.runs - metrics.failed_runs)) / metrics.runs))}%` : '—'}
                  </div>
                  <div style={{ fontSize: '0.68rem', color: 'var(--tm-text-3)' }}>{t('myday.tile_success')}</div>
                </div>
                <div style={tileStyle}>
                  <div style={{ fontSize: '1.05rem', fontWeight: 600 }}>{formatTokens(metrics.tokens)}</div>
                  <div style={{ fontSize: '0.68rem', color: 'var(--tm-text-3)' }}>{t('myday.tile_tokens')}</div>
                </div>
                <div style={tileStyle}>
                  <div style={{ fontSize: '1.05rem', fontWeight: 600 }}>{formatCost(metrics.cost_usd)}</div>
                  <div style={{ fontSize: '0.68rem', color: 'var(--tm-text-3)' }}>{t('myday.tile_cost')}</div>
                </div>
              </div>
            ) : (
              <div style={{ color: 'var(--tm-text-3)', fontSize: '0.82rem' }}>{t('common.loading')}</div>
            )}
          </section>
        </div>
      </div>
    </div>
  )
}

const meterTrackStyle: React.CSSProperties = { height: '6px', borderRadius: 999, background: 'var(--tm-raised)', overflow: 'hidden' }
const meterFillStyle: React.CSSProperties = { height: '100%', borderRadius: 999, background: 'var(--tm-teal, #4fbdba)' }
