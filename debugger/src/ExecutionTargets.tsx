/**
 * «Среды исполнения» (web-desktop-parity-v2 §9.3 «Следующий этап»): общий
 * реестр общих ресурсов — серверы/VM/контейнеры, работающие независимо от
 * личной машины пользователя. Видимость ресурса настраивается по оргструктуре
 * (привязка к оргединице: пустая — вся организация), доступность — отдельным
 * тумблером, подтверждаемым сервером.
 *
 * Личные машины (workstation) в общий реестр не входят: «Кто ещё его будет
 * видеть?» — они живут в секции «Мой компьютер» ниже. Состояния не смешиваются
 * (§9.3): регистрация среды, её доступность, соединение адаптера и авторизация
 * конкретного Run через Mandate — разные вещи. Включение доступности НЕ
 * выдаёт полномочий: каждая операция агента требует отдельного Mandate.
 *
 * Реализация поверх существующего backend API (тот же контракт
 * /v1/desktop/execution-targets, что у десктопа; ?scope=shared — общий
 * реестр). Привязка к оргединице — через общий binding endpoint
 * (docs/org-structure.md §39, admin-only).
 */

import { useCallback, useEffect, useState } from 'react'
import {
  Button,
  Column,
  Grid,
  Heading,
  InlineNotification,
  Select,
  SelectItem,
  Tag,
  TextInput,
  Tile,
  Toggle,
} from '@carbon/react'
import { Add } from '@carbon/icons-react'
import { useT } from './i18n'
import { authHeaders } from './api'
import { whoami, type Whoami } from './kernelApi'
import { workspaceApi, type Secret } from './workspaceApi'
import { useOrgUnits, OrgUnitSelect, OrgBadge } from './orgUnits'
import AppModal from './Modal'

const KERNEL_API = '/kernel-api'

/** Цель реестра сред (desktopExecutionTarget /v1/desktop/execution-targets). */
interface ExecutionTarget {
  id: string
  owner_id: string
  name: string
  type: string
  adapter: string
  trust_level: string
  org_unit_id?: string
  enabled: boolean
  node_id?: string
  registered_at: string
  updated_at: string
  revoked_at?: string
  connection_state: string
  workspaces_count: number
}

interface TargetDetail {
  target: ExecutionTarget
  last_seen_at?: string
}

/** Черновик регистрации общей среды (§3.1): для ssh — настройки подключения
 *  на базовой рабочей области (§2.2), секретов в них нет — только ссылка. */
interface CreateDraft {
  name: string
  type: string
  adapter: string
  trust_level: string
  org_unit_id: string
  ssh: { host: string; port: string; user: string; credential_ref: string; host_key_fingerprint: string }
}

function emptyDraft(): CreateDraft {
  return {
    name: '',
    type: 'server',
    adapter: 'ssh',
    trust_level: 'standard',
    org_unit_id: '',
    ssh: { host: '', port: '22', user: '', credential_ref: '', host_key_fingerprint: '' },
  }
}

function message(error: unknown) { return error instanceof Error ? error.message : 'Request failed' }

/** Машины пользователя (та же семантика выбора, что findWorkstationTarget:
 *  workstation с привязанным узлом) — секция «Мой компьютер». */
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

const TYPE_TONE: Record<string, 'blue' | 'cyan' | 'purple' | 'green'> = {
  server: 'blue',
  vm: 'cyan',
  container: 'purple',
  workstation: 'green',
}

