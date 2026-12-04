import { useEffect, useState, type CSSProperties } from 'react'
import { Button, InlineNotification, Tag } from '@carbon/react'
import { Renew } from '@carbon/icons-react'
import { workspaceApi, type UnifiedInboxRow, type MatrixInboxConversation } from './workspaceApi'
import { useT, useI18n } from './i18n'
import { INTAKE_PROJECT_ID } from './kernelApi'

function message(error: unknown) { return error instanceof Error ? error.message : 'Request failed' }

// Intake state machine statuses first, then the conversation-derived ones
// (active work, bare dialog, finished/failed/cancelled tasks).
const STATUS_ORDER = [
  'received', 'clarifying', 'classified', 'routed', 'answered', 'rejected', 'expired',
  'active', 'dialog', 'completed', 'failed', 'cancelled',
] as const

const STATUS_TAG: Record<string, 'blue' | 'green' | 'warm-gray' | 'red' | 'purple' | 'cool-gray'> = {
  received: 'blue',
  clarifying: 'purple',
  classified: 'blue',
  routed: 'green',
  answered: 'green',
  rejected: 'red',
  expired: 'warm-gray',
  active: 'blue',
  dialog: 'cool-gray',
  completed: 'green',
  failed: 'red',
  cancelled: 'warm-gray',
}

// The list pages in instead of rendering the whole wall of rows; the channel
// filter chips carry the full per-channel counters, so the scale stays visible.
const PAGE_SIZE = 50

/**
 * Unified inbox (Входящие): one feed over both inbound paths. The intake
 * pipeline rows (received → routed → answered) and the conversation path —
 * matrix threads and web chats that never land in workspace_inbound_message.
 * Every row answers: from which channel, from whom, what was requested and
 * what it produced. Matrix delivery diagnostics live collapsed at the bottom.
 */
