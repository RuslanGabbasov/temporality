/**
 * Среды исполнения (web-desktop-parity-v2 §9): «Мой компьютер» — управление
 * доступностью собственной Workstation из Web поверх существующего backend
 * API Execution Targets (тот же контракт /v1/desktop/execution-targets, что
 * у десктопа; отдельной серверной реализации нет).
 *
 * Состояния не смешиваются (§9.3): регистрация машины, её доступность,
 * соединение Desktop Connector и авторизация конкретного Run через Mandate —
 * разные вещи. Включение доступности НЕ выдаёт полномочий: каждая операция
 * агента требует отдельного Mandate.
 */

import { useCallback, useEffect, useState } from 'react'
import { Heading, InlineNotification, Tag, Tile, Toggle } from '@carbon/react'
import { useT } from './i18n'
import { authHeaders } from './api'

const KERNEL_API = '/kernel-api'

/** Цель реестра сред (desktopExecutionTarget /v1/desktop/execution-targets). */
interface ExecutionTarget {
  id: string
  name: string
  type: string
  adapter: string
  enabled: boolean
  node_id?: string
  registered_at: string
  updated_at: string
  revoked_at?: string
  connection_state: string
}

interface TargetDetail {
  target: ExecutionTarget
  last_seen_at?: string
}

function message(error: unknown) { return error instanceof Error ? error.message : 'Request failed' }

/** Машины пользователя в реестре (та же семантика выбора, что
 *  findWorkstationTarget: workstation с привязанным узлом). */
function workstationTargets(targets: ExecutionTarget[]): ExecutionTarget[] {
  return targets.filter((target) => target.type === 'workstation' && target.node_id !== undefined && target.node_id !== '')
}

function isRevoked(target: ExecutionTarget): boolean {
  return target.revoked_at !== undefined && target.revoked_at !== ''
}

function formatLastSeen(iso: string | undefined): string {
  if (iso === undefined || iso === '') return '—'
  const date = new Date(iso)
  return Number.isNaN(date.getTime()) ? iso : date.toLocaleString()
}

const CONNECTION_TONE: Record<string, 'green' | 'gray' | 'red' | 'warm-gray'> = {
  online: 'green',
  unavailable: 'warm-gray',
  revoked: 'red',
  disabled: 'gray',
  offline: 'gray',
}