export default function ExecutionTargets() {
  const t = useT()
  const org = useOrgUnits()
  const [me, setMe] = useState<Whoami | undefined>(undefined)
  const [shared, setShared] = useState<ExecutionTarget[] | undefined>(undefined)
  const [targets, setTargets] = useState<ExecutionTarget[] | undefined>(undefined)
  const [lastSeen, setLastSeen] = useState<Record<string, string>>({})
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [showCreate, setShowCreate] = useState(false)
  const [draft, setDraft] = useState<CreateDraft>(emptyDraft())
  const [secrets, setSecrets] = useState<Secret[]>([])

  const canWrite = ['writer', 'operator', 'admin'].includes(me?.role ?? '')

  const load = useCallback(async () => {
    try {
      const headers = { ...authHeaders() }
      // Общий реестр и личные машины — разные срезы (§9.3): общие ресурсы
      // живут без личной машины, workstation — только «своя» секция.
      const [sharedResponse, mineResponse] = await Promise.all([
        fetch(`${KERNEL_API}/v1/desktop/execution-targets?scope=shared`, { headers }),
        fetch(`${KERNEL_API}/v1/desktop/execution-targets`, { headers }),
      ])
      if (!sharedResponse.ok) throw new Error(`${sharedResponse.status} ${await sharedResponse.text()}`)
      if (!mineResponse.ok) throw new Error(`${mineResponse.status} ${await mineResponse.text()}`)
      const sharedData = (await sharedResponse.json()) as { targets?: ExecutionTarget[] }
      const mineData = (await mineResponse.json()) as { targets?: ExecutionTarget[] }
      setShared(sharedData.targets ?? [])
      const workstations = workstationTargets(mineData.targets ?? [])
      setTargets(workstations)
      // Последнее подключение живёт в карточке каждой среды (§9.3).
      const seen: Record<string, string> = {}
      for (const workstation of workstations) {
        const detailResponse = await fetch(
          `${KERNEL_API}/v1/desktop/execution-targets/${encodeURIComponent(workstation.id)}`,
          { headers },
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

  useEffect(() => {
    void load()
    void whoami().then(setMe).catch(() => setMe(undefined))
    void workspaceApi.listSecrets().then((data) => setSecrets(data.secrets ?? [])).catch(() => setSecrets([]))
  }, [load])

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

  // Видимость по оргструктуре (§39): привязка меняется через общий binding
  // endpoint и подтверждается сервером — локальная правка не считается успехом.
  const bindOrgUnit = useCallback(async (target: ExecutionTarget, orgUnitID: string) => {
    setBusy(true)
    try {
      await workspaceApi.setResourceBinding('execution_target', target.id, orgUnitID)
      await load()
    } catch (failure) {
      setError(message(failure))
    } finally {
      setBusy(false)
    }
  }, [load])

  const isOwn = (target: ExecutionTarget) =>
    me !== undefined && (target.owner_id === (me.user_id ?? '') || target.owner_id === me.subject)

  const submitCreate = async () => {
    const name = draft.name.trim()
    if (name === '') return
    const settings: Record<string, unknown> = {}
    if (draft.adapter === 'ssh') {
      const ssh = draft.ssh
      const host = ssh.host.trim()
      const credentialRef = ssh.credential_ref.trim()
      const fingerprint = ssh.host_key_fingerprint.trim()
      if (host === '' || credentialRef === '' || fingerprint === '') {
        setError(t('exec_targets.form.ssh_required') ?? 'SSH connection requires host, credential_ref and host_key_fingerprint (§15.1).')
        return
      }
      settings.host = host
      settings.credential_ref = credentialRef
      settings.host_key_fingerprint = fingerprint
      if (ssh.user.trim() !== '') settings.user = ssh.user.trim()
      const port = Number(ssh.port.trim())
      if (ssh.port.trim() !== '') settings.port = port
    }
    setBusy(true)
    try {
      const response = await fetch(`${KERNEL_API}/v1/desktop/execution-targets`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', ...authHeaders() },
        body: JSON.stringify({
          name,
          type: draft.type,
          adapter: draft.adapter,
          trust_level: draft.trust_level,
          ...(draft.org_unit_id !== '' ? { org_unit_id: draft.org_unit_id } : {}),
          ...(Object.keys(settings).length > 0 ? { settings } : {}),
        }),
      })
      if (!response.ok) throw new Error(`${response.status} ${await response.text()}`)
      setShowCreate(false)
      setDraft(emptyDraft())
      await load()
    } catch (failure) {
      setError(message(failure))
    } finally {
      setBusy(false)
    }
  }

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
        {canWrite && (
          <Button renderIcon={Add} onClick={() => { setDraft(emptyDraft()); setShowCreate(true) }}>
            {t('exec_targets.create') ?? 'Add environment'}
          </Button>
        )}
      </div>
      <p style={{ color: 'var(--tm-text-2)', fontSize: '0.85rem', marginBottom: '1rem' }}>
        {t('exec_targets.subtitle') ?? 'Shared servers, VMs and containers for agent tasks — they work independently of your computer.'}
      </p>

      {shared === undefined && (
        <p style={{ color: 'var(--tm-text-3)' }}>{t('common.loading') ?? 'Loading…'}</p>
      )}

      {shared !== undefined && shared.length === 0 && (
        <Tile style={{ textAlign: 'center', padding: '3rem', color: 'var(--tm-text-3)' }}>
          <p>{t('exec_targets.shared_missing') ?? 'No shared environments yet.'}</p>
          <p style={{ fontSize: '0.8rem', marginTop: '0.5rem' }}>
            {t('exec_targets.shared_missing_hint') ?? 'Add a server, VM or container — agents will be able to run tasks on it after you approve a mandate.'}
          </p>
        </Tile>
      )}

      <Grid>
        {shared?.map((target) => {
          const revoked = isRevoked(target)
          const own = isOwn(target)
          return (
            <Column key={target.id} sm={4} md={4} lg={4}>
              <Tile style={{ marginBottom: '0.75rem', opacity: target.enabled && !revoked ? 1 : 0.5, display: 'flex', flexDirection: 'column' }}>
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start' }}>
                  <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', flexWrap: 'wrap' }}>
                    <strong>{target.name}</strong>
                    <Tag type={TYPE_TONE[target.type] ?? 'gray'} size="sm">{target.type}</Tag>
                    <Tag type="gray" size="sm">{target.adapter}</Tag>
                    <Tag type={CONNECTION_TONE[target.connection_state] ?? 'gray'} size="sm">
                      {t(`exec_targets.state.${target.connection_state}`) ?? target.connection_state}
                    </Tag>
                  </div>
                </div>
                <div style={{ fontSize: '0.75rem', color: 'var(--tm-text-3)', marginTop: '0.35rem', display: 'flex', flexWrap: 'wrap', gap: '0.5rem' }}>
                  <code style={{ fontSize: '0.65rem' }}>{target.id}</code>
                  <span>
                    {t('exec_targets.workspaces') ?? 'Workspaces'}: {target.workspaces_count}
                  </span>
                  <span>
                    {t('exec_targets.trust') ?? 'Trust'}: {target.trust_level}
                  </span>
                  {!own && <span>{t('exec_targets.owner') ?? 'Owner'}: {target.owner_id}</span>}
                </div>
                <div style={{ display: 'flex', alignItems: 'center', gap: '0.25rem', flexWrap: 'wrap', marginTop: '0.3rem' }}>
                  <OrgBadge orgUnitID={target.org_unit_id} org={org} />
                </div>
                {org.isAdmin && (
                  <div style={{ marginTop: '0.5rem' }}>
                    <OrgUnitSelect
                      id={`target-org-${target.id}`}
                      size="sm"
                      label={t('exec_targets.visibility') ?? 'Visibility'}
                      value={target.org_unit_id ?? ''}
                      org={org}
                      disabled={busy}
                      onChange={(value: string) => void bindOrgUnit(target, value)}
                    />
                  </div>
                )}
                {revoked && (
                  <p style={{ color: 'var(--tm-warning, #e09b5a)', fontSize: '0.75rem', marginTop: '0.5rem' }}>
                    {t('exec_targets.revoked_hint') ?? 'Registration is revoked — reinstate it to make the environment available again.'}
                  </p>
                )}
                {/* Доступность — правый нижний угол мини-карточки: подальше от
                    остальных кнопок, чтобы не попасть случайно (как у триггеров). */}
                <div style={{ marginTop: '0.5rem', display: 'flex', justifyContent: 'flex-end' }}>
                  {own ? (
                    <Toggle
                      id={`target-availability-${target.id}`}
                      labelText=""
                      hideLabel
                      aria-label={t('exec_targets.availability') ?? 'Available for tasks'}
                      size="sm"
                      toggled={target.enabled && !revoked}
                      disabled={busy}
                      onToggle={(value: boolean) => void setAvailability(target, value)}
                    />
                  ) : (
                    <span style={{ fontSize: '0.75rem', color: 'var(--tm-text-3)' }}>
                      {target.enabled && !revoked
                        ? (t('exec_targets.available') ?? 'Available')
                        : (t('exec_targets.state.disabled') ?? 'disabled')}
                    </span>
                  )}
                </div>
              </Tile>
            </Column>
          )
        })}
      </Grid>

      {/* «Мой компьютер» — персональная машина, а не общий ресурс: вне
          общего реестра, со своими состояниями (§9.3). */}
      <div style={{ marginTop: '2rem' }}>
        <Heading style={{ fontSize: '1.1rem' }}>{t('exec_targets.my_computer') ?? 'My computer'}</Heading>
        <p style={{ color: 'var(--tm-text-3)', fontSize: '0.8rem', margin: '0.25rem 0 1rem' }}>
          {t('exec_targets.my_computer_hint') ?? 'Your personal machine — visible only to you, not a shared resource.'}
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
                <Heading style={{ fontSize: '1rem' }}>{target.name}</Heading>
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

      {/* Регистрация общей среды (§3.1): ssh-настройки идут на базовую
          рабочую область (§2.2); секреты вводятся один раз в разделе
          «Учётные данные», здесь — только ссылка (§9). */}
      {showCreate && (
        <AppModal onClose={() => setShowCreate(false)} panelStyle={{ width: '640px' }}>
          <Heading>{t('exec_targets.create') ?? 'Add environment'}</Heading>
          <div style={{ display: 'flex', flexDirection: 'column', gap: '0.5rem', marginTop: '1rem' }}>
            <TextInput
              id="target-create-name"
              labelText={t('exec_targets.form.name') ?? 'Name'}
              value={draft.name}
              onChange={(e: React.ChangeEvent<HTMLInputElement>) => setDraft({ ...draft, name: e.target.value })}
              placeholder="srv99"
            />
            <div style={{ display: 'flex', gap: '0.5rem', flexWrap: 'wrap' }}>
              <div style={{ flex: '1 1 140px', minWidth: 0 }}>
                <Select
                  id="target-create-type"
                  labelText={t('exec_targets.form.type') ?? 'Type'}
                  value={draft.type}
                  onChange={(e: React.ChangeEvent<HTMLSelectElement>) => setDraft({ ...draft, type: e.target.value })}
                >
                  <SelectItem value="server" text="server" />
                  <SelectItem value="vm" text="vm" />
                  <SelectItem value="container" text="container" />
                </Select>
              </div>
              <div style={{ flex: '1 1 140px', minWidth: 0 }}>
                <Select
                  id="target-create-adapter"
                  labelText={t('exec_targets.form.adapter') ?? 'Adapter'}
                  value={draft.adapter}
                  onChange={(e: React.ChangeEvent<HTMLSelectElement>) => setDraft({ ...draft, adapter: e.target.value })}
                >
                  <SelectItem value="ssh" text="ssh" />
                  <SelectItem value="windows" text="windows" />
                  <SelectItem value="desktop-connector" text="desktop-connector" />
                </Select>
              </div>
              <div style={{ flex: '1 1 140px', minWidth: 0 }}>
                <Select
                  id="target-create-trust"
                  labelText={t('exec_targets.form.trust') ?? 'Trust level'}
                  value={draft.trust_level}
                  onChange={(e: React.ChangeEvent<HTMLSelectElement>) => setDraft({ ...draft, trust_level: e.target.value })}
                >
                  <SelectItem value="standard" text={t('exec_targets.trust_standard') ?? 'standard'} />
                  <SelectItem value="trusted" text={t('exec_targets.trust_trusted') ?? 'trusted'} />
                  <SelectItem value="untrusted" text={t('exec_targets.trust_untrusted') ?? 'untrusted'} />
                </Select>
              </div>
            </div>
            {draft.adapter === 'ssh' && (
              <fieldset style={{ border: '1px solid var(--tm-border)', borderRadius: '4px', padding: '0.75rem', display: 'flex', flexDirection: 'column', gap: '0.5rem' }}>
                <legend style={{ fontSize: '0.875rem', fontWeight: 600, padding: '0 0.25rem' }}>
                  {t('exec_targets.form.ssh_settings') ?? 'SSH connection'}
                </legend>
                <div style={{ display: 'flex', gap: '0.5rem', flexWrap: 'wrap' }}>
                  <div style={{ flex: '2 1 200px', minWidth: 0 }}>
                    <TextInput
                      id="target-create-host"
                      labelText={t('exec_targets.form.host') ?? 'Host'}
                      value={draft.ssh.host}
                      onChange={(e: React.ChangeEvent<HTMLInputElement>) => setDraft({ ...draft, ssh: { ...draft.ssh, host: e.target.value } })}
                      placeholder="10.0.0.9"
                    />
                  </div>
                  <div style={{ flex: '1 1 80px', minWidth: 0 }}>
                    <TextInput
                      id="target-create-port"
                      labelText={t('exec_targets.form.port') ?? 'Port'}
                      value={draft.ssh.port}
                      onChange={(e: React.ChangeEvent<HTMLInputElement>) => setDraft({ ...draft, ssh: { ...draft.ssh, port: e.target.value } })}
                    />
                  </div>
                  <div style={{ flex: '1 1 120px', minWidth: 0 }}>
                    <TextInput
                      id="target-create-user"
                      labelText={t('exec_targets.form.user') ?? 'User'}
                      value={draft.ssh.user}
                      onChange={(e: React.ChangeEvent<HTMLInputElement>) => setDraft({ ...draft, ssh: { ...draft.ssh, user: e.target.value } })}
                      placeholder="deploy"
                    />
                  </div>
                </div>
                <TextInput
                  id="target-create-credential"
                  labelText={t('exec_targets.form.credential_ref') ?? 'Credential (reference)'}
                  value={draft.ssh.credential_ref}
                  onChange={(e: React.ChangeEvent<HTMLInputElement>) => setDraft({ ...draft, ssh: { ...draft.ssh, credential_ref: e.target.value } })}
                  placeholder="ssh-srv99"
                  list="exec-target-credentials"
                  helperText={t('exec_targets.form.credential_hint') ?? 'Name of the credential stored in the Credential Broker («Учётные данные»). Secret values are never stored here (§9).'}
                />
                <datalist id="exec-target-credentials">
                  {secrets.filter((secret) => secret.has_value).map((secret) => (
                    <option key={secret.id} value={secret.name} />
                  ))}
                </datalist>
                <TextInput
                  id="target-create-fingerprint"
                  labelText={t('exec_targets.form.host_key_fingerprint') ?? 'Host key fingerprint'}
                  value={draft.ssh.host_key_fingerprint}
                  onChange={(e: React.ChangeEvent<HTMLInputElement>) => setDraft({ ...draft, ssh: { ...draft.ssh, host_key_fingerprint: e.target.value } })}
                  placeholder="SHA256:…"
                  helperText={t('exec_targets.form.fingerprint_hint') ?? 'Pinned server key — the connection is refused without it (§15.1).'}
                />
                <p style={{ fontSize: '0.75rem', color: 'var(--tm-text-3)', margin: 0 }}>
                  {t('exec_targets.form.settings_note') ?? 'Connection settings live on the environment\'s base workspace (§2.2); no secrets here.'}
                </p>
              </fieldset>
            )}
            <OrgUnitSelect
              id="target-create-org"
              label={t('exec_targets.visibility') ?? 'Visibility'}
              value={draft.org_unit_id}
              org={org}
              disabled={!org.isAdmin}
              onChange={(value: string) => setDraft({ ...draft, org_unit_id: value })}
            />
            {!org.isAdmin && (
              <p style={{ fontSize: '0.75rem', color: 'var(--tm-text-3)', margin: 0 }}>
                {t('exec_targets.visibility_admin_hint') ?? 'Only an admin can bind a resource to an org unit — this one is visible to the whole organization.'}
              </p>
            )}
          </div>
          <div className="form-actions">
            <Button kind="secondary" onClick={() => setShowCreate(false)}>{t('action.cancel') ?? 'Cancel'}</Button>
            <Button onClick={() => void submitCreate()} disabled={busy}>{t('action.create') ?? 'Create'}</Button>
          </div>
        </AppModal>
      )}
    </div>
  )
}
