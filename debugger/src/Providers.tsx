import { useEffect, useState, useCallback, useMemo } from 'react'
import {
  Button,
  TextInput,
  InlineNotification,
  Tag,
  Tile,
  Grid,
  Column,
  Stack,
  Heading,
  Toggle,
  Select,
  SelectItem,
} from '@carbon/react'
import PageLoading from './PageLoading'
import { Add, Edit, TrashCan, Renew, SendAlt } from '@carbon/icons-react'
import { workspaceApi, type Provider, type Secret } from './workspaceApi'
import { whoami } from './kernelApi'
import { useT } from './i18n'
import ListFilter, { matchesFilter } from './ListFilter'
import AppModal from './Modal'
import { useConfirm } from './ConfirmDialog'
import { useOrgUnits, OrgUnitSelect, OrgBadge } from './orgUnits'
import {
  modelPrices,
  saveModelPrices,
  priceRows,
  buildPricePayload,
  type ModelPrice,
  type PriceDraft,
} from './modelPrices'

function message(error: unknown) { return error instanceof Error ? error.message : 'Request failed' }

// How many model tags a provider card shows before collapsing the rest —
// auto-discovered catalogs can be large and must not flood the grid.
const MODELS_PREVIEW = 8

// model_limits round-trip: per-model output caps ride the form as readable
// "model=tokens" pairs (the KERNEL_RUN_QUOTAS idiom) — "mimo-v2.6-pro=32768".
// Absent pairs fall back to the kernel default (TEMPORALITY_MODEL_MAX_OUTPUT_TOKENS).
function parseModelLimits(raw: string): Record<string, { max_output_tokens?: number }> | undefined {
  const out: Record<string, { max_output_tokens?: number }> = {}
  for (const pair of raw.split(',')) {
    const [name, value] = pair.split('=').map((s) => s.trim())
    const tokens = Number(value)
    if (!name || !Number.isFinite(tokens) || tokens <= 0) continue
    out[name] = { max_output_tokens: Math.round(tokens) }
  }
  return Object.keys(out).length ? out : undefined
}

// The auth kind that swaps the provider onto the native Anthropic Messages
// wire. Kept in sync with workspace.ProviderAuthAnthropicOAuth (Go).
const AUTH_ANTHROPIC_OAUTH = 'anthropic_oauth'

// Claude subscription tokens come from `claude setup-token`; the catalog
// endpoint may not accept them, so the preset seeds the three stable model
// aliases instead of relying on discovery. The user can edit or re-discover.
const CLAUDE_SUBSCRIPTION_SEED_MODELS = ['claude-sonnet-4-5', 'claude-opus-4-5', 'claude-haiku-4-5']
// The secret name a pasted raw subscription token is stored under.
const CLAUDE_TOKEN_SECRET_NAME = 'claude-subscription-token'

// isEnvName matches the UPPER_SNAKE api_key_ref shape the backend resolves
// from the kernel environment (providerEnvNameRe in main.go).
function isEnvName(ref: string): boolean {
  return /^[A-Z][A-Z0-9_]*$/.test(ref)
}

function formatModelLimits(limits?: Record<string, { max_output_tokens?: number }>): string {
  return Object.entries(limits ?? {})
    .filter(([, v]) => (v?.max_output_tokens ?? 0) > 0)
    .map(([name, v]) => `${name}=${v.max_output_tokens}`)
    .join(', ')
}

// The price editor's four-column row: the model, the providers listing it,
// and the two $/1k inputs.
const PRICE_COLUMNS = 'minmax(0, 1.4fr) minmax(0, 1fr) 6.5rem 6.5rem'

