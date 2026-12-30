import { consoleStateFromTail, type ConsoleFrame, type ConsoleState, type ConsoleTailPayload } from '@temporality/ui-core'
import { authHeaders } from './api'
import { parseSSEBlock } from './journalStream'

// The console model — tail limits, tail buffers, frame reduction, tail
// mapping, copy helpers — lives in @temporality/ui-core/trace/console and is
// shared with the desktop client (the web is the reference implementation).
// Re-exported here under the old module names so existing imports
// (TraceLayers, AgentRuns, ConsoleOutput.test) keep working unchanged.
export { CONSOLE_BYTE_LIMIT, CONSOLE_LINE_LIMIT, appendTail, applyConsoleFrame, consoleCopyText, consoleDroppedBytes, consoleDroppedLines, consoleStateFromTail, consoleTailShort, consoleURI, emptyConsoleState, emptyTailBuffer, shouldAutoScroll, unescapeOnce, type ConsoleFrame, type ConsoleState, type ConsoleTailPayload, type TailBuffer } from '@temporality/ui-core'

/** True when a failure is the fetch abort (subscriber navigated away or the
 *  run switched) — the console subscribe loop must stop silently for it and
 *  surface every other failure. Local helper: the console stream is
 *  self-contained and imports nothing from the run-list loader. */
function isAbortError(failure: unknown): boolean {
  return failure instanceof Error && failure.name === 'AbortError'
}

/** Client contract of the run_command console (v2-consolidated.md §6, §11.2):
 *  `GET /v1/agent/console/{operationID}` returns the tail snapshot, the
 *  `/stream` endpoint appends live SSE frames (`event: stdout|stderr|done`,
 *  `data: {"chunk": …}`). The canonical stream address is
 *  `console://<operation_id>` — the approved final scheme; `artifact://`
 *  belongs to the artifact registry and must never address console output
 *  (DoD-5). The output itself is ephemeral: no redaction is applied on this
 *  stream (secrets live outside sandboxes, §7), and the only invariant —
 *  `secret.*` values are never displayed — is enforced upstream. */

/** Tail snapshot: `GET /v1/agent/console/{operationID}?project=…`. */
export async function fetchConsoleTail(operationId: string, project: string, signal?: AbortSignal): Promise<ConsoleState> {
  const params = new URLSearchParams()
  if (project.trim()) params.set('project', project.trim())
  const qs = params.toString()
  const response = await fetch(`/kernel-api/v1/agent/console/${encodeURIComponent(operationId)}${qs ? `?${qs}` : ''}`, {
    signal,
    headers: authHeaders(),
  })
  if (!response.ok) throw new Error(`console tail ${response.status}`)
  const payload = await response.json() as ConsoleTailPayload
  return consoleStateFromTail(operationId, payload)
}

/** Live tail: `GET /v1/agent/console/{operationID}/stream?project=…&tail=1`.
 *  SSE with named events, parsed directly (the browser EventSource cannot
 *  carry the auth header and would need a listener per event type — same
 *  reasoning as `subscribeRunJournal`). Errors are swallowed: the caller
 *  already holds the tail snapshot, and a hidden-tab resume re-fetches it. */
export function subscribeConsoleStream(operationId: string, project: string, onFrame: (frame: ConsoleFrame) => void, signal: AbortSignal, opts?: { tail?: boolean }): void {
  const params = new URLSearchParams()
  if (project.trim()) params.set('project', project.trim())
  if (opts?.tail) params.set('tail', '1')
  const qs = params.toString()
  const url = `/kernel-api/v1/agent/console/${encodeURIComponent(operationId)}/stream${qs ? `?${qs}` : ''}`
  void fetch(url, { signal, headers: { Accept: 'text/event-stream', ...authHeaders() } })
    .then(async (response) => {
      if (!response.ok || !response.body) return
      const reader = response.body.getReader()
      const decoder = new TextDecoder()
      let buffer = ''
      for (;;) {
        const { done, value } = await reader.read()
        if (done) break
        buffer += decoder.decode(value, { stream: true })
        // Frames are separated by a blank line; the trailing partial stays
        // buffered until the next chunk completes it.
        const blocks = buffer.split('\n\n')
        buffer = blocks.pop() ?? ''
        for (const block of blocks) {
          const frame = parseSSEBlock(block)
          if (frame) onFrame(frame)
        }
      }
    })
    .catch((failure) => {
      // AbortError is the expected pause/unmount path; anything else leaves
      // the last snapshot on screen rather than blanking the console.
      if (!isAbortError(failure)) return
    })
}
