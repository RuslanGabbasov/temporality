import { useCallback, useEffect, useRef, useState } from 'react'
import {
  Button,
  TextInput,
  TextArea,
  Select,
  SelectItem,
  Toggle,
  InlineNotification,
  Tag,
  DismissibleTag,
  Tile,
  Grid,
  Column,
  Stack,
  Heading,
  SelectItemGroup,
} from '@carbon/react'
import PageLoading from './PageLoading'
import { Add, Copy, Edit, Play, TrashCan } from '@carbon/icons-react'
import { workspaceApi, type Trigger, type Agent, type ExecutionIdentity, type Project } from './workspaceApi'
import { copyText } from './clipboard'
import { INTAKE_PROJECT_ID, whoami } from './kernelApi'
import { useT, useI18n } from './i18n'
import { localizedEventGroups, eventInfo } from './eventCatalog'
import ListFilter, { matchesFilter } from './ListFilter'
import AppModal from './Modal'
import { useUnsavedChanges } from './useUnsavedChanges'
import { useConfirm } from './ConfirmDialog'
import { useOrgUnits, OrgUnitSelect, OrgBadge } from './orgUnits'
import { observationApi, type ObservationEvent } from './observationApi'

function message(error: unknown) { return error instanceof Error ? error.message : 'Request failed' }

const TYPE_INFO: Record<string, { icon: string; label: string; color: 'blue' | 'cyan' | 'green' }> = {
  schedule: { icon: '⏰', label: 'triggers.schedule', color: 'blue' },
  webhook: { icon: '🔗', label: 'triggers.webhook', color: 'cyan' },
  event: { icon: '📡', label: 'triggers.event', color: 'green' },
}

// Outcomes shared by webhook, event and schedule triggers.
const DELIVERY_INFO: Record<string, { label: string; tag: 'green' | 'gray' | 'red' }> = {
  'trigger.accepted': { label: 'triggers.delivery_accepted', tag: 'green' },
  'trigger.duplicate': { label: 'triggers.delivery_duplicate', tag: 'gray' },
  'trigger.rejected': { label: 'triggers.delivery_rejected', tag: 'red' },
}

const deliveryTime = (iso: string) => {
  const d = new Date(iso)
  return d.toDateString() === new Date().toDateString()
    ? d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' })
    : d.toLocaleString()
}

// Journal event types the kernel actually emits (cmd/agent-kernel). The
// datalist is suggestions only — the input stays free-form so types added
// later still work without a UI change.
// Journal event types the kernel actually emits were moved into the localized
// catalog (eventCatalog.ts) — the old datalist suggestions are retired. The
// select below still offers a "custom type" escape hatch so types added after
// the catalog keep working without a UI change.