export default function Providers() {
  const t = useT()
  const { confirmDialog, dialog: confirmDialogNode } = useConfirm()
  const org = useOrgUnits()
  const [providers, setProviders] = useState<Provider[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [showForm, setShowForm] = useState(false)
  const [editing, setEditing] = useState<Provider | null>(null)
  const [form, setForm] = useState<Partial<Provider>>({})
  // model_limits live in the input as readable "model=tokens" pairs (the
  // KERNEL_RUN_QUOTAS idiom) — kept as raw text so typing stays smooth and
  // parsed into the payload on save.
  const [limitsText, setLimitsText] = useState('')
  const [filter, setFilter] = useState('')
  // Secrets list for the api_key_ref picker: a provider credential is a
  // secret://name reference first, an env name or literal second.
  const [secrets, setSecrets] = useState<Secret[]>([])
  // Catalog discovery (probe) inside the form, and per-card sync state.
  const [fetching, setFetching] = useState(false)
  const [fetchNote, setFetchNote] = useState('')
  const [syncingId, setSyncingId] = useState('')
  const [expanded, setExpanded] = useState<ReadonlySet<string>>(new Set())
  // Token prices (docs/plan-cost-accounting.md): the editor for what
  // KERNEL_MODEL_PRICES used to be the only way to say. The env value is the
  // seed; a saved list replaces it until it is cleared, and a save reaches
  // the running kernel — no restart.
  const [pricesOpen, setPricesOpen] = useState(false)
  const [prices, setPrices] = useState<ModelPrice[]>([])
  const [priceSource, setPriceSource] = useState<'env' | 'db'>('env')
  const [priceDraft, setPriceDraft] = useState<Record<string, PriceDraft>>({})
  const [priceFilter, setPriceFilter] = useState('')
  const [pricesBusy, setPricesBusy] = useState(false)
  const [pricesSaved, setPricesSaved] = useState(false)
  const [pricesError, setPricesError] = useState('')
  // Provider CRUD, catalog probe/sync/test and the price editor are
  // operator-gated server-side; the enabled switch is writer-level.
  const [identity, setIdentity] = useState<{ role: string } | null>(null)
  useEffect(() => { void whoami().then(setIdentity).catch(() => setIdentity(null)) }, [])
  const role = identity?.role ?? ''
  const canOperator = identity !== null && ['operator', 'admin'].includes(role)
  const canWrite = identity !== null && ['writer', 'operator', 'admin'].includes(role)
  // Rows come from the providers' catalogs plus whatever is already priced —
  // a price can outlive the provider that produced it.
  const priceRowList = useMemo(() => priceRows(providers, prices), [providers, prices])
  const visiblePriceRows = priceRowList.filter((row) => matchesFilter(priceFilter, row.model, ...row.providers))

  const visibleProviders = providers.filter((p) => matchesFilter(filter, p.name, p.base_url, p.id, ...(p.models ?? [])))

  const load = useCallback(async () => {
    setLoading(true)
    try {
      const data = await workspaceApi.listProviders()
      setProviders(data.providers ?? [])
    } catch (f) { setError(message(f)) }
    finally { setLoading(false) }
  }, [])

  useEffect(() => { void load() }, [load])

  const startCreate = () => {
    setEditing(null)
    setForm({ name: '', base_url: '', api_key_ref: '', models: [], max_concurrent_requests: 4 })
    setLimitsText('')
    setFetchNote('')
    loadSecretOptions()
    setShowForm(true)
  }

  const startEdit = (p: Provider) => {
    setEditing(p)
    setForm({ ...p })
    setLimitsText(formatModelLimits(p.model_limits))
    setFetchNote('')
    loadSecretOptions()
    setShowForm(true)
  }

  const loadSecretOptions = () => {
    workspaceApi.listSecrets()
      .then((data) => setSecrets(data.secrets ?? []))
      .catch(() => setSecrets([])) // picker is optional; the field works without it
  }

  // A pasted raw subscription token is too valuable to store as a plaintext
  // literal: wrap it into a builtin secret (create or rotate) and point
  // api_key_ref at it. Falls back to the literal on any failure — the
  // backend accepts it, the token just loses the envelope protection.
  const ensureClaudeTokenSecret = async (): Promise<string | null> => {
    const raw = (form.api_key_ref ?? '').trim()
    if (!raw || raw.startsWith('secret://') || isEnvName(raw)) return null
    try {
      const existing = await workspaceApi.listSecrets()
      const found = (existing.secrets ?? []).find((s) => s.name === CLAUDE_TOKEN_SECRET_NAME)
      if (found) {
        await workspaceApi.updateSecret(found.id, { value: raw })
      } else {
        await workspaceApi.createSecret({ name: CLAUDE_TOKEN_SECRET_NAME, provider: 'builtin', value: raw })
      }
      return `secret://${CLAUDE_TOKEN_SECRET_NAME}`
    } catch {
      return null
    }
  }

  const save = async () => {
    if (!form.name?.trim() || !form.base_url?.trim()) return
    setLoading(true); setError('')
    let payload: Partial<Provider> = { ...form, model_limits: parseModelLimits(limitsText) }
    try {
      if ((form.auth ?? '') === AUTH_ANTHROPIC_OAUTH) {
        const secretRef = await ensureClaudeTokenSecret()
        if (secretRef) payload = { ...payload, api_key_ref: secretRef }
      }
      if (editing) {
        await workspaceApi.updateProvider(editing.id, payload)
        // PUT payloads ignore org bindings: re-scoping goes through the admin
        // binding endpoint (docs/org-structure.md §39).
        if (org.isAdmin && (form.org_unit_id ?? '') !== (editing.org_unit_id ?? '')) {
          await workspaceApi.setResourceBinding('provider', editing.id, form.org_unit_id ?? '')
        }
      } else {
        await workspaceApi.createProvider(payload as Provider & { name: string; base_url: string })
      }
      setShowForm(false); setEditing(null)
      void load()
    } catch (f) { setError(message(f)) }
    finally { setLoading(false) }
  }

  const remove = async (p: Provider) => {
    if (!(await confirmDialog({ title: t('providers.delete_confirm', { name: p.name }) ?? `Delete provider "${p.name}"?`, body: t('action.delete_warning') ?? 'This cannot be undone.', danger: true, confirmLabel: t('action.delete') ?? 'Delete' }))) return
    setLoading(true); setError('')
    try {
      await workspaceApi.deleteProvider(p.id)
      void load()
    } catch (f) { setError(message(f)) }
    finally { setLoading(false) }
  }

  // Discover previews the catalog straight from the form's base URL/key —
  // works for unsaved providers too, nothing is persisted.
  const discoverModels = async () => {
    if (!form.base_url?.trim()) return
    setFetching(true); setFetchNote('')
    try {
      const data = await workspaceApi.probeProviderModels({ base_url: form.base_url.trim(), api_key_ref: form.api_key_ref ?? '', auth: form.auth ?? '' })
      setForm((f) => ({ ...f, models: data.models ?? [] }))
      setFetchNote(t('providers.fetched_n', { count: String(data.count ?? 0) }) ?? `${data.count ?? 0}`)
    } catch (f) {
      setFetchNote(`${t('providers.fetch_failed') ?? 'Failed'}: ${message(f)}`)
    } finally { setFetching(false) }
  }

  // The runtime-path check: one minimal chat completion with the STORED
  // credential. probe-models green + test red = the gateway authorizes
  // /models but not /chat/completions (different route, header or model
  // access) — the raw upstream body shows which.
  const [testingId, setTestingId] = useState('')
  const [testOpen, setTestOpen] = useState<Provider | null>(null)
  const [testModel, setTestModel] = useState('')
  const [testResult, setTestResult] = useState<{ ok: boolean; requestText: string; responseText: string } | null>(null)
  const openTest = (p: Provider) => {
    setTestOpen(p)
    setTestModel(p.models?.[0] ?? '')
    setTestResult(null)
  }
  const testGeneration = async () => {
    const p = testOpen
    if (!p) return
    setTestingId(p.id); setTestResult(null); setError('')
    try {
      const data = await workspaceApi.testProviderGeneration(p.id, testModel || undefined)
      const requestText = [
        data.request.method + ' ' + data.request.url,
        ...Object.entries(data.request.headers ?? {}).map(([k, v]) => k + ': ' + v),
        '',
        data.request.body,
      ].join('\n')
      const responseText = [
        'HTTP ' + data.response.status,
        ...Object.entries(data.response.headers ?? {}).map(([k, v]) => k + ': ' + v),
        '',
        data.response.body,
      ].join('\n')
      setTestResult({ ok: data.ok, requestText, responseText })
    } catch (f) {
      setTestResult({ ok: false, requestText: '', responseText: message(f) })
    }
  }

  // The uniform switch (the trigger pattern): a disabled provider does not
  // serve model calls. Optimistic flip, rollback on failure.
  const toggleProviderEnabled = async (p: Provider) => {
    const next = p.enabled === false
    setProviders((prev) => prev.map((x) => (x.id === p.id ? { ...x, enabled: next } : x)))
    try {
      const updated = await workspaceApi.setProviderEnabled(p.id, next)
      setProviders((prev) => prev.map((x) => (x.id === p.id ? updated : x)))
    } catch (f) {
      setProviders((prev) => prev.map((x) => (x.id === p.id ? { ...x, enabled: p.enabled } : x)))
      setError(message(f))
    }
  }

  // Sync mirrors the stored provider's catalog now (the background loop
  // already does this on a schedule; this covers "do it immediately").
  const syncProvider = async (p: Provider) => {
    setSyncingId(p.id); setError('')
    try {
      await workspaceApi.refreshProviderModels(p.id)
      await load()
    } catch (f) { setError(message(f)) }
    finally { setSyncingId('') }
  }

  // The price editor opens with the EFFECTIVE list (saved, else the env seed)
  // and one draft row per model; nothing is written until Save.
  const openPrices = async () => {
    setPricesOpen(true)
    setPricesError(''); setPricesSaved(false); setPriceFilter('')
    try {
      const data = await modelPrices()
      setPrices(data.prices)
      setPriceSource(data.source)
      const draft: Record<string, PriceDraft> = {}
      for (const price of data.prices) {
        draft[price.model] = { prompt: String(price.prompt_per_1m), completion: String(price.completion_per_1m) }
      }
      setPriceDraft(draft)
    } catch (f) { setPricesError(message(f)) }
  }

  const savePrices = async () => {
    const { prices: payload, invalid } = buildPricePayload(priceRowList, priceDraft)
    if (invalid.length > 0) {
      setPricesError(t('providers.prices_invalid', { models: invalid.join(', ') }) ?? `Not a number: ${invalid.join(', ')}`)
      return
    }
    setPricesBusy(true); setPricesError(''); setPricesSaved(false)
    try {
      const data = await saveModelPrices(payload)
      setPrices(data.prices)
      setPriceSource(data.source)
      setPricesSaved(true)
      window.setTimeout(() => setPricesSaved(false), 2000)
    } catch (f) { setPricesError(message(f)) }
    finally { setPricesBusy(false) }
  }

  return (
    <div data-learn="page.providers" style={{ padding: '1rem' }}>
      {confirmDialogNode}
      {error && <InlineNotification kind="error" title={t('action.error') ?? 'Error'} subtitle={error} onClose={() => setError('')} lowContrast style={{ marginBottom: '1rem' }} />}

      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '0.5rem' }}>
        <Heading>{t('providers.title') ?? 'Model Providers'}</Heading>
        <div style={{ display: 'flex', gap: '0.5rem' }}>
          {canOperator && <Button kind="secondary" onClick={() => void openPrices()}>{t('providers.prices_button') ?? 'Token prices'}</Button>}
          {canOperator && <Button renderIcon={Add} onClick={startCreate}>{t('providers.new_provider') ?? 'New Provider'}</Button>}
        </div>
      </div>
      <div style={{ position: 'sticky', top: '3rem', background: 'var(--tm-bg)', zIndex: 1, paddingBottom: '0.5rem', marginBottom: '0.5rem', maxWidth: '420px' }}>
        <ListFilter value={filter} onChange={setFilter} placeholder={t('common.filter_providers') ?? 'Filter providers…'} />
      </div>

      <Grid>
        {visibleProviders.map((p) => (
          <Column key={p.id} sm={4} md={4} lg={4}>
            <Tile style={{ marginBottom: '0.75rem', opacity: p.enabled === false ? 0.5 : 1, display: 'flex', flexDirection: 'column' }}>
              <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start', flex: 1 }}>
                <div>
                  <div style={{ display: 'flex', alignItems: 'center', gap: '0.3rem', flexWrap: 'wrap' }}>
                    <strong>{p.name}</strong>
                    <OrgBadge orgUnitID={p.org_unit_id} org={org} />
                    {p.labels?.models_source === 'manual'
                      ? <Tag type="gray" size="sm">{t('providers.catalog_manual') ?? 'manual'}</Tag>
                      : (p.models?.length ? <Tag type="green" size="sm">{t('providers.catalog_auto') ?? 'auto'}</Tag> : null)}
                  </div>
                  <p style={{ color: 'var(--tm-text-3)', fontSize: '0.75rem', marginTop: '0.25rem', wordBreak: 'break-all' }}>{p.base_url}</p>
                  {p.api_key_ref && (
                    <Tag type="gray" size="sm" style={{ marginTop: '0.25rem' }}>
                      {p.api_key_ref.startsWith('secret://') ? `secret: ${p.api_key_ref.slice('secret://'.length)}` : 'key: ••••••••'}
                    </Tag>
                  )}
                  {p.auth === AUTH_ANTHROPIC_OAUTH && (
                    <Tag type="purple" size="sm" style={{ marginTop: '0.25rem' }}>
                      {t('providers.oauth_badge') ?? 'Claude subscription'}
                    </Tag>
                  )}
                  {p.models?.length ? (
                    <div style={{ display: 'flex', gap: '0.25rem', flexWrap: 'wrap', marginTop: '0.5rem' }}>
                      {(expanded.has(p.id) ? p.models : p.models.slice(0, MODELS_PREVIEW)).map((m) => <Tag key={m} type="blue" size="sm">{m}</Tag>)}
                      {p.models.length > MODELS_PREVIEW && !expanded.has(p.id) && (
                        <Tag size="sm" type="outline" style={{ cursor: 'pointer' }} onClick={() => setExpanded(new Set([...expanded, p.id]))}>
                          {t('providers.more_models', { count: String(p.models.length - MODELS_PREVIEW) }) ?? `+${p.models.length - MODELS_PREVIEW}`}
                        </Tag>
                      )}
                    </div>
                  ) : <p style={{ color: 'var(--tm-text-3)', fontSize: '0.75rem', marginTop: '0.5rem' }}>{t('providers.no_models') ?? 'No models listed'}</p>}
                </div>
                <Stack orientation="vertical" gap={1} style={{ flexShrink: 0 }}>
                  {canOperator && <Button size="sm" kind="ghost" hasIconOnly renderIcon={Renew} iconDescription={t('providers.sync_now') ?? 'Sync catalog now'}
                    disabled={syncingId === p.id} onClick={() => void syncProvider(p)} />}
                  {canOperator && <Button size="sm" kind="ghost" hasIconOnly renderIcon={SendAlt} iconDescription={t('providers.test_generation') ?? 'Test generation'}
                    onClick={() => openTest(p)} />}
                  {canOperator && <Button size="sm" kind="ghost" hasIconOnly renderIcon={Edit} iconDescription="Edit" onClick={() => startEdit(p)} />}
                  {canOperator && <Button size="sm" kind="danger--ghost" hasIconOnly renderIcon={TrashCan} iconDescription="Delete" onClick={() => void remove(p)} />}
                </Stack>
              </div>
              {/* The uniform switch, bottom-right of the mini-card: a disabled
                  provider does not serve model calls. */}
              <div style={{ display: 'flex', justifyContent: 'flex-end', marginTop: '0.5rem', paddingTop: '0.4rem', borderTop: '1px solid var(--tm-border)' }} title={t('providers.enabled_hint') ?? 'Disabled providers do not serve model calls'}>
                <Toggle id={`provider-enabled-${p.id}`} labelText="" hideLabel aria-label={t('providers.enabled_hint') ?? 'Toggle provider'} toggled={p.enabled !== false} onToggle={() => void toggleProviderEnabled(p)} disabled={!canWrite} size="sm" />
              </div>
            </Tile>
          </Column>
        ))}
      </Grid>

      {testOpen && (
        <AppModal onClose={() => setTestOpen(null)} panelStyle={{ width: '520px' }}>
          <Heading>{t('providers.test_generation') ?? 'Test generation'}</Heading>
          <p style={{ color: 'var(--tm-text-3)', fontSize: '0.8rem', margin: '0.25rem 0 0.75rem' }}>
            {t('providers.test_hint') ?? 'One minimal chat completion with the stored key — the same path a model call takes.'}
          </p>
          <Stack gap={3}>
            <Select
              id="provider-test-model"
              labelText={t('providers.test_model_label') ?? 'Model to test'}
              value={testModel}
              onChange={(e: React.ChangeEvent<HTMLSelectElement>) => setTestModel(e.target.value)}
            >
              {(testOpen.models ?? []).map((m) => <SelectItem key={m} value={m} text={m} />)}
            </Select>
            {testResult && (
              <>
                <InlineNotification
                  kind={testResult.ok ? 'success' : 'error'}
                  lowContrast
                  hideCloseButton
                  title={testResult.ok
                    ? (t('providers.test_ok') ?? 'Generation works with the stored key.')
                    : (t('providers.test_failed_generic') ?? 'The provider rejected this request — see the request/response pair below.')}
                />
                <div style={{ display: 'grid', gap: '0.5rem' }}>
                  <div>
                    <div style={{ fontSize: '0.7rem', color: 'var(--tm-text-3)', marginBottom: '0.2rem' }}>{t('providers.test_request') ?? 'Request'}</div>
                    <pre className="provider-test-block">{testResult.requestText}</pre>
                  </div>
                  <div>
                    <div style={{ fontSize: '0.7rem', color: 'var(--tm-text-3)', marginBottom: '0.2rem' }}>{t('providers.test_response') ?? 'Response'}</div>
                    <pre className="provider-test-block">{testResult.responseText}</pre>
                  </div>
                </div>
              </>
            )}
            <div className="form-actions">
              <Button kind="secondary" onClick={() => setTestOpen(null)}>{t('action.close') ?? 'Close'}</Button>
              <Button onClick={() => void testGeneration()} disabled={testingId === testOpen.id || !testModel}>
                {testingId === testOpen.id ? (t('providers.testing') ?? 'Testing…') : (t('providers.test_run') ?? 'Run test')}
              </Button>
            </div>
          </Stack>
        </AppModal>
      )}

      {/* Token prices: dollars per million tokens — the unit a price page
          quotes — one row per model. The list
          is the effective one — a saved list replaces KERNEL_MODEL_PRICES —
          and rows come from the providers' catalogs plus whatever is already
          priced. */}
      {pricesOpen && (
        <AppModal onClose={() => setPricesOpen(false)} panelStyle={{ width: '700px', maxHeight: '82vh' }}>
          <Heading>{t('providers.prices_title') ?? 'Token prices'}</Heading>
          <p style={{ color: 'var(--tm-text-3)', fontSize: '0.78rem', margin: '0.25rem 0 0.75rem' }}>
            {t('providers.prices_hint') ?? 'Dollars per 1,000,000 tokens — as a vendor price page quotes. An empty row means the cost is not counted. A saved list replaces KERNEL_MODEL_PRICES until it is cleared.'}
          </p>
          <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', marginBottom: '0.5rem' }}>
            <Tag type={priceSource === 'db' ? 'green' : 'gray'} size="sm">
              {priceSource === 'db' ? (t('providers.prices_source_db') ?? 'saved in the UI') : (t('providers.prices_source_env') ?? 'from KERNEL_MODEL_PRICES')}
            </Tag>
            {pricesSaved && <Tag type="green" size="sm">✓ {t('providers.prices_saved') ?? 'Saved'}</Tag>}
            <span style={{ marginLeft: 'auto', minWidth: '14rem' }}>
              <ListFilter value={priceFilter} onChange={setPriceFilter} placeholder={t('providers.prices_filter') ?? 'Filter models…'} />
            </span>
          </div>
          {pricesError && (
            <InlineNotification kind="error" lowContrast hideCloseButton title={t('action.error') ?? 'Error'} subtitle={pricesError} style={{ marginBottom: '0.5rem' }} />
          )}
          <div style={{ overflowY: 'auto', maxHeight: '48vh', border: '1px solid var(--tm-border)', borderRadius: '6px' }}>
            <div style={{ display: 'grid', gridTemplateColumns: PRICE_COLUMNS, gap: '0.4rem', padding: '0.45rem 0.6rem', fontSize: '0.68rem', color: 'var(--tm-text-3)', position: 'sticky', top: 0, background: 'var(--tm-bg)', borderBottom: '1px solid var(--tm-border)' }}>
              <span>{t('providers.prices_col_model') ?? 'Model'}</span>
              <span>{t('providers.prices_col_provider') ?? 'Provider'}</span>
              <span>{t('providers.prices_col_prompt') ?? 'Prompt $ / 1M'}</span>
              <span>{t('providers.prices_col_completion') ?? 'Completion $ / 1M'}</span>
            </div>
            {visiblePriceRows.length === 0 ? (
              <p style={{ color: 'var(--tm-text-3)', fontSize: '0.75rem', padding: '0.6rem' }}>
                {t('providers.prices_empty') ?? 'No models — list one on a provider first.'}
              </p>
            ) : visiblePriceRows.map((row) => (
              <div key={row.model} style={{ display: 'grid', gridTemplateColumns: PRICE_COLUMNS, gap: '0.4rem', padding: '0.3rem 0.6rem', alignItems: 'center', borderBottom: '1px solid var(--tm-border)' }}>
                <span style={{ fontSize: '0.78rem', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }} title={row.model}>{row.model}</span>
                <span style={{ fontSize: '0.7rem', color: 'var(--tm-text-3)', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }} title={row.providers.join(', ')}>
                  {row.providers.length > 0 ? row.providers.join(', ') : '—'}
                </span>
                <TextInput
                  id={`price-prompt-${row.model}`}
                  type="number" min={0} step="0.01"
                  labelText={t('providers.prices_col_prompt') ?? 'Prompt $ / 1M'} hideLabel
                  value={priceDraft[row.model]?.prompt ?? ''}
                  onChange={(e: React.ChangeEvent<HTMLInputElement>) => setPriceDraft((current) => ({ ...current, [row.model]: { prompt: e.target.value, completion: current[row.model]?.completion ?? '' } }))}
                />
                <TextInput
                  id={`price-completion-${row.model}`}
                  type="number" min={0} step="0.01"
                  labelText={t('providers.prices_col_completion') ?? 'Completion $ / 1M'} hideLabel
                  value={priceDraft[row.model]?.completion ?? ''}
                  onChange={(e: React.ChangeEvent<HTMLInputElement>) => setPriceDraft((current) => ({ ...current, [row.model]: { prompt: current[row.model]?.prompt ?? '', completion: e.target.value } }))}
                />
              </div>
            ))}
          </div>
          <div className="form-actions">
            <Button kind="secondary" onClick={() => setPricesOpen(false)}>{t('action.cancel') ?? 'Cancel'}</Button>
            <Button onClick={() => void savePrices()} disabled={pricesBusy}>{t('action.save') ?? 'Save'}</Button>
          </div>
        </AppModal>
      )}

      {showForm && (
        <AppModal onClose={() => { setShowForm(false); setEditing(null) }}>
            <Heading>{editing ? (t('providers.edit_provider') ?? 'Edit Provider') : (t('providers.new_provider') ?? 'New Provider')}</Heading>
            <Stack gap={3}>
              <TextInput id="prov-name" labelText={t('providers.name_label') ?? 'Name'} value={form.name ?? ''} onChange={(e: React.ChangeEvent<HTMLInputElement>) => setForm({ ...form, name: e.target.value })} placeholder="z.ai" autoFocus />
              <TextInput id="prov-url" labelText={t('providers.url_label') ?? 'Base URL'} value={form.base_url ?? ''} onChange={(e: React.ChangeEvent<HTMLInputElement>) => setForm({ ...form, base_url: e.target.value })} placeholder="https://api.z-ai.com/v1" />
              {/* One-click presets for the hosts people reach for first; everything
          OpenAI-compatible works by URL. The Claude subscription preset swaps
          the provider onto the native /v1/messages wire. */}
              <div style={{ display: 'flex', gap: '0.3rem', flexWrap: 'wrap', marginTop: '0.25rem' }}>
                {[
                  { label: 'Anthropic', url: 'https://api.anthropic.com/v1' },
                  { label: 'OpenRouter', url: 'https://openrouter.ai/api/v1' },
                  { label: t('providers.preset_claude_sub') ?? 'Claude (subscription)', url: 'https://api.anthropic.com/v1', auth: AUTH_ANTHROPIC_OAUTH },
                ].map((preset) => (
                  <Tag
                    key={preset.label}
                    size="sm"
                    type={form.base_url === preset.url && (form.auth ?? '') === (preset.auth ?? '') ? 'green' : 'outline'}
                    style={{ cursor: 'pointer' }}
                    onClick={() => setForm((f) => ({
                      ...f,
                      base_url: preset.url,
                      auth: preset.auth,
                      name: f.name?.trim() || preset.label,
                      // Seed the stable aliases for a subscription provider —
                      // the catalog endpoint may not open with an OAuth token.
                      models: preset.auth && !(f.models?.length) ? CLAUDE_SUBSCRIPTION_SEED_MODELS : f.models,
                    }))}
                  >
                    {preset.label}
                  </Tag>
                ))}
              </div>
              {(form.auth ?? '') === AUTH_ANTHROPIC_OAUTH && (
                <InlineNotification kind="info" lowContrast hideCloseButton
                  title={t('providers.oauth_instructions_title') ?? 'Claude subscription (Claude Code)'}
                  subtitle={t('providers.oauth_instructions') ?? '1) Install Claude Code. 2) Run claude setup-token. 3) Paste the token below.'} />
              )}
              <TextInput id="prov-key" labelText={(form.auth ?? '') === AUTH_ANTHROPIC_OAUTH ? (t('providers.oauth_token_label') ?? 'OAuth token (claude setup-token)') : (t('providers.key_label') ?? 'API Key')} value={form.api_key_ref ?? ''} onChange={(e: React.ChangeEvent<HTMLInputElement>) => setForm({ ...form, api_key_ref: e.target.value })} placeholder={(form.auth ?? '') === AUTH_ANTHROPIC_OAUTH ? 'sk-ant-oat01-…' : 'secret://my-api-key, Z_AI_API_KEY or the key itself'} helperText={(form.auth ?? '') === AUTH_ANTHROPIC_OAUTH ? (t('providers.oauth_key_helper') ?? 'A pasted token is stored as secret://claude-subscription-token; secret://name and ENV_NAME work as-is.') : (t('providers.key_helper') ?? 'secret://name (recommended), an env var name, or the key itself')} />
              {secrets.length > 0 && (
                <div style={{ display: 'flex', gap: '0.3rem', flexWrap: 'wrap', marginTop: '0.25rem' }}>
                  {secrets.map((s) => (
                    <Tag key={s.id} size="sm" type={form.api_key_ref === `secret://${s.name}` ? 'green' : 'outline'} style={{ cursor: 'pointer' }} onClick={() => setForm({ ...form, api_key_ref: `secret://${s.name}` })}>
                      secret://{s.name}
                    </Tag>
                  ))}
                </div>
              )}
              <TextInput id="prov-concurrency" type="number" min={1} max={128} labelText={t('providers.concurrency_label') ?? 'Concurrent requests'} value={String(form.max_concurrent_requests ?? 4)} onChange={(e: React.ChangeEvent<HTMLInputElement>) => setForm({ ...form, max_concurrent_requests: Number(e.target.value) })} helperText={t('providers.concurrency_helper') ?? 'Maximum in-flight model requests; 4 is a safe default for providers with strict rate limits.'} />
              <div>
                <TextInput id="prov-models" labelText={t('providers.models_label') ?? 'Models (comma-separated)'} value={form.models?.join(', ') ?? ''} onChange={(e: React.ChangeEvent<HTMLInputElement>) => setForm({ ...form, models: e.target.value.split(',').map((m) => m.trim()).filter(Boolean) })} placeholder="z-ai-turbo, z-ai-pro"
                  helperText={t('providers.models_helper') ?? 'Leave empty to auto-discover from the provider'} />
                <TextInput id="prov-model-limits" labelText={t('providers.model_limits_label') ?? 'Output caps (model=tokens, comma-separated)'} value={limitsText} onChange={(e: React.ChangeEvent<HTMLInputElement>) => setLimitsText(e.target.value)} placeholder="mimo-v2.6-pro=32768"
                  helperText={t('providers.model_limits_helper') ?? 'Optional per-model generation cap; empty falls back to the kernel default'} />
                <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', marginTop: '-0.5rem' }}>
                  <Button size="sm" kind="secondary" renderIcon={Renew} disabled={fetching || !canOperator || !form.base_url?.trim()} onClick={() => void discoverModels()}>
                    {fetching ? (t('providers.fetching_models') ?? 'Discovering…') : (t('providers.fetch_models') ?? 'Discover models')}
                  </Button>
                  {fetchNote && <span style={{ fontSize: '0.75rem', color: 'var(--tm-text-3)' }}>{fetchNote}</span>}
                </div>
                {(form.auth ?? '') === AUTH_ANTHROPIC_OAUTH && (
                  <p style={{ fontSize: '0.72rem', color: 'var(--tm-text-3)', margin: '0.25rem 0 0' }}>
                    {t('providers.oauth_catalog_hint') ?? 'If the catalog does not open with a subscription token, keep the seeded list or type models manually (e.g. claude-sonnet-4-5).'}</p>
                )}
              </div>
              {org.units.length > 0 && (
                <>
                  <OrgUnitSelect
                    id="prov-org"
                    value={form.org_unit_id ?? ''}
                    onChange={(orgUnitID) => setForm({ ...form, org_unit_id: orgUnitID })}
                    org={org}
                    disabled={!!editing && !org.isAdmin}
                  />
                  {!!editing && !org.isAdmin && (
                    <p style={{ fontSize: '0.7rem', color: 'var(--tm-text-3)', margin: 0 }}>{t('org.binding_admin_only') ?? 'Only an administrator can change the availability of an existing resource.'}</p>
                  )}
                </>
              )}
              <div className="form-actions">
                <Button kind="secondary" onClick={() => { setShowForm(false); setEditing(null) }}>{t('action.cancel') ?? 'Cancel'}</Button>
                <Button onClick={() => void save()}>{editing ? (t('action.save') ?? 'Save') : (t('action.create') ?? 'Create')}</Button>
              </div>
            </Stack>
        </AppModal>
      )}

      {loading && <PageLoading />}
    </div>
  )
}
