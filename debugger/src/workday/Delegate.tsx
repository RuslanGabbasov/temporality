import { useCallback, useEffect, useState } from 'react'
import { Play, Renew, UserFollow, Watson } from '@carbon/icons-react'
import {
  delegateAgent, delegateHuman, DELEGATE_AGENT_MODES, workTask,
  type DelegateAgentResult, type WorkTask,
} from '../kernelApi'
import { workspaceApi } from '../workspaceApi'
import { useT } from '../i18n'
import { wallToISO } from './dayTime'
import { browserTimeZone } from './timezones'
import { DelegationStatusChip } from './Chips'
import DateInput from './DateInput'
import { inputStyle, linkStyle, mutedStyle, tinyInputStyle } from './styles'

// Делегирование (ТЗ §7, audit §7.4): two paths from the task card.
//  «Человеку» — user picker + expectation + note → POST delegate-human; the
//    task goes waiting, the recipient gets a delegation_offer inbox item; the
//    state chip (pending/accepted/rejected) tracks the answer.
//  «Агенту» — agent picker + mode + optional prompt → POST delegate-agent
//    (creates the workspace_task shell) and THEN the existing
//    workspaceApi.startRun(workspace_task_id, {agent_id}) actually launches
//    the run. A failed launch keeps the delegation and offers «Запустить».

function navigate(path: string) {
  window.history.pushState(null, '', path)
  window.dispatchEvent(new PopStateEvent('popstate'))
}

interface UserOption { id: string; name: string }
interface AgentOption { id: string; name: string }

/** Run progress of the delegation's workspace task via the existing run API. */
function RunProgress({ workspaceTaskID }: { workspaceTaskID: string }) {
  const t = useT()
  const [runs, setRuns] = useState<{ id: string; status: string; agent_id?: string; project_id?: string }[]>([])
  const [loading, setLoading] = useState(false)

  const load = useCallback(() => {
    setLoading(true)
    workspaceApi.listRuns(workspaceTaskID)
      .then((page) => setRuns((page.runs ?? []).map((r) => ({ id: r.id, status: r.status, agent_id: r.agent_id, project_id: r.project_id }))))
      .catch(() => {})
      .finally(() => setLoading(false))
  }, [workspaceTaskID])

  useEffect(() => { load() }, [load])

  return (
    <div data-testid="delegate-runs" style={{ marginTop: '0.35rem' }}>
      <div style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', fontSize: '0.74rem', color: 'var(--tm-text-2)' }}>
        {t('workday.delegate_runs')}
        <button type="button" onClick={load} style={{ ...linkStyle, color: 'var(--tm-text-3)', display: 'inline-flex', alignItems: 'center' }} title={t('common.refresh')}>
          {loading ? <span className="spinner spinner-sm" /> : <Renew size={11} />}
        </button>
      </div>
      {runs.length === 0 && <div style={mutedStyle}>{t('workday.delegate_runs_empty')}</div>}
      {runs.map((run) => (
        <div key={run.id} style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', padding: '0.12rem 0', fontSize: '0.82rem' }}>
          <button
            type="button"
            onClick={() => navigate(`/agents?project=${encodeURIComponent(run.project_id ?? '')}&run=${encodeURIComponent(run.id)}`)}
            style={{ ...linkStyle, color: 'var(--tm-text)' }}
            title={run.id}
          >
            {run.id}
          </button>
          <span style={mutedStyle}>{run.status}</span>
        </div>
      ))}
    </div>
  )
}

