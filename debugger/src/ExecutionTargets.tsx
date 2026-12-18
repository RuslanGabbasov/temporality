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
import { Add, Edit } from '@carbon/icons-react'
import { useT } from './i18n'
import { authHeaders } from './api'
import { whoami, type Whoami } from './kernelApi'
import { workspaceApi, type Secret } from './workspaceApi'
import { useOrgUnits, OrgUnitSelect, OrgBadge } from './orgUnits'
import { useConfirm } from './ConfirmDialog'
import AppModal from './Modal'

const KERNEL_API = '/kernel-api'

/** Значение-маркер пункта «Создать новую учётную запись…» в селекте credential_ref. */
const CREATE_CREDENTIAL = '__create_credential__'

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
  workspaces?: ExecutionWorkspace[]
  last_seen_at?: string
}

/** Рабочая область среды (desktopExecutionWorkspace, §2.2). */
interface ExecutionWorkspace {
  id: string
  name: string
  kind: string
  root_path: string
  /** Метаданные подключения (§2.2): адрес/порт/пользователь/ссылка на
   *  учётные данные/отпечаток — НЕ секреты, значения живут в Credential
   *  Broker и через интерфейс не возвращаются (§9). */
  connection?: {
    host?: string
    port?: number
    user?: string
    credential_ref?: string
    host_key_fingerprint?: string
  }
}

/** Сессия адаптера (ExecutionSessionInfo, §15.3 GET /v1/desktop/sessions). */
interface ExecutionSession {
  id: string
  workspace_id?: string
  mandate_id?: string
  run_id?: string
  adapter?: string
  state: string
  opened_at: string
  last_active: string
  closed: boolean
  close_reason?: string
}

