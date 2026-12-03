import { useEffect, useState } from 'react'
import { Button, Heading, InlineNotification, Tag, TextArea } from '@carbon/react'
import AppModal from './Modal'
import GeneratingState from './GeneratingState'
import Markdown from './Markdown'
import { createEvolutionProposal, reviewRun, type RunReview, type RunReviewAgentChange, type RunReviewFinding, type RunReviewSkillChange } from './kernelApi'
import { workspaceApi } from './workspaceApi'
import { useT } from './i18n'

function message(error: unknown) { return error instanceof Error ? error.message : 'Request failed' }

type Tab = 'agent' | 'skills' | 'findings'

const severityTag = (s: string): 'red' | 'warm-gray' | 'gray' =>
  s === 'high' ? 'red' : s === 'medium' ? 'warm-gray' : 'gray'

/** One finding as a compact card: what, where, why, and the fix. */
function FindingCard({ f, t }: { f: RunReviewFinding; t: (k: string, v?: Record<string, string>) => string }) {
  return (
    <div style={{ border: '1px solid var(--tm-border)', borderRadius: '6px', padding: '0.5rem 0.75rem', fontSize: '0.8rem' }}>
      <div style={{ display: 'flex', gap: '0.4rem', alignItems: 'center', flexWrap: 'wrap', marginBottom: '0.25rem' }}>
        <strong>{f.title}</strong>
        <Tag size="sm" type={severityTag(f.severity)}>{t(`runs.review.sev_${f.severity}`) ?? f.severity}</Tag>
        {f.where && <span style={{ color: 'var(--tm-text-3)', fontSize: '0.72rem' }}>{f.where}</span>}
      </div>
      <p style={{ margin: '0 0 0.25rem', whiteSpace: 'pre-wrap' }}>{f.what}</p>
      <p style={{ margin: '0 0 0.25rem', color: 'var(--tm-text-2)', whiteSpace: 'pre-wrap' }}>
        <span style={{ color: 'var(--tm-text-3)' }}>{t('runs.review.why') ?? 'Why:'} </span>{f.likely_cause}
      </p>
      <p style={{ margin: 0, whiteSpace: 'pre-wrap' }}>
        <span style={{ color: 'var(--tm-text-3)' }}>{t('runs.review.fix') ?? 'Fix:'} </span>{f.fix}
      </p>
      {f.evidence && f.evidence.length > 0 && (
        <pre style={{ background: 'var(--tm-raised)', borderRadius: '6px', padding: '0.35rem 0.6rem', margin: '0.4rem 0 0', fontSize: '0.72rem', whiteSpace: 'pre-wrap', wordBreak: 'break-word', fontFamily: 'var(--tm-mono, monospace)' }}>
          {f.evidence.join('\n')}
        </pre>
      )}
    </div>
  )
}

/** Definition change as the proposal review shows it: the lists side by side. */
function ListDiff({ label, from, to, t }: { label: string; from: string[]; to: string[]; t: (k: string) => string }) {
  const before = new Set(from)
  const after = new Set(to)
  return (
    <div>
      <p className="cds--label" style={{ margin: '0 0 0.2rem' }}>{label}</p>
      {to.length === 0 && from.length === 0 ? (
        <p style={{ margin: 0, fontSize: '0.78rem', color: 'var(--tm-text-3)' }}>{t('agents.none') ?? '(none)'}</p>
      ) : (
        <ul style={{ margin: 0, paddingLeft: '1.1rem', fontSize: '0.8rem' }}>
          {to.map((item, i) => (
            <li key={i} style={{ color: before.has(item) ? undefined : 'var(--tm-success, #9ece6a)' }}>{item}</li>
          ))}
          {from.filter((item) => !after.has(item)).map((item, i) => (
            <li key={`d${i}`} style={{ color: 'var(--tm-danger, #f7768e)', textDecoration: 'line-through' }}>{item}</li>
          ))}
        </ul>
      )}
    </div>
  )
}

/** «Изучить и предложить улучшения» on a run (docs/agent-evolution.md §6.3):
 *  the supervisor reads the run's trace and reports what to fix — in the
 *  agent definition, in a bound skill, or in the tooling. Three tabs mirror
 *  where the fix lands; saving is explicit, nothing mutates on its own. */