export default function InboundMessages() {
  const t = useT()
  const { locale } = useI18n()
  const [rows, setRows] = useState<UnifiedInboxRow[]>([])
  const [matrixRows, setMatrixRows] = useState<MatrixInboxConversation[]>([])
  const [matrixError, setMatrixError] = useState('')
  const [retrying, setRetrying] = useState('')
  const [counts, setCounts] = useState<Record<string, number>>({})
  const [userNames, setUserNames] = useState<Record<string, string>>({})
  const [channel, setChannel] = useState('')
  const [status, setStatus] = useState('')
  const [limit, setLimit] = useState(PAGE_SIZE)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')

  const load = async (withChannel = channel, withStatus = status, withLimit = limit) => {
    setLoading(true)
    setError('')
    try {
      const data = await workspaceApi.listInbox({
        ...(withChannel ? { channel: withChannel } : {}),
        ...(withStatus ? { status: withStatus } : {}),
        limit: withLimit,
      })
      setRows(data.rows ?? [])
      setCounts(data.counts ?? {})
    } catch (e) {
      setError(message(e))
    } finally {
      setLoading(false)
    }
  }

  const loadMatrix = async (withLimit = limit) => {
    try {
      setMatrixRows(await workspaceApi.listMatrixInbox(withLimit))
    } catch (e) {
      setMatrixError(message(e))
    }
  }

  // Кнопка только ставит доставку в очередь. Фактический статус приходит из API.
  const retryDelivery = async (conversation: string, delivery: string) => {
    setRetrying(delivery)
    setMatrixError('')
    try {
      await workspaceApi.retryMatrixDelivery(conversation, delivery)
      await loadMatrix()
    } catch (e) {
      setMatrixError(message(e))
    } finally {
      setRetrying('')
    }
  }

  useEffect(() => { void load('', '', PAGE_SIZE) }, [])
  useEffect(() => { void loadMatrix(limit) }, [limit])
  // Sender logins → display names via the user directory (closed world); a
  // failure degrades to plain logins rather than breaking the inbox.
  useEffect(() => {
    void workspaceApi.listUsers()
      .then((data) => setUserNames(Object.fromEntries((data.users ?? []).map((u) => [u.id, u.name]))))
      .catch(() => setUserNames({}))
  }, [])

  const total = Object.values(counts).reduce((sum, n) => sum + n, 0)
  // Fixed channels first, the rest (mattermost, telegram, …) alphabetically.
  const channels = Object.keys(counts).sort((a, b) => {
    const rank = (c: string) => (c === 'matrix' ? 0 : c === 'webchat' ? 1 : 2)
    return rank(a) - rank(b) || a.localeCompare(b)
  })
  const remaining = total > 0 ? Math.max(total - rows.length, 0) : 0

  const selectChannel = (c: string) => {
    setChannel(c)
    setLimit(PAGE_SIZE)
    void load(c, status, PAGE_SIZE)
  }

  const selectStatus = (s: string) => {
    setStatus(s)
    setLimit(PAGE_SIZE)
    void load(channel, s, PAGE_SIZE)
  }

  const showMore = () => {
    const next = limit + PAGE_SIZE
    setLimit(next)
    void load(channel, status, next)
  }

  const time = (iso: string) => {
    try { return new Date(iso).toLocaleString(locale === 'ru' ? 'ru-RU' : 'en-GB', { day: '2-digit', month: '2-digit', hour: '2-digit', minute: '2-digit' }) } catch { return iso }
  }

  const statusLabel = (s: string) => t(`inbound.status_${s}`) !== `inbound.status_${s}` ? t(`inbound.status_${s}`) : s
  const classLabel = (c: string) => t(`inbound.class_${c}`) !== `inbound.class_${c}` ? t(`inbound.class_${c}`) : c
  const channelLabel = (c: string) => t(`inbound.channel_${c}`) !== `inbound.channel_${c}` ? t(`inbound.channel_${c}`) : c
  const ru = locale === 'ru'
  const deliveryStatuses: Record<string, string> = ru
    ? { pending: 'В очереди', processing: 'В обработке', delivered: 'Доставлено', failed: 'Ошибка', cancelled: 'Отменено' }
    : { pending: 'Queued', processing: 'Processing', delivered: 'Delivered', failed: 'Failed', cancelled: 'Cancelled' }

  const chipStyle = (active: boolean): CSSProperties => ({
    background: active ? 'var(--tm-teal)' : 'transparent',
    border: '1px solid var(--tm-border)',
    borderRadius: '999px',
    padding: '0.2rem 0.75rem',
    cursor: 'pointer',
    color: active ? '#FFFFFF' : 'var(--tm-text-2)',
    fontSize: '0.75rem',
  })

  const openRun = (project: string, run: string) => {
    const query = new URLSearchParams({ project, run })
    window.history.pushState(null, '', `/agents?${query}`)
    window.dispatchEvent(new PopStateEvent('popstate'))
  }

  return (
    <div className="tm-page" data-learn="page.inbound">
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start', gap: '1rem', flexWrap: 'wrap' }}>
        <div>
          <h2 style={{ marginTop: 0 }}>{t('inbound.title')}</h2>
          <p style={{ color: 'var(--tm-text-3)', maxWidth: '46rem', margin: 0 }}>
            {t('inbound.intro')}
          </p>
        </div>
        <Button size="sm" kind="secondary" renderIcon={Renew} onClick={() => {
          setMatrixError('')
          void load()
          void loadMatrix()
        }}>
          {t('action.refresh') ?? 'Refresh'}
        </Button>
      </div>

      {matrixError && <InlineNotification kind="error" title={t('common.error') ?? 'Error'} subtitle={matrixError} lowContrast />}

      <div style={{ display: 'flex', gap: '0.375rem', flexWrap: 'wrap', margin: '1rem 0 0.375rem' }}>
        <button type="button" data-active={channel === '' ? 'true' : 'false'} onClick={() => selectChannel('')} style={chipStyle(channel === '')}>
          {t('inbound.filter_all')}{total > 0 ? ` · ${total}` : ''}
        </button>
        {channels.map((c) => (
          <button key={c} type="button" onClick={() => selectChannel(c)} style={chipStyle(channel === c)}>
            {channelLabel(c)}{counts[c] ? ` · ${counts[c]}` : ''}
          </button>
        ))}
      </div>
      <div style={{ display: 'flex', gap: '0.375rem', flexWrap: 'wrap', margin: '0 0 1rem' }}>
        {STATUS_ORDER.map((s) => (
          <button key={s} type="button" onClick={() => selectStatus(s)} style={chipStyle(status === s)}>
            {statusLabel(s)}
          </button>
        ))}
      </div>

      {error && <InlineNotification kind="error" title={t('common.error') ?? 'Error'} subtitle={error} lowContrast style={{ marginBottom: '1rem' }} />}
      {loading && <p style={{ color: 'var(--tm-text-3)' }}>{t('common.loading') ?? 'Loading…'}</p>}
      {!loading && rows.length === 0 && !error && (
        <p style={{ color: 'var(--tm-text-3)' }}>{t('inbound.empty')}</p>
      )}

      <div style={{ display: 'flex', flexDirection: 'column', gap: '0.5rem' }}>
        {rows.map((row) => {
          const target = row.kind === 'intake' ? row.produced?.[0] : undefined
          const tasks = row.kind !== 'intake' ? (row.produced ?? []) : []
          return (
            <div key={row.id} style={{ border: '1px solid var(--tm-border)', borderRadius: '6px', padding: '0.6rem 0.85rem', display: 'flex', flexDirection: 'column', gap: '0.35rem' }}>
              <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', flexWrap: 'wrap' }}>
                <span style={{ color: 'var(--tm-text-3)', fontSize: '0.75rem', fontVariantNumeric: 'tabular-nums' }}>{time(row.created_at)}</span>
                <Tag size="sm" type="gray">{channelLabel(row.channel)}</Tag>
                <span style={{ fontSize: '0.8rem' }}>
                  {row.sender_user_id
                    ? <strong title={row.sender_raw || row.sender_user_id}>{userNames[row.sender_user_id] || row.sender_user_id}</strong>
                    : <span title={row.sender_raw} style={{ color: 'var(--tm-text-3)' }}>{row.sender_raw || '—'}</span>}
                </span>
                {row.classification && <Tag size="sm" type="cool-gray">{classLabel(row.classification)}</Tag>}
                <Tag size="sm" type={STATUS_TAG[row.status] ?? 'gray'}>{statusLabel(row.status)}</Tag>
                <span style={{ flex: 1 }} />
                {row.kind === 'thread' && row.room && row.thread_root && (
                  <a href={`https://matrix.to/#/${encodeURIComponent(row.room)}/${encodeURIComponent(row.thread_root)}`}
                    target="_blank" rel="noreferrer" style={{ fontSize: '0.75rem' }}>
                    {t('inbound.thread')} ↗
                  </a>
                )}
                {tasks.map((task, i) => task.run_id && task.project_id && (
                  <a key={task.task_id + i}
                    href={`/agents?project=${encodeURIComponent(task.project_id)}&run=${encodeURIComponent(task.run_id)}`}
                    onClick={(e) => { e.preventDefault(); openRun(task.project_id!, task.run_id!) }}
                    style={{ fontSize: '0.75rem' }}
                  >
                    {t('inbound.open_task')} →
                  </a>
                ))}
                {target?.run_id && target.project_id && (
                  <a
                    href={`/agents?project=${encodeURIComponent(target.project_id)}&run=${encodeURIComponent(target.run_id)}`}
                    onClick={(e) => { e.preventDefault(); openRun(target.project_id!, target.run_id!) }}
                    style={{ fontSize: '0.75rem' }}
                  >
                    {t('inbound.open_task')} →
                  </a>
                )}
                {row.intake_run_id && (
                  <a
                    href={`/agents?project=${INTAKE_PROJECT_ID}&run=${encodeURIComponent(row.intake_run_id)}`}
                    onClick={(e) => { e.preventDefault(); openRun(INTAKE_PROJECT_ID, row.intake_run_id!) }}
                    style={{ fontSize: '0.75rem', color: 'var(--tm-text-3)' }}
                  >
                    intake →
                  </a>
                )}
              </div>
              {row.retired ? (
                <div style={{ fontSize: '0.8rem', color: 'var(--tm-text-3)', fontStyle: 'italic' }}>
                  {t('inbound.retired')}
                </div>
              ) : row.body ? (
                <div style={{ fontSize: '0.85rem', whiteSpace: 'pre-wrap', wordBreak: 'break-word' }}>
                  {row.body.length > 500 ? row.body.slice(0, 500) + '…' : row.body}
                </div>
              ) : null}
              {(row.attachments?.length ?? 0) > 0 && (
                <div style={{ display: 'flex', gap: '0.25rem', flexWrap: 'wrap' }}>
                  {row.attachments!.map((path) => <Tag key={path} size="sm" type="outline">{path.split('/').pop()}</Tag>)}
                </div>
              )}
            </div>
          )
        })}
      </div>

      {!loading && remaining > 0 && (
        <div style={{ display: 'flex', justifyContent: 'center', marginTop: '0.75rem' }}>
          <Button size="sm" kind="secondary" onClick={showMore}>
            {t('inbound.show_more')} ({remaining})
          </Button>
        </div>
      )}

      {matrixRows.length > 0 && (
        <details style={{ marginTop: '2rem' }}>
          <summary style={{ cursor: 'pointer', color: 'var(--tm-text-3)', fontSize: '0.85rem' }}>
            {t('inbound.delivery')} · {matrixRows.length}
          </summary>
          <div style={{ marginTop: '0.5rem' }}>
            {matrixRows.map((row) => (
              <details key={row.conversation_id} style={{ borderBottom: '1px solid var(--tm-border)', padding: '0.5rem 0' }}>
                <summary style={{ cursor: 'pointer' }}>
                  {time(row.updated_at)} · {row.room_id}
                  {row.task_id && <> · {row.task_id}</>}
                </summary>
                <div style={{ display: 'flex', gap: '0.75rem', margin: '0.5rem 0' }}>
                  <a href={`https://matrix.to/#/${encodeURIComponent(row.room_id)}/${encodeURIComponent(row.root_event_id)}`}
                    target="_blank" rel="noreferrer">{t('inbound.thread')}</a>
                  {row.project_id && row.run_id && (
                    <a href={`/agents?${new URLSearchParams({ project: row.project_id, run: row.run_id })}`}>
                      {t('inbound.open_task') ?? 'Task run'}
                    </a>
                  )}
                </div>
                {row.deliveries.map((delivery) => (
                  <div key={delivery.id} style={{ display: 'flex', gap: '0.5rem', alignItems: 'center', flexWrap: 'wrap' }}>
                    <span>{delivery.kind === 'question' ? (ru ? 'Вопрос' : 'Question')
                      : delivery.kind === 'run_answer' ? (ru ? 'Итог' : 'Result') : (ru ? 'Ответ' : 'Reply')}</span>
                    <Tag size="sm" type={delivery.status === 'failed' ? 'red' : 'gray'}>{deliveryStatuses[delivery.status] ?? delivery.status}</Tag>
                    <span>{time(delivery.delivered_at ?? (delivery.status === 'failed' && delivery.last_error !== 'payload_expired'
                      ? delivery.next_attempt_at : null) ?? delivery.created_at)} · {ru ? 'Попыток' : 'Attempts'} {delivery.attempts}</span>
                    {delivery.last_error && <span role="status">{delivery.last_error === 'payload_expired'
                      ? (ru ? 'Срок хранения сообщения истёк.' : 'The message retention period has expired.')
                      : delivery.last_error}</span>}
                    {/* У старых вопросов без записи Outbox ручной повтор недоступен. */}
                    {delivery.status === 'failed' && (delivery.kind !== 'question' || delivery.id.startsWith('matrix-question-'))
                      && delivery.last_error !== 'payload_expired' && (
                      <Button size="sm" kind="ghost" disabled={retrying !== ''} onClick={() => void retryDelivery(row.conversation_id, delivery.id)}>
                        {ru ? 'Повторить доставку' : 'Retry delivery'}
                      </Button>
                    )}
                  </div>
                ))}
              </details>
            ))}
          </div>
        </details>
      )}
    </div>
  )
}