const SESSION_TONE: Record<string, 'green' | 'cyan' | 'gray' | 'red' | 'warm-gray'> = {
  connected: 'green',
  created: 'cyan',
  connecting: 'cyan',
  degraded: 'warm-gray',
  disconnected: 'gray',
  failed: 'red',
  revoked: 'red',
  unknown: 'gray',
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

/** Черновик рабочей области (§2.2): для ssh — настройки подключения. */
interface WorkspaceDraft {
  name: string
  kind: string
  root_path: string
  ssh: CreateDraft['ssh']
}

function emptyWorkspaceDraft(): WorkspaceDraft {
  return {
    name: '',
    kind: 'directory',
    root_path: '',
    ssh: { host: '', port: '22', user: '', credential_ref: '', host_key_fingerprint: '' },
  }
}

/** Поля ssh-подключения (§4.3): общие для формы создания среды и формы
 *  рабочей области. Только метаданные — секреты живут в Credential Broker (§9). */
function SshConnectionFields({ idPrefix, ssh, secrets, onChange }: {
  idPrefix: string
  ssh: CreateDraft['ssh']
  secrets: Secret[]
  onChange: (ssh: CreateDraft['ssh']) => void
}) {
  const t = useT()
  const [probing, setProbing] = useState(false)
  const [probeError, setProbeError] = useState<string | null>(null)
  const [createdSecrets, setCreatedSecrets] = useState<Secret[]>([])
  const [creatingCredential, setCreatingCredential] = useState(false)
  const [credentialDraft, setCredentialDraft] = useState({ name: '', description: '', value: '' })
  const [credentialError, setCredentialError] = useState<string | null>(null)
  const [savingCredential, setSavingCredential] = useState(false)
  const credentialOptions = [...secrets, ...createdSecrets].filter((secret) => secret.has_value)

  // Создание учётной записи на месте (как в десктопе): значение вводится один
  // раз и хранится в Credential Broker; в форме остаётся только ссылка.
  const submitCredential = async () => {
    const name = credentialDraft.name.trim()
    if (name === '' || credentialDraft.value === '') return
    setSavingCredential(true)
    setCredentialError(null)
    try {
      const created = await workspaceApi.createSecret({
        name,
        provider: 'builtin',
        description: credentialDraft.description.trim() || undefined,
        value: credentialDraft.value,
      })
      setCreatedSecrets((rows) => [...rows, created])
      onChange({ ...ssh, credential_ref: created.name })
      setCreatingCredential(false)
      setCredentialDraft({ name: '', description: '', value: '' })
    } catch (error) {
      setCredentialError(error instanceof Error ? error.message : String(error))
    } finally {
      setSavingCredential(false)
    }
  }
  // Отпечаток host key (§15.1): проба рукопожатия без аутентификации —
  // значение заполняет поле пиннинга, пиннинг остаётся обязательным.
  const fetchFingerprint = async () => {
    const host = ssh.host.trim()
    if (host === '') {
      setProbeError(t('exec_targets.form.host_required') ?? 'Host is required')
      return
    }
    setProbing(true)
    setProbeError(null)
    try {
      const response = await fetch(`${KERNEL_API}/v1/desktop/ssh/host-key`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', ...authHeaders() },
        body: JSON.stringify({ host, port: Number(ssh.port.trim()) || 22 }),
      })
      if (!response.ok) throw new Error(await response.text())
      const data = (await response.json()) as { fingerprint: string }
      onChange({ ...ssh, host_key_fingerprint: data.fingerprint })
    } catch (error) {
      setProbeError(error instanceof Error ? error.message : String(error))
    } finally {
      setProbing(false)
    }
  }
  return (
    <fieldset style={{ border: '1px solid var(--tm-border)', borderRadius: '4px', padding: '0.75rem', display: 'flex', flexDirection: 'column', gap: '0.5rem' }}>
      <legend style={{ fontSize: '0.875rem', fontWeight: 600, padding: '0 0.25rem' }}>
        {t('exec_targets.form.ssh_settings') ?? 'SSH connection'}
      </legend>
      <div style={{ display: 'flex', gap: '0.5rem', flexWrap: 'wrap' }}>
        <div style={{ flex: '2 1 200px', minWidth: 0 }}>
          <TextInput
            id={`${idPrefix}-host`}
            labelText={t('exec_targets.form.host') ?? 'Host'}
            value={ssh.host}
            onChange={(e: React.ChangeEvent<HTMLInputElement>) => onChange({ ...ssh, host: e.target.value })}
            placeholder="10.0.0.9"
          />
        </div>
        <div style={{ flex: '1 1 80px', minWidth: 0 }}>
          <TextInput
            id={`${idPrefix}-port`}
            labelText={t('exec_targets.form.port') ?? 'Port'}
            value={ssh.port}
            onChange={(e: React.ChangeEvent<HTMLInputElement>) => onChange({ ...ssh, port: e.target.value })}
          />
        </div>
        <div style={{ flex: '1 1 120px', minWidth: 0 }}>
          <TextInput
            id={`${idPrefix}-user`}
            labelText={t('exec_targets.form.user') ?? 'User'}
            value={ssh.user}
            onChange={(e: React.ChangeEvent<HTMLInputElement>) => onChange({ ...ssh, user: e.target.value })}
            placeholder="deploy"
          />
        </div>
      </div>
      <Select
        id={`${idPrefix}-credential`}
        labelText={t('exec_targets.form.credential_ref') ?? 'Credential (reference)'}
        value={ssh.credential_ref}
        onChange={(e: React.ChangeEvent<HTMLSelectElement>) => {
          const value = e.target.value
          if (value === CREATE_CREDENTIAL) {
            setCreatingCredential(true)
            return
          }
          onChange({ ...ssh, credential_ref: value })
        }}
        helperText={t('exec_targets.form.credential_hint') ?? 'Name of the credential stored in the Credential Broker («Credentials»). Secret values are never stored here.'}
      >
        <SelectItem value="" text={t('exec_targets.form.credential_select') ?? '— select a credential —'} />
        {credentialOptions.map((secret) => (
          <SelectItem key={secret.id} value={secret.name} text={secret.name} />
        ))}
        {ssh.credential_ref !== '' && !credentialOptions.some((secret) => secret.name === ssh.credential_ref) && (
          <SelectItem value={ssh.credential_ref} text={ssh.credential_ref} />
        )}
        <SelectItem value={CREATE_CREDENTIAL} text={t('exec_targets.form.credential_create') ?? 'Create a new credential…'} />
      </Select>
      <TextInput
        id={`${idPrefix}-fingerprint`}
        labelText={t('exec_targets.form.host_key_fingerprint') ?? 'Host key fingerprint'}
        value={ssh.host_key_fingerprint}
        onChange={(e: React.ChangeEvent<HTMLInputElement>) => onChange({ ...ssh, host_key_fingerprint: e.target.value })}
        placeholder="SHA256:…"
        helperText={t('exec_targets.form.fingerprint_hint') ?? 'Pinned server key — the connection is refused without it. The «Fetch fingerprint» button asks the server for its key.'}
      />
      <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', flexWrap: 'wrap' }}>
        <Button
          kind="tertiary"
          size="sm"
          disabled={probing || ssh.host.trim() === ''}
          onClick={() => void fetchFingerprint()}
        >
          {probing ? (t('exec_targets.form.fetching_fingerprint') ?? 'Fetching…') : (t('exec_targets.form.fetch_fingerprint') ?? 'Fetch fingerprint')}
        </Button>
        {probeError !== null && (
          <span style={{ fontSize: '0.75rem', color: 'var(--tm-danger, #f7768e)' }}>{probeError}</span>
        )}
      </div>
      <p style={{ fontSize: '0.75rem', color: 'var(--tm-text-3)', margin: 0 }}>
        {t('exec_targets.form.settings_note') ?? 'Connection settings live on the environment\'s base workspace; no secrets here.'}
      </p>
      {creatingCredential && (
        <AppModal onClose={() => { setCreatingCredential(false); setCredentialError(null) }} panelStyle={{ width: '480px' }}>
          <Heading>{t('exec_targets.form.credential_create') ?? 'Create a new credential'}</Heading>
          <div style={{ display: 'flex', flexDirection: 'column', gap: '0.75rem', marginTop: '0.75rem' }}>
            <TextInput
              id={`${idPrefix}-credential-name`}
              labelText={t('exec_targets.form.credential_name') ?? 'Name'}
              value={credentialDraft.name}
              onChange={(e: React.ChangeEvent<HTMLInputElement>) => setCredentialDraft({ ...credentialDraft, name: e.target.value })}
              placeholder="ssh-srv99"
            />
            <TextInput
              id={`${idPrefix}-credential-description`}
              labelText={t('exec_targets.form.credential_description') ?? 'Description'}
              value={credentialDraft.description}
              onChange={(e: React.ChangeEvent<HTMLInputElement>) => setCredentialDraft({ ...credentialDraft, description: e.target.value })}
            />
            <div>
              <label htmlFor={`${idPrefix}-credential-value`} style={{ fontSize: '0.75rem', color: 'var(--tm-text-2)' }}>
                {t('exec_targets.form.credential_value') ?? 'Value (key or password)'}
              </label>
              <textarea
                id={`${idPrefix}-credential-value`}
                value={credentialDraft.value}
                onChange={(e) => setCredentialDraft({ ...credentialDraft, value: e.target.value })}
                rows={4}
                autoComplete="off"
                spellCheck={false}
                style={{ width: '100%', fontFamily: 'monospace', fontSize: '0.8rem' }}
              />
              <p style={{ fontSize: '0.75rem', color: 'var(--tm-text-3)', margin: '0.25rem 0 0' }}>
                {t('exec_targets.form.credential_value_note') ?? 'The value is stored once and never displayed again. Paste a multi-line SSH private key as a whole.'}
              </p>
            </div>
            {credentialError !== null && (
              <InlineNotification kind="error" title={t('action.error') ?? 'Error'} subtitle={credentialError} lowContrast hideCloseButton />
            )}
            <div style={{ display: 'flex', gap: '0.5rem', justifyContent: 'flex-end' }}>
              <Button kind="secondary" size="sm" onClick={() => { setCreatingCredential(false); setCredentialError(null) }}>
                {t('action.cancel') ?? 'Cancel'}
              </Button>
              <Button
                kind="primary"
                size="sm"
                disabled={savingCredential || credentialDraft.name.trim() === '' || credentialDraft.value === ''}
                onClick={() => void submitCredential()}
              >
                {t('exec_targets.form.credential_create') ?? 'Create a new credential'}
              </Button>
            </div>
          </div>
        </AppModal>
      )}
    </fieldset>
  )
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
  const [detail, setDetail] = useState<ExecutionTarget | undefined>(undefined)
  const [detailSessions, setDetailSessions] = useState<ExecutionSession[] | undefined>(undefined)
  const [detailWorkspaces, setDetailWorkspaces] = useState<ExecutionWorkspace[]>([])
  // Подключение наследуется от базовой рабочей области (§2.2): если оно уже
  // настроено, форма не спрашивает хост/учётные данные/отпечаток повторно.
  const hasConfiguredConnection = detailWorkspaces.some((ws) => ws.connection?.host)
  const [editName, setEditName] = useState('')
  const [editTrust, setEditTrust] = useState('standard')
  // Форма конфигурации доступа: закрыта, добавление или редактирование —
  // постоянной формы нет («мешанина»), всё по кнопкам.
  const [wsForm, setWsForm] = useState<{ mode: 'closed' | 'add' | 'edit'; workspaceID: string; draft: WorkspaceDraft }>({
    mode: 'closed',
    workspaceID: '',
    draft: emptyWorkspaceDraft(),
  })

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

  // Карточка среды (§3.4): сессии (§15.3), рабочие области (владелец) и
  // редактирование имени/доверия. Сессии отдаются только владельцу/админу —
  // чужие просто не видны (§16.2), без обходных путей.
  const openDetail = useCallback(async (target: ExecutionTarget) => {
    setDetail(target)
    setEditName(target.name)
    setEditTrust(target.trust_level || 'standard')
    setDetailSessions(undefined)
    setDetailWorkspaces([])
    try {
      const headers = { ...authHeaders() }
      const [sessionsResponse, detailResponse] = await Promise.all([
        fetch(`${KERNEL_API}/v1/desktop/sessions?target_id=${encodeURIComponent(target.id)}`, { headers }),
        fetch(`${KERNEL_API}/v1/desktop/execution-targets/${encodeURIComponent(target.id)}`, { headers }),
      ])
      if (sessionsResponse.ok) {
        const data = (await sessionsResponse.json()) as { sessions?: ExecutionSession[] }
        setDetailSessions(data.sessions ?? [])
      } else {
        setDetailSessions([])
      }
      // Карточка с рабочими областями доступна владельцу; чужим — список строк.
      if (detailResponse.ok) {
        const data = (await detailResponse.json()) as TargetDetail
        setDetailWorkspaces(data.workspaces ?? [])
      }
    } catch {
      setDetailSessions([])
    }
  }, [])

  // Правка имени/доверия — тот же PATCH реестра, подтверждение сервером (§9.3).
  const saveDetail = useCallback(async () => {
    if (detail === undefined) return
    setBusy(true)
    try {
      const response = await fetch(`${KERNEL_API}/v1/desktop/execution-targets/${encodeURIComponent(detail.id)}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json', ...authHeaders() },
        body: JSON.stringify({ target_id: detail.id, name: editName.trim(), trust_level: editTrust }),
      })
      if (!response.ok) throw new Error(`${response.status} ${await response.text()}`)
      setDetail(undefined)
      await load()
    } catch (failure) {
      setError(message(failure))
    } finally {
      setBusy(false)
    }
  }, [detail, editName, editTrust, load])

  // Конфигурация доступа (§2.2): строка несёт путь и подключение; своё
  // подключение или унаследованное от настроенной области среды.
  const connectionOf = (workspace: ExecutionWorkspace) =>
    workspace.connection ?? detailWorkspaces.find((item) => item.connection?.host)?.connection

  const { confirmDialog, dialog: confirmNode } = useConfirm()

  const openAddWorkspace = () => {
    setWsForm({ mode: 'add', workspaceID: '', draft: emptyWorkspaceDraft() })
  }

  const openEditWorkspace = (workspace: ExecutionWorkspace) => {
    const connection = connectionOf(workspace)
    setWsForm({
      mode: 'edit',
      workspaceID: workspace.id,
      draft: {
        name: workspace.name,
        kind: workspace.kind,
        root_path: workspace.root_path,
        ssh: {
          host: connection?.host ?? '',
          port: connection?.port ? String(connection.port) : '22',
          user: connection?.user ?? '',
          credential_ref: connection?.credential_ref ?? '',
          host_key_fingerprint: connection?.host_key_fingerprint ?? '',
        },
      },
    })
  }

  // Сохранение конфигурации доступа: добавление (POST областей) или
  // редактирование (PATCH области, §2.2). Настройки без ключа settings не
  // трогаются — подключение продолжает наследоваться.
  const submitWsForm = useCallback(async () => {
    if (detail === undefined || wsForm.mode === 'closed') return
    const name = wsForm.draft.name.trim()
    if (name === '') return
    const editing = wsForm.mode === 'edit'
    const settings: Record<string, unknown> = {}
    if (detail.adapter === 'ssh' && (editing || !hasConfiguredConnection)) {
      const ssh = wsForm.draft.ssh
      const host = ssh.host.trim()
      const credentialRef = ssh.credential_ref.trim()
      const fingerprint = ssh.host_key_fingerprint.trim()
      const touched = host !== '' || credentialRef !== '' || fingerprint !== ''
      if (!editing && !touched) {
        // Первая конфигурация обязана нести подключение (§2.2): без него
        // среда остаётся неисполнимой.
        setError(t('exec_targets.form.ssh_required') ?? 'SSH connection requires host, credential_ref and host_key_fingerprint.')
        return
      }
      if (touched && (host === '' || credentialRef === '' || fingerprint === '')) {
        setError(t('exec_targets.form.ssh_required') ?? 'SSH connection requires host, credential_ref and host_key_fingerprint.')
        return
      }
      if (touched) {
        settings.host = host
        settings.credential_ref = credentialRef
        settings.host_key_fingerprint = fingerprint
        if (ssh.user.trim() !== '') settings.user = ssh.user.trim()
        if (ssh.port.trim() !== '') settings.port = Number(ssh.port.trim())
      }
    }
    setBusy(true)
    try {
      const response = editing
        ? await fetch(`${KERNEL_API}/v1/desktop/execution-workspaces/${encodeURIComponent(wsForm.workspaceID)}`, {
            method: 'PATCH',
            headers: { 'Content-Type': 'application/json', ...authHeaders() },
            body: JSON.stringify({
              name,
              kind: wsForm.draft.kind,
              root_path: wsForm.draft.root_path.trim(),
              ...(Object.keys(settings).length > 0 ? { settings } : {}),
            }),
          })
        : await fetch(`${KERNEL_API}/v1/desktop/execution-targets/${encodeURIComponent(detail.id)}/workspaces`, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json', ...authHeaders() },
            body: JSON.stringify({
              name,
              kind: wsForm.draft.kind,
              root_path: wsForm.draft.root_path.trim(),
              ...(Object.keys(settings).length > 0 ? { settings } : {}),
            }),
          })
      if (!response.ok) throw new Error(`${response.status} ${await response.text()}`)
      setWsForm({ mode: 'closed', workspaceID: '', draft: emptyWorkspaceDraft() })
      await load()
      await openDetail(detail)
    } catch (failure) {
      setError(message(failure))
    } finally {
      setBusy(false)
    }
  }, [detail, wsForm, hasConfiguredConnection, load, openDetail, t])

  // Удаление конфигурации доступа — с подтверждением (мандаты с её ссылкой
  // остаются: их проверка по несуществующей области даёт отказ, §8.2).
  const deleteWs = useCallback(async (workspace: ExecutionWorkspace) => {
    const confirmed = await confirmDialog({
      title: t('exec_targets.ws_delete_confirm', { name: workspace.name }) ?? `Delete "${workspace.name}"?`,
      body: t('action.delete_warning') ?? 'This cannot be undone.',
      danger: true,
      confirmLabel: t('action.delete') ?? 'Delete',
    })
    if (!confirmed) return
    setBusy(true)
    try {
      const response = await fetch(`${KERNEL_API}/v1/desktop/execution-workspaces/${encodeURIComponent(workspace.id)}`, {
        method: 'DELETE',
        headers: { ...authHeaders() },
      })
      if (!response.ok) throw new Error(`${response.status} ${await response.text()}`)
      await load()
      if (detail !== undefined) await openDetail(detail)
    } catch (failure) {
      setError(message(failure))
    } finally {
      setBusy(false)
    }
  }, [confirmDialog, detail, load, openDetail, t])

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
              <Tile
                style={{ marginBottom: '0.75rem', opacity: target.enabled && !revoked ? 1 : 0.5, display: 'flex', flexDirection: 'column', cursor: 'pointer' }}
                onClick={() => void openDetail(target)}
              >
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start' }}>
                  <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', flexWrap: 'wrap' }}>
                    <strong>{target.name}</strong>
                    <Tag type={TYPE_TONE[target.type] ?? 'gray'} size="sm">{target.type}</Tag>
                    <Tag type="gray" size="sm">{target.adapter}</Tag>
                    <Tag type={CONNECTION_TONE[target.connection_state] ?? 'gray'} size="sm">
                      {t(`exec_targets.state.${target.connection_state}`) ?? target.connection_state}
                    </Tag>
                  </div>
                  <Button
                    size="sm"
                    kind="ghost"
                    hasIconOnly
                    renderIcon={Edit}
                    iconDescription={t('exec_targets.open_card') ?? 'Open card'}
                    onClick={(e: React.MouseEvent) => { e.stopPropagation(); void openDetail(target) }}
                  />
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
                  {/* ssh-среда без области с подключением неисполнима (§2.2) —
                      видно сразу, без погружения в карточку. */}
                  {target.adapter === 'ssh' && target.workspaces_count === 0 && (
                    <span style={{ color: 'var(--tm-warning, #e09b5a)' }}>
                      {t('exec_targets.ws_unconfigured') ?? 'connection not configured'}
                    </span>
                  )}
                </div>
                <div style={{ display: 'flex', alignItems: 'center', gap: '0.25rem', flexWrap: 'wrap', marginTop: '0.3rem' }}>
                  <OrgBadge orgUnitID={target.org_unit_id} org={org} />
                </div>
                {org.isAdmin && (
                  <div style={{ marginTop: '0.5rem' }} onClick={(e: React.MouseEvent) => e.stopPropagation()}>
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
                <div style={{ marginTop: '0.5rem', display: 'flex', justifyContent: 'flex-end' }} onClick={(e: React.MouseEvent) => e.stopPropagation()}>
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

      {/* Редактирование среды (§3.4): сверху основные параметры, посередине —
          конфигурация доступа (пути задач и подключение, §2.2) с правкой и
          добавлением по кнопкам, внизу — сессии (§15.3, только видимые
          вызывающему, §16.2). */}
      {detail !== undefined && (
        <AppModal onClose={() => setDetail(undefined)} panelStyle={{ width: '720px' }}>
          <Heading>{t('exec_targets.edit_target') ?? 'Edit environment'}</Heading>
          <div style={{ display: 'flex', gap: '0.5rem', flexWrap: 'wrap', marginTop: '0.5rem' }}>
            <Tag type={TYPE_TONE[detail.type] ?? 'gray'} size="sm">{detail.type}</Tag>
            <Tag type="gray" size="sm">{detail.adapter}</Tag>
            <Tag type={CONNECTION_TONE[detail.connection_state] ?? 'gray'} size="sm">
              {t(`exec_targets.state.${detail.connection_state}`) ?? detail.connection_state}
            </Tag>
            <OrgBadge orgUnitID={detail.org_unit_id} org={org} />
          </div>

          {/* Основные параметры (§3.5): имя и доверие — сверху. */}
          <Heading style={{ fontSize: '0.95rem', marginTop: '1rem' }}>{t('exec_targets.section_main') ?? 'Main attributes'}</Heading>
          {isOwn(detail) ? (
            <div style={{ display: 'flex', gap: '0.5rem', flexWrap: 'wrap', marginTop: '0.5rem' }}>
              <div style={{ flex: '2 1 200px', minWidth: 0 }}>
                <TextInput
                  id="target-edit-name"
                  labelText={t('exec_targets.form.name') ?? 'Name'}
                  value={editName}
                  onChange={(e: React.ChangeEvent<HTMLInputElement>) => setEditName(e.target.value)}
                />
              </div>
              <div style={{ flex: '1 1 140px', minWidth: 0 }}>
                <Select
                  id="target-edit-trust"
                  labelText={t('exec_targets.form.trust') ?? 'Trust level'}
                  value={editTrust}
                  onChange={(e: React.ChangeEvent<HTMLSelectElement>) => setEditTrust(e.target.value)}
                >
                  <SelectItem value="standard" text={t('exec_targets.trust_standard') ?? 'standard'} />
                  <SelectItem value="trusted" text={t('exec_targets.trust_trusted') ?? 'trusted'} />
                  <SelectItem value="untrusted" text={t('exec_targets.trust_untrusted') ?? 'untrusted'} />
                </Select>
              </div>
            </div>
          ) : (
            <div style={{ fontSize: '0.75rem', color: 'var(--tm-text-2)', marginTop: '0.5rem', display: 'flex', gap: '0.75rem', flexWrap: 'wrap' }}>
              <span>
                {t('exec_targets.form.name') ?? 'Name'}: <strong>{detail.name}</strong>
              </span>
              <span>
                {t('exec_targets.form.trust') ?? 'Trust'}: {detail.trust_level}
              </span>
            </div>
          )}
          <div style={{ fontSize: '0.75rem', color: 'var(--tm-text-3)', marginTop: '0.35rem', display: 'flex', gap: '0.75rem', flexWrap: 'wrap' }}>
            <code style={{ fontSize: '0.65rem' }}>{detail.id}</code>
            <span>{t('exec_targets.owner') ?? 'Owner'}: {detail.owner_id}</span>
          </div>

          {/* Конфигурация доступа (§2.2): пути задач и подключение; правка и
              добавление — по кнопкам, без постоянной формы. */}
          <Heading style={{ fontSize: '0.95rem', marginTop: '1rem' }}>{t('exec_targets.section_access') ?? 'Access configuration'}</Heading>
          {detail.adapter === 'ssh' && !hasConfiguredConnection && (
            <p style={{ color: 'var(--tm-warning, #e09b5a)', fontSize: '0.75rem', marginTop: '0.5rem' }}>
              {t('exec_targets.ws_unconfigured_hint') ?? 'No workspace with SSH connection settings yet — agents cannot run commands on this environment (§2.2).'}
            </p>
          )}
          {detailWorkspaces.map((workspace) => {
            const connection = connectionOf(workspace)
            return (
              <div key={workspace.id} style={{ border: '1px solid var(--tm-border)', borderRadius: '4px', padding: '0.5rem 0.75rem', marginTop: '0.5rem', fontSize: '0.75rem', color: 'var(--tm-text-2)', display: 'flex', justifyContent: 'space-between', gap: '0.5rem', alignItems: 'flex-start' }}>
                <div style={{ display: 'flex', gap: '0.5rem', alignItems: 'center', flexWrap: 'wrap' }}>
                  <strong>{workspace.name}</strong>
                  <Tag type="gray" size="sm">{workspace.kind}</Tag>
                  <code style={{ fontSize: '0.65rem' }}>{workspace.root_path}</code>
                  {/* Подключение (§2.2): своё или унаследованное; метаданные,
                      не секреты (§9). */}
                  {connection && (
                    <span style={{ color: 'var(--tm-text-3)', display: 'inline-flex', gap: '0.35rem', alignItems: 'center', flexWrap: 'wrap' }}>
                      <code style={{ fontSize: '0.65rem' }}>
                        {`${connection.user ? `${connection.user}@` : ''}${connection.host}${connection.port ? `:${connection.port}` : ''}`}
                      </code>
                      {connection.credential_ref && (
                        <span>
                          {t('exec_targets.form.credential_ref') ?? 'Credential'}:{' '}
                          <code style={{ fontSize: '0.65rem' }}>{connection.credential_ref}</code>
                        </span>
                      )}
                      {connection.host_key_fingerprint && (
                        <code style={{ fontSize: '0.65rem' }} title={t('exec_targets.form.host_key_fingerprint') ?? 'Host key fingerprint'}>
                          {connection.host_key_fingerprint}
                        </code>
                      )}
                      {!workspace.connection && (
                        <em style={{ fontSize: '0.7rem' }}>{t('exec_targets.inherited') ?? 'inherited'}</em>
                      )}
                    </span>
                  )}
                </div>
                {isOwn(detail) && (
                  <div style={{ display: 'flex', gap: '0.25rem', flexShrink: 0 }}>
                    <Button size="sm" kind="ghost" onClick={() => openEditWorkspace(workspace)}>
                      {t('exec_targets.access_edit') ?? 'Edit'}
                    </Button>
                    <Button size="sm" kind="danger--ghost" onClick={() => void deleteWs(workspace)}>
                      {t('action.delete') ?? 'Delete'}
                    </Button>
                  </div>
                )}
              </div>
            )
          })}
          {isOwn(detail) && wsForm.mode === 'closed' && (
            <div style={{ marginTop: '0.75rem' }}>
              <Button size="sm" renderIcon={Add} onClick={openAddWorkspace}>
                {t('exec_targets.access_add') ?? 'Add configuration'}
              </Button>
            </div>
          )}
          {isOwn(detail) && wsForm.mode !== 'closed' && (
            <div style={{ border: '1px solid var(--tm-border)', borderRadius: '4px', padding: '0.75rem', marginTop: '0.75rem', display: 'flex', flexDirection: 'column', gap: '0.5rem' }}>
              <div style={{ fontSize: '0.875rem', fontWeight: 600 }}>
                {wsForm.mode === 'edit'
                  ? (t('exec_targets.access_edit_title') ?? 'Edit configuration')
                  : (t('exec_targets.access_add') ?? 'Add configuration')}
              </div>
              <div style={{ display: 'flex', gap: '0.5rem', flexWrap: 'wrap' }}>
                <div style={{ flex: '2 1 180px', minWidth: 0 }}>
                  <TextInput
                    id="target-ws-name"
                    labelText={t('exec_targets.form.name') ?? 'Name'}
                    value={wsForm.draft.name}
                    onChange={(e: React.ChangeEvent<HTMLInputElement>) => setWsForm({ ...wsForm, draft: { ...wsForm.draft, name: e.target.value } })}
                    placeholder="Основная"
                  />
                </div>
                <div style={{ flex: '1 1 120px', minWidth: 0 }}>
                  <Select
                    id="target-ws-kind"
                    labelText={t('exec_targets.ws_kind') ?? 'Kind'}
                    value={wsForm.draft.kind}
                    onChange={(e: React.ChangeEvent<HTMLSelectElement>) => setWsForm({ ...wsForm, draft: { ...wsForm.draft, kind: e.target.value } })}
                  >
                    <SelectItem value="directory" text="directory" />
                    <SelectItem value="repository" text="repository" />
                    <SelectItem value="project" text="project" />
                  </Select>
                </div>
              </div>
              <TextInput
                id="target-ws-root"
                labelText={t('exec_targets.ws_root') ?? 'Root path'}
                value={wsForm.draft.root_path}
                onChange={(e: React.ChangeEvent<HTMLInputElement>) => setWsForm({ ...wsForm, draft: { ...wsForm.draft, root_path: e.target.value } })}
                placeholder="/srv/app"
              />
              {detail.adapter === 'ssh' && (wsForm.mode === 'edit' || !hasConfiguredConnection) && (
                <SshConnectionFields
                  idPrefix="target-ws"
                  ssh={wsForm.draft.ssh}
                  secrets={secrets}
                  onChange={(ssh) => setWsForm({ ...wsForm, draft: { ...wsForm.draft, ssh } })}
                />
              )}
              {detail.adapter === 'ssh' && wsForm.mode !== 'edit' && hasConfiguredConnection && (
                <p style={{ fontSize: '0.75rem', color: 'var(--tm-text-3)', margin: 0 }}>
                  {t('exec_targets.form.connection_inherited') ?? 'Connection settings are inherited from the base workspace — no need to re-enter them.'}
                </p>
              )}
              <div style={{ display: 'flex', justifyContent: 'flex-end', gap: '0.5rem' }}>
                <Button size="sm" kind="secondary" onClick={() => setWsForm({ mode: 'closed', workspaceID: '', draft: emptyWorkspaceDraft() })}>
                  {t('action.cancel') ?? 'Cancel'}
                </Button>
                <Button size="sm" onClick={() => void submitWsForm()} disabled={busy || wsForm.draft.name.trim() === ''}>
                  {wsForm.mode === 'edit' ? (t('action.save') ?? 'Save') : (t('exec_targets.access_add') ?? 'Add configuration')}
                </Button>
              </div>
            </div>
          )}

          {/* Сессии (§15.3) — внизу карточки. */}
          <Heading style={{ fontSize: '0.95rem', marginTop: '1rem' }}>{t('exec_targets.sessions') ?? 'Sessions'}</Heading>
          {detailSessions === undefined && (
            <p style={{ color: 'var(--tm-text-3)', fontSize: '0.8rem' }}>{t('common.loading') ?? 'Loading…'}</p>
          )}
          {detailSessions !== undefined && detailSessions.length === 0 && (
            <p style={{ color: 'var(--tm-text-3)', fontSize: '0.8rem' }}>{t('exec_targets.no_sessions') ?? 'No sessions yet.'}</p>
          )}
          {detailSessions?.map((session) => (
            <div key={session.id} style={{ border: '1px solid var(--tm-border)', borderRadius: '4px', padding: '0.5rem 0.75rem', marginTop: '0.5rem', fontSize: '0.75rem', color: 'var(--tm-text-2)' }}>
              <div style={{ display: 'flex', gap: '0.5rem', alignItems: 'center', flexWrap: 'wrap' }}>
                <Tag type={SESSION_TONE[session.state] ?? 'gray'} size="sm">
                  {t(`exec_targets.state.${session.state}`) ?? session.state}
                </Tag>
                {session.adapter && <Tag type="gray" size="sm">{session.adapter}</Tag>}
                <code style={{ fontSize: '0.65rem' }}>{session.id}</code>
                {session.run_id && (
                  <span>
                    {t('exec_targets.session_run') ?? 'Run'}: <code style={{ fontSize: '0.65rem' }}>{session.run_id}</code>
                  </span>
                )}
              </div>
              <div style={{ display: 'flex', gap: '0.75rem', flexWrap: 'wrap', marginTop: '0.25rem', color: 'var(--tm-text-3)' }}>
                <span>{t('exec_targets.session_opened') ?? 'Opened'}: {formatLastSeen(session.opened_at)}</span>
                <span>{t('exec_targets.session_last_active') ?? 'Last activity'}: {formatLastSeen(session.last_active)}</span>
                {session.close_reason && (
                  <span>{t('exec_targets.session_close_reason') ?? 'Close reason'}: {session.close_reason}</span>
                )}
              </div>
            </div>
          ))}
          <div className="form-actions">
            <Button kind="secondary" onClick={() => setDetail(undefined)}>{t('action.close') ?? 'Close'}</Button>
            {isOwn(detail) && (
              <Button onClick={() => void saveDetail()} disabled={busy}>{t('action.save') ?? 'Save'}</Button>
            )}
          </div>
        </AppModal>
      )}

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
              <SshConnectionFields idPrefix="target-create" ssh={draft.ssh} secrets={secrets} onChange={(ssh) => setDraft({ ...draft, ssh })} />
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
      {confirmNode}
    </div>
  )
}
