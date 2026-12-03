import { useEffect, useState } from 'react'
import { ListChecked } from '@carbon/icons-react'
import { workdayReview, type ReviewDigest, type ReviewNeedsConfirmation, type ReviewRow } from '../kernelApi'
import { browserTimeZone } from './timezones'
import { useT } from '../i18n'
import { reviewSection } from './helpers'
import AiBadge from './AiBadge'
import { Chip, StatusChip } from './Chips'
import { cardStyle, linkStyle, mutedStyle, sectionHeadStyle, sectionIconStyle, subHeadStyle } from './styles'
import { SkeletonLines } from '../Skeleton'

// Обзор дня (ТЗ §9.4, §7.3): the inline review panel — six fact sections with
// counts (Выполнено / Осталось / Перенести / Новые обязательства / Требуют
// подтверждения / Изменения) and the summary bullets on top. The lists are
// deterministic facts; the narrative summary is model-written, so it carries
// the AiBadge (§12.4).

const SECTIONS: { key: 'done' | 'remaining' | 'to_move' | 'new_commitments'; labelKey: string }[] = [
  { key: 'done', labelKey: 'workday.review_done' },
  { key: 'remaining', labelKey: 'workday.review_remaining' },
  { key: 'to_move', labelKey: 'workday.review_to_move' },
  { key: 'new_commitments', labelKey: 'workday.review_new' },
]

function ReviewRowItem({ row, onOpenTask }: { row: ReviewRow; onOpenTask?: (taskID: string) => void }) {
  return (
    <div style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', padding: '0.12rem 0', fontSize: '0.82rem', color: 'var(--tm-text)' }}>
      {row.task_id ? (
        <button type="button" onClick={() => onOpenTask?.(row.task_id)} style={{ ...linkStyle, color: 'var(--tm-text)', textAlign: 'left' }}>
          {row.title || row.task_id}
        </button>
      ) : (
        <span>{row.title}</span>
      )}
      {row.status && <StatusChip status={row.status} />}
      {row.reason && <span style={mutedStyle}>{row.reason}</span>}
    </div>
  )
}

export default function DayReview({ date, onOpenTask, onOpenItem }: {
  date: string
  onOpenTask?: (taskID: string) => void
  onOpenItem?: (itemID: string) => void
}) {
  const t = useT()
  const [digest, setDigest] = useState<ReviewDigest | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')

  useEffect(() => {
    let alive = true
    setLoading(true)
    workdayReview(date, browserTimeZone())
      .then((page) => {
        if (!alive) return
        setDigest(page)
        setError('')
      })
      .catch((e) => {
        if (!alive) return
        setError(e instanceof Error ? e.message : String(e))
      })
      .finally(() => { if (alive) setLoading(false) })
    return () => { alive = false }
  }, [date])

  return (
    <section data-testid="day-review" style={cardStyle}>
      <div style={sectionHeadStyle}>
        <ListChecked size={15} style={sectionIconStyle} />
        {t('workday.review_title')}
      </div>

      {error && <div style={{ ...mutedStyle, color: 'var(--tm-danger)' }}>{t('common.error')}: {error}</div>}
      {loading && !digest && <SkeletonLines lines={4} />}

      {digest && (
        <>
          {/* Model narrative on top — the only AI-written part (AiBadge). */}
          {(digest.summary ?? []).length > 0 && (
            <div data-testid="review-summary" style={{ marginBottom: '0.8rem' }}>
              {(digest.summary ?? []).map((line, i) => (
                <div key={i} style={{ padding: '0.12rem 0', fontSize: '0.84rem', color: 'var(--tm-text)' }}>
                  <AiBadge source="model">{line}</AiBadge>
                </div>
              ))}
            </div>
          )}
          {(digest.summary ?? []).length === 0 && <div style={{ ...mutedStyle, marginBottom: '0.8rem' }}>{t('workday.review_summary_empty')}</div>}

          {/* Only non-empty sections render — a zero-count section is noise.
              A section with a count but no rows keeps just its count badge. */}
          {SECTIONS.map(({ key, labelKey }) => {
            const section = reviewSection(digest[key])
            if (section.count === 0) return null
            return (
              <div key={key} data-testid={`review-section-${key}`} style={{ marginBottom: '0.55rem' }}>
                <div style={{ ...subHeadStyle, display: 'flex', alignItems: 'center', gap: '0.35rem' }}>
                  <ListChecked size={13} />
                  {t(labelKey)}
                  <Chip tone="muted">{String(section.count)}</Chip>
                </div>
                {section.items.map((row, i) => (
                  <ReviewRowItem key={row.task_id || i} row={row} onOpenTask={onOpenTask} />
                ))}
              </div>
            )
          })}

          {/* Требуют подтверждения — inbox items and reviews needing a decision. */}
          {(digest.needs_confirmation ?? []).length > 0 && (
            <div data-testid="review-section-needs_confirmation" style={{ marginBottom: '0.55rem' }}>
              <div style={{ ...subHeadStyle, display: 'flex', alignItems: 'center', gap: '0.35rem' }}>
                <ListChecked size={13} />
                {t('workday.review_confirm')}
                <Chip tone="muted">{String((digest.needs_confirmation ?? []).length)}</Chip>
              </div>
              {(digest.needs_confirmation ?? []).map((row: ReviewNeedsConfirmation) => (
                <div key={`${row.kind}-${row.id}`} style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', padding: '0.12rem 0', fontSize: '0.82rem', flexWrap: 'wrap', color: 'var(--tm-text)' }}>
                  <Chip tone="warn">{t(`workday.review_confirm_kind_${row.kind}`)}</Chip>
                  <button
                    type="button"
                    onClick={() => (row.kind === 'inbox' ? onOpenItem?.(row.id) : onOpenTask?.(row.id))}
                    style={{ ...linkStyle, color: 'var(--tm-text)', textAlign: 'left' }}
                  >
                    {row.title || row.id}
                  </button>
                  {row.text && <span style={mutedStyle}>{row.text}</span>}
                </div>
              ))}
            </div>
          )}

          {/* Изменения — deterministic change counts. */}
          {(digest.changed ?? []).some((row) => row.count > 0) && (
            <div data-testid="review-section-changed" style={{ marginBottom: '0.55rem' }}>
              <div style={{ ...subHeadStyle, display: 'flex', alignItems: 'center', gap: '0.35rem' }}>
                <ListChecked size={13} />
                {t('workday.review_changed')}
                <Chip tone="muted">{String((digest.changed ?? []).filter((row) => row.count > 0).length)}</Chip>
              </div>
              {(digest.changed ?? []).filter((row) => row.count > 0).map((row) => (
                <div key={row.kind} data-testid={`review-changed-${row.kind}`} style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', padding: '0.12rem 0', fontSize: '0.82rem', color: 'var(--tm-text)' }}>
                  <span>{row.kind}</span>
                  <Chip tone="teal">{String(row.count)}</Chip>
                </div>
              ))}
            </div>
          )}
        </>
      )}
    </section>
  )
}