export function RunReviewDialog({ agentId, runId, project, onClose, onChanged }: {
  agentId: string
  runId: string
  project?: string
  onClose: () => void
  onChanged?: () => void
}) {
  const t = useT()
  const [focus, setFocus] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [review, setReview] = useState<RunReview | null>(null)
  const [tab, setTab] = useState<Tab>('agent')
  // The agent's current lists: the definition diff is drawn against them.
  const [current, setCurrent] = useState<{ constraints: string[]; completion: string[] }>({ constraints: [], completion: [] })
  // Per-tab save state: the agent proposal and every skill change save
  // independently, so one failure does not hide the others.
  const [savingAgent, setSavingAgent] = useState(false)
  const [agentSaved, setAgentSaved] = useState(false)
  const [savingSkill, setSavingSkill] = useState<string>('')
  const [savedSkills, setSavedSkills] = useState<Set<string>>(new Set())
  // Skill ids → names: the review carries ids only, the tab shows names.
  const [skillNames, setSkillNames] = useState<Map<string, string>>(new Map())

  useEffect(() => {
    let cancelled = false
    workspaceApi.getAgent(agentId).then((agent) => {
      if (!cancelled) setCurrent({ constraints: agent.definition?.constraints ?? [], completion: agent.definition?.completion ?? [] })
    }).catch(() => { /* the diff degrades to «all added» */ })
    return () => { cancelled = true }
  }, [agentId])

  useEffect(() => {
    if (!review) return
    let cancelled = false
    workspaceApi.listSkills().then((page) => {
      if (cancelled) return
      setSkillNames(new Map(page.skills.map((s) => [s.id, s.name])))
    }).catch(() => { /* names are cosmetic — ids still render */ })
    return () => { cancelled = true }
  }, [review])

  const start = async () => {
    setBusy(true); setError('')
    try {
      const result = await reviewRun(agentId, { run_id: runId, ...(focus.trim() ? { focus: focus.trim() } : {}) })
      setReview(result)
      // Open on the tab with content: the agent change first, then skills,
      // then findings — an empty tab is a dead end for the first click.
      setTab(result.agent.change ? 'agent' : result.skills.length > 0 ? 'skills' : 'findings')
    } catch (f) { setError(message(f)) }
    finally { setBusy(false) }
  }

  const saveAgent = async () => {
    if (!review?.agent.change) return
    setSavingAgent(true); setError('')
    try {
      await createEvolutionProposal(agentId, {
        problem: review.agent.problem,
        change: review.agent.change,
        effect: review.agent.effect,
        description: review.agent.change_summary,
        definition: { constraints: review.agent.constraints, completion: review.agent.completion },
        evidence: [`run:${runId}`],
        source: 'supervisor',
        context: { run_id: runId, project },
      })
      setAgentSaved(true)
      onChanged?.()
    } catch (f) { setError(message(f)) }
    finally { setSavingAgent(false) }
  }

  const saveSkill = async (change: RunReviewSkillChange) => {
    setSavingSkill(change.skill_id); setError('')
    try {
      const skill = await workspaceApi.getSkill(change.skill_id)
      await workspaceApi.proposeSkillVersion(change.skill_id, {
        markdown: change.markdown,
        manifest: skill.manifest,
        origin: 'agent-proposal',
        source_runs: [runId],
        change_summary: change.proposed_change,
        observed_problem: change.observed_problem,
        proposed_change: change.proposed_change,
        expected_effect: change.expected_effect,
      })
      setSavedSkills((prev) => new Set(prev).add(change.skill_id))
      onChanged?.()
    } catch (f) { setError(message(f)) }
    finally { setSavingSkill('') }
  }

  const hasAgent = Boolean(review?.agent.change)

  return (
    <AppModal onClose={onClose} panelClassName="tabbed" panelStyle={{ width: '760px', maxWidth: 'calc(100vw - 2rem)', maxHeight: '85vh', minHeight: '420px', display: 'flex', flexDirection: 'column' }}>
      {busy ? (
        <GeneratingState
          title={t('runs.review.working') ?? 'Supervisor is studying the trace…'}
          hint={t('runs.review.working_hint') ?? 'The supervisor reads the run step by step and decides what to fix in the agent, in a skill, or in the tooling. This usually takes a minute or two.'}
        />
      ) : !review ? (
        <>
          <Heading style={{ fontSize: '1.05rem' }}>{t('runs.review.title') ?? 'Study and suggest improvements'}</Heading>
          <p style={{ color: 'var(--tm-text-3)', fontSize: '0.8rem', margin: '0.25rem 0 0.75rem' }}>
            {t('runs.review.hint') ?? 'The supervisor will read this run\'s trace and propose what would make a similar run go better next time: a rule for the agent, a fix to a skill it used, or a note about tools and the task prompt.'}
          </p>
          {error && <InlineNotification kind="error" title={t('action.error') ?? 'Error'} subtitle={error} onClose={() => setError('')} lowContrast style={{ marginBottom: '0.75rem' }} />}
          <TextArea
            id="run-review-focus"
            labelText={t('runs.review.focus_label') ?? 'What to look at (optional)'}
            placeholder={t('runs.review.focus_ph') ?? 'e.g. the agent lost context after the third tool, or kept re-reading the same file…'}
            rows={3}
            value={focus}
            onChange={(e: React.ChangeEvent<HTMLTextAreaElement>) => setFocus(e.target.value)}
          />
          <div className="form-actions" style={{ marginTop: '0.75rem' }}>
            <Button kind="secondary" onClick={onClose}>{t('action.cancel') ?? 'Cancel'}</Button>
            <Button onClick={() => void start()}>{t('runs.review.start') ?? 'Study the run'}</Button>
          </div>
        </>
      ) : (
        <>
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start', gap: '0.75rem' }}>
            <div style={{ minWidth: 0 }}>
              <Heading style={{ fontSize: '1.05rem' }}>{t('runs.review.title') ?? 'Study and suggest improvements'}</Heading>
              <div style={{ display: 'flex', gap: '0.4rem', marginTop: '0.25rem', flexWrap: 'wrap' }}>
                <Tag size="sm" type="gray">{runId}</Tag>
                <Tag size="sm" type={review.outcome === 'completed' ? 'green' : review.outcome.startsWith('failed') ? 'red' : 'warm-gray'}>{review.outcome}</Tag>
              </div>
            </div>
          </div>
          {review.summary && (
            <p style={{ fontSize: '0.85rem', margin: '0.6rem 0 0.5rem', whiteSpace: 'pre-wrap' }}>{review.summary}</p>
          )}
          <div className="skill-tabs modal-tabs" role="tablist">
            <button role="tab" aria-selected={tab === 'agent'} className={`skill-tab ${tab === 'agent' ? 'active' : ''}`} onClick={() => setTab('agent')}>
              {t('runs.review.tab_agent') ?? 'For the agent'}{hasAgent && <Tag size="sm" type="blue" style={{ marginLeft: '0.35rem' }}>1</Tag>}
            </button>
            <button role="tab" aria-selected={tab === 'skills'} className={`skill-tab ${tab === 'skills' ? 'active' : ''}`} onClick={() => setTab('skills')}>
              {t('runs.review.tab_skills') ?? 'For skills'}{review.skills.length > 0 && <Tag size="sm" type="blue" style={{ marginLeft: '0.35rem' }}>{review.skills.length}</Tag>}
            </button>
            <button role="tab" aria-selected={tab === 'findings'} className={`skill-tab ${tab === 'findings' ? 'active' : ''}`} onClick={() => setTab('findings')}>
              {t('runs.review.tab_findings') ?? 'General findings'}{review.findings.length > 0 && <Tag size="sm" type="blue" style={{ marginLeft: '0.35rem' }}>{review.findings.length}</Tag>}
            </button>
          </div>
          <div className="modal-scroll" style={{ marginTop: '0.5rem' }}>
            {error && <InlineNotification kind="error" title={t('action.error') ?? 'Error'} subtitle={error} onClose={() => setError('')} lowContrast style={{ marginBottom: '0.75rem' }} />}
            {tab === 'agent' && (
              hasAgent ? (
                <AgentChangeView
                  change={review.agent}
                  currentConstraints={current.constraints}
                  currentCompletion={current.completion}
                  saved={agentSaved}
                  saving={savingAgent}
                  onSave={() => void saveAgent()}
                  t={t}
                />
              ) : (
                <EmptyTab text={t('runs.review.agent_empty') ?? 'The supervisor found no definition change worth making: the run did not fail because of a missing or wrong rule. See the other tabs for what actually went wrong.'} />
              )
            )}
            {tab === 'skills' && (
              review.skills.length === 0 ? (
                <EmptyTab text={t('runs.review.skills_empty') ?? 'No skill change proposed: either the skills behaved as written, or the agent had no skill bound for this task.'} />
              ) : (
                <div style={{ display: 'flex', flexDirection: 'column', gap: '0.75rem' }}>
                  {review.skills.map((change, i) => (
                    <div key={i} style={{ border: '1px solid var(--tm-border)', borderRadius: '6px', padding: '0.6rem 0.75rem', fontSize: '0.8rem' }}>
                      <div style={{ display: 'flex', gap: '0.4rem', alignItems: 'center', marginBottom: '0.35rem', flexWrap: 'wrap' }}>
                        <Tag size="sm" type="purple">{skillNames.get(change.skill_id) ?? change.skill_id}</Tag>
                      </div>
                      <Labeled label={t('runs.review.observed') ?? 'Observed'} text={change.observed_problem} />
                      <Labeled label={t('runs.review.proposed') ?? 'Proposed'} text={change.proposed_change} />
                      <Labeled label={t('runs.review.effect') ?? 'Expected effect'} text={change.expected_effect} />
                      <details style={{ marginTop: '0.4rem' }}>
                        <summary style={{ cursor: 'pointer', color: 'var(--tm-text-2)', fontSize: '0.75rem' }}>{t('runs.review.show_markdown') ?? 'Show new SKILL.md'}</summary>
                        <pre style={{ background: 'var(--tm-elevated)', border: '1px solid var(--tm-border)', borderRadius: '6px', padding: '0.5rem 0.75rem', fontSize: '0.72rem', whiteSpace: 'pre-wrap', wordBreak: 'break-word', maxHeight: '16rem', overflow: 'auto', margin: '0.4rem 0 0' }}>{change.markdown}</pre>
                      </details>
                      <div style={{ marginTop: '0.5rem' }}>
                        {savedSkills.has(change.skill_id) ? (
                          <span style={{ fontSize: '0.78rem', color: 'var(--tm-success, #9ece6a)' }}>{t('runs.review.skill_saved') ?? 'Draft version saved — apply it in Skills.'}</span>
                        ) : (
                          <Button size="sm" kind="secondary" disabled={savingSkill === change.skill_id} onClick={() => void saveSkill(change)}>
                            {savingSkill === change.skill_id ? '…' : (t('runs.review.save_skill') ?? 'Save as draft version')}
                          </Button>
                        )}
                      </div>
                    </div>
                  ))}
                </div>
              )
            )}
            {tab === 'findings' && (
              review.findings.length === 0 ? (
                <EmptyTab text={t('runs.review.findings_empty') ?? 'Nothing to flag: the supervisor found no concrete problems in this run.'} />
              ) : (
                <div style={{ display: 'flex', flexDirection: 'column', gap: '0.5rem' }}>
                  {review.findings.map((f, i) => <FindingCard key={i} f={f} t={t} />)}
                </div>
              )
            )}
          </div>
          <div className="form-actions" style={{ marginTop: '0.75rem' }}>
            <Button kind="secondary" onClick={onClose}>{t('action.close') ?? 'Close'}</Button>
            <Button kind="ghost" onClick={() => { setReview(null); setAgentSaved(false); setSavedSkills(new Set()) }}>
              {t('runs.review.again') ?? 'Study again'}
            </Button>
          </div>
        </>
      )}
    </AppModal>
  )
}