export default function ExecutionTargets() {
  const t = useT()
  const [targets, setTargets] = useState<ExecutionTarget[] | undefined>(undefined)
  const [lastSeen, setLastSeen] = useState<Record<string, string>>({})
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  const load = useCallback(async () => {
    try {
      const response = await fetch(`${KERNEL_API}/v1/desktop/execution-targets`, { headers: { ...authHeaders() } })
      if (!response.ok) throw new Error(`${response.status} ${await response.text()}`)
      const data = (await response.json()) as { targets?: ExecutionTarget[] }
      const workstations = workstationTargets(data.targets ?? [])
      setTargets(workstations)
      // Последнее подключение живёт в карточке каждой среды (§9.3).
      const seen: Record<string, string> = {}
      for (const workstation of workstations) {
        const detailResponse = await fetch(
          `${KERNEL_API}/v1/desktop/execution-targets/${encodeURIComponent(workstation.id)}`,
          { headers: { ...authHeaders() } },
        )
        if (detailResponse.ok) {
          const detail = (await detailResponse.json()) as TargetDetail
          if (detail.last_seen_at !== undefined) seen[workstation.id] = detail.last_seen_at
        }
      }
      setLastSeen(seen)
      setError('')
    } catch (failure) {
      setError(message(failure))
    }
  }, [])

  useEffect(() => { void load() }, [load])

  // Доступность меняется ТОЛЬКО после подтверждения сервером (§9.3):
  // локальный переворот тумблера не считается успехом.
  const setAvailability = useCallback(async (target: ExecutionTarget, enable: boolean) => {
    setBusy(true)
    try {
      const response = await fetch(`${KERNEL_API}/v1/desktop/execution-targets/${encodeURIComponent(target.id)}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json', ...authHeaders() },
        body: JSON.stringify({ target_id: target.id, availability: enable ? 'enabled' : 'paused' }),
      })
      if (!response.ok) throw new Error(`${response.status} ${await response.text()}`)
      await load()
    } catch (failure) {
      setError(message(failure))
    } finally {
      setBusy(false)
    }
  }, [load])

  return (
    <div data-learn="page.execution-targets" style={{ padding: '1rem' }}>
      {error && (
        <InlineNotification
          kind="error"
          title={t('action.error') ?? 'Error'}
          subtitle={error}
          onClose={() => setError('')}
          lowContrast
          style={{ marginBottom: '1rem' }}
        />
      )}
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '0.5rem' }}>
        <Heading>{t('exec_targets.title') ?? 'Execution environments'}</Heading>
      </div>
      <p style={{ color: 'var(--tm-text-2)', fontSize: '0.85rem', marginBottom: '1rem' }}>
        {t('exec_targets.subtitle') ?? 'Your workstations and execution environments for agent tasks.'}
      </p>

      {targets === undefined && (
        <p style={{ color: 'var(--tm-text-3)' }}>{t('common.loading') ?? 'Loading…'}</p>
      )}

      {targets !== undefined && targets.length === 0 && (
        <Tile style={{ maxWidth: '640px', textAlign: 'center', padding: '2rem' }}>
          <p style={{ color: 'var(--tm-text-2)' }}>{t('exec_targets.missing') ?? 'No workstation is registered yet.'}</p>
          <p style={{ color: 'var(--tm-text-3)', fontSize: '0.8rem', marginTop: '0.5rem' }}>
            {t('exec_targets.missing_hint') ?? 'Install and open the Temporality desktop app on your computer — the machine registers itself and appears here.'}
          </p>
        </Tile>
      )}

      {targets?.map((target) => {
        const revoked = isRevoked(target)
        return (
          <Tile key={target.id} style={{ maxWidth: '640px', marginBottom: '1rem' }}>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
              <Heading style={{ fontSize: '1rem' }}>
                {t('exec_targets.my_computer') ?? 'My computer'} · {target.name}
              </Heading>
              <Tag type={CONNECTION_TONE[target.connection_state] ?? 'gray'} size="sm">
                {t(`exec_targets.state.${target.connection_state}`) ?? target.connection_state}
              </Tag>
            </div>
            <div style={{ display: 'flex', flexWrap: 'wrap', gap: '0.5rem', fontSize: '0.8rem', color: 'var(--tm-text-2)', margin: '0.75rem 0' }}>
              <Tag type="gray" size="sm">{target.type}</Tag>
              <code style={{ color: 'var(--tm-text-3)' }}>{target.id}</code>
              {/* Регистрация — отдельное состояние от доступности и связи (§9.3). */}
              <span>
                {t('exec_targets.registration') ?? 'Registration'}:{' '}
                {revoked ? t('exec_targets.state.revoked') ?? 'revoked' : t('exec_targets.state.active') ?? 'active'}
              </span>
            </div>

            <Toggle
              id={`workstation-availability-${target.id}`}
              labelText={t('exec_targets.availability') ?? 'Available for tasks'}
              labelA={t('common.off') ?? 'Off'}
              labelB={t('common.on') ?? 'On'}
              toggled={target.enabled && !revoked}
              disabled={busy}
              onToggle={(value: boolean) => void setAvailability(target, value)}
            />
            <p style={{ color: 'var(--tm-text-3)', fontSize: '0.75rem', marginTop: '0.5rem' }}>
              {t('exec_targets.availability_hint') ?? 'Availability does not grant permissions: every agent operation still requires its own mandate approval.'}
            </p>

            <div style={{ display: 'flex', flexWrap: 'wrap', gap: '0.75rem', fontSize: '0.8rem', color: 'var(--tm-text-2)', marginTop: '0.75rem' }}>
              <span>
                {t('exec_targets.last_seen') ?? 'Last connection'}: {formatLastSeen(lastSeen[target.id])}
              </span>
              <span>
                {t('exec_targets.updated') ?? 'State updated'}: {formatLastSeen(target.updated_at)}
              </span>
            </div>
            {target.connection_state !== 'online' && (
              <p style={{ color: 'var(--tm-warning, #e09b5a)', fontSize: '0.8rem', marginTop: '0.5rem' }}>
                {t('exec_targets.connector_hint') ?? 'The desktop connector is not online — agent tasks cannot reach this machine until the desktop app reconnects.'}
              </p>
            )}
          </Tile>
        )
      })}
    </div>
  )
}
