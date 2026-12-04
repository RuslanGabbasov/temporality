import { useEffect, useState, useCallback } from 'react'
import {
  Button,
  TextInput,
  TextArea,
  InlineNotification,
  Tag,
  Tile,
  Grid,
  Column,
  Stack,
  Heading,
  Select,
  SelectItem,
  Checkbox,
  Toggle,
} from '@carbon/react'
import PageLoading from './PageLoading'
import { Add, Edit, TrashCan } from '@carbon/icons-react'
import { workspaceApi, type MCPServer, type MCPToolInfo } from './workspaceApi'
import { whoami } from './kernelApi'
import { useT } from './i18n'
import ListFilter, { matchesFilter } from './ListFilter'
import AppModal from './Modal'
import { useConfirm } from './ConfirmDialog'
import { useOrgUnits, OrgUnitSelect, OrgBadge } from './orgUnits'

function message(error: unknown) { return error instanceof Error ? error.message : 'Request failed' }

/** Card view of a server address: one ellipsized line, and the credentials
 *  some servers demand inside the URL (token=/key=/password= params, or a
 *  user:password@host pair) never render — neither in the line nor in the
 *  hover tooltip. The full address stays available in the edit form. */
export function maskServerAddress(raw: string): string {
  let address = raw
  // user:password@host → the pair collapses to •••
  address = address.replace(/(https?:\/\/|^)([^:\/?#]+):([^@\/?#]+)@/, '$1•••@')
  // token=…/key=…/api_key=…/password=… query values → •••
  address = address.replace(/([?&](?:api_?key|token|key|secret|password|access_?token)=)[^&]*/gi, '$1•••')
  return address
}

type ServerForm = Partial<MCPServer> & { envText?: string; headersText?: string; timeoutSec?: string }

export default function Mcp() {
  const t = useT()
  const { confirmDialog, dialog: confirmDialogNode } = useConfirm()
  const org = useOrgUnits()
  const [servers, setServers] = useState<MCPServer[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [showForm, setShowForm] = useState(false)
  const [editing, setEditing] = useState<MCPServer | null>(null)
  const [form, setForm] = useState<ServerForm>({})
  const [discovered, setDiscovered] = useState<MCPToolInfo[]>([])
  const [discovering, setDiscovering] = useState(false)
  const [discoverError, setDiscoverError] = useState('')
  const [filter, setFilter] = useState('')
  // Role gates mirror the kernel: create/update/enable/discover are RoleWriter,
  // delete is RoleOperator. Fail-closed until whoami resolves.
  const [canWrite, setCanWrite] = useState(false)
  const [canOperator, setCanOperator] = useState(false)
  useEffect(() => {
    void whoami().then((identity) => {
      setCanWrite(['writer', 'operator', 'admin'].includes(identity.role))
      setCanOperator(['operator', 'admin'].includes(identity.role))
    }).catch(() => { setCanWrite(false); setCanOperator(false) })
  }, [])

  const visibleServers = servers.filter((s) => matchesFilter(filter, s.name, s.id, s.command, s.url))

  const load = useCallback(async () => {
    setLoading(true)
    try {
      const data = await workspaceApi.listMCPServers()
      setServers(data.servers ?? [])
    } catch (f) { setError(message(f)) }
    finally { setLoading(false) }
  }, [])

  useEffect(() => { void load() }, [load])

  // The uniform switch (the trigger pattern): the registry refresher applies
  // it on its next pass — a disabled server's tools drop out of every run.
  const toggleMCPServerEnabled = async (s: MCPServer) => {
    const next = !s.enabled
    setServers((prev) => prev.map((x) => (x.id === s.id ? { ...x, enabled: next } : x)))
    try {
      const updated = await workspaceApi.setMCPServerEnabled(s.id, next)
      setServers((prev) => prev.map((x) => (x.id === s.id ? updated : x)))
    } catch (f) {
      setServers((prev) => prev.map((x) => (x.id === s.id ? { ...x, enabled: s.enabled } : x)))
      setError(message(f))
    }
  }

  const startCreate = () => {
    setEditing(null)
    setDiscovered([])
    setDiscoverError('')
    setForm({ name: '', type: 'stdio', command: '', args: [], env: [], headers: {}, allowed_tools: [], approval_tools: [], enabled: true, envText: '', headersText: '', timeoutSec: '' })
    setShowForm(true)
  }

    // The edit dialog's copy of the uniform switch: applied through the
  // /enabled endpoint after the config save (the PUT never carries it).
  const [formEnabled, setFormEnabled] = useState(true)

  const startEdit = (s: MCPServer) => {
    setEditing(s)
    setFormEnabled(s.enabled)
    setDiscovered([])
    setDiscoverError('')
    setForm({ ...s, envText: (s.env ?? []).join('\n'), headersText: Object.entries(s.headers ?? {}).map(([k, v]) => `${k}: ${v}`).join('\n'), timeoutSec: s.timeout_ms ? String(Math.round(s.timeout_ms / 1000)) : '' })
    setShowForm(true)
  }

  const toPayload = (): Partial<MCPServer> & { name: string } => {
    const env = (form.envText ?? '').split('\n').map((l) => l.trim()).filter(Boolean)
    const headers: Record<string, string> = {}
    for (const line of (form.headersText ?? '').split('\n')) {
      const idx = line.indexOf(':')
      if (idx > 0) headers[line.slice(0, idx).trim()] = line.slice(idx + 1).trim()
    }
    const args = form.args ?? []
    return {
      id: form.id,
      name: form.name ?? '',
      type: form.type ?? 'stdio',
      url: form.url ?? '',
      command: form.command ?? '',
      args,
      env,
      headers,
      allowed_tools: form.allowed_tools ?? [],
      approval_tools: form.approval_tools ?? [],
      enabled: form.enabled ?? true,
      // The card asks in seconds; the wire contract is milliseconds.
      timeout_ms: timeoutSecToMs(form.timeoutSec),
      org_unit_id: form.org_unit_id,
    }
  }

  // The card's timeout field is in seconds; the API contract is milliseconds.
  // Empty/0/garbage = unset (the kernel default ceiling, 10 minutes).
  function timeoutSecToMs(value: string | number | undefined): number {
    const n = Number(value ?? 0)
    if (!Number.isFinite(n) || n <= 0) return 0
    return Math.min(86400, Math.round(n)) * 1000
  }

  const discover = async () => {
    setDiscovering(true); setDiscoverError(''); setDiscovered([])
    try {
      const data = await workspaceApi.discoverMCPServer(toPayload())
      setDiscovered(data.tools ?? [])
    } catch (f) {
      setDiscoverError(message(f))
    } finally { setDiscovering(false) }
  }

  const save = async () => {
    if (!form.name?.trim()) return
    setLoading(true); setError('')
    try {
      if (editing) {
        await workspaceApi.updateMCPServer(editing.id, toPayload())
        // PUT payloads ignore org bindings: re-scoping goes through the admin
        // binding endpoint (docs/org-structure.md §39).
        if (org.isAdmin && (form.org_unit_id ?? '') !== (editing.org_unit_id ?? '')) {
          await workspaceApi.setResourceBinding('mcp-server', editing.id, form.org_unit_id ?? '')
        }
        if (formEnabled !== editing.enabled) {
          await workspaceApi.setMCPServerEnabled(editing.id, formEnabled)
        }
      } else {
        const created = await workspaceApi.createMCPServer(toPayload())
        if (!formEnabled) {
          await workspaceApi.setMCPServerEnabled(created.id, false)
        }
      }
      setShowForm(false); setEditing(null)
      void load()
    } catch (f) { setError(message(f)) }
    finally { setLoading(false) }
  }

  const remove = async (s: MCPServer) => {
    if (!(await confirmDialog({ title: t('mcp.delete_confirm', { name: s.name }) ?? `Delete MCP server "${s.name}"?`, body: t('action.delete_warning') ?? 'This cannot be undone.', danger: true, confirmLabel: t('action.delete') ?? 'Delete' }))) return
    setLoading(true); setError('')
    try {
      await workspaceApi.deleteMCPServer(s.id)
      void load()
    } catch (f) { setError(message(f)) }
    finally { setLoading(false) }
  }

  const toggleTool = (toolName: string, checked: boolean) => {
    const allowed = form.allowed_tools ? [...form.allowed_tools] : []
    if (checked) allowed.push(toolName)
    else {
      const idx = allowed.indexOf(toolName)
      if (idx >= 0) allowed.splice(idx, 1)
      // approval-only tools must stay in the allowlist
      const approval = (form.approval_tools ?? []).filter((x) => x !== toolName)
      setForm({ ...form, allowed_tools: allowed, approval_tools: approval })
      return
    }
    setForm({ ...form, allowed_tools: allowed })
  }

  const toggleApproval = (toolName: string, checked: boolean) => {
    const allowed = form.allowed_tools ? [...form.allowed_tools] : []
    const approval = form.approval_tools ? [...form.approval_tools] : []
    if (checked) {
      if (!allowed.includes(toolName)) allowed.push(toolName)
      approval.push(toolName)
    } else {
      const idx = approval.indexOf(toolName)
      if (idx >= 0) approval.splice(idx, 1)
    }
    setForm({ ...form, allowed_tools: allowed, approval_tools: approval })
  }

  const selectAllTools = () => {
    setForm({ ...form, allowed_tools: discovered.map((tool) => tool.name) })
  }

  const clearAllTools = () => {
    // Mirrors toggleTool: dropping the allowlist entry drops its approval flag.
    setForm({ ...form, allowed_tools: [], approval_tools: [] })
  }

  const type = form.type ?? 'stdio'

  return (
    <div data-learn="page.mcp" style={{ padding: '1rem' }}>
      {confirmDialogNode}
      {error && <InlineNotification kind="error" title={t('action.error') ?? 'Error'} subtitle={error} onClose={() => setError('')} lowContrast style={{ marginBottom: '1rem' }} />}

      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: '0.5rem' }}>
        <Heading>{t('mcp.title') ?? 'MCP Servers'}</Heading>
        {canWrite && <Button renderIcon={Add} onClick={startCreate}>{t('mcp.new_server') ?? 'New Server'}</Button>}
      </div>
      <div style={{ position: 'sticky', top: '3rem', background: 'var(--tm-bg)', zIndex: 1, paddingBottom: '0.5rem', marginBottom: '0.5rem', maxWidth: '420px' }}>
        <ListFilter value={filter} onChange={setFilter} placeholder={t('common.filter_mcp') ?? 'Filter servers…'} />
      </div>

      {servers.length === 0 && !loading && (
        <Tile style={{ textAlign: 'center', padding: '3rem', color: 'var(--tm-text-3)' }}>
          <p>{t('mcp.no_servers') ?? 'No MCP servers yet.'}</p>
          <p style={{ fontSize: '0.8rem', marginTop: '0.5rem' }}>{t('mcp.no_servers_hint') ?? 'Connect an MCP server over stdio, SSE or HTTP to give agents access to external tools.'}</p>
        </Tile>
      )}

      <Grid>
        {visibleServers.map((s) => (
          <Column key={s.id} sm={4} md={4} lg={4}>
            <Tile style={{ marginBottom: '0.75rem', opacity: s.enabled ? 1 : 0.5, display: 'flex', flexDirection: 'column' }}>
              				<div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start', flex: 1 }}>
              					<div style={{ minWidth: 0, flex: 1 }}>
              						<div style={{ display: 'flex', alignItems: 'center', gap: '0.3rem', flexWrap: 'wrap' }}>
              							<strong>{s.name}</strong>
              							<OrgBadge orgUnitID={s.org_unit_id} org={org} />
              						</div>
              						{/* One ellipsized line: long URLs (some servers embed tokens in
              						 * them) must not stretch the card; credentials inside the address
              						 * are masked even when visible. */}
              						<p title={s.type === 'stdio' ? undefined : maskServerAddress(s.url ?? '')} style={{ color: 'var(--tm-text-3)', fontSize: '0.75rem', marginTop: '0.25rem', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
              							{s.type === 'stdio' ? (s.command + (s.args?.length ? ' ' + s.args.join(' ') : '')) : maskServerAddress(s.url ?? '')}
              						</p>
                  <div style={{ display: 'flex', gap: '0.25rem', flexWrap: 'wrap', marginTop: '0.5rem', alignItems: 'center' }}>
                    <Tag type={s.type === 'stdio' ? 'gray' : 'blue'} size="sm">{s.type}</Tag>
                    {!s.enabled && <Tag type="red" size="sm">{t('mcp.disabled') ?? 'disabled'}</Tag>}
                    {s.allowed_tools?.length
                      ? <Tag type="green" size="sm">{t('mcp.tools_count', { count: String(s.allowed_tools.length) }) ?? `${s.allowed_tools.length} tools`}</Tag>
                      : <Tag type="green" size="sm">{t('mcp.all_tools') ?? 'all tools'}</Tag>}
                    {s.approval_tools?.length ? <Tag type="purple" size="sm">{t('mcp.approval_count', { count: String(s.approval_tools.length) }) ?? `${s.approval_tools.length} approval`}</Tag> : null}
                    {s.timeout_ms ? <Tag type="cool-gray" size="sm" title={t('mcp.timeout_tag_hint') ?? 'Max tool-call timeout'}>{Math.round(s.timeout_ms / 1000)}s</Tag> : null}
                  </div>
                </div>
                <Stack orientation="horizontal" gap={1}>
                  {canWrite && <Button size="sm" kind="ghost" hasIconOnly renderIcon={Edit} iconDescription="Edit" onClick={() => startEdit(s)} />}
                  {canOperator && <Button size="sm" kind="danger--ghost" hasIconOnly renderIcon={TrashCan} iconDescription="Delete" onClick={() => void remove(s)} />}
                </Stack>
              </div>
              {/* The uniform switch, bottom-right of the mini-card: a disabled
                  server's tools drop out of every run. */}
              <div style={{ display: 'flex', justifyContent: 'flex-end', marginTop: '0.5rem', paddingTop: '0.4rem', borderTop: '1px solid var(--tm-border)' }} title={t('mcp.enabled_hint') ?? 'Disabled servers are not connected — their tools are unavailable'}>
                <Toggle id={`mcp-enabled-${s.id}`} labelText="" hideLabel aria-label={t('mcp.enabled_hint') ?? 'Toggle server'} toggled={s.enabled} disabled={!canWrite} onToggle={() => void toggleMCPServerEnabled(s)} size="sm" />
              </div>
            </Tile>
          </Column>
        ))}
      </Grid>

      {showForm && (
        <AppModal onClose={() => { setShowForm(false); setEditing(null) }} panelStyle={{ width: '640px' }}>
            <Heading>{editing ? (t('mcp.edit_server') ?? 'Edit MCP Server') : (t('mcp.new_server') ?? 'New MCP Server')}</Heading>
            <Stack gap={3}>
              <TextInput id="mcp-name" labelText={t('mcp.name_label') ?? 'Name'} value={form.name ?? ''} onChange={(e: React.ChangeEvent<HTMLInputElement>) => setForm({ ...form, name: e.target.value })} placeholder="github" autoFocus />
              <Select id="mcp-type" labelText={t('mcp.type_label') ?? 'Transport'} value={type} onChange={(e: React.ChangeEvent<HTMLSelectElement>) => setForm({ ...form, type: e.target.value as MCPServer['type'] })}>
                <SelectItem value="stdio" text={t('mcp.type_stdio') ?? 'stdio — local process'} />
                <SelectItem value="sse" text={t('mcp.type_sse') ?? 'SSE — server-sent events'} />
                <SelectItem value="http" text={t('mcp.type_http') ?? 'HTTP — streamable HTTP'} />
              </Select>

              {type === 'stdio' ? (
                <>
                  <TextInput id="mcp-command" labelText={t('mcp.command_label') ?? 'Command'} value={form.command ?? ''} onChange={(e: React.ChangeEvent<HTMLInputElement>) => setForm({ ...form, command: e.target.value })} placeholder="npx -y @modelcontextprotocol/server-github" />
                  <TextInput id="mcp-args" labelText={t('mcp.args_label') ?? 'Arguments'} value={(form.args ?? []).join(' ')} onChange={(e: React.ChangeEvent<HTMLInputElement>) => setForm({ ...form, args: e.target.value.split(/\s+/).filter(Boolean) })} placeholder="--port 3000" helperText={t('mcp.args_helper') ?? 'Space-separated'} />
                  <TextArea id="mcp-env" labelText={t('mcp.env_label') ?? 'Environment (one KEY=VALUE per line)'} value={form.envText ?? ''} onChange={(e: React.ChangeEvent<HTMLTextAreaElement>) => setForm({ ...form, envText: e.target.value })} rows={3} placeholder={'GITHUB_TOKEN=ghp_...\nNODE_ENV=production'} />
                </>
              ) : (
                <>
                  <TextInput id="mcp-url" labelText={t('mcp.url_label') ?? 'URL'} value={form.url ?? ''} onChange={(e: React.ChangeEvent<HTMLInputElement>) => setForm({ ...form, url: e.target.value })} placeholder="https://mcp.example.com/sse" />
                  <TextArea id="mcp-headers" labelText={t('mcp.headers_label') ?? 'Headers (one "Name: value" per line)'} value={form.headersText ?? ''} onChange={(e: React.ChangeEvent<HTMLTextAreaElement>) => setForm({ ...form, headersText: e.target.value })} rows={3} placeholder={'Authorization: Bearer ...'} />
                </>
              )}

              <TextInput
                id="mcp-timeout"
                labelText={t('mcp.timeout_label') ?? 'Max call timeout, seconds'}
                value={form.timeoutSec ?? ''}
                onChange={(e: React.ChangeEvent<HTMLInputElement>) => setForm({ ...form, timeoutSec: e.target.value.replace(/[^0-9]/g, '') })}
                placeholder="600"
                helperText={t('mcp.timeout_helper') ?? 'Caps one tool call against this server. Empty = the default 10 minutes. Heavy tools (exports, renders) may need more.'}
              />

              <div style={{ display: 'flex', gap: '0.75rem', alignItems: 'center' }}>
                <Button size="sm" kind="secondary" onClick={() => void discover()} disabled={discovering}>
                  {discovering ? (t('mcp.discovering') ?? 'Connecting…') : (t('mcp.discover') ?? 'Discover tools')}
                </Button>
                {discovered.length > 0 && (
                  <span style={{ color: 'var(--tm-text-3)', fontSize: '0.75rem' }}>
                    {t('mcp.discovered_count', { count: String(discovered.length) }) ?? `${discovered.length} tools found`}
                  </span>
                )}
              </div>

              {discoverError && <InlineNotification kind="error" title={t('action.error') ?? 'Error'} subtitle={discoverError} onClose={() => setDiscoverError('')} lowContrast />}

              {discovered.length > 0 && (
                <div>
                  <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: '0.25rem' }}>
                    <p className="cds--label" style={{ marginBottom: 0 }}>{t('mcp.tools_label') ?? 'Tools'}</p>
                    <div style={{ display: 'flex', gap: '0.25rem' }}>
                      <Button size="sm" kind="ghost" onClick={selectAllTools}>{t('mcp.select_all') ?? 'Select all'}</Button>
                      <Button size="sm" kind="ghost" onClick={clearAllTools}>{t('mcp.clear_all') ?? 'Clear all'}</Button>
                    </div>
                  </div>
                  <p style={{ color: 'var(--tm-text-3)', fontSize: '0.75rem', margin: '0 0 0.5rem' }}>
                    {t('mcp.tools_hint') ?? 'Unchecked tools are hidden from agents. "Approval" sends the tool through the human approval flow.'}
                  </p>
                  <div style={{ maxHeight: '14rem', overflow: 'auto', padding: '0.5rem 0.75rem', border: '1px solid var(--tm-border)', borderRadius: '6px' }}>
                    {discovered.map((tool) => {
                      const allowed = (form.allowed_tools ?? []).includes(tool.name)
                      return (
                        <div key={tool.name} style={{ padding: '0.25rem 0', borderBottom: '1px solid var(--tm-border)', minWidth: 0, overflowWrap: 'anywhere' }}>
                          <div style={{ display: 'flex', alignItems: 'center', gap: '0.75rem' }}>
                            <div style={{ minWidth: 0, flex: '1 1 auto' }}>
                              <Checkbox
                                id={`mcp-tool-${tool.name}`}
                                labelText={tool.name}
                                title={tool.description || tool.name}
                                checked={allowed}
                                onChange={(_: React.ChangeEvent<HTMLInputElement>, { checked }: { checked: boolean }) => toggleTool(tool.name, checked)}
                              />
                            </div>
                            {allowed && (
                              <div style={{ marginLeft: 'auto', flexShrink: 0 }}>
                                <Checkbox
                                  id={`mcp-approval-${tool.name}`}
                                  labelText={t('mcp.approval') ?? 'Approval'}
                                  checked={(form.approval_tools ?? []).includes(tool.name)}
                                  onChange={(_: React.ChangeEvent<HTMLInputElement>, { checked }: { checked: boolean }) => toggleApproval(tool.name, checked)}
                                />
                              </div>
                            )}
                          </div>
                          {tool.description && (
                            <div
                              style={{
                                color: 'var(--tm-text-3)',
                                fontSize: '0.7rem',
                                paddingLeft: '1.5rem',
                                maxWidth: '100%',
                                display: '-webkit-box',
                                WebkitLineClamp: 2,
                                WebkitBoxOrient: 'vertical',
                                overflow: 'hidden',
                              }}
                              title={tool.description}
                            >
                              {tool.description}
                            </div>
                          )}
                        </div>
                      )
                    })}
                  </div>
                </div>
              )}

              <Toggle id="mcp-enabled" labelText={t('mcp.enabled') ?? 'Enabled'} toggled={form.enabled ?? true} onToggle={(checked: boolean) => setForm({ ...form, enabled: checked })} />

              {org.units.length > 0 && (
                <>
                  <OrgUnitSelect
                    id="mcp-org"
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
                {/* The uniform switch at the bottom-left of the button block. */}
                <div style={{ marginRight: 'auto', display: 'flex', alignItems: 'center' }} title={t('mcp.enabled_hint') ?? 'Disabled servers are not connected'}>
                  <Toggle id="mcp-form-enabled" labelText="" hideLabel aria-label={t('mcp.enabled_hint') ?? 'Enabled'} labelA={t('common.off') ?? 'Off'} labelB={t('common.on') ?? 'On'} toggled={formEnabled} onToggle={(v: boolean) => setFormEnabled(v)} size="sm" />
                </div>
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