function Labeled({ label, text }: { label: string; text: string }) {
  if (!text) return null
  return (
    <p style={{ margin: '0 0 0.3rem', whiteSpace: 'pre-wrap' }}>
      <span style={{ color: 'var(--tm-text-3)' }}>{label}: </span>{text}
    </p>
  )
}

function EmptyTab({ text }: { text: string }) {
  return <p style={{ color: 'var(--tm-text-3)', fontSize: '0.82rem', margin: 0 }}>{text}</p>
}

function AgentChangeView({ change, currentConstraints, currentCompletion, saved, saving, onSave, t }: {
  change: RunReviewAgentChange
  currentConstraints: string[]
  currentCompletion: string[]
  saved: boolean
  saving: boolean
  onSave: () => void
  t: (k: string, v?: Record<string, string>) => string
}) {
  return (
    <div style={{ fontSize: '0.8rem' }}>
      <div style={{ marginBottom: '0.6rem' }}>
        <p className="cds--label" style={{ margin: '0 0 0.2rem' }}>{t('agents.change_summary') ?? 'What changes'}</p>
        <Markdown content={change.change_summary} />
      </div>
      <Labeled label={t('runs.review.observed') ?? 'Observed'} text={change.problem} />
      <Labeled label={t('runs.review.proposed') ?? 'Proposed'} text={change.change} />
      <Labeled label={t('runs.review.effect') ?? 'Expected effect'} text={change.effect} />
      <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: '0.75rem', margin: '0.6rem 0' }}>
        <ListDiff label={t('agents.diff_field_constraints') ?? 'Constraints'} from={currentConstraints} to={change.constraints} t={t} />
        <ListDiff label={t('agents.diff_field_completion') ?? 'Completion checks'} from={currentCompletion} to={change.completion} t={t} />
      </div>
      {saved ? (
        <p style={{ fontSize: '0.78rem', color: 'var(--tm-success, #9ece6a)', margin: 0 }}>{t('runs.review.agent_saved') ?? 'Proposal saved — review and apply it on the Evolution tab.'}</p>
      ) : (
        <Button size="sm" disabled={saving} onClick={onSave}>
          {saving ? '…' : (t('runs.review.save_agent') ?? 'Save as agent proposal')}
        </Button>
      )}
    </div>
  )
}
