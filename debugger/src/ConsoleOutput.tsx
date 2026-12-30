import { useMemo } from 'react'
import { ConsolePanel, unescapeOnce, type ConsoleTransport } from '@temporality/ui-core'
import '@temporality/ui-core/trace/consolePanel.css'
import { useT } from './i18n'
import { fetchConsoleTail, subscribeConsoleStream, type ConsoleState } from './consoleStream'
import { copyText } from './clipboard'
import { observationApi } from './observationApi'

/** Journal fallback for a swept/in-memory-lost console: the tool.completed
 *  event of this operation carries up to 1KB of the output — recovered and
 *  shown with a "saved copy" marker instead of a dead console. The event
 *  payload is a JSON string, so what arrived may still carry escape
 *  sequences (\n, \") — unescape once for human reading. */
async function recoverSavedOutput(runId: string, operationId: string, project: string, signal: AbortSignal): Promise<string | null> {
  const page = await observationApi.events(project, undefined, undefined, undefined, { run: runId, type: 'tool.completed', limit: 500 })
  if (signal.aborted) return null
  const match = page.events.find((e) => e.data?.operation_id === operationId)
  const output = match?.data?.output
  if (typeof output !== 'string' || !output.trim()) return null
  return unescapeOnce(output)
}

/** Console panel of one run_command event, Zed-terminal style: ONE merged
 *  output block (stderr tinted), a one-line status header, a copy icon. No
 *  tabs, no address rows, no stacked hints — the output is the interface.
 *
 *  The panel itself — mechanics and rendering — is the shared ConsolePanel
 *  from @temporality/ui-core (web + desktop): tail snapshot → stream →
 *  404 retries → lost output → journal copy, hidden-tab pause, auto-follow.
 *  This wrapper supplies the web side: the kernel-API transport (fetch/SSE
 *  plus the journal recovery), the localized labels and the clipboard.
 *
 *  Budget (NFR-9): exactly one subscription per expanded event — created on
 *  expand, cancelled on collapse/unmount/run switch/hidden tab via a single
 *  AbortController; `document.hidden` pauses (abort + re-fetch on resume). */

export interface ConsoleOutputProps {
  operationId: string
  /** The event lives under a run; the console endpoint scopes by project. */
  project: string
  /** The run this operation belongs to: when the in-memory console is gone
   *  (sweep, kernel restart), the saved tool.completed output is recovered
   *  from the journal instead — that copy is capped at 1KB but always there. */
  runId?: string
  /** True while tool.completed/tool.failed has not landed in the trace —
   *  i.e. the run is selected AND still live. Gates the SSE subscription:
   *  a console opened on a run that is no longer live holds the tail fetch
   *  but no stream (NFR-9: one subscription per expanded live event). */
  live: boolean
  /** §8/NFR-9: publish each settled console state to the owner (AgentRuns)
   *  so the trace text search covers exactly the loaded buffers — the
   *  search itself never fetches. */
  onStateLoaded?: (state: ConsoleState) => void
}

export default function ConsoleOutput({ operationId, project, runId, live, onStateLoaded }: ConsoleOutputProps) {
  const t = useT()

  // Built once: the panel keys its subscription effect on the operation/
  // project/live keys, and a stable reference keeps the transport object
  // out of any future identity-sensitive consumers too.
  const transport = useMemo<ConsoleTransport>(() => ({
    loadTail: fetchConsoleTail,
    subscribe: subscribeConsoleStream,
    recoverSaved: recoverSavedOutput,
  }), [])

  return (
    <ConsolePanel
      operationId={operationId}
      project={project}
      runId={runId}
      live={live}
      transport={transport}
      labels={{
        live: t('runs.console.live') ?? 'live',
        lost: t('runs.console.lost') ?? 'вывод недоступен',
        exited: (code) => t('runs.console.exited', { code: String(code) }),
        savedCopy: t('runs.console.saved_copy') ?? 'saved copy',
        waiting: t('runs.console.waiting') ?? 'Ожидание вывода…',
        empty: t('runs.console.empty') ?? '(no output)',
        lostHint: t('runs.console.lost_hint') ?? 'вывод недоступен: воркер перезапустился во время команды — остаётся только код выхода, он придёт в уведомлении',
        copy: t('runs.console.copy') ?? 'Copy',
        toTail: t('runs.console.to_tail') ?? 'to tail',
      }}
      onCopy={(text) => { void copyText(text) }}
      onStateLoaded={onStateLoaded}
    />
  )
}
