import { Hourglass } from '@carbon/icons-react'
import type { WorkTask } from '../kernelApi'
import { useI18n } from '../i18n'
import { BlockedChip, DelegatedChip, DelegationStatusChip, StatusChip } from './Chips'
import { cardStyle, emptyLineCardStyle, emptyLineLabelStyle, mutedStyle, sectionHeadStyle, sectionIconStyle } from './styles'

// Ожидания (ТЗ §3.4): work the user does not perform directly — delegated
// tasks, awaited answers/results, external blockers. Rows are the
// workday.expectations tasks: who / what / when / next event / blocker.
// With nothing to wait for the card collapses to ONE muted line.

export default function Expectations({ expectations }: { expectations: WorkTask[] }) {
  const { t, locale } = useI18n()

  if (expectations.length === 0) {
    return (
      <section style={emptyLineCardStyle} data-testid="expectations">
        <span style={emptyLineLabelStyle}>{t('workday.expectations_title')}</span>
        <span style={mutedStyle}>{t('workday.expectations_empty')}</span>
      </section>
    )
  }

  return (
    <section style={cardStyle} data-testid="expectations">
      <div style={sectionHeadStyle}>
        <Hourglass size={15} style={sectionIconStyle} />
        {t('workday.expectations_title')}
        <span style={{ color: 'var(--tm-text-2)', fontSize: '0.75rem' }}>{expectations.length}</span>
      </div>
      {expectations.map((task) => {
        const exp = task.expectation ?? {}
        const delegation = task.delegation
        return (
          <div key={task.id} style={{ padding: '0.35rem 0', borderBottom: '1px solid var(--tm-border)', fontSize: '0.82rem', color: 'var(--tm-text)' }}>
            <div style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', flexWrap: 'wrap' }}>
              <span style={{ fontWeight: 600 }}>{task.title}</span>
              <StatusChip status={task.status} />
              {delegation && <DelegatedChip />}
              {delegation?.kind === 'human' && <DelegationStatusChip status={delegation.status} />}
              {task.status === 'blocked' && <BlockedChip />}
            </div>
            <div style={{ display: 'grid', gridTemplateColumns: 'auto 1fr', gap: '0.15rem 0.6rem', marginTop: '0.25rem', color: 'var(--tm-text)' }}>
              <span style={mutedStyle}>{t('workday.expect_owner')}</span>
              <span>{task.owner_name || task.owner_id || '—'}</span>
              {!!exp.expected_result && (
                <>
                  <span style={mutedStyle}>{t('workday.expect_result')}</span>
                  <span>{exp.expected_result}</span>
                </>
              )}
              {!!exp.expected_at && (
                <>
                  <span style={mutedStyle}>{t('workday.expect_at')}</span>
                  <span>{new Date(exp.expected_at).toLocaleString(locale)}</span>
                </>
              )}
              {!!exp.next_event && (
                <>
                  <span style={mutedStyle}>{t('workday.expect_next')}</span>
                  <span>{exp.next_event}</span>
                </>
              )}
              {!!exp.blocker && (
                <>
                  <span style={mutedStyle}>{t('workday.expect_blocker')}</span>
                  <span style={{ color: 'var(--tm-danger)' }}>{exp.blocker}</span>
                </>
              )}
              {delegation && (
                <>
                  <span style={mutedStyle}>{t('workday.expect_delegation')}</span>
                  <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.35rem', flexWrap: 'wrap' }}>
                    <span>
                      {delegation.kind === 'agent'
                        ? t('workday.delegation_agent', {
                            target: delegation.agent_id || delegation.run_id || delegation.workspace_task_id || '—',
                          })
                        : t('workday.delegation_human', { target: delegation.name || delegation.user_id || '—' })}
                    </span>
                    {delegation.kind === 'human' && <DelegationStatusChip status={delegation.status} />}
                    {delegation.expected_result && <span style={mutedStyle}>{delegation.expected_result}</span>}
                  </span>
                </>
              )}
            </div>
          </div>
        )
      })}
    </section>
  )
}