export default function Delegate({ task, users, onUpdated }: {
  task: WorkTask
  users: UserOption[]
  onUpdated: (task: WorkTask) => void
}) {
  const t = useT()
  const [open, setOpen] = useState(false)
  const [path, setPath] = useState<'human' | 'agent'>('human')
  const [busy, setBusy] = useState<'' | 'human' | 'agent' | 'run'>('')
  const [error, setError] = useState('')

  // Human path.
  const [humanUser, setHumanUser] = useState('')
  const [humanResult, setHumanResult] = useState('')
  // «YYYY-MM-DDTHH:MM» — sent as RFC3339 (the kernel accepts RFC3339 or
  // YYYY-MM-DD only; the old datetime-local value parsed as neither).
  const [humanAt, setHumanAt] = useState('')
  const [humanNote, setHumanNote] = useState('')

  // Agent path.
  const [agents, setAgents] = useState<AgentOption[]>([])
  const [agentID, setAgentID] = useState('')
  const [agentMode, setAgentMode] = useState<string>('execute')
  const [agentPrompt, setAgentPrompt] = useState('')
  const [agentResult, setAgentResult] = useState('')

  // Launch state (delegate-agent succeeded, startRun pending/failed).
  const [launch, setLaunch] = useState<DelegateAgentResult | null>(null)
  const [startFailed, setStartFailed] = useState(false)

  useEffect(() => {
    if (!open || agents.length > 0) return
    let alive = true
    workspaceApi.listAllAgents()
      .then((page) => { if (alive) setAgents((page.agents ?? []).map((a) => ({ id: a.id, name: a.name || a.id }))) })
      .catch(() => {})
    return () => { alive = false }
  }, [open, agents.length])

  const refreshTask = useCallback(() => {
    workTask(task.id)
      .then((page) => onUpdated(page.task))
      .catch(() => {})
  }, [task.id, onUpdated])

  const startRun = useCallback(async (workspaceTaskID: string, targetAgentID: string) => {
    setBusy('run')
    setStartFailed(false)
    try {
      await workspaceApi.startRun(workspaceTaskID, { agent_id: targetAgentID })
      refreshTask()
    } catch {
      // The delegation exists; the run can be launched again by hand.
      setStartFailed(true)
    } finally {
      setBusy('')
    }
  }, [refreshTask])

  const submitHuman = useCallback(async () => {
    if (!humanUser) return
    setBusy('human')
    setError('')
    try {
      const { task: next } = await delegateHuman(task.id, {
        user_id: humanUser,
        expected_result: humanResult.trim() || undefined,
        expected_at: humanAt.trim() ? wallToISO(humanAt, browserTimeZone()) || undefined : undefined,
        note: humanNote.trim() || undefined,
      })
      onUpdated(next)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }, [humanUser, humanResult, humanAt, humanNote, task.id, onUpdated])

  const submitAgent = useCallback(async () => {
    if (!agentID) return
    setBusy('agent')
    setError('')
    try {
      const result = await delegateAgent(task.id, {
        agent_id: agentID,
        mode: agentMode,
        prompt: agentPrompt.trim() || undefined,
        expected_result: agentResult.trim() || undefined,
      })
      setLaunch(result)
      refreshTask()
      // The delegation endpoint does NOT start runs — launch explicitly.
      await startRun(result.workspace_task_id, result.agent_id)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy('')
    }
  }, [agentID, agentMode, agentPrompt, agentResult, task.id, refreshTask, startRun])

  const delegation = task.delegation
  const workspaceTaskID = launch?.workspace_task_id ?? delegation?.workspace_task_id ?? ''

  return (
    <div data-testid="delegate-section">
      <div style={{ display: 'flex', alignItems: 'center', gap: '0.45rem', flexWrap: 'wrap' }}>
        <button
          type="button"
          data-testid="delegate-toggle"
          onClick={() => setOpen((prev) => !prev)}
          style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}
        >
          <UserFollow size={13} />
          {t('workday.delegate_title')}
        </button>
        {delegation && (
          <span style={{ display: 'inline-flex', alignItems: 'center', gap: '0.35rem', fontSize: '0.78rem', color: 'var(--tm-text-2)' }}>
            {delegation.kind === 'agent'
              ? t('workday.delegation_agent', { target: delegation.agent_id || delegation.run_id || delegation.workspace_task_id || '—' })
              : t('workday.delegation_human', { target: delegation.name || delegation.user_id || '—' })}
            {delegation.kind === 'human' && <DelegationStatusChip status={delegation.status} />}
            {delegation.expected_result && <span style={mutedStyle}>{delegation.expected_result}</span>}
          </span>
        )}
      </div>

      {/* Launch recovery: delegate-agent created the shell but startRun failed. */}
      {startFailed && workspaceTaskID && (
        <div data-testid="delegate-start-retry" style={{ display: 'flex', alignItems: 'center', gap: '0.45rem', margin: '0.35rem 0', fontSize: '0.8rem', color: 'var(--tm-danger)' }}>
          <span>{t('workday.delegate_start_failed')}</span>
          <button
            type="button"
            disabled={busy !== ''}
            onClick={() => void startRun(workspaceTaskID, launch?.agent_id ?? agentID)}
            style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem' }}
          >
            {busy === 'run' ? <span className="spinner spinner-sm" /> : <Play size={12} />}
            {t('workday.delegate_start')}
          </button>
        </div>
      )}

      {(delegation?.kind === 'agent' || launch) && workspaceTaskID && <RunProgress workspaceTaskID={workspaceTaskID} />}

      {open && (
        <div style={{ border: '1px solid var(--tm-border)', borderRadius: 6, padding: '0.55rem 0.7rem', margin: '0.45rem 0', background: 'var(--tm-raised)' }}>
          <div style={{ display: 'flex', gap: '0.45rem', marginBottom: '0.45rem' }}>
            <button type="button" onClick={() => setPath('human')} style={{ ...linkStyle, color: path === 'human' ? 'var(--tm-teal, #4fbdba)' : 'var(--tm-text-2)' }}>
              {t('workday.delegate_human')}
            </button>
            <button type="button" onClick={() => setPath('agent')} style={{ ...linkStyle, color: path === 'agent' ? 'var(--tm-teal, #4fbdba)' : 'var(--tm-text-2)' }}>
              {t('workday.delegate_agent')}
            </button>
          </div>

          {error && <div style={{ ...mutedStyle, color: 'var(--tm-danger)', marginBottom: '0.35rem' }}>{error}</div>}

          {path === 'human' ? (
            <div data-testid="delegate-human-form" style={{ display: 'grid', gridTemplateColumns: 'auto 1fr', gap: '0.3rem 0.55rem', alignItems: 'center', fontSize: '0.78rem' }}>
              <span style={mutedStyle}>{t('workday.delegate_user')}</span>
              <select value={humanUser} onChange={(e) => setHumanUser(e.target.value)} style={tinyInputStyle} data-testid="delegate-human-user">
                <option value="">{t('workday.detail_user_pick')}</option>
                {users.map((u) => <option key={u.id} value={u.id}>{u.name || u.id}</option>)}
              </select>
              <span style={mutedStyle}>{t('workday.expect_result')}</span>
              <input value={humanResult} onChange={(e) => setHumanResult(e.target.value)} placeholder={t('workday.delegate_expected_ph')} style={inputStyle} data-testid="delegate-human-result" />
              <span style={mutedStyle}>{t('workday.expect_at')}</span>
              <DateInput withTime value={humanAt} onChange={setHumanAt} ariaLabel={t('workday.expect_at')} testId="delegate-human-at" />
              <span style={mutedStyle}>{t('workday.delegate_note')}</span>
              <input value={humanNote} onChange={(e) => setHumanNote(e.target.value)} style={inputStyle} />
              <span />
              <button
                type="button"
                disabled={busy !== '' || !humanUser}
                onClick={() => void submitHuman()}
                data-testid="delegate-human-submit"
                style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem', justifySelf: 'start' }}
              >
                {busy === 'human' ? <span className="spinner spinner-sm" /> : <UserFollow size={13} />}
                {t('workday.delegate_human_submit')}
              </button>
            </div>
          ) : (
            <div data-testid="delegate-agent-form" style={{ display: 'grid', gridTemplateColumns: 'auto 1fr', gap: '0.3rem 0.55rem', alignItems: 'center', fontSize: '0.78rem' }}>
              <span style={mutedStyle}>{t('workday.delegate_agent_pick')}</span>
              <select value={agentID} onChange={(e) => setAgentID(e.target.value)} style={tinyInputStyle} data-testid="delegate-agent-id">
                <option value="">{t('workday.delegate_agent_ph')}</option>
                {agents.map((a) => <option key={a.id} value={a.id}>{a.name}</option>)}
              </select>
              <span style={mutedStyle}>{t('workday.delegate_mode')}</span>
              <select value={agentMode} onChange={(e) => setAgentMode(e.target.value)} style={tinyInputStyle} data-testid="delegate-agent-mode">
                {DELEGATE_AGENT_MODES.map((m) => <option key={m} value={m}>{t(`workday.delegate_mode_${m}`)}</option>)}
              </select>
              <span style={mutedStyle}>{t('workday.delegate_prompt')}</span>
              <textarea value={agentPrompt} onChange={(e) => setAgentPrompt(e.target.value)} rows={2} style={{ ...inputStyle, width: '100%', boxSizing: 'border-box', resize: 'vertical' }} />
              <span style={mutedStyle}>{t('workday.expect_result')}</span>
              <input value={agentResult} onChange={(e) => setAgentResult(e.target.value)} placeholder={t('workday.delegate_expected_ph')} style={inputStyle} />
              <span />
              <button
                type="button"
                disabled={busy !== '' || !agentID}
                onClick={() => void submitAgent()}
                data-testid="delegate-agent-submit"
                style={{ ...linkStyle, display: 'inline-flex', alignItems: 'center', gap: '0.25rem', justifySelf: 'start' }}
              >
                {busy === 'agent' || busy === 'run' ? <span className="spinner spinner-sm" /> : <Watson size={13} />}
                {t('workday.delegate_agent_submit')}
              </button>
            </div>
          )}
        </div>
      )}

      {/* Waiting state after a human delegation (§7.4): what we expect back. */}
      {delegation && (delegation.expected_result || delegation.requested_at) && (
        <div style={{ fontSize: '0.76rem', color: 'var(--tm-text-2)', marginTop: '0.2rem' }} data-testid="delegate-expectation">
          <span style={mutedStyle}>{t('workday.expect_result')}: </span>
          {delegation.expected_result || '—'}
          {delegation.requested_at && <span style={mutedStyle}> · {t('workday.delegate_requested')}: {new Date(delegation.requested_at).toLocaleString()}</span>}
        </div>
      )}
    </div>
  )
}
