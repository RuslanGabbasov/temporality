import { useCallback, useEffect, useState } from 'react'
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
import {
  cardStyle, linkStyle, mutedStyle, rowStyle,
  sectionHeadStyle, sectionIconStyle, subHeadStyle,
} from '../workday/styles'

// «Мой день» — the personal landing tab (docs/system-dashboard.md): the
// supervisor's brief plus the live fact sections (approvals with direct
// artifact links, runs, learning, month tiles). The Personal Work OS areas
// (workday/*) form the page: QuickAdd under ONE header (the brief's source
// label and «Обновить» are passed into WorkDay as `headerExtra`), the plan on
// the left, the context on the right — and the fact cards ride the right rail
// through WorkDay's `aside` slot (Согласования → Запуски → Метрики → Обучение),
// so the tab reads as ONE coherent two-column page. All lists render from the
// kernel-collected facts; only the narrative bullets are written by the model.

function navigate(path: string) {
  window.history.pushState(null, '', path)
  window.dispatchEvent(new PopStateEvent('popstate'))
}

const badgeStyle = (danger: boolean): React.CSSProperties => ({
  background: danger ? 'var(--tm-danger)' : 'var(--tm-raised)',
  color: danger ? 'var(--tm-white)' : 'var(--tm-text-2)',
  borderRadius: 999,
  fontSize: '0.68rem',
  fontWeight: 600,
  padding: '0.05rem 0.5rem',
})

/** Metric tiles are plain labelled numbers — no nested cards inside a card. */
const tileStyle: React.CSSProperties = {
  flex: 1,
  minWidth: '5.5rem',
  padding: '0.15rem 0',
}