export default function Triggers({ project }: { project: string }) {
  const t = useT()
  const { locale } = useI18n()
  const { confirmDialog, dialog: confirmDialogNode } = useConfirm()
  const org = useOrgUnits()
  const [triggers, setTriggers] = useState<Trigger[]>([])
  const [agents, setAgents] = useState<Agent[]>([])
  const [identities, setIdentities] = useState<ExecutionIdentity[]>([])
  // Projects feed the create form's routing target (docs/activity-scoping.md
  // §6): a new trigger needs a concrete project even when the listing is
  // global — without it, creation would silently bind to the wrong project.
  const [projects, setProjects] = useState<Project[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [showForm, setShowForm] = useState(false)
  const [editing, setEditing] = useState<Trigger | null>(null)
  const [form, setForm] = useState<Partial<Trigger> & { config: any }>({ type: 'schedule', name: '', enabled: true, config: {} })
  const [filter, setFilter] = useState('')
  // Role gates mirror the kernel: trigger create/update/enable are RoleWriter,
  // delete and the webhook-token issue/revoke are RoleOperator. Fail-closed.
  const [canWrite, setCanWrite] = useState(false)
  const [canOperator, setCanOperator] = useState(false)
  useEffect(() => {
    void whoami().then((identity) => {
      setCanWrite(['writer', 'operator', 'admin'].includes(identity.role))
      setCanOperator(['operator', 'admin'].includes(identity.role))
    }).catch(() => { setCanWrite(false); setCanOperator(false) })
  }, [])
  // Draft row for data.<field> filter entries (event triggers): committed to
  // form.config.filter only on "Add", so a half-typed pair never reaches the API.
  const [eventDataField, setEventDataField] = useState('')
  const [eventDataValue, setEventDataValue] = useState('')
  const { requestClose: closeForm, dialog: unsavedDialog } = useUnsavedChanges(
    showForm, { form, eventDataField, eventDataValue },
    () => { setShowForm(false); setEditing(null) },
  )
  // "Other type…" mode for the event-type select: the raw input is shown
  // instead of a catalog pick (also auto-on when editing an unknown type).
  const [eventCustomType, setEventCustomType] = useState(false)
  // Per-trigger webhook delivery token (shown once, hash lives server-side):
  // generatedToken is displayed in a dedicated modal exactly like user tokens.
  const [generatedToken, setGeneratedToken] = useState<string | null>(null)
  const [tokenBusy, setTokenBusy] = useState(false)
  const [tokenError, setTokenError] = useState('')
  // Test fire (карточка → «Тест»): демо-payload в textarea для webhook/event,
  // результат — 202 с run_id (переход в трейс) или отказ с причиной боя.
  const [testTarget, setTestTarget] = useState<Trigger | null>(null)
  const [testPayload, setTestPayload] = useState('')
  const [testBusy, setTestBusy] = useState(false)
  const [testError, setTestError] = useState('')
  const [testResult, setTestResult] = useState<{ runId: string } | null>(null)
  // Keep the fetched window so filtering precedes the 20-row display limit.
  const [deliveries, setDeliveries] = useState<ObservationEvent[]>([])
  const [deliverySource, setDeliverySource] = useState('')
  const visibleDeliveries = deliveries.filter((e) => !deliverySource || e.data?.source === deliverySource).slice(0, 20)

  const visibleTriggers = triggers.filter((tr) => matchesFilter(filter, tr.name, tr.type, tr.id))

  // The routing target the form will actually save — the hint and the copy
  // button must speak about it, not about the project selected in the header
  // (they used to diverge: the copied URL said intake while the picker said
  // omni, and the webhook ran wherever the URL pointed).
  const targetProject = form.project_id || projects[0]?.id || ''
  // The truth about odd targets: a trigger bound to a project missing from
  // the picker (the intake system project, a deleted project) renders as the
  // first option of a native select — showing the real id beats a plausible
  // lie that hides where the runs actually go.
  const projectOptions = targetProject && !projects.some((p) => p.id === targetProject)
    ? [{ id: targetProject, name: targetProject }, ...projects]
    : projects

  const loadBusy = useRef(false)
  const loadDeliveries = useCallback(async () => {
    // Global delivery feed when the filter is empty — the journal scopes an
    // unfiltered query to the caller's visible projects (docs/activity-scoping.md
    // §5), so deliveries of every visible project light up.
    // One typed query instead of three parallel scans, and a tick never fires
    // on top of a hanging one (the 15 s poll keeps running while the journal
    // is slow — the guard keeps it from piling up).
    if (loadBusy.current) return
    loadBusy.current = true
    try {
      const scope = project.trim() || undefined
      const page = await observationApi.events(scope, undefined, undefined, undefined, { types: ['trigger.accepted', 'trigger.rejected', 'trigger.duplicate'], limit: 100, order: 'desc' })
      setDeliveries(page.events ?? [])
    } catch { setDeliveries([]) } finally { loadBusy.current = false }
  }, [project])

  const load = useCallback(async () => {
    setLoading(true)
    try {
      const [tData, aData, idData, pData] = await Promise.all([
        // Empty filter = the global listing (docs/activity-scoping.md §5).
        workspaceApi.listTriggers(project.trim() || undefined),
        workspaceApi.listAllAgents(),
        workspaceApi.listExecutionIdentities().catch(() => ({ identities: [] })),
        workspaceApi.listProjects().catch(() => ({ projects: [] as Project[] })),
      ])
      setTriggers(tData.triggers ?? [])
      setAgents(aData.agents ?? [])
      setIdentities(idData.identities ?? [])
      setProjects((pData.projects ?? []).filter((p) => p.id !== INTAKE_PROJECT_ID))
    } catch (f) { setError(message(f)) }
    finally { setLoading(false) }
  }, [project])

  useEffect(() => { void load() }, [load])
  useEffect(() => {
    void loadDeliveries()
    const timer = setInterval(() => void loadDeliveries(), 15000)
    return () => clearInterval(timer)
  }, [loadDeliveries])

  const startCreate = (type: 'schedule' | 'webhook' | 'event') => {
    setEditing(null)
    setEventCustomType(false)
    const defaultConfig = type === 'schedule'
      ? { cron: '0 9 * * 1-5', prompt: '', timezone: 'UTC' }
      : type === 'webhook'
      ? { path: '', secret: '', prompt_template: '' }
      : { event_type: 'tool.failed', filter: {}, prompt: '' }
    // In the global listing the form must still name a routing target; the
    // first real project is only the pre-selection, the select makes it
    // explicit (docs/activity-scoping.md §6).
    // Pre-select the routing target: the currently selected project unless
    // it is the hidden intake system project — intake is not among the
    // options, and a select value outside the options silently displays the
    // first real project while the payload keeps the system id (the trigger
    // then lists and runs under intake no matter what the form showed).
    const selected = project.trim()
    const preselected = selected && selected !== INTAKE_PROJECT_ID ? selected : (projects[0]?.id ?? '')
    setForm({ type, name: '', enabled: true, config: defaultConfig, project_id: preselected, org_unit_id: '', execution_identity_id: '' })
    setShowForm(true)
  }

  const startEdit = (trigger: Trigger) => {
    setEditing(trigger)
    setEventCustomType(false)
    setForm({ ...trigger, config: typeof trigger.config === 'string' ? JSON.parse(trigger.config) : trigger.config })
    setShowForm(true)
  }

  // Event filter keys are the server-validated vocabulary (workspace.EventConfig,
  // unknown keys are a 422): actor_id / actor_type / project / data.<field>.
  // An empty value removes the key — a stored "" would never match an event.
  const setEventFilter = (key: string, value: string) => {
    const filter: Record<string, string> = { ...(form.config?.filter ?? {}) }
    if (value.trim() === '') delete filter[key]
    else filter[key] = value
    setForm({ ...form, config: { ...form.config, filter } })
  }

  const addEventDataFilter = () => {
    const field = eventDataField.trim().replace(/^data\./, '')
    const value = eventDataValue.trim()
    if (!field || !value) return
    setEventFilter(`data.${field}`, value)
    setEventDataField('')
    setEventDataValue('')
  }

  const save = async () => {
    if (!form.name?.trim()) return
    setLoading(true); setError('')
    try {
      // config travels as a JSON object, not a stringified one: the server
      // stores jsonb and every consumer unmarshals it into a struct. (The
      // stringified form used to double-encode and broke matching/firing.)
      const payload = { ...form, project_id: form.project_id || projects[0]?.id || '', config: form.config }
      if (editing) {
        await workspaceApi.updateTrigger(editing.id, payload)
        // PUT payloads ignore org bindings: re-scoping goes through the admin
        // binding endpoint (docs/org-structure.md §39).
        if (org.isAdmin && (form.org_unit_id ?? '') !== (editing.org_unit_id ?? '')) {
          await workspaceApi.setResourceBinding('trigger', editing.id, form.org_unit_id ?? '')
        }
      } else {
        await workspaceApi.createTrigger(payload)
      }
      setShowForm(false); setEditing(null)
      void load()
    } catch (f) { setError(message(f)) }
    finally { setLoading(false) }
  }

  const remove = async (trigger: Trigger) => {
    if (!(await confirmDialog({ title: t('triggers.delete_confirm', { name: trigger.name }) ?? `Delete trigger "${trigger.name}"?`, body: t('action.delete_warning') ?? 'This cannot be undone.', danger: true, confirmLabel: t('action.delete') ?? 'Delete' }))) return
    setLoading(true); setError('')
    try {
      await workspaceApi.deleteTrigger(trigger.id)
      void load()
    } catch (f) { setError(message(f)) }
    finally { setLoading(false) }
  }

  const toggleEnabled = async (trigger: Trigger) => {
    try {
      await workspaceApi.updateTrigger(trigger.id, { enabled: !trigger.enabled })
      void load()
    } catch (f) { setError(message(f)) }
  }

  // Full delivery address as the external system sees it (origin included):
  // the form hint must be pasteable into TFS/CI as-is, not a path fragment.
  const webhookUrlFor = (projectId: string, path: string) =>
    `${window.location.origin}/kernel-api/v1/workspace/webhook/${projectId}/${path || ''}`

  const webhookUrl = (t: Trigger) => {
    const cfg = typeof t.config === 'string' ? JSON.parse(t.config) : t.config
    return webhookUrlFor(t.project_id, cfg.path)
  }

  const copyToClipboard = (text: string) => {
    void copyText(text)
  }

  const genToken = async () => {
    if (!editing) return
    setTokenBusy(true); setTokenError('')
    try {
      const res = await workspaceApi.generateWebhookToken(editing.id)
      setGeneratedToken(res.token)
      // Placeholder flag only: the real hash never reaches the form and PUT
      // preserves the stored one server-side.
      setForm((f) => ({ ...f, config: { ...f.config, auth_token_hash: 'set' } }))
    } catch (f) { setTokenError(message(f)) }
    finally { setTokenBusy(false) }
  }

  const revokeToken = async () => {
    if (!editing) return
    setTokenBusy(true); setTokenError('')
    try {
      await workspaceApi.revokeWebhookToken(editing.id)
      const cfg = { ...form.config }
      delete cfg.auth_token_hash
      setForm((f) => ({ ...f, config: cfg }))
      setGeneratedToken(null)
    } catch (f) { setTokenError(message(f)) }
    finally { setTokenBusy(false) }
  }

  // Открытие тестового прогона: дефолтный демо-payload по типу — webhook
  // получает форму реальной доставки, event — тело демо-события, schedule —
  // без payload (промпт фиксированный).
  const openTest = (trigger: Trigger) => {
    setTestTarget(trigger)
    setTestError('')
    setTestResult(null)
    const cfg = typeof trigger.config === 'string' ? JSON.parse(trigger.config) : (trigger.config ?? {})
    if (trigger.type === 'webhook') {
      setTestPayload(JSON.stringify({ demo: true, message: 'Test delivery from the triggers UI', ...((cfg.path ? { path: cfg.path } : {}) as Record<string, unknown>) }, null, 2))
    } else if (trigger.type === 'event') {
      setTestPayload(JSON.stringify({ demo: true, ...(cfg.filter ?? {}) }, null, 2))
    } else {
      setTestPayload('')
    }
  }

  const runTest = async () => {
    if (!testTarget) return
    setTestBusy(true); setTestError(''); setTestResult(null)
    try {
      let payload: Record<string, unknown> | undefined
      if (testTarget.type !== 'schedule' && testPayload.trim()) {
        payload = JSON.parse(testPayload)
      }
      const res = await workspaceApi.testTrigger(testTarget.id, payload)
      setTestResult({ runId: res.run_id })
    } catch (f) { setTestError(message(f)) }
    finally { setTestBusy(false) }
  }

  return (
    <div data-learn="page.triggers" style={{ padding: '1rem' }}>
      {confirmDialogNode}
      {error && <InlineNotification kind="error" title={t('action.error') ?? 'Error'} subtitle={error} onClose={() => setError('')} lowContrast style={{ marginBottom: '1rem' }} />}

      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '0.5rem' }}>
        <Heading>{t('triggers.title') ?? 'Triggers'}</Heading>
        {canWrite && <Button renderIcon={Add} onClick={() => startCreate('schedule')}>{t('triggers.new_trigger') ?? 'New Trigger'}</Button>}
      </div>
      <div style={{ position: 'sticky', top: '3rem', background: 'var(--tm-bg)', zIndex: 1, paddingBottom: '0.5rem', marginBottom: '0.5rem', maxWidth: '420px' }}>
        <ListFilter value={filter} onChange={setFilter} placeholder={t('common.filter_triggers') ?? 'Filter triggers…'} />
      </div>

      {triggers.length === 0 && !loading && (
        <Tile style={{ textAlign: 'center', padding: '3rem', color: 'var(--tm-text-3)' }}>
          <p>{t('triggers.no_triggers') ?? 'No triggers configured.'}</p>
          <p style={{ fontSize: '0.8rem', marginTop: '0.5rem' }}>{t('triggers.no_triggers_hint') ?? 'Triggers launch agent runs automatically based on schedules, webhooks, or events.'}</p>
        </Tile>
      )}

      <Grid>
        {visibleTriggers.map((trigger) => {
          const info = TYPE_INFO[trigger.type] ?? TYPE_INFO.schedule
          const cfg = typeof trigger.config === 'string' ? JSON.parse(trigger.config) : trigger.config
          return (
            <Column key={trigger.id} sm={4} md={4} lg={4}>
              <Tile style={{ marginBottom: '0.75rem', opacity: trigger.enabled ? 1 : 0.5, display: 'flex', flexDirection: 'column' }}>
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start' }}>
                  <div>
                    <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', flexWrap: 'wrap' }}>
                      <span>{info.icon}</span>
                      <strong>{trigger.name}</strong>
                      <Tag type={info.color} size="sm">{t(info.label) ?? info.label}</Tag>
                      <Tag type={trigger.enabled ? 'green' : 'red'} size="sm">{trigger.enabled ? (t('triggers.on') ?? 'on') : (t('triggers.off') ?? 'off')}</Tag>
                      {/* Project attribution in the global listing
                          (docs/activity-scoping.md §7). */}
                      {!project.trim() && <Tag type="gray" size="sm">{trigger.project_id}</Tag>}
                    </div>
                    <div style={{ fontSize: '0.75rem', color: 'var(--tm-text-3)', marginTop: '0.35rem' }}>
                      {trigger.type === 'schedule' && cfg.cron && <span>{t('triggers.cron_label') ?? 'cron:'} <code>{cfg.cron}</code></span>}
                      {trigger.type === 'webhook' && cfg.path && <span>POST <code style={{ fontSize: '0.65rem' }}>{webhookUrl(trigger)}</code></span>}
                      {trigger.type === 'event' && cfg.event_type && <span>on <code>{cfg.event_type}</code></span>}
                    </div>
                    {trigger.agent_id && (
                      <div style={{ fontSize: '0.7rem', color: 'var(--tm-text-3)', marginTop: '0.2rem' }}>
                        {t('triggers.agent_label') ?? 'agent:'} {agents.find((a) => a.id === trigger.agent_id)?.name ?? trigger.agent_id}
                      </div>
                    )}
                    <div style={{ display: 'flex', alignItems: 'center', gap: '0.25rem', flexWrap: 'wrap', marginTop: '0.3rem' }}>
                      <OrgBadge orgUnitID={trigger.org_unit_id} org={org} />
                      {trigger.execution_identity_id && (
                        <Tag type="purple" size="sm" title={trigger.execution_identity_id}>
                          {t('triggers.identity_label') ?? 'identity:'} {identities.find((i) => i.id === trigger.execution_identity_id)?.name ?? trigger.execution_identity_id}
                        </Tag>
                      )}
                    </div>
                  </div>
                  <Stack orientation="horizontal" gap={1}>
                    {canWrite && <Button size="sm" kind="ghost" hasIconOnly renderIcon={Play} iconDescription={t('triggers.test') ?? 'Test run'} onClick={() => openTest(trigger)} />}
                    {canWrite && <Button size="sm" kind="ghost" hasIconOnly renderIcon={Edit} iconDescription="Edit" onClick={() => startEdit(trigger)} />}
                    {canOperator && <Button size="sm" kind="danger--ghost" hasIconOnly renderIcon={TrashCan} iconDescription="Delete" onClick={() => void remove(trigger)} />}
                  </Stack>
                </div>
                {/* The uniform switch, bottom-right of the mini-card: far from
                    the edit/delete buttons so it cannot be hit by accident. */}
                <div style={{ marginTop: '0.5rem', display: 'flex', justifyContent: 'flex-end' }}>
                  <Toggle id={`toggle-${trigger.id}`} labelText="" hideLabel aria-label={t('triggers.toggle_hint') ?? 'Toggle trigger'} toggled={trigger.enabled} disabled={!canWrite} onToggle={() => void toggleEnabled(trigger)} size="sm" />
                </div>
              </Tile>
            </Column>
          )
        })}
      </Grid>

      {/* Outcome history is independent of the configured-trigger text filter. */}
      {(triggers.length > 0 || deliveries.length > 0) && (
        <section aria-label={t('triggers.deliveries_title')} style={{ marginTop: '1.5rem' }}>
          <div style={{ fontSize: '0.875rem', fontWeight: 600, marginBottom: '0.25rem' }}>{t('triggers.deliveries_title')}</div>
          <div style={{ maxWidth: '260px', marginBottom: '0.75rem' }}>
            <label className="toolbar-select" title={t('triggers.history_source')} style={{ display: 'flex' }}>
              <select id="trigger-history-source" aria-label={t('triggers.history_source')} value={deliverySource} onChange={(e) => setDeliverySource(e.target.value)} style={{ width: '100%' }}>
                <option value="">{t('triggers.history_all')}</option>
                <option value="webhook">{`${TYPE_INFO.webhook.icon} ${t('triggers.webhook')}`}</option>
                <option value="event">{`${TYPE_INFO.event.icon} ${t('triggers.event')}`}</option>
                <option value="schedule">{`${TYPE_INFO.schedule.icon} ${t('triggers.schedule')}`}</option>
              </select>
            </label>
          </div>
          {visibleDeliveries.length === 0 ? (
            <p style={{ fontSize: '0.8rem', color: 'var(--tm-text-3)', margin: 0 }}>{t('triggers.delivery_empty')}</p>
          ) : (
            visibleDeliveries.map((e) => {
              const info = DELIVERY_INFO[e.type] ?? DELIVERY_INFO['trigger.rejected']
              const sourceInfo = typeof e.data?.source === 'string' ? TYPE_INFO[e.data.source] : undefined
              const reason = typeof e.data?.reason === 'string' ? e.data.reason : ''
              // Accepted events carry the run in the context; duplicates — in
              // data.run_id; rejected deliveries have no run to link to.
              const runID = typeof e.data?.run_id === 'string' && e.data.run_id
                ? e.data.run_id
                : e.type === 'trigger.accepted' && typeof e.context?.run === 'string' ? e.context.run : ''
              const name = typeof e.data?.trigger_name === 'string' && e.data.trigger_name ? e.data.trigger_name : '—'
              return (
                <div key={e.event_id} style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', flexWrap: 'wrap', padding: '0.4rem 0', borderBottom: '1px solid var(--tm-border)', fontSize: '0.8rem' }}>
                  <span style={{ color: 'var(--tm-text-3)', fontVariantNumeric: 'tabular-nums' }}>{deliveryTime(e.occurred_at)}</span>
                  <span style={{ fontWeight: 600 }}>{name}</span>
                  {sourceInfo && <Tag type={sourceInfo.color} size="sm">{t(sourceInfo.label)}</Tag>}
                  <Tag type={info.tag} size="sm">{t(info.label) ?? info.label}</Tag>
                  {reason && <span style={{ color: 'var(--tm-text-3)', flexBasis: '100%', wordBreak: 'break-word' }}>{reason}</span>}
                  {runID && (
                    <a href={`/agents?project=${encodeURIComponent(e.context?.project ?? '')}&run=${encodeURIComponent(runID)}`} style={{ marginLeft: 'auto' }}>{t('triggers.open_run') ?? 'Open run →'}</a>
                  )}
                </div>
              )
            })
          )}
        </section>
      )}

      {loading && <PageLoading />}

      {/* Create/Edit modal */}
      {showForm && (
        <AppModal onClose={() => void closeForm()} panelStyle={{ width: '600px' }}>
            <Heading>{editing ? (t('triggers.edit_trigger') ?? 'Edit Trigger') : (t('triggers.new_trigger') ?? 'New Trigger')}</Heading>
            <Select id="trigger-type" labelText={t('triggers.type') ?? 'Type'} value={form.type ?? 'schedule'} onChange={(e: React.ChangeEvent<HTMLSelectElement>) => {
              const type = e.target.value as 'schedule' | 'webhook' | 'event'
              const defaultConfig = type === 'schedule'
                ? { cron: '0 9 * * 1-5', prompt: '', timezone: 'UTC' }
                : type === 'webhook'
                ? { path: '', secret: '', prompt_template: '' }
                : { event_type: 'tool.failed', filter: {}, prompt: '' }
              setForm({ ...form, type, config: defaultConfig })
            }}>
              <SelectItem value="schedule" text={`⏰ ${t('triggers.schedule') ?? 'Schedule'}`} />
              <SelectItem value="webhook" text={`🔗 ${t('triggers.webhook') ?? 'Webhook'}`} />
              <SelectItem value="event" text={`📡 ${t('triggers.event') ?? 'Event'}`} />
            </Select>
            <TextInput id="trigger-name" labelText={t('triggers.name') ?? 'Name'} value={form.name ?? ''} onChange={(e: React.ChangeEvent<HTMLInputElement>) => setForm({ ...form, name: e.target.value })} placeholder="Daily report" />
            {/* Routing target (docs/activity-scoping.md §6): the project whose
                sandbox/agents the triggered run works in. */}
            <Select id="trigger-project" labelText={t('triggers.project') ?? 'Project'} value={form.project_id ?? ''} onChange={(e: React.ChangeEvent<HTMLSelectElement>) => setForm({ ...form, project_id: e.target.value })} helperText={form.type === 'webhook' ? (t('triggers.project_helper_webhook') ?? 'Runs execute in this project and the webhook URL embeds it — after moving a trigger, repoint the external system to the new address (the delivery token stays valid).') : (t('triggers.project_helper') ?? 'Runs execute in this project and the webhook URL embeds it.')}>
              {projectOptions.map((p) => <SelectItem key={p.id} value={p.id} text={p.name} />)}
            </Select>
            <Select id="trigger-agent" labelText={t('triggers.agent') ?? 'Agent'} value={form.agent_id ?? ''} onChange={(e: React.ChangeEvent<HTMLSelectElement>) => setForm({ ...form, agent_id: e.target.value })}>
              <SelectItem value="" text={t('triggers.default_agent') ?? 'Default agent'} />
              {agents.filter((a) => !a.project_id || a.project_id === (form.project_id ?? project)).map((a) => <SelectItem key={a.id} value={a.id} text={a.name} />)}
            </Select>

            {/* Org visibility (org-structure.md §46): the unit the trigger
                belongs to; re-scoping after creation is admin-only. */}
            <OrgUnitSelect
              id="trigger-org-unit"
              org={org}
              value={form.org_unit_id ?? ''}
              onChange={(orgUnitID) => setForm({ ...form, org_unit_id: orgUnitID })}
              disabled={!!editing && !org.isAdmin}
            />

            {/* Execution identity (org-structure.md §20): the security context
                the fired run acts under. Empty = legacy behavior (no
                identity-scoped re-checks at fire time). */}
            <Select
              id="trigger-identity"
              labelText={t('triggers.execution_identity') ?? 'Execution identity'}
              value={form.execution_identity_id ?? ''}
              onChange={(e: React.ChangeEvent<HTMLSelectElement>) => setForm({ ...form, execution_identity_id: e.target.value })}
              helperText={t('triggers.identity_helper') ?? 'The permissions the fired run acts under: agents, MCP servers, providers and projects it may touch. Without an identity the run is not permission-scoped.'}
            >
              <SelectItem value="" text={t('triggers.no_identity') ?? 'Without identity (not recommended)'} />
              {identities.map((i) => <SelectItem key={i.id} value={i.id} text={i.name} />)}
            </Select>

            {/* Schedule config */}
            {form.type === 'schedule' && (
              <>
                <TextInput id="trigger-cron" labelText={t('triggers.cron_expression') ?? 'Cron expression'} value={form.config?.cron ?? ''} onChange={(e: React.ChangeEvent<HTMLInputElement>) => setForm({ ...form, config: { ...form.config, cron: e.target.value } })} placeholder="0 9 * * 1-5" helperText={t('triggers.cron_helper') ?? 'minute hour day month weekday — e.g. 0 9 * * 1-5 = weekdays at 9:00'} />
                <TextArea id="trigger-prompt" labelText={t('triggers.prompt') ?? 'Prompt'} value={form.config?.prompt ?? ''} onChange={(e: React.ChangeEvent<HTMLTextAreaElement>) => setForm({ ...form, config: { ...form.config, prompt: e.target.value } })} rows={4} placeholder="Review recent changes and generate a daily summary." />
              </>
            )}

            {/* Webhook config */}
            {form.type === 'webhook' && (
              <>
                <TextInput id="trigger-path" labelText={t('triggers.webhook_path') ?? 'Webhook path'} value={form.config?.path ?? ''} onChange={(e: React.ChangeEvent<HTMLInputElement>) => setForm({ ...form, config: { ...form.config, path: e.target.value } })} placeholder="deploy-notify" helperText={t('triggers.webhook_helper') ?? 'Authorization required: a writer Bearer token, this trigger’s delivery token, Basic (token as password) or ?token= in the URL.'} />
                <div style={{ display: 'flex', alignItems: 'flex-start', gap: '0.5rem', margin: '-0.5rem 0 0.75rem', flexWrap: 'wrap' }}>
                  <span style={{ fontSize: '0.75rem', color: 'var(--tm-text-3)', fontFamily: 'monospace' }}>POST</span>
                  <code style={{ fontSize: '0.7rem', wordBreak: 'break-all', color: 'var(--tm-text-2)', minWidth: 0 }}>{webhookUrlFor(targetProject || '…', form.config?.path || '…')}</code>
                  {!!form.config?.path && (
                    <Button size="sm" kind="ghost" hasIconOnly renderIcon={Copy} iconDescription={t('action.copy') ?? 'Copy'} onClick={() => copyToClipboard(webhookUrlFor(targetProject, form.config?.path ?? ''))} />
                  )}
                </div>
                <TextInput id="trigger-secret" labelText={t('triggers.secret_optional') ?? 'Signing secret (optional)'} value={form.config?.secret ?? ''} onChange={(e: React.ChangeEvent<HTMLInputElement>) => setForm({ ...form, config: { ...form.config, secret: e.target.value } })} placeholder="hmac-secret" helperText={t('triggers.secret_hint') ?? 'When set, deliveries must be signed: X-Temporality-Signature: sha256-<HMAC-SHA256 of the body>'} />
                <TextArea id="trigger-prompt-tpl" labelText={t('triggers.prompt_template') ?? 'Prompt template'} value={form.config?.prompt_template ?? ''} onChange={(e: React.ChangeEvent<HTMLTextAreaElement>) => setForm({ ...form, config: { ...form.config, prompt_template: e.target.value } })} rows={4} placeholder="Deploy completed: {{body.tag}}. Review changes and verify." helperText={t('triggers.prompt_template_helper') ?? 'Use {{body.field}} to insert values from the JSON request body.'} />
                {/* Delivery token exists only for a saved webhook trigger —
                    generation needs the trigger id. The hash itself never
                    leaves the server; the form only tracks set/unset. */}
                {editing && (
                  <div style={{ border: '1px solid var(--tm-border)', borderRadius: '4px', padding: '0.75rem' }}>
                    <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', flexWrap: 'wrap' }}>
                      <span style={{ fontSize: '0.875rem', fontWeight: 600 }}>{t('triggers.token_title') ?? 'Delivery token'}</span>
                      {!!form.config?.auth_token_hash && <Tag type="green" size="sm">{t('triggers.token_active') ?? 'active'}</Tag>}
                    </div>
                    <p style={{ fontSize: '0.75rem', color: 'var(--tm-text-3)', margin: '0.5rem 0' }}>
                      {t('triggers.token_hint') ?? 'A dedicated token for this webhook: put it into the external system (TFS, CI, chat bot) instead of your user token. Send it as Bearer or as the password in Basic auth — it works only on this trigger’s endpoint.'}
                    </p>
                    {tokenError && <InlineNotification kind="error" title={t('action.error') ?? 'Error'} subtitle={tokenError} onClose={() => setTokenError('')} lowContrast style={{ marginBottom: '0.5rem' }} />}
                    <Stack orientation="horizontal" gap={3}>
                      <Button size="sm" kind="secondary" disabled={tokenBusy || !canOperator} onClick={() => void genToken()}>
                        {form.config?.auth_token_hash ? (t('triggers.token_regenerate') ?? 'Regenerate token') : (t('triggers.token_generate') ?? 'Generate token')}
                      </Button>
                      {!!form.config?.auth_token_hash && (
                        <Button size="sm" kind="danger--ghost" disabled={tokenBusy || !canOperator} onClick={() => void revokeToken()}>{t('triggers.token_revoke') ?? 'Revoke'}</Button>
                      )}
                    </Stack>
                  </div>
                )}
              </>
            )}

            {/* Event config: the type comes from the localized catalog
                (eventCatalog.ts) — raw dotted names are meaningless to users.
                A "custom" option keeps types emitted after the catalog valid. */}
            {form.type === 'event' && (
              <>
                <Select
                  id="trigger-event-type"
                  labelText={t('triggers.event_type') ?? 'Event type'}
                  value={((): string => {
                    const current = (form.config?.event_type ?? '') as string
                    if (eventCustomType || (current !== '' && !eventInfo(current))) return '__custom__'
                    return current
                  })()}
                  onChange={(e: React.ChangeEvent<HTMLSelectElement>) => {
                    const value = e.target.value
                    if (value === '__custom__') {
                      setEventCustomType(true)
                      return
                    }
                    setEventCustomType(false)
                    setForm({ ...form, config: { ...form.config, event_type: value } })
                  }}
                >
                  <SelectItem value="" text={t('triggers.event_type_pick') ?? 'Select an event…'} />
                  {localizedEventGroups(locale).map(({ group, events }) => (
                    <SelectItemGroup key={group.id} label={group[locale]}>
                      {events.map((ev) => (
                        <SelectItem key={ev.type} value={ev.type} text={ev.title} />
                      ))}
                    </SelectItemGroup>
                  ))}
                  <SelectItem value="__custom__" text={t('triggers.event_type_custom') ?? 'Other type…'} />
                </Select>
                {/* Below the select: raw input for "Other type…" (or a type
                    unknown to the catalog, loaded from an existing trigger),
                    the catalog description for a known type, nothing if empty. */}
                {(() => {
                  const current = (form.config?.event_type ?? '') as string
                  if (eventCustomType || (current !== '' && !eventInfo(current))) {
                    return (
                      <TextInput
                        id="trigger-event-type-custom"
                        labelText={t('triggers.event_type_custom_label') ?? 'Custom event type'}
                        value={current}
                        onChange={(e: React.ChangeEvent<HTMLInputElement>) => setForm({ ...form, config: { ...form.config, event_type: e.target.value } })}
                        placeholder="tool.failed"
                        helperText={t('triggers.event_type_hint') ?? 'Journal event type to watch.'}
                        style={{ marginBottom: '0.5rem' }}
                      />
                    )
                  }
                  if (current !== '') {
                    return (
                      <p style={{ fontSize: '0.75rem', color: 'var(--tm-text-3)', margin: '-0.25rem 0 0.5rem' }}>
                        <code style={{ fontSize: '0.7rem' }}>{current}</code> — {eventInfo(current)?.[locale].desc}
                      </p>
                    )
                  }
                  return null
                })()}
                {/* Event filter: every entry must hold; empty filter = match all
                    events of the type. Only the validated keys are offered —
                    the server 422s unknown ones at save time. */}
                <div style={{ border: '1px solid var(--tm-border)', borderRadius: '4px', padding: '0.75rem', display: 'flex', flexDirection: 'column', gap: '0.5rem' }}>
                  <div style={{ fontSize: '0.875rem', fontWeight: 600 }}>{t('triggers.event_filter') ?? 'Filter (all entries must match)'}</div>
                  <TextInput id="trigger-event-filter-actor" labelText={t('triggers.event_filter_actor') ?? 'Actor ID'} value={form.config?.filter?.actor_id ?? ''} onChange={(e: React.ChangeEvent<HTMLInputElement>) => setEventFilter('actor_id', e.target.value)} placeholder="kernel-internal" />
                  <TextInput id="trigger-event-filter-project" labelText={t('triggers.event_filter_project') ?? 'Event project'} value={form.config?.filter?.project ?? ''} onChange={(e: React.ChangeEvent<HTMLInputElement>) => setEventFilter('project', e.target.value)} placeholder="omni" />
                  <div style={{ display: 'flex', alignItems: 'flex-end', gap: '0.5rem', flexWrap: 'wrap' }}>
                    <div style={{ flex: '1 1 140px', minWidth: 0 }}>
                      <TextInput id="trigger-event-filter-data-field" labelText={t('triggers.event_filter_data_field') ?? 'Data field'} value={eventDataField} onChange={(e: React.ChangeEvent<HTMLInputElement>) => setEventDataField(e.target.value)} placeholder="status" />
                    </div>
                    <div style={{ flex: '1 1 140px', minWidth: 0 }}>
                      <TextInput id="trigger-event-filter-data-value" labelText={t('triggers.event_filter_data_value') ?? 'Value'} value={eventDataValue} onChange={(e: React.ChangeEvent<HTMLInputElement>) => setEventDataValue(e.target.value)} placeholder="draft" />
                    </div>
                    <Button kind="secondary" disabled={!eventDataField.trim() || !eventDataValue.trim()} onClick={addEventDataFilter}>{t('triggers.event_filter_data_add') ?? 'Add'}</Button>
                  </div>
                  {Object.entries(form.config?.filter ?? {}).filter(([key]) => key.startsWith('data.')).length > 0 && (
                    <div style={{ display: 'flex', gap: '0.25rem', flexWrap: 'wrap' }}>
                      {Object.entries(form.config?.filter ?? {}).filter(([key]) => key.startsWith('data.')).map(([key, value]) => (
                        <DismissibleTag key={key} type="gray" size="sm" text={`${key}=${String(value)}`} title={t('action.delete') ?? 'Delete'} onClose={() => setEventFilter(key, '')} />
                      ))}
                    </div>
                  )}
                  <p style={{ fontSize: '0.75rem', color: 'var(--tm-text-3)', margin: 0 }}>
                    {t('triggers.event_filter_hint') ?? 'Fires on events observed after the trigger is activated; every filter entry must match; events produced by runs started from triggers never re-fire triggers.'}
                  </p>
                </div>
                <TextArea id="trigger-prompt" labelText={t('triggers.prompt') ?? 'Prompt'} value={form.config?.prompt ?? ''} onChange={(e: React.ChangeEvent<HTMLTextAreaElement>) => setForm({ ...form, config: { ...form.config, prompt: e.target.value } })} rows={4} placeholder="A tool failed. Investigate the issue and propose a fix." />
              </>
            )}

            <div className="form-actions">
              <Button kind="secondary" onClick={() => void closeForm()}>{t('action.cancel') ?? 'Cancel'}</Button>
              <Button onClick={() => void save()}>{editing ? (t('action.save') ?? 'Save') : (t('action.create') ?? 'Create')}</Button>
            </div>
        </AppModal>
      )}

      {/* One-time delivery token reveal. Rendered AFTER the form modal so the
          equal z-index stacks it on top (later sibling wins) — it used to sit
          underneath the still-open edit form. */}
      {generatedToken && (
        <AppModal onClose={() => setGeneratedToken(null)} panelStyle={{ width: '600px' }}>
          <Heading>{t('triggers.token_modal_title') ?? 'Webhook delivery token'}</Heading>
          <p style={{ color: 'var(--tm-text-3)', marginBottom: '1rem' }}>{t('triggers.token_modal_hint') ?? 'The token is shown exactly once — copy it now. Lost it? Regenerate.'}</p>
          <div style={{ background: 'var(--tm-elevated)', border: '1px solid var(--tm-border)', borderRadius: '4px', padding: '0.75rem', fontFamily: 'monospace', fontSize: '0.875rem', wordBreak: 'break-all', marginBottom: '1rem' }}>
            {generatedToken}
          </div>
          <div className="form-actions">
            <Button kind="secondary" onClick={() => setGeneratedToken(null)}>{t('action.close') ?? 'Close'}</Button>
            <Button onClick={() => { copyToClipboard(generatedToken); setGeneratedToken(null) }}>{t('triggers.token_copy_close') ?? 'Copy & Close'}</Button>
          </div>
        </AppModal>
      )}
      {/* Test fire: renders the real prompt from demo data and starts a run
          through the same path a live delivery would take. */}
      {testTarget && (
        <AppModal onClose={() => setTestTarget(null)} panelStyle={{ width: '600px' }}>
          <Heading>{t('triggers.test_title') ?? 'Test run'} — {testTarget.name}</Heading>
          {testTarget.type === 'schedule' ? (
            <p style={{ color: 'var(--tm-text-3)', marginBottom: '1rem' }}>{t('triggers.test_schedule_note') ?? 'The prompt is fixed in the trigger config — the test runs with it.'}</p>
          ) : (
            <>
              <p style={{ color: 'var(--tm-text-3)', marginBottom: '0.5rem' }}>{t('triggers.test_payload_hint') ?? 'Demo JSON payload: the prompt template is rendered against it exactly as a live delivery would be.'}</p>
              <TextArea id="trigger-test-payload" labelText={t('triggers.test_payload_label') ?? 'Payload (JSON)'} value={testPayload} onChange={(e: React.ChangeEvent<HTMLTextAreaElement>) => setTestPayload(e.target.value)} rows={8} style={{ marginBottom: '1rem' }} />
            </>
          )}
          {testError && <InlineNotification kind="error" title={t('triggers.test_failed') ?? 'Test failed'} subtitle={testError} onClose={() => setTestError('')} lowContrast style={{ marginBottom: '1rem' }} />}
          {testResult && (
            <InlineNotification kind="success" title={t('triggers.test_success') ?? 'Test run started'} subtitle={t('triggers.test_success_hint') ?? 'The run went through the same path as a live trigger fire.'} lowContrast style={{ marginBottom: '1rem' }} />
          )}
          {testResult && testTarget.project_id && (
            <p style={{ marginBottom: '1rem' }}>
              <a href={`/agents?project=${encodeURIComponent(testTarget.project_id)}&run=${encodeURIComponent(testResult.runId)}`}>{t('triggers.open_run') ?? 'Open run →'}</a>
            </p>
          )}
          <div className="form-actions">
            <Button kind="secondary" onClick={() => setTestTarget(null)}>{t('action.close') ?? 'Close'}</Button>
            <Button onClick={() => void runTest()} disabled={testBusy} renderIcon={Play}>{t('triggers.test_run') ?? 'Run test'}</Button>
          </div>
        </AppModal>
      )}
      {unsavedDialog}
    </div>
  )
}