function RunRow({ run, locale, showStatus }: { run: UserBriefRun; locale: string; showStatus?: boolean }) {
  const failed = run.status === 'failed'
  return (
    <div style={{ ...rowStyle, color: failed ? 'var(--tm-danger)' : 'var(--tm-text)' }}>
      <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
        <button
          type="button"
          style={{ ...linkStyle, color: failed ? 'var(--tm-danger)' : 'var(--tm-text)' }}
          onClick={() => navigate(`/agents?project=${encodeURIComponent(run.project ?? '')}&run=${encodeURIComponent(run.run_id)}`)}
          title={run.error ?? run.run_id}
        >
          {runLabel(run)}
        </button>
        {showStatus && <span style={{ marginLeft: '0.4rem', fontSize: '0.72rem', color: 'var(--tm-text-3)' }}>{run.status}</span>}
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

  const learning = brief?.learning
  const metrics = brief?.metrics
  const approvals = brief?.approvals ?? []
  const approvalCount = approvals.length
  const failedCount = brief?.failed?.length ?? 0

  // The brief's own line (source label + «Обновить») is folded into the
  // «Мой день» header instead of stacking a second heading on top of it.
  // The label carries meta weight (text-2), never the faintest tone.
  const headerExtra = (
    <>
      {brief && (
        <span style={{ fontSize: '0.72rem', color: 'var(--tm-text-2)' }}>
          {brief.source === 'model' ? t('myday.source_model') : t('myday.source_fallback')}
        </span>
      )}
      <button type="button" style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }} disabled={refreshing} onClick={() => void loadBrief(true)}>
        <Renew size={13} /> {refreshing || loading ? t('common.loading') : t('myday.refresh')}
      </button>
    </>
  )

  // The fact cards ride WorkDay's right rail (`aside`): approvals (≤3 with a
  // link to the full list), runs, the month tiles and learning — same
  // behaviour as before, one coherent page instead of a second grid below.
  const facts = (
    <div data-testid="myday-facts">
      <section style={cardStyle} data-testid="facts-approvals">
        <div style={sectionHeadStyle}>
          <CheckmarkOutline size={15} style={sectionIconStyle} />
          {t('myday.approvals')}
          {approvalCount > 0 && <span style={badgeStyle(false)}>{approvalCount}</span>}
        </div>
        {approvalCount === 0 && <div style={mutedStyle}>{t('myday.approvals_empty')}</div>}
        {approvals.slice(0, 3).map((a) => (
          <div key={a.review_id} data-testid="approval-row" style={{ ...rowStyle, alignItems: 'center' }}>
            <span style={{ overflow: 'hidden', minWidth: 0 }}>
              <button
                type="button"
                style={{ ...linkStyle, color: 'var(--tm-text)', fontSize: '0.84rem', textAlign: 'left' }}
                onClick={() => navigate(`/artifacts?id=${encodeURIComponent(a.artifact_id)}`)}
                title={t('myday.approvals_open_artifact')}
              >
                {a.artifact_title}
              </button>
              {/* Only who asked: the reviewer-mode marker («all») wrapped to a
                  line of its own and told the reader nothing actionable. */}
              {a.origin_user && (
                <span style={{ marginLeft: '0.45rem', fontSize: '0.72rem', color: 'var(--tm-text-3)' }}>
                  {a.origin_user}
                </span>
              )}
            </span>
            <span style={{ fontSize: '0.72rem', color: 'var(--tm-text-3)', flexShrink: 0 }}>{formatStamp(a.requested_at, locale)}</span>
          </div>
        ))}
        {/* The list caps at three rows; the overflow is one link, not a «+N». */}
        {approvalCount > 3 && (
          <button type="button" data-testid="approvals-all" style={{ ...linkStyle, marginTop: '0.35rem', display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }} onClick={() => navigate('/artifacts')}>
            {t('myday.approvals_all_n', { n: String(approvalCount) })} <ArrowRight size={13} />
          </button>
        )}
        <div>
          <button type="button" style={{ ...linkStyle, marginTop: '0.35rem', display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }} onClick={() => navigate('/artifacts')}>
            {t('myday.approvals_open')} <ArrowRight size={13} />
          </button>
        </div>
      </section>

      <section style={cardStyle} data-testid="facts-runs">
        <div style={sectionHeadStyle}>
          <Renew size={15} style={sectionIconStyle} />
          {t('myday.runs')}
        </div>
        <div style={{ ...subHeadStyle, display: 'flex', alignItems: 'center', gap: '0.35rem' }}>
          <InProgress size={14} />
          {t('myday.runs_running')} {(brief?.running?.length ?? 0) > 0 && <span style={badgeStyle(false)}>{brief!.running.length}</span>}
        </div>
        {(brief?.running?.length ?? 0) === 0 && <div style={mutedStyle}>{t('myday.runs_empty')}</div>}
        {(brief?.running ?? []).map((r) => <RunRow key={r.run_id} run={r} locale={locale} />)}

        {failedCount > 0 && (
          <>
            <div style={{ ...subHeadStyle, color: 'var(--tm-danger)', margin: '0.8rem 0 0.4rem', display: 'flex', alignItems: 'center', gap: '0.35rem' }}>
              <Warning size={14} />
              {t('myday.runs_failed')} <span style={badgeStyle(true)}>{failedCount}</span>
            </div>
            {brief!.failed.map((r) => <RunRow key={r.run_id} run={r} locale={locale} />)}
          </>
        )}

        <div style={{ ...subHeadStyle, margin: '0.8rem 0 0.4rem' }}>{t('myday.runs_recent')}</div>
        {(brief?.recent?.length ?? 0) === 0 && <div style={mutedStyle}>{t('myday.runs_empty')}</div>}
        {(brief?.recent ?? []).map((r) => <RunRow key={r.run_id} run={r} locale={locale} showStatus />)}
      </section>

      <section style={cardStyle} data-testid="facts-metrics">
        <div style={sectionHeadStyle}>
          <Calendar size={15} style={sectionIconStyle} />
          {t('myday.metrics', { month: metrics?.month ?? '' })}
        </div>
        {metrics ? (
          <div style={{ display: 'flex', gap: '0.8rem', flexWrap: 'wrap' }}>
            <div style={tileStyle}>
              <div style={{ fontSize: '1.05rem', fontWeight: 600, color: 'var(--tm-text)' }}>{metrics.runs}</div>
              <div style={{ fontSize: '0.72rem', color: 'var(--tm-text-3)' }}>{t('myday.tile_runs')}</div>
            </div>
            <div style={tileStyle}>
              <div style={{ fontSize: '1.05rem', fontWeight: 600, color: metrics.failed_runs > 0 ? 'var(--tm-danger)' : 'var(--tm-text)' }}>
                {metrics.runs > 0 ? `${Math.max(0, Math.round((100 * (metrics.runs - metrics.failed_runs)) / metrics.runs))}%` : '—'}
              </div>
              <div style={{ fontSize: '0.72rem', color: 'var(--tm-text-3)' }}>{t('myday.tile_success')}</div>
            </div>
            <div style={tileStyle}>
              <div style={{ fontSize: '1.05rem', fontWeight: 600, color: 'var(--tm-text)' }}>{formatTokens(metrics.tokens)}</div>
              <div style={{ fontSize: '0.72rem', color: 'var(--tm-text-3)' }}>{t('myday.tile_tokens')}</div>
            </div>
            <div style={tileStyle}>
              <div style={{ fontSize: '1.05rem', fontWeight: 600, color: 'var(--tm-text)' }}>{formatCost(metrics.cost_usd)}</div>
              <div style={{ fontSize: '0.72rem', color: 'var(--tm-text-3)' }}>{t('myday.tile_cost')}</div>
            </div>
          </div>
        ) : (
          <div style={mutedStyle}>{t('common.loading')}</div>
        )}
      </section>

      <section style={cardStyle} data-testid="facts-learning">
        <div style={sectionHeadStyle}>
          <Education size={15} style={sectionIconStyle} />
          {t('myday.learning')}
        </div>
        {learning?.active ? (
          <>
            <div style={{ fontSize: '0.84rem', color: 'var(--tm-text)' }}>
              {t('myday.learning_progress', { done: String(learning.done), total: String(learning.total) })}
            </div>
            <div style={{ ...meterTrackStyle, margin: '0.4rem 0' }}>
              <div style={{ ...meterFillStyle, width: `${learning.total > 0 ? Math.round((100 * learning.done) / learning.total) : 0}%` }} />
            </div>
            {learning.next_id && <div style={{ fontSize: '0.78rem', color: 'var(--tm-text-3)' }}>{t('myday.learning_next')}: {learning.next_id}</div>}
          </>
        ) : (
          <div style={mutedStyle}>{t('myday.learning_empty')}</div>
        )}
        <div>
          <button type="button" style={{ ...linkStyle, marginTop: '0.35rem', display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }} onClick={() => navigate('/learning')}>
            {t('myday.learning_open')} <ArrowRight size={13} />
          </button>
        </div>
      </section>
    </div>
  )

  return (
    <div>
      {error && (
        <div style={{ ...cardStyle, borderColor: 'var(--tm-danger)', color: 'var(--tm-danger)', fontSize: '0.82rem' }}>
          {t('myday.error')}: {error}
        </div>
      )}

      {/* The Personal Work OS areas (replacing the old todo board): the brief
          narrative bullets feed Фокус дня («passed in» — rendered on top of the
          focus items, exactly as the old summary card) and the fact cards take
          the right rail through `aside`. */}
      <WorkDay summary={brief?.summary} headerExtra={headerExtra} aside={facts} />
    </div>
  )
}

const meterTrackStyle: React.CSSProperties = { height: '6px', borderRadius: 999, background: 'var(--tm-raised)', overflow: 'hidden' }
const meterFillStyle: React.CSSProperties = { height: '100%', borderRadius: 999, background: 'var(--tm-teal, #4fbdba)' }
