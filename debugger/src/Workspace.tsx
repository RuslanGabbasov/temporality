import { useCallback, useEffect, useState, useRef } from 'react'
import {
  Button,
  TextInput,
  TextArea,
  Select,
  SelectItem,
  InlineNotification,
  Tag,
  Heading,
} from '@carbon/react'
import { Add, ArrowDown, Attachment, Branch, Checkmark, Restart, Send, Share, TrashCan, WarningAltFilled } from '@carbon/icons-react'
import { workspaceApi, type Agent, type UploadedFile, ApiError } from './workspaceApi'
import { runCost, taskCost, KERNEL_API, whoami, interactWithPresentation, type Whoami } from './kernelApi'
import { authHeaders } from './api'
import Markdown, { linkifyWorkspacePaths } from './Markdown'
import PresentationView, { type PresentationInteract } from './PresentationView'

// stripPresentationFences removes ```presentation fenced blocks from an
// answer before rendering: the IR arrives separately (presentation.published
// event → PresentationView), and the raw JSON is an internal transport
// convention, never user-facing (docs/presentation-engine.md §2.1). The
// replacement marker keeps the prose flow honest.
function stripPresentationFences(content: string): string {
  const lines = content.split('\n')
  const out: string[] = []
  let skipping = false
  for (const line of lines) {
    if (!skipping && line.startsWith('```')) {
      if (line.slice(3).trim().split(/\s+/)[0] === 'presentation') {
        skipping = true
        out.push('📊 _[structured answer rendered below]_')
      }
      continue
    }
    if (skipping) {
      if (line.startsWith('```')) skipping = false
      continue
    }
    out.push(line)
  }
  return out.join('\n')
}

// stripDispatchMarker hides the DISPATCH_TASK tail while the direct answer is
// still streaming: the model prints the marker as its final line, the durable
// answer then lands WITHOUT it (the kernel strips it into metadata), but the
// live bubble would otherwise flash the raw protocol line.
function stripDispatchMarker(content: string): string {
  const at = content.lastIndexOf('DISPATCH_TASK:')
  return at < 0 ? content : content.slice(0, at).trimEnd()
}

// presentationFromContent extracts a Presentation IR from the FIRST
// terminated ```presentation fence inside an answer body. Direct turns (chat
// answers without a run behind them) never publish through the kernel — the
// fence in the durable answer is all there is, and the IR is plain data that
// PresentationView renders untrusted. An unterminated fence (a stream
// mid-write) parses nothing, the first terminated fence decides: broken JSON
// inside it renders nothing rather than silently swapping in a later fence.
const presentationFromContentCache = new Map<string, unknown | null>()
export function presentationFromContent(content: string): unknown | undefined {
  const hit = presentationFromContentCache.get(content)
  if (hit !== undefined) return hit ?? undefined
  const value = extractPresentationFence(content)
  if (presentationFromContentCache.size > 400) presentationFromContentCache.clear()
  presentationFromContentCache.set(content, value ?? null)
  return value
}

function extractPresentationFence(content: string): unknown | undefined {
  const lines = content.split('\n')
  let collecting: string[] | null = null
  for (const line of lines) {
    if (collecting === null) {
      if (line.startsWith('```') && line.slice(3).trim().split(/\s+/)[0] === 'presentation') collecting = []
      continue
    }
    if (line.startsWith('```')) {
      try {
        const doc: unknown = JSON.parse(collecting.join('\n'))
        return doc && typeof doc === 'object' ? doc : undefined
      } catch {
        return undefined
      }
    }
    collecting.push(line)
  }
  return undefined
}
import { CallReportView } from './AgentRuns'
import { observationApi, type ObservationEvent } from './observationApi'
import HumanForm, { normalizeFormValues, validateFormValues, type FormSchema } from './HumanForm'
import { useRunTokenMetrics } from './tokenStream'
import DelegationTree from './DelegationTree'
import PlanGraph from './PlanGraph'
import ListFilter, { matchesFilter } from './ListFilter'
import AppModal from './Modal'
import ProjectRequired from './ProjectRequired'
import { useI18n, pluralT } from './i18n'
import { pseudoToolLabel, formatDuration, friendlyRunFailure } from './eventSummary'
import {
  StreamRecovery,
  chatFragmentLine,
  clientErrorFromException,
  createEventDeduplicator,
  describeDecisionResponse,
  describeError,
  eventKey,
  formatStreamEvent,
  hitlQuestionState,
  hitlQuestionStateLabel,
  isLocalExecutionTool,
  isStaleRequest,
  normalizeRunStatus as coreNormalizeRunStatus,
  parseErrorResponse,
  type ChatStreamLine,
  type ClientErrorModel,
  type EventCursor,
} from '@temporality/ui-core'
import { journalFramePayload } from './journalStream'
// Карточка вопроса HITL — общий рендер (@temporality/ui-core): текст вопроса,
// контекст и исход рисует пакет, здесь — web-кожа действий.
import { ChatQuestionCard as CoreChatQuestionCard } from '@temporality/ui-core'
export { chatFragmentLine, formatStreamEvent, squashQuestion, toolArgDetail } from '@temporality/ui-core'
// Лента активности пузыря — общий view-слой (packages/ui-core/src/chat/view.tsx):
// тот же компонент рисует таймлайн чата в десктопе.
import { ChatStreamLines } from '@temporality/ui-core/chat/view'
// Thinking digest — компактный прогресс размышлений (§5.1 механизм C):
// дайджест в заголовке, полный reasoning — по раскрытию.
import { ThinkingBlock } from '@temporality/ui-core/chat/thinking'
import '@temporality/ui-core/chat/thinking.css'
import { TimeHint } from './timeHint'
import { buildChatPrompt } from './chatPrompt'
import { copyText } from './clipboard'
import MediaViewer, { type MediaViewerPayload } from './MediaViewer'
import { loadWorkspaceFilePreview, isWorkspaceDirectoryPath, storageBrowseUrl } from './filePreview'
import { useMentionMenu, MentionMenu } from './MentionMenu'
import BrowserHandoffPanel from './BrowserHandoffPanel'
import { randomUUID } from './uuid'

function message(error: unknown) { return error instanceof Error ? error.message : 'Request failed' }

// Позиции последних доставленных событий run-stream'ов (§4.3 S-04/S-08):
// живут дольше подписки — ресабскрайб чата продолжает поток с курсора
// (?after=occurred_at|event_id), без дублей и без потерь. Контракт и
// хелперы — @temporality/ui-core (events/recovery).
const runStreamCursors = new Map<string, EventCursor>()

/** The runs-tab trace view of one chat run — the «Трейс» link next to Stop.
 *  Same URL contract AgentRuns' initializers read (project/run/view), so the
 *  page opens straight on the trace tab. */
export function runTraceUrl(project: string, runId: string): string {
  return `/agents?project=${encodeURIComponent(project)}&run=${encodeURIComponent(runId)}&view=trace`
}

function formatSize(bytes: number) {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / 1024 / 1024).toFixed(1)} MB`
}
function shortTime(iso: string) {
  const d = new Date(iso)
  return Number.isNaN(d.getTime()) ? '' : d.toLocaleTimeString()
}

// Chat header task chips: one chip per task linked to the conversation
// (latest projection row wins), oldest first, capped so a long-lived chat
// doesn't overflow the header row.
function taskChipRows(rows: { id: string; task_id: string; run_id?: string; status: string }[]) {
  const byTask: Record<string, { id: string; task_id: string; run_id?: string; status: string }> = {}
  for (const r of rows) if (r.task_id) byTask[r.task_id] = r
  return Object.values(byTask).slice(-4)
}

const STATUS_COLORS: Record<string, 'blue' | 'green' | 'warm-gray' | 'gray' | 'red'> = {
  completed: 'green', failed: 'red', running: 'blue', turn_limit: 'warm-gray', pending: 'gray',
  started: 'blue', cancelled: 'warm-gray', canceled: 'warm-gray',
  time_limit: 'warm-gray', token_limit: 'warm-gray', budget_limit: 'warm-gray',
}

/** A conversation's recency is its LAST MESSAGE, not its creation date —
 *  an old chat that speaks now belongs on top of the sidebar. Empty
 *  conversations fall back to their creation time. */
export function conversationActivity(conv: { messages: { timestamp: Date }[]; createdAt: Date }): number {
  const last = conv.messages.length > 0 ? conv.messages[conv.messages.length - 1].timestamp.getTime() : NaN
  if (Number.isFinite(last)) return last
  const created = conv.createdAt.getTime()
  return Number.isFinite(created) ? created : 0
}

/** Sidebar order: most recently active conversation first. */
export function sortConversationsByActivity<T extends { messages: { timestamp: Date }[]; createdAt: Date }>(convs: T[]): T[] {
  return [...convs].sort((a, b) => conversationActivity(b) - conversationActivity(a))
}

/** Normalize a run status from the backend into the canonical vocabulary.
 * Temporal-derived statuses used to arrive as American "canceled" while the
 * whole UI (terminal lists, tags, colors) speaks British "cancelled". Единый
 * словарь живёт в @temporality/ui-core (lifecycle) — web и desktop нормализуют
 * статусы одинаково (§4.2 R-02). */
export function normalizeRunStatus(status: string | undefined | null): string {
  return coreNormalizeRunStatus(status)
}

// One ask_human question bound to a run (docs/interactive-HITL.md §5): the
// chat renders it as an interactive card; the answer goes through the same
// approval endpoint the runs page uses. State follows the journaled events:
// human.requested → answered | cancelled | timed_out | rejected.
export interface ChatQuestion {
  operationId: string
  argumentsHash: string
  question: string
  context?: string
  options: string[]
  recipient?: string
  /** Вид вопроса из события human.requested (kind): mandate_request — карточка
   *  запроса полномочий (§7) с решениями утвердить/отклонить, а не свободным
   *  ответом. */
  kind?: string
  /** Optional form definition (docs/interactive-HITL.md §7): when present
   *  the card renders a form instead of the free-text answer. */
  schema?: FormSchema
  state: 'pending' | 'answered' | 'cancelled' | 'timed_out' | 'rejected'
  response?: string
  actor?: string
  /** Время решения (H-10 «история решений») — ISO из события human.answered. */
  answeredAt?: string
  busy?: boolean
  error?: string
}

/** One line of the bubble's activity feed. Fragment lines carry an
 * intermediate model answer — rendered softer than tool lines and clamped
 * to two lines: the trace-style breadcrumbs of a multi-turn run. */
interface ChatMessage {
  id?: string
  role: 'user' | 'assistant'
  content: string
  /** Durable id of the row on the server when it differs from the client id
   *  (legacy transcript rows imported without a client id). The edit PATCH
   *  addresses the message by THIS id; for every message sent from this
   *  client the server keeps the client UUID as the row id, so it is unset. */
  durableId?: string
  reasoning?: string
  /** Thinking digest — эфемерная суть размышлений (label-событие SSE). */
  thinkingLabel?: string
  /** Когда началось рассуждение хода (Date.now()) — для счётчика секунд. */
  reasoningAt?: number
  timestamp: Date
  runId?: string
  status?: string
  streamLines?: ChatStreamLine[]
  /** The run waits for a server slot (memory quota): it starts by itself, and
   *  the chat says so instead of spinning channel noise at the user. */
  queued?: boolean
  attachments?: UploadedFile[]
  /** Delivery failure of a user message (messenger-style «not delivered»):
   *  the send died before a run started — network down, kernel unreachable.
   *  The plate on the bubble offers a resend; the text still rides the next
   *  full-history send's prompt, so a newer successful send clears stale
   *  plates. */
  sendError?: string
  totals?: string
  /** Whole-task budget (all follow-up runs + delegation tree), docs: cost accounting. */
  taskTotals?: string
  /** Tool the model is streaming arguments for right now (no answer text this
   * turn) — transient, cleared when the model moves on to text. */
  liveTool?: string
  /** Files the run delivered with send_file — download chips under the
   * answer. Sourced from the journaled tool.completed events. */
  files?: { path: string; name: string }[]
  /** User addenda sent into a RUNNING run: they augment this original task
   *  message (reply-style, timestamped) instead of dangling at the chat
   *  bottom after the model's answer. */
  addenda?: { text: string; at: Date; attachments?: UploadedFile[] }[]
  /** Open (or last resolved) ask_human question of this run — the interactive
   *  HITL card. A newer human.requested replaces it. */
  question?: ChatQuestion
  /** Structured presentation (docs/presentation-engine.md): the Presentation
   *  IR published by the run (present tool or a ```presentation answer block),
   *  rendered by PresentationView below the answer text. Runs deliver it via
   *  presentation.published; direct turns never publish, so the renderer also
   *  falls back to the first terminated ```presentation fence in `content` —
   *  the model mimicking the fence from history produced the dangling
   *  «📊 [structured answer rendered below]» marker with no visual under it.
   *  The raw IR is plain data — PresentationView treats it as untrusted. */
  presentation?: unknown
}

interface Conversation {
  id: string
  title: string
  messages: ChatMessage[]
  agentId: string
  taskId: string
  createdAt: Date
  /** The project the chat belongs to: stamped at creation, confirmed from
   *  the server copy at restore. The sync push sends THIS value, never the
   *  currently selected project — the push walks every stored conversation,
   *  and keying it to the selector migrated every chat into whichever
   *  project the user switched to last (R&D chats re-emerging in omni).
   *  Unset only on chats created before the field existed; the push then
   *  falls back to the current project for local-only chats and leaves
   *  server-known chats alone until their restore stamps them. */
  projectId?: string
  /** True once the server listing CONFIRMED this chat as ours (the scoped
   *  ownership response contained it). A synced flag + absence from the next
   * scoped response = the chat left the user's server set (foreign copy from
   * the old shared wall, deleted elsewhere) — the restore prunes it. Local
   * chats never synced (offline sends) carry no flag and are never pruned. */
  syncedFromServer?: boolean
}

type DurableChatMessage = Awaited<ReturnType<typeof workspaceApi.getConversationMessages>>['messages'][number]

/** Linked conversation task as the heal sees it (GET /conversations/{id}/tasks
 *  projection): the durable record of «this conversation's suggestion became a
 *  run». */
export interface LinkedConversationTask {
  task_id: string
  run_id?: string
  status: string
  origin_message_id?: string
}

/** Heal plan for a chat transcript that lost its local-only run state: a tab
 *  switched away mid-dispatch lets the response land on the unmounted
 *  component, so the linked run exists on the server while the restored copy
 *  shows no run bubble. Returns the running runs missing a bubble (mount +
 *  stream, inserted after the origin's answer chain). The DISPATCH_TASK card
 *  is retired (§12.5) — launches live in start_background_task, so there is
 *  no card to clear. */
export function planConversationHeal(
  messages: { id?: string; role?: string; runId?: string }[],
  tasks: LinkedConversationTask[],
): { mount: { runId: string; afterMessageId?: string }[] } {
  const mount: { runId: string; afterMessageId?: string }[] = []
  for (const task of tasks) {
    const originIndex = task.origin_message_id
      ? messages.findIndex((m) => m.id === task.origin_message_id)
      : -1
    const running = task.status === 'starting' || task.status === 'active'
    if (!running || !task.run_id || messages.some((m) => m.runId === task.run_id)) continue
    // The card belongs AFTER the turn's answer to its origin question —
    // «запустил задачу» → then the card, never between the question and the
    // answer (incident 2026-12-05: the card drew before the answer balloon).
    // Anchor at the end of the origin's answer chain: the answers, the live
    // placeholder the answer will fill in place, and cards already mounted
    // for the same turn stack in task order. Unknown origins append at the
    // end.
    let anchorID = task.origin_message_id
    if (originIndex >= 0) {
      for (let i = originIndex + 1; i < messages.length && messages[i].role !== 'user'; i++) {
        if (messages[i].id) anchorID = messages[i].id
      }
    }
    mount.push({ runId: task.run_id, afterMessageId: anchorID })
  }
  return { mount }
}

interface ConversationMessageCursor {
  afterSequence: number
  parentSourceIDs: Map<string, string>
}

// Commit the cursor only after every page succeeds, so a failed request can
// retry the same batch. Keep only human ID aliases across batches, not history.
export async function readConversationMessageUpdates(
  cursor: ConversationMessageCursor,
  readPage: (afterSequence: number, limit: number) => Promise<{ messages: DurableChatMessage[] }>,
): Promise<DurableChatMessage[]> {
  const updates: DurableChatMessage[] = []
  let after = cursor.afterSequence
  for (;;) {
    const page = await readPage(after, 100)
    if (page.messages.length === 0) break
    const lastSequence = page.messages[page.messages.length - 1].sequence
    if (lastSequence <= after) break
    updates.push(...page.messages)
    after = lastSequence
    if (page.messages.length < 100) break
  }
  for (const message of updates) {
    if (message.sender_type === 'human') {
      cursor.parentSourceIDs.set(message.id, message.source_message_id ?? message.id)
    }
  }
  cursor.afterSequence = after
  return updates
}

// Direct answers are durable independently of the UI transcript. Recover them
// after navigation/reload without repeating the model call or dropping local work.
export function recoverDirectAnswers(messages: ChatMessage[], durable: DurableChatMessage[], parentSourceIDs?: ReadonlyMap<string, string>): ChatMessage[] {
  let next = messages
  for (const response of durable) {
    if (response.sender_type !== 'agent' || response.source !== 'workspace_chat_response') continue
    const text = typeof response.content === 'string' ? response.content : response.content.text ?? ''
    if (!text.trim() || next.some(m => m.id === response.id)) continue
    const parent = durable.find(m => m.id === response.parent_message_id && m.sender_type === 'human')
    const parentID = response.parent_message_id
    if (!parentID) continue
    const sourceID = parent?.source_message_id ?? parentSourceIDs?.get(parentID)
    const parentIndex = next.findIndex(m => m.role === 'user' && (m.id === parentID || (sourceID !== undefined && m.id === sourceID)))
    if (parentIndex < 0) continue
    if (next === messages) next = [...messages]
    next[parentIndex] = { ...next[parentIndex], sendError: undefined, durableId: parentID }
    let index = parentIndex + 1
    while (index < next.length && next[index].role !== 'user') {
      if (next[index].role === 'assistant' && next[index].status === 'running' && !next[index].runId) break
      // A task card: the turn's answer reads BEFORE its launched work — the
      // walk stops here so the answer lands in front of the card (incident
      // 2026-12-05: it used to skip run bubbles and land after them).
      if (next[index].runId) break
      index++
    }
    const placeholder = next[index]?.role === 'assistant' && next[index].status === 'running' && !next[index].runId
    next.splice(index, placeholder ? 1 : 0, {
      id: response.id, role: 'assistant', content: text, status: 'completed',
      timestamp: new Date(response.created_at ?? next[parentIndex].timestamp),
    })
  }
  return next
}

/** Local transcript after a message edit (PATCH /messages/{id}, §12.2 of the
 *  edit contract): the edited line carries the new text, and everything after
 *  it leaves the active branch — the server superseded that tail, so keeping
 *  it locally would show answers the model no longer sees. The answer
 *  placeholder is NOT part of this: the caller mounts it with its own id and
 *  hands it to the turn observer, exactly like a fresh send. */
export function applyMessageEdit(messages: ChatMessage[], index: number, newText: string): ChatMessage[] {
  if (index < 0 || index >= messages.length || messages[index].role !== 'user') return messages
  return [
    ...messages.slice(0, index),
    { ...messages[index], content: newText, sendError: undefined },
  ]
}

/** Observer keys (${convId}:${userMsgID}) of the direct turns an edit cuts
 *  off. A placeholder (assistant, running, no run) at or after the edited
 *  line belongs to a turn whose answer is superseded and whose model call the
 *  server cancels — left alone, its poll would land the stale answer after the
 *  edited message or park a «stopped by you» plate on an unrelated line. The
 *  edited message's own key is always included: its turn may be in flight with
 *  the placeholder already gone. */
export function supersededTurnKeys(convId: string, messages: ChatMessage[], keepCount: number, editedKey?: string): string[] {
  const keys = new Set<string>()
  if (editedKey) keys.add(`${convId}:${editedKey}`)
  for (let i = Math.max(0, keepCount); i < messages.length; i++) {
    const msg = messages[i]
    if (msg.role !== 'assistant' || msg.status !== 'running' || msg.runId) continue
    for (let j = i - 1; j >= 0; j--) {
      if (messages[j].role === 'user') {
        const parentID = messages[j].durableId ?? messages[j].id
        if (parentID) keys.add(`${convId}:${parentID}`)
        break
      }
    }
  }
  return [...keys]
}

const STORAGE_KEY = 'temporality_chats'

/** Agent bound to a conversation: its own lead, else the project default,
 *  else any runnable agent of that project. Legacy chats carry none — server
 *  rows with agent_id='' and localStorage copies from before conversations
 *  had agents — and an unbound conversation must not block sending: runs
 *  resolve the project default anyway (startRun), and direct turns need a
 *  lead stamped server-side («conversation has no lead agent» is permanent).
 *  The '' answer means even the fallbacks are empty — only then is the send
 *  refused. */
export function resolveConversationAgent(
  convAgentId: string,
  defaultAgentId: string | undefined,
  agents: { id: string; provider?: string; project_id?: string }[],
  projectId: string,
): string {
  if (convAgentId) return convAgentId
  if (defaultAgentId) return defaultAgentId
  const fallback = agents.find((a) => a.provider && (!a.project_id || a.project_id === projectId))
  return fallback?.id ?? ''
}

// linkifyWorkspacePaths is a full regex pass over the message text; the
// conversations state re-renders the whole chat on every coalesced stream
// flush (~8×/s while a run streams, and burst after burst during the tail
// catch-up), and each render re-linkified EVERY settled bubble's content —
// O(all messages × length) regex work per frame is what made the chat
// stutter when returning to a running conversation. The transform is a pure
// function of (project, content), so a small cache turns the repeats into a
// Map lookup.
const linkifyCache = new Map<string, string>()
function linkifyCached(content: string, project: string): string {
  const key = `${project}\u0000${content}`
  const hit = linkifyCache.get(key)
  if (hit !== undefined) return hit
  const value = linkifyWorkspacePaths(content, project)
  if (linkifyCache.size > 400) linkifyCache.clear()
  linkifyCache.set(key, value)
  return value
}

// BubblePresentation renders the structured visual of an assistant answer.
// A run delivers the IR via presentation.published (msg.presentation); a
// direct turn never publishes — its IR arrives inline in the answer body as
// a ```presentation fence (the model mimics the fence it saw in run answers),
// so the renderer falls back to extracting it from the content. Without the
// fallback the fence-strip marker «📊 [structured answer rendered below]»
// hung under the answer with nothing beneath it.
function BubblePresentation(props: {
  msg: { presentation?: unknown; content: string }
  project: string
  onFile: (path: string) => void
  onInteract: PresentationInteract
}) {
  const doc = props.msg.presentation ?? presentationFromContent(props.msg.content)
  if (!doc) return null
  return (
    <PresentationView
      document={doc}
      project={props.project}
      onFile={props.onFile}
      onInteract={props.onInteract}
    />
  )
}

function loadConversations(): Conversation[] {
  try {
    const raw = localStorage.getItem(STORAGE_KEY)
    if (!raw) return []
    return JSON.parse(raw).map((c: any) => ({
      ...c,
      taskId: c.taskId ?? '',
      agentId: c.agentId ?? '',
      createdAt: new Date(c.createdAt),
      messages: c.messages.map((m: any) => ({
        ...m,
        timestamp: new Date(m.timestamp),
        // Mid-run addenda ride the same JSON round-trip: their Date comes
        // back as an ISO string and must be revived before rendering.
        addenda: (m.addenda ?? []).map((a: any) => ({ ...a, at: new Date(a.at) })),
        // streamLines gained the {text, fragment} shape mid-project; older
        // localStorage copies store plain strings — revive both.
        streamLines: Array.isArray(m.streamLines)
          ? m.streamLines.map((l: any) => (typeof l === 'string' ? { text: l } : l))
          : undefined,
        // Транзиентные флаги диспетча не переживают страницу: промис мог
        // завершиться уже на размонтированной вкладке — восстановленный
        // «Запускаю…» никем не сбрасывается и висит вечно.
      })),
    }))
  } catch { return [] }
}

function saveConversations(convs: Conversation[]) {
  localStorage.setItem(STORAGE_KEY, JSON.stringify(convs))
}

type Translate = (key: string, vars?: Record<string, string>) => string

/** Extract the download chip from a send_file tool.completed event: the
 * arguments JSON carries the workspace path. Null for any other tool or an
 * unparseable shape — pure, unit-testable. */
export function sendFileChip(d: { tool?: unknown; arguments?: unknown }): { path: string; name: string } | null {
  if (d.tool !== 'send_file') return null
  try {
    const args = typeof d.arguments === 'string' ? JSON.parse(d.arguments) : {}
    const path = String(args.path ?? '')
    if (!path) return null
    const name = path.split('/').filter(Boolean).pop() || path
    return { path, name }
  } catch {
    return null
  }
}

/** The newest user message of a dialogue — the intent a run starts from.
 *  Hint selection (docs/plan-priming-relevance.md §7) matches against this
 *  text: the stored task prompt is the whole transcript, whose header and
 *  oldest messages say nothing about what the user asks now. */
function lastUserText(messages: ChatMessage[]): string {
  for (let i = messages.length - 1; i >= 0; i--) {
    const message = messages[i]
    if (message.role === 'user' && message.content.trim()) return message.content
  }
  return ''
}

// The hint query for a follow-up run: the retrieval text is the TASK LAYER
// of the dialogue, not the report layer. Anchor — the first user message
// (the task statement, stable for the whole conversation); the new phrase
// rides along as the addition. The agent's last report deliberately does
// NOT: it is stylistically sibling to the knowledge records (file/user/
// project, numbers, paths) and matched them task-agnostically — the
// «подсказки почти не коррелируют с задачей» failure. Glue phrases
// («да продолжай», «выбираем вариант А») lose retrieval power to the anchor
// instead of replacing it.
function firstUserText(messages: ChatMessage[]): string {
  for (const message of messages) {
    if (message.role === 'user' && message.content.trim()) {
      const text = message.content.trim()
      return text.length > 1500 ? text.slice(0, 1500) : text
    }
  }
  return ''
}

function hintQueryForFollowUp(messages: ChatMessage[]): string {
  const anchor = firstUserText(messages)
  const phrase = lastUserText(messages).trim()
  if (!anchor) return phrase
  if (!phrase || phrase === anchor) return anchor
  return `${anchor}\n\nНовое сообщение пользователя: ${phrase}`
}

/** Interactive HITL card (docs/interactive-HITL.md §5): pending questions
 * render options + free-form answer + cancel; resolved questions collapse to
 * a one-line outcome. With a form schema the card renders the shared form
 * instead of the free-text input. Local input state keeps typing from
 * re-rendering the whole conversation. Рендер карточки (текст вопроса,
 * контекст, исход) — общий @temporality/ui-core; здесь — web-кожа действий:
 * варианты ответа, свободный ввод, отмена и HumanForm для схем. */
function ChatQuestionCard({ question, busy, locked, onAnswer, project, onFile, runFinished, runId }: {
  question: ChatQuestion
  busy: boolean
  // HITL approvals are operator-gated server-side; a lower role sees the
  // question read-only instead of pressing buttons that 403.
  locked?: boolean
  onAnswer: (response: string, approved: boolean, values?: Record<string, unknown>, reason?: string) => void
  project: string
  onFile: (path: string) => void
  // Ран уже завершён (отменён/упал/кончился лимит): ждать ответа некому —
  // карточка сворачивается в исход «отменён» без кнопок. Страхует и старые
  // раны без события human.cancelled в журнале: решение всё равно отвечает 409.
  runFinished?: boolean
  /** Run of the asking message — browser_help открывает живую вкладку этого
   *  рана (§9); без него кнопка помощи не показывается. */
  runId?: string
}) {
  const { t, locale } = useI18n()
  const [answer, setAnswer] = useState('')
  const renderText = (text: string) => (
    <Markdown content={linkifyWorkspacePaths(text, project)} project={project} onFile={onFile} />
  )
  // Состояния HITL — единый словарь (@temporality/ui-core lifecycle, §4.2):
  // подписи карточки совпадают с серверными состояниями и с десктопом.
  const stateLabel = (state: ChatQuestion['state']) => hitlQuestionStateLabel(state, locale)
  const effective = question.state === 'pending' && runFinished
    ? { ...question, state: 'cancelled' as const }
    : question
  // Запрос полномочий (§7): карточка решений утвердить/отклонить — не
  // свободный ответ (как и в Agent Runs/десктопе).
  const isMandate = question.kind === 'mandate_request'
  // Помощь в браузере (§9): вместо свободного ответа человек работает в
  // живой вкладке агента — панель с пробросом кликов и ввода прямо в карточке.
  const isBrowserHelp = question.kind === 'browser_help'
  const [browserOpen, setBrowserOpen] = useState(false)
  if (effective.state !== 'pending') {
    // H-10 «история принятых решений»: решение/субъект/время — в строке
    // исхода решённого вопроса (данные — из серверного human_request или
    // события human.answered: actor + occurred_at).
    const decidedAt = effective.answeredAt ? shortTime(effective.answeredAt) : ''
    const resolvedMeta = effective.actor || decidedAt
      ? [effective.actor, decidedAt].filter(Boolean).join(' · ')
      : undefined
    return (
      <CoreChatQuestionCard
        question={effective}
        title={null}
        stateLabel={stateLabel}
        renderText={renderText}
        resolvedMeta={resolvedMeta}
        formatResponse={(response) => describeDecisionResponse(response, t)}
        error={effective.error ? (
          <div style={{ fontSize: '0.7rem', color: 'var(--tm-danger)', marginTop: '0.25rem' }}>{effective.error}</div>
        ) : undefined}
      />
    )
  }
  return (
    <CoreChatQuestionCard
      question={question}
      title={isMandate ? <>🔑 {t('runs.mandate_request') ?? 'Mandate request'}</> : <>❓ {t('runs.human_question') ?? 'Agent asks'}</>}
      stateLabel={stateLabel}
      renderText={renderText}
      actions={
        <>
          {isBrowserHelp ? (
            <>
              {!browserOpen ? (
                <div style={{ marginTop: '0.5rem' }}>
                  <button
                    disabled={busy || locked || !runId}
                    onClick={() => setBrowserOpen(true)}
                    style={{ background: 'var(--tm-teal)', border: 'none', borderRadius: '4px', color: '#fff', cursor: 'pointer', fontSize: '0.78rem', padding: '0.4rem 0.9rem' }}
                  >🌐 {t('browser.handoff_open')}</button>
                </div>
              ) : (
                <BrowserHandoffPanel
                  project={project}
                  runId={runId ?? ''}
                  onDone={(note) => onAnswer(note || t('browser.handoff_done_default'), true)}
                />
              )}
              <div style={{ display: 'flex', gap: '0.4rem', alignItems: 'center', marginTop: '0.4rem' }}>
                <button
                  disabled={busy || locked}
                  onClick={() => onAnswer('', false)}
                  style={{ background: 'none', border: '1px solid var(--tm-border)', borderRadius: '4px', color: 'var(--tm-muted)', cursor: 'pointer', fontSize: '0.72rem', padding: '0.25rem 0.5rem' }}
                >{t('runs.cancel_question') ?? 'Cancel question'}</button>
              </div>
            </>
          ) : isMandate ? (
            <>
              <div style={{ display: 'flex', gap: '0.4rem', alignItems: 'center', marginTop: '0.5rem' }}>
                <input
                  value={answer}
                  disabled={busy || locked}
                  onChange={(e) => setAnswer(e.target.value)}
                  placeholder={t('runs.decision_note') ?? 'Decision note'}
                  aria-label={t('runs.decision_note') ?? 'Decision note'}
                  style={{ flex: 1, minWidth: 0, background: 'var(--tm-raised)', border: '1px solid var(--tm-border)', borderRadius: '4px', color: 'var(--tm-text)', fontSize: '0.8rem', padding: '0.3rem 0.5rem' }}
                />
              </div>
              <div style={{ display: 'flex', gap: '0.4rem', marginTop: '0.5rem' }}>
                <button
                  disabled={busy || locked}
                  onClick={() => onAnswer('', true, undefined, answer.trim())}
                  style={{ background: 'var(--tm-teal)', border: 'none', borderRadius: '4px', color: '#fff', cursor: 'pointer', fontSize: '0.75rem', padding: '0.35rem 0.8rem' }}
                >{t('runs.mandate_approve') ?? 'Approve'}</button>
                <button
                  disabled={busy || locked}
                  onClick={() => onAnswer('', false, undefined, answer.trim())}
                  style={{ background: 'none', border: '1px solid var(--tm-border)', borderRadius: '4px', color: 'var(--tm-danger, #c00)', cursor: 'pointer', fontSize: '0.75rem', padding: '0.35rem 0.8rem' }}
                >{t('runs.reject') ?? 'Reject'}</button>
              </div>
            </>
          ) : question.schema && Object.keys(question.schema.properties ?? {}).length > 0 ? (
            <HumanForm
              schema={question.schema}
              disabled={busy || locked}
              submitLabel={t('runs.send_answer') ?? 'Send'}
              onValidSubmit={(values) => onAnswer('', true, values)}
            />
          ) : (
            <>
              {question.options.length > 0 && (
                // Options wrap INSIDE their button and never exceed the balloon:
                // ask_human options are full sentences («Готовлю инструкцию…»),
                // a nowrap chip stretched past the bubble border (incident
                // 2026-12-05). Long tokens (URLs, ids) break too — the option is
                // a choice, its details must stay readable.
                <div style={{ display: 'flex', gap: '0.35rem', flexWrap: 'wrap', marginTop: '0.5rem', maxWidth: '100%' }}>
                  {question.options.map((option) => (
                    <button
                      key={option}
                      disabled={busy || locked}
                      onClick={() => onAnswer(option, true)}
                      style={{ background: 'var(--tm-elevated)', border: '1px solid var(--tm-teal)', borderRadius: '4px', color: 'var(--tm-teal)', cursor: 'pointer', fontSize: '0.75rem', padding: '0.3rem 0.6rem', textAlign: 'left', whiteSpace: 'normal', overflowWrap: 'anywhere', flex: '0 1 auto', minWidth: 0, maxWidth: '100%' }}
                      title={option}
                    >{option}</button>
                  ))}
                </div>
              )}
              <div style={{ display: 'flex', gap: '0.4rem', alignItems: 'center', marginTop: '0.5rem' }}>
                <input
                  value={answer}
                  disabled={busy || locked}
                  onChange={(e) => setAnswer(e.target.value)}
                  onKeyDown={(e) => {
                    if (e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); if (answer.trim()) onAnswer(answer.trim(), true) }
                  }}
                  placeholder={t('runs.answer_placeholder') ?? 'Free-form answer…'}
                  aria-label={t('runs.answer_label') ?? 'Your answer'}
                  style={{ flex: 1, minWidth: 0, background: 'var(--tm-raised)', border: '1px solid var(--tm-border)', borderRadius: '4px', color: 'var(--tm-text)', fontSize: '0.8rem', padding: '0.3rem 0.5rem' }}
                />
                <button
                  disabled={busy || locked || !answer.trim()}
                  onClick={() => onAnswer(answer.trim(), true)}
                  style={{ background: 'var(--tm-teal)', border: 'none', borderRadius: '4px', color: '#fff', cursor: 'pointer', fontSize: '0.72rem', padding: '0.3rem 0.6rem' }}
                >{t('runs.send_answer') ?? 'Send'}</button>
                {busy && <span className="spinner" />}
              </div>
            </>
          )}
          {!isMandate && (
            <div style={{ display: 'flex', gap: '0.4rem', alignItems: 'center', marginTop: '0.4rem' }}>
              <button
                disabled={busy || locked}
                onClick={() => onAnswer('', false)}
                style={{ background: 'none', border: '1px solid var(--tm-border)', borderRadius: '4px', color: 'var(--tm-muted)', cursor: 'pointer', fontSize: '0.72rem', padding: '0.25rem 0.5rem' }}
              >{t('runs.cancel_question') ?? 'Cancel question'}</button>
            </div>
          )}
        </>
      }
      error={question.error ? (
        <div style={{ fontSize: '0.72rem', color: 'var(--tm-danger)', marginTop: '0.3rem' }}>
          {t('chat.question.error', { error: question.error }) ?? `Answer failed: ${question.error}`}
        </div>
      ) : undefined}
    />
  )
}

export default function Workspace({ project, defaultAgentId, defaultModel }: { project: string; defaultAgentId?: string; defaultModel?: string }) {
  const { locale, t } = useI18n()
  const [allAgents, setAllAgents] = useState<Agent[]>([])
  const [error, setError] = useState('')
  const [loading, setLoading] = useState(false)
  // Answering HITL questions needs an actor id. Kernels without /whoami (or
  // anonymous access) fall back to a stable label — the approval endpoint
  // overrides it with the authenticated principal when one exists.
  const [identity, setIdentity] = useState<Whoami | null>(null)
  useEffect(() => { void whoami().then(setIdentity).catch(() => setIdentity(null)) }, [])
  const humanActorID = identity?.subject && identity.subject !== 'anonymous' ? identity.subject : 'human-chat'
  // Server-side the chat is writer-level end to end (conversations POST,
  // messages POST, chats PUT/DELETE, uploads, run cancel/note/continue) and
  // HITL approvals are operator-level — lower roles get read-only affordances
  // instead of buttons that answer 403. Fail-closed while identity loads.
  const chatRole = identity?.role ?? ''
  const canWriteChat = identity !== null && ['writer', 'operator', 'admin'].includes(chatRole)
  const canOperatorChat = identity !== null && ['operator', 'admin'].includes(chatRole)

  // Chat state
  const [conversations, setConversations] = useState<Conversation[]>(() => loadConversations())
  const [activeConvId, setActiveConvId] = useState<string | null>(null)
  // Черновик сообщения — по диалогам (§4.1 C-07 «черновик не теряется при
  // переключении диалога», §5.3 «состояния не смешиваются»): переключение
  // не теряет текст и не «переносит» его в чужой разговор.
  const [drafts, setDrafts] = useState<Record<string, string>>({})
  const draftKey = activeConvId ?? '__new__'
  const inputValue = drafts[draftKey] ?? ''
  const setInputValue = (text: string) => setDrafts((prev) => ({ ...prev, [draftKey]: text }))
  const [showNewChat, setShowNewChat] = useState(false)
  const [newChatAgentId, setNewChatAgentId] = useState('')
  const [attachments, setAttachments] = useState<UploadedFile[]>([])
  const [uploading, setUploading] = useState(false)
  // Task chips in the chat header, keyed by conversation id. Absent entry =
  // chips stay hidden (kernel without GET /tasks, or nothing linked yet).
  const [convTasks, setConvTasks] = useState<Record<string, { id: string; task_id: string; run_id?: string; status: string; origin_message_id?: string }[]>>({})
  const refreshConvTasks = useCallback((cid: string) => {
    void workspaceApi.getConversationTasks(cid)
      .then((r) => setConvTasks((prev) => ({ ...prev, [cid]: r.tasks })))
      .catch(() => { /* chips stay hidden — projection endpoint unavailable */ })
  }, [])
  const fileInputRef = useRef<HTMLInputElement>(null)
  // The chat input grows with its content — up to a third of the screen —
  // then scrolls internally. The composer sits at the column's bottom edge,
  // so the extra height eats into the message pane: the field grows upward.
  const chatInputRef = useRef<HTMLTextAreaElement | null>(null)
  // Manual composer height (drag the splitter above the textarea): persisted
  // so a comfortable writing window survives reloads; null = auto-grow.
  const [inputHeight, setInputHeight] = useState<number | null>(() => {
    try {
      const stored = Number(localStorage.getItem('temporality_chat_input_height'))
      return Number.isFinite(stored) && stored >= 72 ? stored : null
    } catch {
      return null
    }
  })
  const resizeChatInput = useCallback(() => {
    const el = chatInputRef.current
    if (!el) return
    if (inputHeight !== null) {
      el.style.height = `${inputHeight}px`
      el.style.overflowY = 'auto'
      return
    }
    const cap = Math.floor(window.innerHeight / 3)
    el.style.height = 'auto'
    el.style.height = `${Math.min(el.scrollHeight, cap)}px`
    el.style.overflowY = el.scrollHeight > cap ? 'auto' : 'hidden'
  }, [inputHeight])
  useEffect(() => {
    resizeChatInput()
    window.addEventListener('resize', resizeChatInput)
    return () => window.removeEventListener('resize', resizeChatInput)
  }, [inputValue, resizeChatInput, inputHeight])
  // The splitter above the textarea: drag to set a fixed composer height,
  // double-click returns to auto-grow.
  const startInputResize = useCallback((e: React.MouseEvent) => {
    e.preventDefault()
    const el = chatInputRef.current
    const startY = e.clientY
    const startHeight = el?.getBoundingClientRect().height ?? 96
    const move = (ev: MouseEvent) => {
      const next = Math.min(Math.max(72, startHeight + (startY - ev.clientY)), Math.floor(window.innerHeight * 0.6))
      setInputHeight(next)
    }
    const up = () => {
      window.removeEventListener('mousemove', move)
      window.removeEventListener('mouseup', up)
      setInputHeight((current) => {
        try {
          if (current !== null) localStorage.setItem('temporality_chat_input_height', String(current))
          else localStorage.removeItem('temporality_chat_input_height')
        } catch { /* private mode */ }
        return current
      })
    }
    window.addEventListener('mousemove', move)
    window.addEventListener('mouseup', up)
  }, [])
  const resetInputHeight = useCallback(() => {
    setInputHeight(null)
    try { localStorage.removeItem('temporality_chat_input_height') } catch { /* private mode */ }
  }, [])
  // @-mentions of workspace entities (docs/chat-mentions.md): typing `@` opens
  // the registry menu above the composer and inserts a canonical `@kind:id`.
  // The kernel resolves the same reference from Telegram/Matrix messages too.
  const mention = useMentionMenu({
    value: inputValue,
    textareaRef: chatInputRef,
    project,
    setValue: (text, caret) => {
      setInputValue(text)
      requestAnimationFrame(() => chatInputRef.current?.setSelectionRange(caret, caret))
    },
  })
  // Auto-scroll stickiness: while the user reads near the bottom the chat
  // follows new content; once they scroll up into history it stops yanking
  // them down and counts unread messages on a floating jump button instead.
  const messagesRef = useRef<HTMLDivElement>(null)
  const stickRef = useRef(true)
  const jumpingRef = useRef(false)
  const lastConvIdRef = useRef<string | null>(null)
  const prevLenRef = useRef(0)
  const [atBottom, setAtBottom] = useState(true)
  const [unread, setUnread] = useState(0)
  // Share-answer menu on an assistant bubble: copy the text as Markdown or
  // copy the run's deep link for colleagues with access (docs/chat-mentions.md
  // is unrelated — this is plain sharing of one answer).
  const [shareMenu, setShareMenu] = useState<number | null>(null)
  const [shareFlash, setShareFlash] = useState<'md' | 'link' | null>(null)
  const shareFlashTimer = useRef<number | null>(null)
  // Правка своего сообщения на месте (как в десктопе): текст правится в баббле,
  // сохранение перезапускает разговор с этого шага. Ключ — id строки.
  const [editingId, setEditingId] = useState<string | null>(null)
  const [editingText, setEditingText] = useState('')
  const [savingEdit, setSavingEdit] = useState(false)
  // Inline preview for /workspace/... documents the answer points at: images
  // and text-like files open in the fullscreen viewer, the rest downloads.
  const [mediaViewer, setMediaViewer] = useState<MediaViewerPayload | null>(null)
  const closeMediaViewer = useCallback(() => {
    setMediaViewer((current) => {
      if (current?.kind === 'image') URL.revokeObjectURL(current.src)
      return null
    })
  }, [])
  const flashShare = (kind: 'md' | 'link') => {
    setShareMenu(null)
    setShareFlash(kind)
    if (shareFlashTimer.current !== null) window.clearTimeout(shareFlashTimer.current)
    shareFlashTimer.current = window.setTimeout(() => setShareFlash(null), 1600)
  }
  const streamRef = useRef<Map<string, EventSource>>(new Map())
  // Parallel-send guard (see sendMessage): settles atomically across renders,
  // unlike the `loading` state which two rapid Enters can both pass.
  const sendingRef = useRef(false)
  // Live token streams (ephemeral /runs/{id}/tokens SSE), one per conversation.
  const tokenStreamRef = useRef<Map<string, EventSource>>(new Map())
  const conversationMessageCursors = useRef(new Map<string, ConversationMessageCursor>())
  // Живые наблюдатели direct-ходов (ход без рана): SSE-стрим токенов на пару
  // conversation+human-message. Ключ — не скоуп вызова отправки, а ref-карта:
  // наблюдение переживает выход из sendCurrentMessage и переподключается
  // после F5 (старый код держал стрим локальной переменной и `loading` весь
  // ход — пустой балун, заблокированный композер, и никто не наблюдает
  // заглушку после перезагрузки страницы).
  const directTurnStreams = useRef<Map<string, EventSource>>(new Map())
  // Отозванные наблюдатели (правка сообщения срезает хвост беседы): полл
  // отозванного хода выходит молча — ни ответа, ни плашки «остановлен» на
  // чужой строке. Ключ тот же, что в directTurnStreams.
  const directTurnRevoked = useRef<Set<string>>(new Set())
  // Ref-зеркало conversations для эффектов с пустыми зависимостями (mount,
  // 30-сек интервал, wake-from-sleep heal): reconnect direct-ходов читает
  // СВЕЖИЙ список бесед, а не замыкание первого рендера.
  const conversationsRef = useRef<Conversation[]>(conversations)
  useEffect(() => { conversationsRef.current = conversations }, [conversations])

  const activeConv = conversations.find((c) => c.id === activeConvId) ?? null

  // Внешнее исполнение (§5.2): явная задача на выполнение на внешнем стенде —
  // тумблер включает тулы execution/моста для этого разговора; без него ход
  // работает только в родной песочнице и не провоцируется «выпросить стенд».
  const [externalExecution, setExternalExecution] = useState(false)
  useEffect(() => {
    let cancelled = false
    setExternalExecution(false)
    if (!activeConvId) return
    void workspaceApi.getConversation(activeConvId)
      .then((conv) => {
        if (!cancelled) setExternalExecution(Boolean((conv.metadata as { external_execution?: boolean } | undefined)?.external_execution))
      })
      .catch(() => {})
    return () => { cancelled = true }
  }, [activeConvId])
  const toggleExternalExecution = async () => {
    if (!activeConvId) return
    const next = !externalExecution
    setExternalExecution(next) // сервер подтвердит; откат при ошибке
    try {
      await workspaceApi.updateConversation(activeConvId, { external_execution: next })
    } catch {
      setExternalExecution(!next)
    }
  }

  // Тикер секунд («Модель формулирует ответ · N с» и ThinkingBlock ранов и
  // прямых ходов): интервал живёт, пока в активном чате есть живой
  // прямой ход или ход с тикающим рассуждением.
  const [directNowTick, setDirectNowTick] = useState(() => Date.now())
  const hasLiveDirectTurn = !!activeConv?.messages.some((m) => m.role === 'assistant' && m.status === 'running' && !m.runId)
  const hasTickingThinking = !!activeConv?.messages.some((m) => m.role === 'assistant' && m.status === 'running' && m.content === '' && m.reasoningAt !== undefined)
  useEffect(() => {
    if (!hasLiveDirectTurn && !hasTickingThinking) return
    const timer = window.setInterval(() => setDirectNowTick(Date.now()), 1000)
    return () => window.clearInterval(timer)
  }, [hasLiveDirectTurn, hasTickingThinking])

  // Ран, запущенный лидом посреди direct-хода (start_background_task), обязан
  // появиться сразу: пузырь рана и чипы задач монтируются из convTasks, а тот
  // обновлялся только при смене беседы — ран «не появлялся в интерфейсе» до
  // переключения вкладок или F5. Пока ход жив — поллим задачи беседы.
  useEffect(() => {
    if (!activeConvId || !hasLiveDirectTurn) return
    refreshConvTasks(activeConvId)
    const timer = window.setInterval(() => refreshConvTasks(activeConvId), 5000)
    return () => window.clearInterval(timer)
  }, [activeConvId, hasLiveDirectTurn, refreshConvTasks])

  useEffect(() => {
    if (!activeConvId || loading) return
    let cursor = conversationMessageCursors.current.get(activeConvId)
    if (!cursor) {
      cursor = { afterSequence: 0, parentSourceIDs: new Map() }
      conversationMessageCursors.current.set(activeConvId, cursor)
    }
    const messageCursor = cursor
    let alive = true
    let refreshing = false
    const refresh = async () => {
      if (refreshing || document.visibilityState !== 'visible') return
      refreshing = true
      try {
        const durable = await readConversationMessageUpdates(messageCursor, async (after, limit) => {
          const page = await workspaceApi.getConversationMessages(activeConvId, after, limit)
          // A cancelled effect must not advance the shared cursor and hide
          // unread messages from the next selection or send completion.
          if (!alive) throw new Error('Conversation polling stopped')
          return page
        })
        if (!alive || durable.length === 0) return
        setConversations(prev => prev.map(c => {
          if (c.id !== activeConvId) return c
          const messages = recoverDirectAnswers(c.messages, durable, messageCursor.parentSourceIDs)
          return messages === c.messages ? c : { ...c, messages }
        }))
        // Чужой ответ (другое устройство, пропущенный ход) мог нести запущенный
        // ран — задачи беседы (чипы + пузыри) догоняем сразу.
        refreshConvTasks(activeConvId)
      } catch { /* Keep the local transcript while the server is unavailable. */ }
      finally { refreshing = false }
    }
    void refresh()
    const timer = window.setInterval(() => { void refresh() }, 5000)
    document.addEventListener('visibilitychange', refresh)
    return () => {
      alive = false
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', refresh)
    }
  }, [activeConvId, loading, refreshConvTasks]) // eslint-disable-line react-hooks/exhaustive-deps

  // Наблюдение одного direct-хода: SSE-стрим токенов для картинки (ответ и
  // reasoning попадают в бабл СтРИМом) и durable-поллинг как терминатор.
  // Поллинг стартует СРАЗУ, а не по done стрима: мёртвый/тихий сокет
  // (фатальный 404, proxy-обрыв, проснувшийся ноутбук) больше не может
  // осиротить заглушку — стрим только быстрый визуальный путь, ответ всегда
  // приземляет поллинг (11 минут — с запасом за webTurnTimeout ядра).
  // Идемпотентность по ключу conversation:userMsgID: повторный вызов
  // (mount/интервал/heal) для уже наблюдаемого хода — no-op.
  const observeDirectTurn = (opts: {
    convId: string
    userMsgID: string
    placeholderID: string
    /** Нижняя граница durable-поллинга (sequence). Живая отправка знает её
     *  из ответа POST; переподключённый ход читает хвост беседы. */
    afterSeq?: number
    onAnswered?: () => void
    onGiveUp?: (reason: 'failed' | 'timeout' | 'cancelled') => void
  }) => {
    const key = `${opts.convId}:${opts.userMsgID}`
    if (directTurnStreams.current.has(key)) return
    const token = localStorage.getItem('temporality_token') ?? ''
    const tokenQuery = token ? `?token=${encodeURIComponent(token)}` : ''
    let es: EventSource | null = null
    try {
      es = new EventSource(`/kernel-api/v1/conversations/${encodeURIComponent(opts.convId)}/messages/${encodeURIComponent(opts.userMsgID)}/stream${tokenQuery}`)
    } catch { es = null }
    if (es) {
      directTurnStreams.current.set(key, es)
      // delta — аппендит, snapshot — заменяет накопленное целиком (снапшот
      // ядра — весь буфер разом; omitempty-поля читаем как '').
      const applyTokens = (text: string | undefined, reasoning: string | undefined, snapshot: boolean) => {
        setConversations((prev) => prev.map((c) => c.id !== opts.convId ? c : ({
          ...c,
          messages: c.messages.map((m) => m.id !== opts.placeholderID ? m : {
            ...m,
            content: snapshot ? (text ?? '') : m.content + (text ?? ''),
            reasoning: snapshot ? (reasoning ?? '') : (m.reasoning ?? '') + (reasoning ?? ''),
            reasoningAt: (reasoning ?? '') !== '' && m.reasoningAt === undefined ? Date.now() : m.reasoningAt,
            status: 'running',
          }),
        })))
      }
      es.addEventListener('delta', (event) => {
        try {
          const tokenEvent = JSON.parse((event as MessageEvent).data)
          applyTokens(
            typeof tokenEvent.text === 'string' ? tokenEvent.text : undefined,
            typeof tokenEvent.reasoning === 'string' ? tokenEvent.reasoning : undefined,
            false)
        } catch { /* durable-ответ остаётся авторитетным */ }
      })
      // label — thinking digest (суть размышлений одной фразой, механизм C):
      // живой заголовок прогресса; пустой не затирает предыдущий.
      es.addEventListener('label', (event) => {
        try {
          const tokenEvent = JSON.parse((event as MessageEvent).data)
          const label = typeof tokenEvent.label === 'string' ? tokenEvent.label : ''
          if (label === '') return
          setConversations((prev) => prev.map((c) => c.id !== opts.convId ? c : ({
            ...c,
            messages: c.messages.map((m) => m.id !== opts.placeholderID ? m : { ...m, thinkingLabel: label }),
          })))
        } catch { /* durable-ответ остаётся авторитетным */ }
      })
      es.addEventListener('snapshot', (event) => {
        try {
          const tokenEvent = JSON.parse((event as MessageEvent).data)
          applyTokens(
            typeof tokenEvent.text === 'string' ? tokenEvent.text : '',
            typeof tokenEvent.reasoning === 'string' ? tokenEvent.reasoning : '',
            true)
        } catch { /* durable-ответ остаётся авторитетным */ }
      })
      // done: ход завершился — гасим стрим (иначе EventSource вечно
      // переподключается к закрытому ключу). Терминатор — поллинг ниже.
      es.addEventListener('done', () => { es?.close() })
      // Фатальное закрытие стрима (404/410 → CLOSED) больше не осиротивает
      // заглушку: поллинг живёт своим сроком; транзиентные обрывы
      // (readyState CONNECTING) EventSource переподключает сам.
    }
    const exitQuietly = () => {
      directTurnRevoked.current.delete(key)
      // Чистим только СВОЙ стрим: по ключу уже мог встать наблюдатель нового
      // хода (reedit того же сообщения).
      if (directTurnStreams.current.get(key) === es) directTurnStreams.current.delete(key)
      es?.close()
    }
    void (async () => {
      let floor = opts.afterSeq
      if (floor === undefined) {
        try {
          const conversation = await workspaceApi.getConversation(opts.convId)
          floor = Math.max(0, (conversation.last_message_sequence ?? 0) - 10)
        } catch { floor = 0 }
      }
      const deadline = Date.now() + 11 * 60_000
      let reason: 'failed' | 'timeout' | 'cancelled' = 'timeout'
      let passes = 0
      poll: while (Date.now() < deadline) {
        try {
          const page = await workspaceApi.getConversationMessages(opts.convId, floor, 50)
          // Отозванный во время запроса ход: чистим только свой стрим и
          // уходим молча — ни ответа, ни плашки «остановлен» на чужой строке.
          if (directTurnRevoked.current.has(key)) { exitQuietly(); return }
          const found = page.messages.find((m) => m.parent_message_id === opts.userMsgID && m.sender_type === 'agent')
          if (found) {
            const body = found.content
            const text = typeof body === 'string' ? body : body?.text ?? ''
            if (text.trim()) {
              const responseMsg: ChatMessage = {
                id: found.id, role: 'assistant', content: text,
                timestamp: new Date(found.created_at ?? Date.now()), status: 'completed',
              }
              // Хирургическая замена заглушки (никогда не вся беседа: при
              // параллельной отправке снапшот-замена стирает чужие сообщения).
              setConversations((prev) => prev.map((c) => {
                if (c.id !== opts.convId) return c
                const at = c.messages.findIndex((m) => m.id === opts.placeholderID)
                if (c.messages.some((m) => m.id === found.id)) {
                  // 5-сек durable-полл (recoverDirectAnswers) приземлил ответ
                  // раньше: осталась только убрать осиротевшую заглушку.
                  return at < 0 ? c : { ...c, messages: c.messages.filter((m) => m.id !== opts.placeholderID) }
                }
                const messages = [...c.messages]
                if (at >= 0) messages[at] = responseMsg
                else {
                  // Заглушки уже нет (полечена где-то ещё) — вставляем ответ
                  // после родительского сообщения, чтобы он остался на месте
                  // своего хода.
                  const parentIdx = c.messages.findIndex((m) => m.role === 'user' && m.id === opts.userMsgID)
                  messages.splice(parentIdx >= 0 ? parentIdx + 1 : messages.length, 0, responseMsg)
                }
                return { ...c, messages }
              }))
              opts.onAnswered?.()
              // Ответ мог включать запущенные лидом раны (start_background_task):
              // чипы задач и пузыри ранов догоняем сразу, без смены беседы.
              refreshConvTasks(opts.convId)
              if (directTurnStreams.current.get(key) === es) directTurnStreams.current.delete(key)
              es?.close()
              return
            }
          }
          // Терминальный провал строки хода: recovery его не передёрнет —
          // ждать дальше бессмысленно.
          const human = page.messages.find((m) => m.id === opts.userMsgID)
          if (human && (human.status === 'failed' || human.status === 'cancelled')) {
            // Отмена пользователем (§13.1) — отдельная причина: плакат
            // говорит «остановлен вами», а не «упал на сервере».
            reason = human.status === 'cancelled' ? 'cancelled' : 'failed'
            break poll
          }
        } catch { /* сеть моргнула — продолжаем поллить */ }
        passes += 1
        await new Promise((r) => setTimeout(r, passes < 5 ? 500 : 2000))
        // Отозванный во время сна ход — тот же тихий выход.
        if (directTurnRevoked.current.has(key)) { exitQuietly(); return }
      }
      // Ответ не приземлился за 11 минут (или ход failed): убираем вечный
      // спиннер — заглушку. Живой ход через onGiveUp ставит плашку на
      // сообщение пользователя; переподключённый ход просто убирает мусор.
      setConversations((prev) => prev.map((c) => c.id !== opts.convId ? c : ({
        ...c, messages: c.messages.filter((m) => m.id !== opts.placeholderID),
      })))
      opts.onGiveUp?.(reason)
      if (directTurnStreams.current.get(key) === es) directTurnStreams.current.delete(key)
      es?.close()
    })()
  }

  // Переподключение direct-ходов из свежего состояния (mount, 30-сек интервал,
  // wake-from-sleep heal): для каждой заглушки (assistant, running, без runId)
  // наблюдатель уже есть? — map-guard внутри observeDirectTurn решает.
  // Побочный эффект: зомби-заглушки прошлых сессий (крутившийся веками спиннер
  // в localStorage) получают своего наблюдателя и через поллинг либо
  // приземляют доживший ответ, либо снимаются по таймауту.
  const reconnectDirectTurns = () => {
    // Мёртвые наблюдатели (фатальный 404, обрыв) чистим, чтобы map-guard
    // разрешил переподключение; их поллинг завершает свой ход сам.
    for (const [key, es] of directTurnStreams.current) {
      if (es.readyState === EventSource.CLOSED) directTurnStreams.current.delete(key)
    }
    for (const conv of conversationsRef.current) {
      for (let i = 0; i < conv.messages.length; i++) {
        const msg = conv.messages[i]
        if (msg.role !== 'assistant' || msg.status !== 'running' || msg.runId || !msg.id) continue
        let userMsgID: string | undefined
        for (let j = i - 1; j >= 0; j--) {
          if (conv.messages[j].role === 'user') { userMsgID = conv.messages[j].id; break }
        }
        if (!userMsgID) continue
        observeDirectTurn({ convId: conv.id, userMsgID, placeholderID: msg.id })
      }
    }
  }

  // Header task chips follow the open conversation; each conversation keeps
  // its own cached list so switching back doesn't flash empty.
  useEffect(() => { if (activeConv?.id) refreshConvTasks(activeConv.id) }, [activeConv?.id, refreshConvTasks]) // eslint-disable-line react-hooks/exhaustive-deps

  // Heal orphaned runs: a tab switched away mid-dispatch (or mid-send) lets
  // the createTask/startRun response land on the unmounted component — the
  // run exists (runs list, linked conversation task) while the restored copy
  // shows the frozen «dispatching» card and no bubble. The durable links are
  // the source of truth: mount the running runs the transcript is missing and
  // clear the dispatch cards already turned into a run (a second click would
  // start a duplicate).
  useEffect(() => {
    const conv = activeConv
    if (!conv) return
    const tasks = convTasks[conv.id]
    if (!tasks || tasks.length === 0) return
    const { mount } = planConversationHeal(conv.messages, tasks)
    if (mount.length === 0) return
    setConversations((prev) => prev.map((c) => {
      if (c.id !== conv.id) return c
      let messages = c.messages
      for (const entry of mount) {
        if (messages.some((m) => m.runId === entry.runId)) continue
        const runMsg: ChatMessage = { id: randomUUID(), role: 'assistant', content: '', timestamp: new Date(), status: 'running', runId: entry.runId, streamLines: [{ text: `${t('chat.run_started') ?? 'Run started'} · ${t('chat.streaming') ?? 'streaming…'}` }] }
        const at = entry.afterMessageId ? messages.findIndex((m) => m.id === entry.afterMessageId) : -1
        messages = [...messages]
        messages.splice(at >= 0 ? at + 1 : messages.length, 0, runMsg)
      }
      return { ...c, messages }
    }))
    for (const entry of mount) {
      if (!streamRef.current.has(conv.id)) streamRun(entry.runId, conv.id, { tail: true })
    }
  }, [activeConv, convTasks]) // eslint-disable-line react-hooks/exhaustive-deps

  // Live runs BY TASK (any start source: this chat, a trigger, a channel
  // intake, a delegation, a continuation): the chat list badge must not
  // depend on this tab having started the run or on a restored transcript's
  // stale statuses. The journal's run.started (it carries task_id — delegates
  // and continuations inherit the parent task's) minus the terminal events is
  // the authoritative liveness map — the same pair of queries the Runs page
  // uses. Refreshed on mount and every 30s while the tab is visible; a journal
  // outage degrades to the local message statuses.
  const [liveTaskRuns, setLiveTaskRuns] = useState<Set<string>>(new Set())
  useEffect(() => {
    if (!project) return
    let alive = true
    let busy = false
    const load = async () => {
      if (document.visibilityState !== 'visible' || busy) return
      busy = true
      try {
        // One typed query covers starts and terminals (the four parallel scans
        // of the old version taxed the journal every 30 s from every open tab).
        const page = await observationApi.events(project, undefined, undefined, undefined, { types: ['run.started', 'run.completed', 'run.failed', 'run.cancelled'], limit: 500, order: 'desc' })
        const events = page.events ?? []
        const ended = new Set<string>()
        for (const e of events) {
          if (e.type !== 'run.started') ended.add(e.context?.run ?? '')
        }
        const live = new Set<string>()
        // «Plausibly alive» cap: a run.started with no terminal event is live
        // only within a day of its start. A leaked detached run (crashed
        // workflow, lost terminal) used to pin the chat-list spinner forever —
        // every refresh kept resurrecting it. Real runs the badge is for
        // finish within hours; the kernel reconciles the zombies on its own.
        const liveCutoff = Date.now() - 24 * 60 * 60 * 1000
        for (const e of events) {
          if (e.type !== 'run.started') continue
          const run = e.context?.run ?? ''
          const task = typeof e.data?.task_id === 'string' ? e.data.task_id : ''
          if (run && task && !ended.has(run) && Date.parse(e.occurred_at) > liveCutoff) live.add(task)
        }
        if (alive) setLiveTaskRuns((prev) => prev.size === live.size && [...live].every((id) => prev.has(id)) ? prev : live)
      } catch { /* journal unreachable — keep the last map */ } finally { busy = false }
    }
    void load()
    const timer = window.setInterval(() => { void load() }, 30000)
    return () => { alive = false; window.clearInterval(timer) }
  }, [project])

  // The live step line (what-is-it-doing-right-now) rides the shared token
  // metrics hook — the same source the runs-page trace uses: elapsed tokens,
  // rate, liveness (alive/stalled/reconnecting) and the pending tool's args
  // tail. Only the active conversation's running run is watched: the user can
  // only look at one chat at a time.
  // The LAST running message, not the first: a conversation that survived a
  // dead run (crashed provider, forced stop) keeps the stale bubble's status
  // 'running' forever — the first-match lookup would point the token channel
  // at that dead run while the fresh run streams in the newer bubble.
  const activeRunningMessages = activeConv?.messages.filter((m) => m.status === 'running' && m.runId) ?? []
  const activeRunningRunId = activeRunningMessages.length > 0 ? activeRunningMessages[activeRunningMessages.length - 1].runId : undefined
  const activeRunningQueued = activeRunningMessages.length > 0 ? Boolean(activeRunningMessages[activeRunningMessages.length - 1].queued) : false
  const tokenMetrics = useRunTokenMetrics(activeRunningRunId ?? '', !!activeRunningRunId)

  // Pending attachments belong to the active conversation — never leak them
  // into another chat when the user switches.
  useEffect(() => { setAttachments([]) }, [activeConvId])

  // Anti-stuck composer safety net: every send path settles `loading` in its
  // finally and the API layer times out at 60s, but ANY unforeseen leak
  // leaves the spinner spinning forever and quietly no-ops every later send
  // (the guard above) until a page reload — the reported «крутилка крутится,
  // ничего не начинается». A hard deadline just past the API timeout flips it
  // back; the visible error tells the user the send died instead of leaving
  // them guessing.
  useEffect(() => {
    if (!loading) return
    const timer = window.setTimeout(() => {
      setLoading(false)
      sendingRef.current = false
      setError(t('chat.send_stuck') ?? 'The send did not complete (network error?) — try again')
    }, 70000)
    return () => window.clearTimeout(timer)
  }, [loading, t])

  const onFilesPicked = async (e: React.ChangeEvent<HTMLInputElement>) => {
    const files = Array.from(e.target.files ?? [])
    e.target.value = '' // allow picking the same file twice
    if (!files.length) return
    setUploading(true)
    setError('')
    try {
      // Parallel with partial success: one bad file in the batch must not
      // discard the rest — attach what landed, name what failed.
      const results = await Promise.allSettled(files.map((f) => workspaceApi.uploadFile(project, f)))
      const uploaded: UploadedFile[] = []
      const failed: string[] = []
      results.forEach((result, i) => {
        if (result.status === 'fulfilled') uploaded.push(result.value)
        else failed.push(files[i]?.name ?? String(i))
      })
      if (uploaded.length) setAttachments((prev) => [...prev, ...uploaded])
      if (failed.length) setError(t('chat.upload_failed_batch', { files: failed.join(', ') }) ?? `Failed to upload: ${failed.join(', ')}`)
    } finally {
      setUploading(false)
    }
  }

  // Assistant messages reference agent-produced files by /workspace/... path;
  // clicking such a link previews it inline when the browser can show it
  // (image/text-like) and downloads the rest.
  // Stable identity (useCallback): it rides into memoized Markdown as onFile —
  // an inline arrow would remount the memo on every render and re-parse every
  // bubble's markdown.
  const onFileLink = useCallback(async (path: string) => {
    if (isWorkspaceDirectoryPath(path)) {
      window.location.assign(storageBrowseUrl(project, path))
      return
    }
    try {
      const preview = await loadWorkspaceFilePreview(project, path)
      if (preview) {
        setMediaViewer((current) => {
          if (current?.kind === 'image') URL.revokeObjectURL(current.src)
          return preview
        })
        return
      }
      await workspaceApi.downloadFile(project, path)
    } catch (f) {
      setError(t('chat.download_failed') ?? 'Failed to download file')
      console.error(f)
    }
  }, [project, t])

  useEffect(() => { saveConversations(conversations) }, [conversations])

  // Server-side chat sync (docs/resilience-and-scale.md §4): the durable
  // copy lives in the workspace DB — localStorage stays as the offline
  // cache, but a browser wipe (or a second device) restores from here.
  // Push is debounced: conversations change on every streamed token batch.
  const chatSyncTimer = useRef<number | null>(null)
  const chatSyncSnapshots = useRef(new Map(conversations.map(c => [c.id, c])))
  useEffect(() => {
    if (!project || conversations.length === 0) return
    if (chatSyncTimer.current) window.clearTimeout(chatSyncTimer.current)
    chatSyncTimer.current = window.setTimeout(() => {
      for (const c of conversations) {
        const previous = chatSyncSnapshots.current.get(c.id)
        if (!previous && c.syncedFromServer) {
          chatSyncSnapshots.current.set(c.id, c)
          continue
        }
        // Changing one chat must not publish stale copies of every other chat
        // loaded by this tab. Restoring metadata alone is not a transcript edit.
        if (previous && previous.messages === c.messages && previous.title === c.title
          && previous.agentId === c.agentId && previous.taskId === c.taskId
          && previous.projectId === c.projectId) continue
        // Each chat pushes its OWN project, never the selector: this loop
        // walks every stored conversation across projects, and keying the
        // payload to the selected project re-attributed them all on every
        // switch (the restore of the old project then pruned them locally —
        // chats «moved» to the last opened project). A server-confirmed chat
        // without a captured project (pre-field legacy) waits for its
        // restore instead of guessing; a local-only one takes the current
        // project as the best available attribution.
        const projectId = c.projectId ?? (c.syncedFromServer ? '' : project)
        if (!projectId) continue
        // Осиротевшая заглушка direct-хода (assistant, status running, без
        // runId) — мусор от упавшей отправки старого кода: пушить её нельзя,
        // каждый пуш снова взводил вечный спиннер после восстановления.
        // Живая заглушка пересоздаётся стримом, durable-ответ приходит
        // уже со статусом completed — фильтр живым ходам не мешает.
        const pushable = c.messages.filter((m) => !(m.role === 'assistant' && m.status === 'running' && !m.runId))
        const transcript = pushable.map((m) => ({
          id: m.id, role: m.role, content: m.content, at: m.timestamp,
          addenda: m.addenda ?? [], attachments: m.attachments ?? [],
          // Live-run identity: without these a restored transcript (another
          // device, wiped browser) cannot reconnect the stream or light the
          // chat-list badge — the run id is the join key, the status carries
          // «was still executing when this copy was pushed».
          runId: m.runId, status: m.status,
        }))
        chatSyncSnapshots.current.set(c.id, c)
        workspaceApi.putServerChat(c.id, {
          project_id: projectId, agent_id: c.agentId ?? '', task_id: c.taskId ?? '',
          title: c.title || 'Untitled', transcript,
        }).catch(() => {
          if (chatSyncSnapshots.current.get(c.id) === c) chatSyncSnapshots.current.delete(c.id)
        })
      }
    }, 2000)
    return () => { if (chatSyncTimer.current) window.clearTimeout(chatSyncTimer.current) }
  }, [conversations, project])

  // Restore on mount: the server listing is SCOPED to the caller's own
  // chats (ownership, migration 0025). Server chats missing locally (other
  // device, wiped browser) are appended; locally newer copies win (by
  // message count). Chats previously synced but ABSENT from this response
  // (foreign copies leaked by the old shared wall, or deleted on another
  // device) are pruned — the syncedFromServer flag marks exactly the chats
  // the server once confirmed as ours, so unsynced local work is untouched.
  useEffect(() => {
    if (!project) return
    let alive = true
    workspaceApi.listServerChats(project).then((page) => {
      if (!alive) return
      const serverIds = new Set((page.chats ?? []).map((chat) => chat.id))
      setConversations((prev) => {
        const known = new Map(prev.map((c) => [c.id, c]))
        const next = prev.filter((c) => !c.syncedFromServer || serverIds.has(c.id))
        for (const chat of page.chats ?? []) {
          if (known.has(chat.id)) {
            // The server just confirmed this row as ours — mark it so a
            // future absence prunes it (foreign copies never get the mark),
            // and capture its project: the listing is project-scoped, so
            // this is the authoritative attribution a legacy local copy
            // (created before conversations carried a project) lacks.
            const local = known.get(chat.id)
            if (local && (!local.syncedFromServer || local.projectId !== chat.project_id)) {
              const idx = next.indexOf(local)
              if (idx >= 0) next[idx] = { ...local, syncedFromServer: true, projectId: chat.project_id || local.projectId }
            }
            continue // local copy wins: it may be newer
          }
          // Older kernels marshaled Chat without json tags ("Transcript") —
          // such rows carry no readable transcript; skip instead of crashing.
          if (!Array.isArray(chat.transcript)) continue
          const messages = (chat.transcript as any[]).map((m) => ({
            id: typeof m.id === 'string' ? m.id : undefined,
            role: m.role, content: m.content ?? '', timestamp: new Date(m.at ?? chat.updated_at),
            addenda: m.addenda ?? [], attachments: m.attachments ?? [],
            runId: typeof m.runId === 'string' && m.runId ? m.runId : undefined,
            status: typeof m.status === 'string' ? m.status : undefined,
          })).flatMap((m) => {
            // Осиротевшая заглушка direct-хода (running без runId): хилеры
            // требуют runId, заглушка навсегда крутила спиннер чата в списке.
            // Видимый текст сохраняем как failed (рендерится обычным
            // сообщением — плашки и кнопки завязаны на runId), пустую
            // заглушку выбрасываем целиком.
            if (m.role === 'assistant' && m.status === 'running' && !m.runId) {
              return m.content.trim() ? [{ ...m, status: 'failed' }] : []
            }
            return [m]
          })
          if (messages.length === 0) continue
          next.push({
            id: chat.id, title: chat.title || 'Chat', messages,
            agentId: chat.agent_id ?? '', taskId: chat.task_id ?? '', createdAt: new Date(chat.updated_at),
            projectId: chat.project_id || project,
            syncedFromServer: true,
          })
        }
        return next
      })
    }).catch(() => { /* server chats are a durability feature, not a dependency */ })
    return () => { alive = false }
  }, [project])
  useEffect(() => () => {
    streamRef.current.forEach((es) => es.close()); streamRef.current.clear()
    tokenStreamRef.current.forEach((es) => es.close()); tokenStreamRef.current.clear()
    directTurnStreams.current.forEach((es) => es.close()); directTurnStreams.current.clear()
  }, [])

  // Reconnect SSE streams for in-progress messages on mount (e.g. after
  // navigating away and back to the Workspace tab). tail=1: resume from the
  // journal tail instead of replaying the run's whole history — returning to
  // a long-running chat must show the live state, not storm through dozens of
  // already-seen steps. Also poll for stale running messages as a safety net.
  useEffect(() => {
    // Direct-ходы переподключаются из ref-зеркала (см. reconnectDirectTurns):
    // после F5 заглушка выживает в localStorage, но наблюдать её было некому.
    reconnectDirectTurns()
    for (const conv of conversations) {
      for (const msg of conv.messages) {
        if (msg.status === 'running' && msg.runId && !streamRef.current.has(conv.id)) {
          streamRun(msg.runId, conv.id, { tail: true })
        }
      }
    }
    // Poll for stale running messages every 30s
    const timer = window.setInterval(() => {
      reconnectDirectTurns()
      setConversations((prev) => {
        for (const conv of prev) {
          for (const msg of conv.messages) {
            if (msg.status === 'running' && msg.runId && !streamRef.current.has(conv.id)) {
              void fetchFinalAnswer(msg.runId, conv.id)
            }
          }
        }
        return prev
      })
    }, 30000)
    return () => window.clearInterval(timer)
  }, []) // eslint-disable-line react-hooks/exhaustive-deps

  // Wake-from-sleep heal (docs/resilience-and-scale.md): a laptop that slept
  // mid-run wakes with dead SSE sockets that STILL sit in streamRef — the
  // plain mount-reconnect sees has(conv.id) and skips, the run ended hours
  // ago, and the bubble stays «running» next to stale retry lines forever.
  // On every return to visibility, rebuild the streams for running messages
  // (tail=1 re-attaches cheaply; a finished run's server closes right after
  // the replay and fetchFinalAnswer lands the terminal status) and re-run the
  // terminal check.
  useEffect(() => {
    const heal = () => {
      if (document.visibilityState !== 'visible') return
      reconnectDirectTurns()
      for (const conv of conversations) {
        for (const msg of conv.messages) {
          if (msg.status === 'running' && msg.runId) {
            // Re-subscribe from the tail: a finished run's server closes right
            // after the replay and fetchFinalAnswer lands the terminal
            // status; an actually-live run just continues streaming.
            const old = streamRef.current.get(conv.id)
            if (old) { old.close(); streamRef.current.delete(conv.id) }
            streamRun(msg.runId, conv.id, { tail: true })
            void fetchFinalAnswer(msg.runId, conv.id)
          }
        }
      }
    }
    document.addEventListener('visibilitychange', heal)
    return () => document.removeEventListener('visibilitychange', heal)
  }, [conversations]) // heal uses the fresh conversation list on every change

  const loadAllAgents = useCallback(async () => {
    try {
      const data = await workspaceApi.listAllAgents()
      setAllAgents(data.agents ?? [])
    } catch { /* ignore */ }
  }, [])

  useEffect(() => { void loadAllAgents() }, [loadAllAgents])

  // "At bottom" with a tolerance: minor sub-pixel drift or a shrinking
  // last message must not count as reading history.
  const BOTTOM_TOLERANCE = 80

  const onMessagesScroll = () => {
    const el = messagesRef.current
    if (!el) return
    const nearBottom = el.scrollHeight - el.scrollTop - el.clientHeight < BOTTOM_TOLERANCE
    if (jumpingRef.current) {
      // Programmatic smooth jump: ignore intermediate frames, settle once arrived.
      if (nearBottom) {
        jumpingRef.current = false
        stickRef.current = true
        setAtBottom(true)
        setUnread(0)
      }
      return
    }
    if (nearBottom === stickRef.current) return
    stickRef.current = nearBottom
    setAtBottom(nearBottom)
    if (nearBottom) setUnread(0)
  }

  const jumpToBottom = () => {
    const el = messagesRef.current
    if (!el) return
    jumpingRef.current = true
    stickRef.current = true
    el.scrollTo({ top: el.scrollHeight, behavior: 'smooth' })
    // Safety net: user interaction cancels the smooth animation and no
    // settling scroll event may arrive — never stay in jumping mode forever.
    window.setTimeout(() => { jumpingRef.current = false }, 800)
  }

  // Follow new content only while stuck to the bottom; otherwise count
  // unread messages and let the jump button bring the user back.
  useEffect(() => {
    const convId = activeConv?.id ?? null
    const msgs = activeConv?.messages ?? []
    const switched = lastConvIdRef.current !== convId
    lastConvIdRef.current = convId
    const prevLen = prevLenRef.current
    prevLenRef.current = msgs.length
    if (switched) {
      stickRef.current = true
      setAtBottom(true)
      setUnread(0)
      const el = messagesRef.current
      if (el) el.scrollTop = el.scrollHeight
      return
    }
    if (stickRef.current) {
      const el = messagesRef.current
      if (el) el.scrollTop = el.scrollHeight
      return
    }
    const grew = msgs.length - prevLen
    if (grew > 0) setUnread((u) => u + grew)
  }, [activeConv?.messages, activeConv?.id]) // eslint-disable-line react-hooks/exhaustive-deps

  const agentName = (id: string) => allAgents.find((a) => a.id === id)?.name ?? (t('chat.default_agent') ?? 'Default')

  // Live step line for the running turn of the active chat — the compact-trace
  // counterpart of the runs-page liveModelParts: elapsed, tool+args tail,
  // token rate and liveness (alive/stalled/reconnecting). Ticks once a second
  // so the elapsed part breathes while a thinking model is silent.
  const [nowTick, setNowTick] = useState(0)
  useEffect(() => {
    if (!activeRunningRunId) return
    const timer = window.setInterval(() => setNowTick((v) => v + 1), 1000)
    return () => window.clearInterval(timer)
  }, [activeRunningRunId])
  const liveStepParts = (() => {
    if (!tokenMetrics) return ['…']
    // A queued run has no token channel to watch — the queue line already
    // said everything; channel liveness would only add noise.
    if (activeRunningQueued) return []
    const parts: string[] = []
    if (!tokenMetrics.connected) {
      parts.push(tokenMetrics.reconnects > 0
        ? t('runs.live.sse_reconnecting', { count: String(tokenMetrics.reconnects) })
        : t('runs.live.sse_down'))
      return parts
    }
    if (tokenMetrics.tool) parts.push(`⚙ ${tokenMetrics.tool}`)
    if (tokenMetrics.approxTokens > 0) parts.push(`~${tokenMetrics.approxTokens} tok`)
    if (tokenMetrics.tps > 0) parts.push(`${tokenMetrics.tps} tok/s`)
    const stalled = tokenMetrics.lastChunkAgoMs > 15_000
    if (tokenMetrics.streaming) {
      parts.push(stalled
        ? t('runs.live.stalled', { seconds: String(Math.floor(tokenMetrics.lastChunkAgoMs / 1000)) })
        : t('runs.live.alive'))
    } else if (tokenMetrics.approxTokens === 0) {
      parts.push(t('runs.live.waiting_first_token'))
    }
    return parts
  })()
  void nowTick

  // Client-side filter for the conversation list sidebar. A chat lives in
  // the project it was created in (its server copy is listed per project
  // too) — a chat without a captured project (legacy, not yet restored)
  // stays visible everywhere rather than vanishing until attribution lands.
  const [convFilter, setConvFilter] = useState('')
  const visibleConversations = sortConversationsByActivity(
    conversations.filter((conv) => (!conv.projectId || conv.projectId === project)
      && matchesFilter(convFilter, conv.title, conv.agentId ? agentName(conv.agentId) : ''))
  )

  const createConversation = () => {
    const conv: Conversation = {
      id: randomUUID(),
      title: t('new.conversation') ?? 'New conversation',
      messages: [],
      agentId: newChatAgentId,
      taskId: '',
      createdAt: new Date(),
      projectId: project,
    }
    setConversations((prev) => [conv, ...prev])
    setActiveConvId(conv.id)
    setShowNewChat(false)
    setNewChatAgentId('')
  }

  const deleteConversation = async (id: string) => {
    const es = streamRef.current.get(id)
    if (es) { es.close(); streamRef.current.delete(id) }
    const tes = tokenStreamRef.current.get(id)
    if (tes) { tes.close(); tokenStreamRef.current.delete(id) }
    setConversations((prev) => prev.filter((c) => c.id !== id))
    if (activeConvId === id) setActiveConvId(null)
    // The server copy must go too: chats sync to the server (putServerChat)
    // and the mount restore appends server chats missing locally — a local-
    // only delete resurrected the chat on the next reload.
    try {
      await workspaceApi.deleteServerChat(id)
    } catch (failure) {
      setError(t('chat.delete_failed') ?? 'The chat was removed locally, but the server copy could not be deleted — it may reappear after reload')
      console.error(failure)
    }
  }

  const branchConversation = (convId: string, messageIndex: number) => {
    const conv = conversations.find((c) => c.id === convId)
    if (!conv) return
    // Create a new conversation with messages up to (and including) the clicked message
    const branchMessages = conv.messages.slice(0, messageIndex + 1)
    const branch: Conversation = {
      id: randomUUID(),
      title: conv.title + ' (branch)',
      messages: branchMessages,
      agentId: conv.agentId,
      taskId: '',
      createdAt: new Date(),
      projectId: conv.projectId ?? project,
    }
    setConversations((prev) => [branch, ...prev])
    setActiveConvId(branch.id)
  }

  const updateMsg = (convId: string, runId: string, patch: Partial<ChatMessage>) => {
    setConversations((prev) => prev.map((c) => {
      if (c.id !== convId) return c
      return { ...c, messages: c.messages.map((m) => m.runId === runId ? { ...m, ...patch } : m) }
    }))
  }

  const streamRun = (runId: string, convId: string, opts?: { tail?: boolean }) => {
    const token = localStorage.getItem('temporality_token') ?? ''
    // Общий контракт восстановления (@temporality/ui-core): курсор последней
    // доставленной позиции + честная фиксация пропуска tail-окна (S-04/S-10).
    const recovery = new StreamRecovery({
      after: runStreamCursors.get(runId) ?? null,
      onEventsLost: (lost) => pushLine(t('chat.stream.events_lost', { at: lost.before.occurredAt })),
    })
    // tail=1 asks the kernel to skip the journal backlog and replay only the
    // recent past + live events: reconnecting to a long in-flight run must not
    // storm the chat with hundreds of stale updates before catching up.
    // Известная позиция важнее хвоста: ?after= отдаёт ровно пропущенные
    // события (workspace.StreamCursor), а tail-окно может их перепрыгнуть.
    const streamParams = new URLSearchParams()
    if (token) streamParams.set('token', token)
    const resumeFrom = recovery.resumeParam()
    if (resumeFrom) streamParams.set('after', resumeFrom)
    else if (opts?.tail) streamParams.set('tail', '1')
    const streamQS = streamParams.toString()
    const es = new EventSource(`/kernel-api/v1/workspace/runs/${encodeURIComponent(runId)}/stream${streamQS ? `?${streamQS}` : ''}`)
    streamRef.current.set(convId, es)
    const lines: ChatStreamLine[] = []

    // Coalesce stream-line updates: a reconnect burst (or a busy delegation)
    // lands dozens of events at once, and one setState per event turns the
    // replay into a render storm. Flush at most once per short interval.
    let linesTimer: number | undefined
    const stopLinesTimer = () => {
      if (linesTimer !== undefined) { window.clearTimeout(linesTimer); linesTimer = undefined }
    }
    const flushLines = () => {
      linesTimer = undefined
      updateMsg(convId, runId, { streamLines: [...lines] })
    }
    const pushLine = (line: string | ChatStreamLine) => {
      lines.push(typeof line === 'string' ? { text: line } : line)
      // Catch-up replays dozens of lines in one burst; 120ms would flush a
      // full-tree render 8×/s for history that is not live news. 400ms keeps
      // the feed filling without strobing the whole chat; finishCatchUp
      // flushes the remainder once.
      if (linesTimer === undefined) linesTimer = window.setTimeout(flushLines, catchingUp ? 400 : 120)
    }

    // Compact-trace bookkeeping: per-turn stats (thinking measured from the
    // live reasoning→text delta gap), the run's start time for +elapsed
    // prefixes, and each turn's text fragment — flushed as an intermediate-
    // answer line only when the turn turns out to have tools after it.
    const runStartAt: { at?: number } = {}
    // Routes already shown in this run's activity feed: a repeat is not news
    // (the run pins its provider), only a change is.
    const shownRoutes: string[] = []
    const turnStats: Record<number, { reasoningAt?: number; textAt?: number }> = {}
    const fragments: Record<number, string> = {}
    const elapsedFor = (outer: any): number | undefined => {
      const at = Date.parse(outer?.occurred_at ?? '')
      if (!runStartAt.at || Number.isNaN(at)) return undefined
      return Math.max(0, (at - runStartAt.at) / 1000)
    }

    // Live token stream (ephemeral SSE, never journaled): preview the model's
    // answer and reasoning while it is being generated. The journal's
    // model.text_delta / model.reasoning events remain the authoritative
    // per-turn text and replace the live preview once the turn completes.
    const closeTokenStream = () => {
      stopLiveFlush() // a pending preview flush must not land after the streams closed
      const tes = tokenStreamRef.current.get(convId)
      if (tes) { tes.close(); tokenStreamRef.current.delete(convId) }
    }
    const tes = new EventSource(`/kernel-api/v1/workspace/runs/${encodeURIComponent(runId)}/tokens${token ? `?token=${token}` : ''}`)
    tokenStreamRef.current.set(convId, tes)
    let liveTurn = -1
    let liveText = ''
    let liveReasoning = ''
    let liveTool = ''
    // Когда началось рассуждение текущего сегмента — для счётчика секунд
    // ThinkingBlock (сбрасывается со сменой хода, как сам сегмент).
    let liveReasoningAt: number | undefined
    // Fragment of the last finished turn. It stays on screen while the next
    // turn runs its tools — the bubble never blanks mid-run, so intermediate
    // results remain readable until the next substantive text (or the final
    // answer) replaces them. settledTurn guards against a stale live copy
    // overwriting the journal-authoritative fragment.
    let settledTurn = -1
    let settledText = ''
    let settledReasoning = ''

    // Coalesced live preview: token deltas land dozens of times a second, and
    // one setState per delta re-parses the streaming markdown just as often —
    // the bubble strobes (mid-stream constructs like an unclosed ``` fence
    // flip between parses: the text renders, then «disappears» into the
    // fence, then back) and the whole conversation list janks. Flush at most
    // once per tick, like the activity feed's pushLine.
    let liveFlushTimer: number | undefined
    const stopLiveFlush = () => {
      if (liveFlushTimer !== undefined) { window.clearTimeout(liveFlushTimer); liveFlushTimer = undefined }
    }
    // Monotonic merge of the live preview and the journal-authoritative text:
    // within ONE turn a lagging token channel must never write a shorter text
    // over the longer journal-settled one (the answer visibly shrinks, then
    // grows back — the «renders / doesn't render» strobe); a newer turn
    // replaces the segment wholesale and keeps the previous fragment as the
    // never-blank fallback.
    const mergedLive = () => {
      const liveWins = liveTurn > settledTurn
      const content = liveWins
        ? (liveText || settledText)
        : (liveText.length >= settledText.length ? liveText : settledText)
      const reasoning = liveWins
        ? (liveReasoning || settledReasoning)
        : (liveReasoning.length >= settledReasoning.length ? liveReasoning : settledReasoning)
      return { content, reasoning, liveTool: liveTool || undefined, reasoningAt: liveReasoningAt }
    }
    const flushLive = () => {
      liveFlushTimer = undefined
      updateMsg(convId, runId, mergedLive())
    }
    const scheduleLive = () => {
      if (liveFlushTimer !== undefined) return
      liveFlushTimer = window.setTimeout(flushLive, 120)
    }

    // Tail-reconnect catch-up (?tail=1): while the server replays the recent
    // past, replayed turns must not strobe the answer block — the activity
    // feed filling up IS the progress. The settled answer applies atomically
    // once the replay boundary lands (stream.replayed marker, or done/close
    // when the run finished while the client was away).
    let catchingUp = opts?.tail === true
    let finalAnswerLanded = false
    let catchUpTimer: number | undefined
    const stopCatchUp = () => {
      if (catchUpTimer !== undefined) { window.clearTimeout(catchUpTimer); catchUpTimer = undefined }
      catchingUp = false
    }
    const finishCatchUp = () => {
      if (!catchingUp) return
      stopCatchUp()
      // Never touch an already-terminal message: fetchFinalAnswer (the
      // heal path or the flag below) may have landed the answer + status
      // while the replay was still draining — a turn fragment must not
      // overwrite it.
      setConversations((prev) => prev.map((c) => {
        if (c.id !== convId) return c
        return { ...c, messages: c.messages.map((m) => {
          if (m.runId !== runId) return m
          if ((m.status && m.status !== 'running') || finalAnswerLanded) return m
          return { ...m, ...mergedLive() }
        }) }
      }))
    }
    const fetchFinal = () => {
      void fetchFinalAnswer(runId, convId).then(() => { finalAnswerLanded = true })
    }
    if (catchingUp) {
      // Old-kernel safety net: without the stream.replayed marker the
      // catch-up resolves on a generous timer, not forever-suppressed.
      catchUpTimer = window.setTimeout(finishCatchUp, 5000)
    }
    const applyLive = (data: { type?: string; turn?: number; text?: string; reasoning?: string; tool?: string; args?: string }) => {
      if (data.type === 'done') { closeTokenStream(); return }
      const turn = Number(data.turn ?? 0)
      if (turn !== liveTurn) {
        if (liveText && liveTurn > settledTurn) {
          settledText = liveText
          settledReasoning = liveReasoning
          settledTurn = liveTurn
        }
        liveTurn = turn
        liveText = ''
        liveReasoning = ''
        liveTool = ''
        liveReasoningAt = undefined
      }
      // Thinking measurement for the compact trace: the gap between the first
      // reasoning delta and the first text delta of the turn. Live-only — a
      // tail replay shows the line without the 💭 part.
      if (data.reasoning && !turnStats[turn]?.reasoningAt) {
        turnStats[turn] = { ...turnStats[turn], reasoningAt: Date.now() }
      }
      if (data.reasoning && liveReasoningAt === undefined) {
        liveReasoningAt = Date.now()
      }
      if (data.text && !turnStats[turn]?.textAt) {
        turnStats[turn] = { ...turnStats[turn], textAt: Date.now() }
      }
      if (data.reasoning) liveReasoning += data.reasoning
      if (data.text) liveText += data.text
      // Tool args are never rendered as content — they only say which tool the
      // model is preparing, so the bubble shows life on tool-only turns. The
      // live detail/metrics line comes from the shared useRunTokenMetrics hook
      // (the same source the runs-page trace uses).
      if (data.tool) liveTool = data.tool
      else if (data.text) liveTool = ''
      // During catch-up the token preview only accumulates: the answer block
      // stays frozen until finishCatchUp applies it in one step.
      if (!catchingUp) scheduleLive()
    }
    tes.addEventListener('snapshot', (e) => {
      try { applyLive(JSON.parse((e as MessageEvent).data)) } catch { /* ignore */ }
    })
    tes.addEventListener('delta', (e) => {
      try { applyLive(JSON.parse((e as MessageEvent).data)) } catch { /* ignore */ }
    })
    // label — thinking digest (суть размышлений одной фразой, механизм C):
    // живой заголовок ThinkingBlock рана; пустой не затирает предыдущий,
    // дайджест нового хода сменяет старый (последний выигрывает).
    tes.addEventListener('label', (e) => {
      try {
        const tokenEvent = JSON.parse((e as MessageEvent).data)
        const label = typeof tokenEvent.label === 'string' ? tokenEvent.label : ''
        if (label === '') return
        updateMsg(convId, runId, { thinkingLabel: label })
      } catch { /* ignore */ }
    })
    tes.addEventListener('done', closeTokenStream)
    tes.onerror = closeTokenStream

    // S-07 (docs/web-desktop-parity.md §4.3): повторная доставка события
    // (tail-replay при браузерном переподключении, ресабскрайб) не приводит к
    // повторному UI-эффекту — общий гейт по устойчивому ключу события
    // (event_id + seq, scope=run) из @temporality/ui-core. Обёртка вешается на
    // сам объект EventSource: все обработчики ниже регистрируются через неё
    // без механических правок каждой регистрации.
    const seenEvents = createEventDeduplicator({ limit: 8192 })
    const rawAddEventListener = es.addEventListener.bind(es)
    es.addEventListener = ((type: string, handler: EventListenerOrEventListenerObject) => {
      rawAddEventListener(type, ((e: Event) => {
        const payload = journalFramePayload({ event: type, data: (e as MessageEvent).data })
        if (payload) {
          recovery.observe(payload)
          const cursor = recovery.lastCursor()
          if (cursor) runStreamCursors.set(runId, cursor)
        }
        const key = payload ? eventKey(payload, runId) : `${runId}|~${type}|${(e as MessageEvent).data ?? ''}`
        seenEvents.apply(key, () => (handler as (ev: Event) => void)(e))
      }) as EventListener)
    }) as typeof es.addEventListener
    // 'open' приходит на каждое (пере)подключение EventSource, включая
    // браузерный auto-reconnect — проверка пропуска армится заново (S-04).
    rawAddEventListener('open', () => {
      recovery.begin(resumeFrom ? 'resume' : opts?.tail ? 'tail' : 'full')
    })

    es.onmessage = () => {}

    const handleEvent = (type: string) => (e: MessageEvent) => {
      try {
        const outer = JSON.parse(e.data)
        const line = formatStreamEvent(type, outer, t, locale)
        if (line) pushLine(line)
      } catch { /* ignore */ }
    }

    // Compact trace: run start anchors the +elapsed prefixes; model.completed
    // is enriched with the live-measured thinking time; a turn's text fragment
    // becomes an intermediate-answer line only when tools follow it.
    es.addEventListener('run.started', (e) => {
      try {
        const outer = JSON.parse(e.data)
        runStartAt.at = Date.parse(outer.occurred_at ?? '')
        if (Number.isNaN(runStartAt.at)) runStartAt.at = Date.now()
        const line = formatStreamEvent('run.started', outer, t, locale)
        if (line) pushLine(line)
        // A queued run has left the line: the channel noise stops being noise.
        updateMsg(convId, runId, { queued: false })
      } catch { /* ignore */ }
    })
    // Quota queue: the run waits for a server slot and starts by itself. The
    // chat must say «in line», not pretend the run is already working (and
    // not feed the user token-channel reconnect counts for a stream that
    // does not exist yet).
    es.addEventListener('run.queued', () => {
      const line = t('chat.stream.queued')
      if (!lines.some((l) => l.text === line)) lines.push({ text: line })
      // The «Run started · streaming…» placeholder is not true yet — the
      // message adopts the queue line while the run waits for its slot.
      updateMsg(convId, runId, { queued: true, streamLines: [...lines] })
    })
    es.addEventListener('model.started', () => { /* pacing marker; the completed line carries the numbers */ })
    // send_file starts attach the file chip to the bubble immediately: the
    // journaled tool.started carries the workspace path (tool.completed does
    // NOT — it ships only the delivery summary). The run workspace serves the
    // download, so the chat gets the file even when the model's reply forgets
    // to mention the path.
    es.addEventListener('tool.started', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const chip = sendFileChip(outer.data ?? outer)
        if (!chip) return
        const { path, name } = chip
        setConversations((prev) => prev.map((c) => c.id !== convId ? c : ({
          ...c,
          messages: c.messages.map((m) => m.runId !== runId ? m : ({
            ...m,
            files: [...(m.files ?? []).filter((f) => f.path !== path), { path, name }],
          })),
        })))
      } catch { /* ignore */ }
    })

    es.addEventListener('model.completed', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        const stats = turnStats[Number(d.turn ?? 0)] ?? {}
        const thinking = stats.reasoningAt && stats.textAt ? (stats.textAt - stats.reasoningAt) / 1000 : undefined
        const line = formatStreamEvent('model.completed', { ...outer, data: { ...d, thinking_s: thinking, elapsed_s: elapsedFor(outer) } }, t, locale)
        if (line) pushLine(line)
      } catch { /* ignore */ }
    })
    es.addEventListener('tool.started', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        const line = formatStreamEvent('tool.started', { ...outer, data: { ...d, elapsed_s: elapsedFor(outer) } }, t, locale)
        // Локальное исполнение (§5.2) — опасная операция: строка выделяется
        // цветом опасности, а не тонет в ленте событий.
        if (line) pushLine(isLocalExecutionTool(d.tool) ? { text: line, local: true } : line)
      } catch { /* ignore */ }
    })
    es.addEventListener('tool.failed', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        const line = formatStreamEvent('tool.failed', { ...outer, data: { ...d, elapsed_s: elapsedFor(outer) } }, t, locale)
        if (line) pushLine(isLocalExecutionTool(d.tool) ? { text: line, local: true } : line)
      } catch { /* ignore */ }
    })
    es.addEventListener('turn.completed', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        const turn = Number(d.turn ?? 0)
        const fragment = fragments[turn]
        // Text followed by tools is intermediate commentary — the breadcrumbs
        // worth keeping; a turn with no tools was the final answer, which the
        // bubble already shows.
        if (fragment && Number(d.tool_calls ?? 0) > 0) {
          pushLine(chatFragmentLine(elapsedFor(outer), fragment, t, locale))
        }
        delete fragments[turn]
      } catch { /* ignore */ }
    })
    es.addEventListener('model.attempt', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        // Routing marker: the run pins its model and provider, so the only
        // news is a CHANGE of route — identical repeats (activity retries,
        // stream fallbacks re-running routing) are noise in the chat.
        if (d.reason === 'routed') {
          const route = String(d.route ?? '')
          if (route && route === shownRoutes[shownRoutes.length - 1]) return
          if (route) shownRoutes.push(route)
        }
        const line = formatStreamEvent('model.attempt', outer, t, locale)
        if (line) pushLine(line)
      } catch { /* ignore */ }
    })
    es.addEventListener('knowledge.proposed', handleEvent('knowledge.proposed'))

    // model.text_delta (journal) carries the authoritative full text of the
    // finished turn — it corrects the live preview and becomes the fragment
    // that stays visible through the next turn's tool work.
    es.addEventListener('model.text_delta', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        const text = d.text ?? ''
        const turn = Number(d.turn ?? 0)
        if (!text || turn < liveTurn) return // stale: a newer turn already streams live
        fragments[turn] = text
        settledText = text
        settledTurn = turn
        // During catch-up the authoritative text only settles into the buffer;
        // the bubble gets it in one step from finishCatchUp.
        if (!catchingUp) setConversations((prev) => prev.map((c) => {
          if (c.id !== convId) return c
          return { ...c, messages: c.messages.map((m) => {
            if (m.runId !== runId) return m
            // Only update if we don't already have a final answer
            if (m.status && m.status !== 'running') return m
            return { ...m, content: text }
          }) }
        }))
      } catch { /* ignore */ }
    })

    // model.reasoning (journal) carries the full thinking text of the finished
    // turn — same fragment policy as model.text_delta above.
    es.addEventListener('model.reasoning', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        const text = d.text ?? ''
        const turn = Number(d.turn ?? 0)
        if (!text || turn < liveTurn) return
        settledReasoning = text
        if (!catchingUp) setConversations((prev) => prev.map((c) => {
          if (c.id !== convId) return c
          return { ...c, messages: c.messages.map((m) => {
            if (m.runId !== runId) return m
            if (m.status && m.status !== 'running') return m
            return { ...m, reasoning: text }
          }) }
        }))
      } catch { /* ignore */ }
    })

    // agent.summary arrives via SSE but the answer in observation_events
    // loses newlines (JSONB storage). Always fetch the real answer from REST.
    es.addEventListener('agent.summary', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        if (d.answer) {
          pushLine(t('chat.answer_received') ?? 'Answer received')
          fetchFinal()
        }
      } catch { /* ignore */ }
    })

    // Presentation Engine (docs/presentation-engine.md): a published
    // presentation rides the run stream with its full IR — attach it to the
    // run's message so the bubble renders the visual. A newer publication
    // replaces the older one (update_presentation re-publishes).
    es.addEventListener('presentation.published', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        if (d.presentation && typeof d.presentation === 'object') {
          updateMsg(convId, runId, { presentation: d.presentation })
        }
      } catch { /* ignore */ }
    })
    es.addEventListener('presentation.updated', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        if (d.presentation && typeof d.presentation === 'object') {
          updateMsg(convId, runId, { presentation: d.presentation })
        }
      } catch { /* ignore */ }
    })

    // Approval events — show in stream lines
    es.addEventListener('approval.requested', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        const action = d.action ?? d.operation?.tool ?? 'action'
        pushLine(t('chat.stream.approval_needed', { action: String(action) }))
      } catch { /* ignore */ }
    })
    es.addEventListener('approval.granted', () => {
      pushLine(t('chat.stream.approval_granted'))
    })
    es.addEventListener('approval.rejected', () => {
      pushLine(t('chat.stream.approval_rejected'))
    })
    // approval.auto_granted is deliberately NOT a stream line: a policy
    // auto-approving every run_command is noise for an observer watching
    // progress (the tool line right below it already says what is running).
    // It stays in the journal, and the trace renders it with the
    // «автосогласование» marker — the right place when investigating.
    // HITL questions (docs/interactive-HITL.md §5): human.requested attaches
    // the interactive card to this run's bubble; the terminal events close it.
    // All of them also land in the activity feed via formatStreamEvent. The
    // tail replay on reconnect re-attaches an open question, so a page reload
    // during a paused run restores the card.
    es.addEventListener('human.requested', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        const line = formatStreamEvent('human.requested', outer, t, locale)
        if (line) pushLine(line)
        updateMsg(convId, runId, {
          question: {
            operationId: String(d.operation_id ?? ''),
            argumentsHash: String(d.arguments_hash ?? ''),
            question: String(d.question ?? ''),
            context: d.context ? String(d.context) : undefined,
            options: Array.isArray(d.options) ? d.options.map((o: unknown) => String(o)) : [],
            recipient: d.recipient ? String(d.recipient) : undefined,
            kind: d.kind ? String(d.kind) : undefined,
            schema: (d.schema && typeof d.schema === 'object' && !Array.isArray(d.schema)) ? (d.schema as FormSchema) : undefined,
            state: 'pending',
          },
        })
      } catch { /* ignore */ }
    })
    // Terminal transitions resolve the card only when they belong to the
    // question it shows — an older ask's events must not close the newer one.
    es.addEventListener('human.answered', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        const line = formatStreamEvent('human.answered', outer, t, locale)
        if (line) pushLine(line)
        setConversations((prev) => prev.map((c) => c.id !== convId ? c : ({
          ...c,
          messages: c.messages.map((m) => m.runId !== runId || m.question?.operationId !== String(d.operation_id ?? '') ? m : ({
            ...m,
            // H-10 «история решений»: решение, субъект и время — из события
            // (actor + occurred_at), карточка вопроса показывает их в исходе.
            question: { ...m.question!, state: 'answered', response: d.response ? String(d.response) : undefined, actor: d.actor ? String(d.actor) : undefined, answeredAt: outer.occurred_at ? String(outer.occurred_at) : undefined },
          })),
        })))
      } catch { /* ignore */ }
    })
    es.addEventListener('human.cancelled', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        const line = formatStreamEvent('human.cancelled', outer, t, locale)
        if (line) pushLine(line)
        setConversations((prev) => prev.map((c) => c.id !== convId ? c : ({
          ...c,
          messages: c.messages.map((m) => m.runId !== runId || m.question?.operationId !== String(d.operation_id ?? '') ? m : ({
            ...m,
            question: { ...m.question!, state: 'cancelled', actor: d.actor ? String(d.actor) : undefined },
          })),
        })))
      } catch { /* ignore */ }
    })
    es.addEventListener('human.timed_out', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        const line = formatStreamEvent('human.timed_out', outer, t, locale)
        if (line) pushLine(line)
        setConversations((prev) => prev.map((c) => c.id !== convId ? c : ({
          ...c,
          messages: c.messages.map((m) => m.runId !== runId || m.question?.operationId !== String(d.operation_id ?? '') ? m : ({
            ...m,
            question: { ...m.question!, state: 'timed_out' },
          })),
        })))
      } catch { /* ignore */ }
    })
    es.addEventListener('human.rejected', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        const line = formatStreamEvent('human.rejected', outer, t, locale)
        if (line) pushLine(line)
        setConversations((prev) => prev.map((c) => c.id !== convId ? c : ({
          ...c,
          messages: c.messages.map((m) => m.runId !== runId || m.question?.operationId !== String(d.operation_id ?? '') ? m : ({
            ...m,
            question: { ...m.question!, state: 'rejected' },
          })),
        })))
      } catch { /* ignore */ }
    })
    es.addEventListener('human.reasked', handleEvent('human.reasked'))

    es.addEventListener('run.completed', handleEvent('run.completed'))

    // Mid-run note acceptance: the workflow drained a user note into the
    // conversation at this turn's boundary (the chat already showed an
    // optimistic "sent" line when the signal was posted).
    es.addEventListener('run.user_note', handleEvent('run.user_note'))
    es.addEventListener('run.note_dropped', handleEvent('run.note_dropped'))

    // A cancelled run never emits run.completed/run.failed — without this the
    // message spinner runs forever (the server stream also used to never send
    // `done` for cancelled runs).
    es.addEventListener('run.cancelled', () => {
      es.close(); streamRef.current.delete(convId)
      closeTokenStream()
      stopLinesTimer()
      stopCatchUp()
      fetchFinal()
    })

    // Delegation events — surface child agent activity in the stream
    const delegationAgentName = (id: unknown) => {
      const s = typeof id === 'string' ? id : ''
      return allAgents.find((a) => a.id === s)?.name ?? s ?? 'agent'
    }
    es.addEventListener('delegation.started', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        const name = delegationAgentName(d.agent_id)
        pushLine(t('chat.delegation.stream_started', { name }) ?? `Delegated to ${name}`)
      } catch { /* ignore */ }
    })
    es.addEventListener('delegation.completed', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        const name = delegationAgentName(d.agent_id)
        const turns = d.turns != null ? String(d.turns) : ''
        const line = turns
          ? (t('chat.delegation.stream_completed', { name, count: turns }))
          : `${name} · ${t('chat.delegation.completed')}`
        pushLine(line)
      } catch { /* ignore */ }
    })
    es.addEventListener('delegation.failed', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        const name = delegationAgentName(d.agent_id)
        pushLine(t('chat.delegation.stream_failed', { name }) ?? `${name} · failed`)
      } catch { /* ignore */ }
    })
    // Plan events — DAG task progress of plan calls in the stream
    es.addEventListener('plan.started', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        const goal = typeof d.goal === 'string' && d.goal.trim() ? d.goal : t('chat.plan.untitled')
        pushLine(t('chat.plan.stream_started', { goal }) ?? `Plan started: ${goal}`)
      } catch { /* ignore */ }
    })
    es.addEventListener('plan.task.started', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        const round = Number(d.round ?? 1)
        const roundSuffix = round > 1 ? ` ×${round}` : ''
        const gate = Array.isArray(d.review_of) && d.review_of.length ? ` ⌾ ${d.review_of.join(', ')}` : ''
        pushLine((t('chat.plan.stream_task_started', { task: String(d.task_id ?? '') + roundSuffix + gate, name: delegationAgentName(d.agent_id) })) ?? `Plan · ${d.task_id}`)
      } catch { /* ignore */ }
    })
    es.addEventListener('plan.task.completed', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        const round = Number(d.round ?? 1)
        const roundSuffix = round > 1 ? ` ×${round}` : ''
        const verdict = String(d.verdict ?? '')
        const verdictSuffix = verdict === 'accept' ? ' ✓' : verdict === 'rework' ? ' ↺' : ''
        pushLine((t('chat.plan.stream_task_completed', { task: String(d.task_id ?? '') + roundSuffix + verdictSuffix, name: delegationAgentName(d.agent_id) })) ?? `Plan · ${d.task_id} · completed`)
      } catch { /* ignore */ }
    })
    es.addEventListener('plan.task.failed', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        pushLine(t('chat.plan.stream_task_failed', { task: String(d.task_id ?? ''), name: delegationAgentName(d.agent_id) }) ?? `Plan · ${d.task_id} · failed`)
      } catch { /* ignore */ }
    })
    es.addEventListener('plan.task.incomplete', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        pushLine(t('chat.plan.stream_task_incomplete', { task: String(d.task_id ?? ''), name: delegationAgentName(d.agent_id) }) ?? `Plan · ${d.task_id} · incomplete`)
      } catch { /* ignore */ }
    })
    es.addEventListener('plan.task.rejected', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        pushLine(t('chat.plan.stream_task_rejected', { task: String(d.task_id ?? ''), by: delegationAgentName(d.rejected_by), feedback: String(d.feedback ?? '') }) ?? `Plan · ${d.task_id} · rework`)
      } catch { /* ignore */ }
    })
    es.addEventListener('plan.task.reopened', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        const round = Number(d.round ?? 0)
        pushLine(t('chat.plan.stream_task_reopened', { task: String(d.task_id ?? ''), round: String(round + 1) }) ?? `Plan · ${d.task_id} · reopened`)
      } catch { /* ignore */ }
    })
    es.addEventListener('plan.task.invalidated', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        pushLine(t('chat.plan.stream_task_invalidated', { task: String(d.task_id ?? '') }) ?? `Plan · ${d.task_id} · discarded`)
      } catch { /* ignore */ }
    })
    es.addEventListener('plan.task.skipped', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        pushLine(t('chat.plan.stream_task_skipped', { task: String(d.task_id ?? '') }) ?? `Plan · ${d.task_id} · skipped`)
      } catch { /* ignore */ }
    })
    es.addEventListener('plan.completed', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        const statuses = (d.statuses ?? {}) as Record<string, unknown>
        const counts = new Map<string, number>()
        for (const value of Object.values(statuses)) counts.set(String(value), (counts.get(String(value)) ?? 0) + 1)
        const summary = ['completed', 'incomplete', 'failed', 'skipped', 'invalidated']
          .map((status) => counts.get(status) ? `${counts.get(status)} ${t(`chat.plan.status_${status}`)}` : '')
          .filter(Boolean).join(' · ')
        pushLine(t('chat.plan.stream_completed', { summary }) ?? `Plan finished: ${summary}`)
        stopLinesTimer()
        flushLines()
      } catch { /* ignore */ }
    })

    es.addEventListener('run.failed', (e) => {
      try {
        const outer = JSON.parse(e.data)
        const d = outer.data ?? outer
        const line = formatStreamEvent('run.failed', outer, t, locale)
        if (line) lines.push({ text: line })
        stopLinesTimer()
        stopCatchUp()
        // Human copy first: a model call that timed out reads as «провайдер
        // не отвечал N мин», not as an activity-error wall — the raw chain is
        // details-layer material (the trace and the call report keep it).
        updateMsg(convId, runId, { content: friendlyRunFailure(t, d), status: 'failed', streamLines: [...lines] })
      } catch {
        stopLinesTimer()
        updateMsg(convId, runId, { content: t('chat.run_failed') ?? 'Run failed', status: 'failed', streamLines: [...lines] })
      }
      es.close(); streamRef.current.delete(convId)
      closeTokenStream()
    })

    es.addEventListener('done', () => {
      es.close(); streamRef.current.delete(convId)
      closeTokenStream()
      stopLinesTimer()
      // The catch-up applies the settled fragment before the REST fetch: a
      // finished run shows its answer immediately, totals follow.
      finishCatchUp()
      // The final answer replaces the kept fragment — the REST copy also
      // fills the terminal status and totals. Skipping the fetch when a
      // fragment was on screen left policy-limited runs spinning forever.
      fetchFinal()
    })

    // Tail-replay boundary (kernel main.go writes it right after the recent
    // past): everything before this frame is backlog — the answer block
    // applies once, here; everything after is live.
    es.addEventListener('stream.replayed', () => {
      finishCatchUp()
    })

    es.onerror = () => {
      // Транзиентный обрыв (readyState CONNECTING): браузер переподключается
      // сам, повторные кадры гасит дедупликация. Потеря соединения ≠ остановка
      // Run и ≠ конец подписки (§5.3, S-10) — поток не закрываем.
      if (es.readyState === EventSource.CONNECTING) return
      es.close(); streamRef.current.delete(convId)
      closeTokenStream()
      stopLinesTimer()
      finishCatchUp()
      fetchFinal()
    }
  }

  const fetchFinalAnswer = async (runId: string, convId: string) => {
    // run.completed lands in the journal while knowledge extraction (another
    // model call, up to minutes) still keeps the Temporal workflow running —
    // the run row reaches its terminal status noticeably later than the
    // event. A single check here loses that race and the chat spinner never
    // stops; poll with a backoff until the run is actually terminal.
    const terminal = ['completed', 'failed', 'turn_limit', 'cancelled', 'time_limit', 'token_limit', 'budget_limit']
    // ~5 minutes total: extraction StartToClose is 3m, cover its retries too.
    const delays = [...Array(10).fill(2000), ...Array(55).fill(5000)]
    for (const delay of delays) {
      try {
        const run = await workspaceApi.getRun(runId)
        const status = normalizeRunStatus(run.status)
        if (terminal.includes(status)) {
          const answer = run.answer || run.error || 'No answer received'
          // Best-effort token/cost totals for the finished run; pricing may be
          // unconfigured, and this must never block the answer itself.
          let totals: string | undefined
          // Whole-task budget: every run sharing this task (follow-ups and
          // delegated children) so a long conversation totals its full spend.
          let taskTotals: string | undefined
          const [runCostResult, taskCostResult] = await Promise.all([
            runCost(project, runId).catch(() => null),
            run.task_id ? taskCost(project, run.task_id).catch(() => null) : Promise.resolve(null),
          ])
          try {
            const cost = runCostResult
            if (cost) {
              const parts: string[] = []
              const tokens = (cost.total_prompt_tokens ?? 0) + (cost.total_completion_tokens ?? 0)
              if (tokens > 0) parts.push(t('chat.totals.tokens', { count: tokens.toLocaleString(locale) }))
              if ((cost.total_cached_tokens ?? 0) > 0) parts.push(t('chat.totals.cached', { count: (cost.total_cached_tokens ?? 0).toLocaleString(locale) }))
              if (cost.total_cost_usd > 0) parts.push(`$${cost.total_cost_usd.toFixed(4)}`)
              if (parts.length) totals = parts.join(' · ')
            }
            const task = taskCostResult
            if (task && task.run_count > 1) {
              const parts: string[] = [pluralT(t, locale, 'chat.task_totals.runs_n', task.run_count), pluralT(t, locale, 'chat.task_totals.agents_n', task.agents.length)]
              if (task.elapsed_ms > 0) parts.push(`⏱ ${formatDuration(task.elapsed_ms, t)}`)
              if (task.total_tokens > 0) parts.push(t('chat.totals.tokens', { count: task.total_tokens.toLocaleString(locale) }))
              if ((task.total_cached_tokens ?? 0) > 0) parts.push(t('chat.totals.cached', { count: (task.total_cached_tokens ?? 0).toLocaleString(locale) }))
              if (task.total_cost_usd > 0) parts.push(`$${task.total_cost_usd.toFixed(4)}`)
              taskTotals = parts.join(' · ')
            }
          } catch { /* totals stay hidden */ }
          updateMsg(convId, runId, { content: answer, status, totals, taskTotals })
          const linkedConversation = conversations.find((conv) => conv.id === convId)
          if (linkedConversation?.taskId) {
            void workspaceApi.linkConversationTask(convId, {
              origin_message_id: [...linkedConversation.messages].reverse().find((m) => m.role === 'user')?.id ?? '',
              task_id: linkedConversation.taskId, run_id: runId,
              project_id: linkedConversation.projectId ?? project,
              status: status === 'completed' ? 'completed' : status,
            }).then(() => refreshConvTasks(convId)).catch(() => { /* run state remains authoritative if projection update is delayed */ })
          }
          return
        }
      } catch { /* transient — keep polling */ }
      await new Promise((resolve) => setTimeout(resolve, delay))
    }
  }

  // The rejected provider call behind a failed chat run: the «запрос → ответ»
  // button fetches the run's model.call_failed journal event on demand and
  // opens the same pair the provider test dialog shows.
  const [callReport, setCallReport] = useState<{ runId: string; event: ObservationEvent } | null>(null)

  const cancelRun = async (runId: string) => {
    try {
      await workspaceApi.cancelRun(runId)
      if (activeConv) {
        const es = streamRef.current.get(activeConv.id)
        if (es) { es.close(); streamRef.current.delete(activeConv.id) }
        const tes = tokenStreamRef.current.get(activeConv.id)
        if (tes) { tes.close(); tokenStreamRef.current.delete(activeConv.id) }
        updateMsg(activeConv.id, runId, { status: 'cancelled', content: t('chat.run_cancelled') ?? 'Run cancelled by user', streamLines: [] })
      }
    } catch (f) { setError(message(f)) }
  }

  // Answer one open ask_human question from the chat (docs/interactive-HITL.md
  // §5): same approval endpoint the runs page uses — one signal path, one
  // authorization model. Values carry the structured form answer; the server
  // validates them against the row's schema before resuming the run. The
  // journaled human.answered/human.cancelled event is the authoritative card
  // state; the optimistic update below only keeps the UI honest while the
  // event travels (and on flaky SSE reconnects).
  // §5.4 «Сервер как источник истины»: подтверждение не показывается успешным
  // до серверного ответа; устаревший запрос (H-07/H-09: уже отвечён/отменён/
  // завершившийся Run) объясняется и состояние карточки сверяется с сервером.
  const answerQuestion = async (convId: string, runId: string, q: ChatQuestion, response: string, approved: boolean, values?: Record<string, unknown>, reason?: string) => {
    updateMsg(convId, runId, { question: { ...q, busy: true, error: undefined } })
    let failure: ClientErrorModel | null = null
    try {
      const resp = await fetch(`${KERNEL_API}/v1/agent/runs/${encodeURIComponent(runId)}/approval?project=${encodeURIComponent(project)}`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', ...authHeaders() },
        // Комментарий к решению уходит reason'ом (а не response): для карточек
        // полномочий response остаётся пустым — сервер сам пишет туда
        // итоговый документ решения (grant/revoke), его ждёт модель.
        body: JSON.stringify({ operation_id: q.operationId, arguments_hash: q.argumentsHash, approved, actor_id: humanActorID, response, values, ...(reason ? { reason } : {}) }),
      })
      if (!resp.ok) failure = parseErrorResponse(resp.status, await resp.text())
    } catch (f) {
      failure = clientErrorFromException(f)
    }
    if (failure) {
      if (isStaleRequest(failure) || failure.status === 409 || failure.status === 410) {
        await reconcileQuestion(convId, runId, q, failure)
        return
      }
      updateMsg(convId, runId, { question: { ...q, busy: false, error: describeError(failure, locale) } })
      return
    }
    // Успех — только после серверного ответа (§5.4); окончательное состояние
    // подтвердит событие журнала human.answered (с субъектом и временем).
    // Отказ по карточке полномочий — решение (answered), а не отмена вопроса.
    const decided = approved || q.kind === 'mandate_request'
    updateMsg(convId, runId, { question: { ...q, state: decided ? 'answered' : 'cancelled', response: response || undefined, busy: false } })
  }

  // Устаревший HITL-запрос (§4.4 H-07/H-09): сервер отвечает typed-кодом
  // stale_request/409/410 и НЕ применяет решение повторно. UI объясняет это
  // и сверяет карточку с серверным human_request (§5.4): состояние, ответ,
  // субъект и время решения (H-10) приходят от сервера, а не из догадок.
  const reconcileQuestion = async (convId: string, runId: string, q: ChatQuestion, failure: ClientErrorModel) => {
    const staleNote = t('chat.question.stale', { detail: describeError(failure, locale) })
    try {
      const page = await workspaceApi.listHumanRequests({ project })
      const row = (page.requests ?? []).find((r) => r.id === q.operationId)
      if (row && hitlQuestionState(row.status) !== 'pending') {
        updateMsg(convId, runId, {
          question: {
            ...q,
            state: hitlQuestionState(row.status),
            response: row.response ?? q.response,
            actor: row.answered_by ?? q.actor,
            answeredAt: row.answered_at ?? q.answeredAt,
            busy: false,
            error: staleNote,
          },
        })
        return
      }
    } catch { /* сервер недоступен — остаёмся при своих данных */ }
    // Строка ещё открыта или не найдена — это не подтверждённое устаревание
    // (например, сбой сигнала): показываем ошибку как есть, повтор безопасен.
    updateMsg(convId, runId, {
      question: { ...q, busy: false, error: isStaleRequest(failure) ? staleNote : describeError(failure, locale) },
    })
  }

  const sendMessage = async () => {
    if ((!inputValue.trim() && attachments.length === 0) || loading || uploading || !activeConv) return
    // Parallel-send guard: `loading` is render-scoped — two rapid Enters before
    // the re-render BOTH pass the check above, race two tasks/runs and corrupt
    // the conversation state (an orphaned run with no bubble, the composer
    // spinner spinning over a dead send). A ref settles atomically.
    if (sendingRef.current) return
    sendingRef.current = true
    try {
    await sendCurrentMessage()
    } finally { sendingRef.current = false }
  }

  // The shared tail of every full-history send: sync the task prompt, start
  // the run, mount the streaming assistant bubble. Both the composer's send
  // and the bubble's «not delivered → resend» plate land here.
  const launchRun = async (conv: Conversation): Promise<void> => {
    const firstLine = conv.messages[0]?.content ?? ''
    // Build the run prompt from the conversation: a follow-up (there is
    // history) is framed as a continuation — every message stamped with its
    // date-time, the history bounded, the header saying the LAST message is
    // the new request. Without the frame the model read the transcript as
    // one compound task and struggled to tell a resumed dialogue (days
    // later) from a fresh one.
    const fullPrompt = buildChatPrompt(conv.messages.map((m) => ({
      role: m.role, content: m.content, timestamp: m.timestamp, attachments: m.attachments,
    })))

    // Reuse existing task for follow-up messages, create new one for first message
    let taskId = conv.taskId
    if (!taskId) {
      const task = await workspaceApi.createTask({
        project_id: project,
        agent_id: conv.agentId || undefined,
        title: firstLine.slice(0, 80),
        prompt: fullPrompt,
      })
      taskId = task.id
      // Store taskId on the conversation
      setConversations((prev) => prev.map((c) => c.id === conv.id ? { ...c, taskId } : c))
    } else {
      // Update the existing task's prompt with the full conversation. The
      // title is intentionally omitted: it was set from the first message
      // and the store keeps the stored one when the field is empty.
      await workspaceApi.updateTask(taskId, { prompt: fullPrompt })
    }

    const result = await workspaceApi.startRun(taskId, { agent_id: conv.agentId || undefined, hint_query: hintQueryForFollowUp(conv.messages) })
    const runId = result.run_id
    const originMessage = [...conv.messages].reverse().find((m) => m.role === 'user')
    if (originMessage?.id) {
      // Best-effort: агентные раны не хранят историю чата на сервере, поэтому
      // origin_message_id часто не существует в базе. Упавшая связь — потерянная
      // проекция, а не провал отправки: ран уже стартовал, и ошибка линковки
      // не должна превращать сообщение в «не доставлено» (дубли при resend).
      void workspaceApi.linkConversationTask(conv.id, {
        origin_message_id: originMessage.id, task_id: taskId, run_id: runId,
        project_id: conv.projectId ?? project, status: 'active',
      }).then(() => refreshConvTasks(conv.id)).catch(() => { /* run state remains authoritative */ })
    }

    const assistantMsg: ChatMessage = { id: randomUUID(), role: 'assistant', content: '', timestamp: new Date(), status: 'running', runId, streamLines: [{ text: `${t('chat.run_started') ?? 'Run started'} · ${t('chat.streaming') ?? 'streaming…'}` }] }
    const withAssistant = { ...conv, taskId, messages: [...conv.messages, assistantMsg] }
    setConversations((prev) => prev.map((c) => c.id === withAssistant.id ? withAssistant : c))

    streamRun(runId, conv.id)
  }

  // Messenger-style delivery-failure plate (see ChatMessage.sendError): the
  // failure lives on the user's own bubble with a resend button — no fake
  // «Error: …» assistant turn in the transcript.
  const markSendError = (convId: string, msgIndex: number, detail: string) => {
    setConversations((prev) => prev.map((c) => c.id !== convId ? c : ({
      ...c,
      messages: c.messages.map((m, idx) => idx === msgIndex ? { ...m, sendError: detail } : m),
    })))
  }

  const clearSendErrors = (convId: string) => {
    setConversations((prev) => prev.map((c) => {
      if (c.id !== convId || !c.messages.some((m) => m.sendError)) return c
      return { ...c, messages: c.messages.map((m) => m.sendError ? { ...m, sendError: undefined } : m) }
    }))
  }

  const dismissSendError = (convId: string, msgIndex: number) => {
    setConversations((prev) => prev.map((c) => c.id !== convId ? c : ({
      ...c,
      messages: c.messages.map((m, idx) => idx === msgIndex ? { ...m, sendError: undefined } : m),
    })))
  }

  // «Повторить» on a not-delivered bubble: relaunch the run over the full
  // history. Only the conversation's tail is retryable — any later full send
  // already carried this message's text in its prompt (and clears the plate
  // on success); for a mid-history leftover the plate just clears.
  const retrySend = async (convId: string, msgIndex: number) => {
    if (loading || sendingRef.current) return
    sendingRef.current = true
    setLoading(true)
    setError('')
    try {
      const conv = conversations.find((c) => c.id === convId)
      const target = conv?.messages[msgIndex]
      if (!conv || !target || target.role !== 'user') return
      if (msgIndex !== conv.messages.length - 1) {
        dismissSendError(convId, msgIndex)
        return
      }
      const cleaned = { ...conv, messages: conv.messages.map((m, idx) => idx === msgIndex ? { ...m, sendError: undefined } : m) }
      await launchRun(cleaned)
      clearSendErrors(convId)
    } catch (f) {
      markSendError(convId, msgIndex, message(f))
    } finally { setLoading(false); sendingRef.current = false }
  }

  // Правка своего сообщения: разговор перезапускается с этого шага (PATCH
  // /conversations/{id}/messages/{messageID}, restart=true). Сервер переписывает
  // текст, убирает из активной ветки всё после сообщения (ответы, которые
  // модель больше не видит) и обрывает идущий по нему ход. Лента повторяет то
  // же локально: хвост срезается, на редактируемой строке — новый текст и
  // заглушка ответа, которую ведёт обычный наблюдатель direct-хода.
  const startEdit = (msg: ChatMessage) => {
    if (!canWriteChat || !msg.id || msg.sendError) return
    setEditingId(msg.id)
    setEditingText(msg.content)
    setError('')
  }

  const cancelEdit = () => {
    setEditingId(null)
    setEditingText('')
  }

  const saveEdit = async (conv: Conversation, msgIndex: number) => {
    const target = conv.messages[msgIndex]
    const value = editingText.trim()
    if (!target || target.role !== 'user' || savingEdit) return
    // Пустая правка и правка без изменений ничего не перезапускают.
    if (!value || value === target.content) { cancelEdit(); return }
    const messageID = target.durableId ?? target.id
    if (!messageID) { cancelEdit(); return }
    setSavingEdit(true)
    setError('')
    try {
      const result = await workspaceApi.editConversationMessage(conv.id, messageID, value, true)
      // Наблюдатели срезаемых ходов отзываем ДО правки ленты: их полл больше
      // не вправе приземлить устаревший ответ или плашку на чужой строке.
      for (const key of supersededTurnKeys(conv.id, conv.messages, msgIndex + 1, messageID)) {
        directTurnRevoked.current.add(key)
        directTurnStreams.current.get(key)?.close()
        directTurnStreams.current.delete(key)
      }
      stickRef.current = true
      setAtBottom(true)
      setUnread(0)
      let placeholderID: string | null = randomUUID()
      setConversations((prev) => prev.map((c) => {
        if (c.id !== conv.id) return c
        const at = c.messages.findIndex((m) => m.id === target.id)
        if (at < 0) return c
        const kept = applyMessageEdit(c.messages, at, value)
        // Сервер не перезапускал ход (restarted=false) — заглушка не нужна.
        return { ...c, messages: result.restarted && placeholderID ? [...kept, {
          id: placeholderID, role: 'assistant', content: '', timestamp: new Date(), status: 'running',
        }] : kept }
      }))
      setEditingId(null)
      setEditingText('')
      if (!result.restarted) return
      observeDirectTurn({
        convId: conv.id,
        userMsgID: result.message.id,
        placeholderID,
        afterSeq: Math.max(0, (result.message.sequence ?? 0) - 2),
        onAnswered: () => clearSendErrors(conv.id),
        onGiveUp: (reason) => markSendError(conv.id, msgIndex, reason === 'cancelled'
          ? 'Ход остановлен вами.'
          : reason === 'failed'
            ? 'Ход завершился ошибкой на сервере — ответ не сформирован.'
            : 'Ход не завершился за 11 минут — обнови страницу позже, ответ догонит recovery-скан.'),
      })
      placeholderID = null
    } catch (f) {
      setError(message(f))
    } finally { setSavingEdit(false) }
  }

  // The actual send, extracted so the parallel-send guard's finally covers
  // EVERY exit (the addendum early-returns included) — a leaked sendingRef
  // would silently no-op every later Enter until a page reload, which is
  // exactly the «спиннер крутится, ничего не начинается, F5 лечит» report.
  const sendCurrentMessage = async () => {
    const conv = activeConv
    if (!conv) return
    const content = inputValue.trim()
    const sentAttachments = attachments
    setAttachments([])
    setInputValue('')
    mention.sync('', 0)
    setLoading(true)
    setError('')

    const sendAttachments = sentAttachments.length ? sentAttachments : undefined

    // Every message is its own conversation turn with its own answer (docs/
    // conversation-runtime-improvement.md §4.1): a message sent while another
    // turn or a background run is in flight is NEVER redirected to that run.
    // Reaching a running executor is an explicit action (Run Instruction), not
    // a side effect of sending a chat message.
    const userMsg: ChatMessage = { id: randomUUID(), role: 'user', content, timestamp: new Date(), attachments: sendAttachments }
    // Sending implies reading the reply: always follow it from the bottom,
    // even if the user was browsing history a moment ago.
    stickRef.current = true
    setAtBottom(true)
    setUnread(0)
    let updatedConv = { ...activeConv, messages: [...conv.messages, userMsg] }
    const firstLine = content || sentAttachments[0]?.name || ''
    if (updatedConv.messages.length === 1) {
      updatedConv.title = firstLine.slice(0, 60) + (firstLine.length > 60 ? '…' : '')
    }
    setConversations((prev) => prev.map((c) => c.id === updatedConv.id ? updatedConv : c))

    const failedIdx = updatedConv.messages.length - 1
    // Живёт до observeDirectTurn: если отправка упала ДО его старта, catch
    // вычищает заглушку; после старта наблюдение переезжает в ref-карту.
    let directAssistantID: string | null = null
    try {
      const projectId = updatedConv.projectId ?? project
      // Resolve INSTEAD of refusing: legacy chats (server rows with agent_id='',
      // localStorage copies from before conversations carried agents) used to
      // fail EVERY send right here — the guard used to gate only direct answers,
      // the merge moved it above the route and started blocking task launches
      // too, while «Повторить» worked precisely because retrySend bypasses it
      // (startRun falls back to the project default). Direct turns do need a
      // lead stamped server-side (kernel: «conversation has no lead agent" is
      // permanent), so the resolution is written back onto the conversation —
      // later sends and the durable row (chat sync, createConversation below)
      // inherit it.
      const resolvedAgentId = resolveConversationAgent(updatedConv.agentId, defaultAgentId, allAgents, projectId)
      if (!resolvedAgentId) throw new Error('Choose a lead agent before starting a conversation.')
      if (resolvedAgentId !== updatedConv.agentId) {
        updatedConv = { ...updatedConv, agentId: resolvedAgentId }
        setConversations((prev) => prev.map((c) => c.id === updatedConv.id ? updatedConv : c))
      }
      // Routing needs a durable conversation even before the first debounced
      // transcript sync. A concurrent sync may create it between GET and POST.
      try {
        await workspaceApi.getConversation(updatedConv.id)
      } catch (f) {
        if (!(f instanceof ApiError && f.status === 404)) throw f
        try {
          await workspaceApi.createConversation({
            id: updatedConv.id, agent_id: updatedConv.agentId, project_id: projectId,
            title: updatedConv.title || 'Untitled',
          })
        } catch (createError) {
          if (!(createError instanceof ApiError && createError.status === 409)) throw createError
        }
      }
      // Assistant-first (docs/conversational-runtime-refactoring.md §4.2):
      // every message rides the Lead turn — the semantic /route pre-check and
      // its lead-first hijack are gone. Escalation to Task Runtime is the
      // Lead's own decision (start_background_task) or the user's click on the
      // DISPATCH_TASK card — deterministic handlers, not routing.
      {
        // Тот же фильтр осиротевших заглушек, что и в дебаунс-пуше: отправка
        // здесь пишет транскрипт ДО POST — заглушка ещё не создана, но фильтр
        // страхует ретрай и промежуточные вызовы на живом ходе.
        const transcript = (conversation: Conversation) => conversation.messages
          .filter((m) => !(m.role === 'assistant' && m.status === 'running' && !m.runId))
          .map((m) => ({
          id: m.id, role: m.role, content: m.content, at: m.timestamp,
          addenda: m.addenda ?? [], attachments: m.attachments ?? [],
          runId: m.runId, status: m.status,
        }))
        // The compatibility write imports any old transcript first. The
        // normalized message API uses the same stable message id, so this
        // import and the direct send collapse to one durable event. Best-effort
        // like every other transcript sync (the debounced push re-states it):
        // a sync failure must never fail the SEND — the unwrapped await used to
        // park the user's message behind a «Повторить» plaque whenever the
        // server refused the transcript.
        try {
          await workspaceApi.putServerChat(updatedConv.id, {
            project_id: projectId, agent_id: updatedConv.agentId, task_id: updatedConv.taskId ?? '',
            title: updatedConv.title || 'Untitled', transcript: transcript(updatedConv),
          })
        } catch { /* транскрипт-синк догонит дебаунс-пушем */ }
        directAssistantID = randomUUID()
        const assistantPlaceholder: ChatMessage = {
          id: directAssistantID, role: 'assistant', content: '', timestamp: new Date(), status: 'running',
        }
        setConversations((prev) => prev.map((c) => c.id === updatedConv.id
          ? { ...c, messages: [...updatedConv.messages, assistantPlaceholder] } : c))
        // POST first: the stream handler polls for the message row for only
        // one second, so the row must exist before the stream opens. Tokens
        // published before the subscribe are covered by the bus snapshot, and
        // a turn that already finished replays an immediate done (closed key).
        const result = await workspaceApi.postConversationMessage(updatedConv.id, {
          id: userMsg.id!, content: { text: content }, attachments: sendAttachments,
        })
        // Legacy transcript import can replace the client UUID with a stable
        // server ID. Both SSE and parent_message_id use that returned ID.
        const directMessageID = result.message.id
        const directSequence = result.message.sequence
        // The row id is what the edit PATCH addresses: remember it when the
        // server kept a different one.
        if (directMessageID !== userMsg.id) {
          setConversations((prev) => prev.map((c) => c.id !== updatedConv.id ? c : ({
            ...c, messages: c.messages.map((m) => m.id === userMsg.id ? { ...m, durableId: directMessageID } : m),
          })))
        }
        if (result.response?.id) {
          // Duplicate-recovery fast path: durable-ответ уже был — рендерим сразу.
          const responseBody = result.response.content
          const responseContent = typeof responseBody === 'string' ? responseBody : responseBody?.text ?? ''
          if (responseContent.trim()) {
            const assistantMsg: ChatMessage = {
              id: result.response.id, role: 'assistant', content: responseContent,
              timestamp: new Date(), status: 'completed',
            }
            // Хирургическая замена заглушки: снапшот-замена всей беседы
            // (updatedConv старее параллельных отправок) стирала их сообщения.
            // Ответ мог уже приземлиться 5-сек durable-поллом (это как раз
            // путь дубликата) — тогда только убираем заглушку.
            setConversations((prev) => prev.map((c) => {
              if (c.id !== updatedConv.id) return c
              const at = c.messages.findIndex((m) => m.id === directAssistantID)
              if (c.messages.some((m) => m.id === assistantMsg.id)) {
                return at < 0 ? c : { ...c, messages: c.messages.filter((m) => m.id !== directAssistantID) }
              }
              const messages = [...c.messages]
              if (at >= 0) messages[at] = assistantMsg
              else messages.push(assistantMsg)
              return { ...c, messages }
            }))
            // Транскрипт догоняет дебаунс-пушем (2 с) — ручной PUT с
            // устаревшим снапшотом делал то же самое, но грязнее.
            clearSendErrors(conv.id)
            // Ответ мог включать запущенные лидом раны (start_background_task):
            // чипы задач и пузыри ранов — сразу, не при смене беседы.
            refreshConvTasks(conv.id)
            directAssistantID = null
            return
          }
        }
        // Асинхронный ход: POST вернул 202 без ответа — модель исполняется
        // в горутине ядра (рестарт клиента больше не убивает вызов, а зомби-
        // статусы подхватывает recovery-скан). Наблюдение (стрим + durable-
        // поллинг) переезжает в observeDirectTurn и живёт в ref-карте:
        // композер освобождается сразу, как у ранов, а после F5 mount-эффект
        // переподключается к ещё идущему ходу (заглушка переживает
        // перезагрузку в localStorage). Раньше здесь висел await на весь ход:
        // крутилка у кнопки, пустой балун без reasoning и без прогресса.
        observeDirectTurn({
          convId: updatedConv.id,
          userMsgID: directMessageID,
          placeholderID: directAssistantID,
          afterSeq: Math.max(0, directSequence - 2),
          onAnswered: () => clearSendErrors(conv.id),
          onGiveUp: (reason) => markSendError(conv.id, failedIdx, reason === 'cancelled'
            ? 'Ход остановлен вами.'
            : reason === 'failed'
              ? 'Ход завершился ошибкой на сервере — ответ не сформирован.'
              : 'Ход не завершился за 11 минут — обнови страницу позже, ответ догонит recovery-скан.'),
        })
        // Заглушка и наблюдение теперь живут в ref-карте observeDirectTurn —
        // catch ниже не должен их вычистить при позднем падении.
        directAssistantID = null
      }
    } catch (f) {
      if (directAssistantID) {
        setConversations((prev) => prev.map((c) => c.id !== conv.id ? c : ({
          ...c, messages: c.messages.filter((m) => m.id !== directAssistantID),
        })))
      }
      markSendError(conv.id, failedIdx, message(f))
    } finally { setLoading(false) }
  }

  // «Продолжить» after a failed run: start a new attempt of the same task —
  // the kernel feeds it the previous attempt's journal tail (PriorTail), so
  // the work resumes from where it stopped instead of starting blind. The
  // conversation may have lost its task id (older chats) — the run knows its
  // own task, so the button never lies about being there.
  const continueRun = async (conv: Conversation, runId?: string) => {
    if (loading) return
    setLoading(true)
    try {
      let taskId = conv.taskId
      if (!taskId && runId) {
        taskId = (await workspaceApi.getRun(runId)).task_id ?? ''
      }
      if (!taskId) {
        setError(t('chat.continue_no_task') ?? 'Cannot resume: this run has no task to continue.')
        return
      }
      const result = await workspaceApi.startRun(taskId, { agent_id: conv.agentId || undefined, hint_query: hintQueryForFollowUp(conv.messages) })
      const runId2 = result.run_id
      const assistantMsg: ChatMessage = { id: randomUUID(), role: 'assistant', content: '', timestamp: new Date(), status: 'running', runId: runId2, streamLines: [{ text: `${t('chat.run_started') ?? 'Run started'} · ${t('chat.streaming') ?? 'streaming…'}` }] }
      setConversations((prev) => prev.map((c) => c.id === conv.id ? { ...c, taskId, messages: [...c.messages, assistantMsg] } : c))
      streamRun(runId2, conv.id)
    } catch (f) {
      setError(message(f))
    } finally {
      setLoading(false)
    }
  }

  // Chats, files and the project inbox are anchored to one project
  // (docs/activity-scoping.md §7): the global filter has nothing to open.
  if (!project.trim()) return <ProjectRequired what={t('workspace.title') ?? 'Workspace'} />

  return (
    <div className="workspace-root" data-learn="page.workspace">
      {/* Left panel: conversations */}
      <div className="workspace-sidebar">
        <div style={{ padding: '0.75rem', borderBottom: '1px solid var(--tm-border)' }}>
          {canWriteChat && <Button renderIcon={Add} size="sm" onClick={() => { setNewChatAgentId(defaultAgentId ?? allAgents.find((a) => !a.project_id || a.project_id === project)?.id ?? ''); setShowNewChat(true) }} style={{ width: '100%' }}>{t('new.chat') ?? 'New chat'}</Button>}
          <div style={{ marginTop: '0.5rem' }}>
            <ListFilter value={convFilter} onChange={setConvFilter} placeholder={t('common.filter_chats') ?? 'Filter chats…'} />
          </div>
        </div>
        <div style={{ flex: 1, overflowY: 'auto', padding: '0.5rem' }}>
          {conversations.length === 0 && (
            <p style={{ color: 'var(--tm-text-3)', fontSize: '0.75rem', padding: '1rem', textAlign: 'center' }}>No conversations yet</p>
          )}
          {conversations.length > 0 && visibleConversations.length === 0 && (
            <p style={{ color: 'var(--tm-text-3)', fontSize: '0.75rem', padding: '1rem', textAlign: 'center' }}>{t('common.no_matches') ?? 'Nothing matches the filter'}</p>
          )}
          {visibleConversations.map((conv) => {
            // Last message time (creation time for an empty chat) — the same
            // activity stamp the sidebar sorts by, so the user sees WHY a chat
            // sits on top. Bare clock time + hover with the full date («today
            // or yesterday?» is the question it answers).
            const lastAt = conv.messages.length > 0 ? conv.messages[conv.messages.length - 1].timestamp : conv.createdAt
            const lastIso = lastAt instanceof Date ? lastAt.toISOString() : String(lastAt)
            // A still-running run marks the chat even when it is not the
            // active one — the badge is why the user would switch to it.
            // Two sources: a message this tab knows is streaming, and the
            // journal's live runs of the chat's task (covers runs started
            // elsewhere and restored transcripts).
            const hasLiveRun = conv.messages.some((m) => m.status === 'running') || (conv.taskId ? liveTaskRuns.has(conv.taskId) : false)
            return (
            <div
              key={conv.id}
              onClick={() => setActiveConvId(conv.id)}
              style={{
                padding: '0.75rem',
                marginBottom: '0.25rem',
                borderRadius: '6px',
                cursor: 'pointer',
                background: conv.id === activeConvId ? 'var(--tm-elevated)' : 'transparent',
                border: conv.id === activeConvId ? '1px solid var(--tm-border)' : '1px solid transparent',
              }}
            >
              <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start' }}>
                <div style={{ flex: 1, minWidth: 0 }}>
                  {/* Flex row, NOT a text-flow line: the title truncates on its
                     own (minWidth 0 + ellipsis span) and the live-run badge is
                     an unclippable sibling — inside an ellipsized div the
                     badge rendered past the clip and was invisible for every
                     long title, i.e. for practically every chat. */}
                  <div style={{ display: 'flex', alignItems: 'center', gap: '0.35rem', fontSize: '0.875rem', fontWeight: 500 }}>
                    {/* Spinner only, BEFORE the title: a compact always-visible
                     live marker — no text label eating the already narrow
                     sidebar. The hover hint carries the meaning. */}
                    {hasLiveRun && (
                      <span
                        title={t('chat.live_run_title') ?? 'A run is still working in this chat'}
                        className="spinner spinner-sm"
                        style={{ flexShrink: 0 }}
                      />
                    )}
                    <span style={{ flex: 1, minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{conv.title}</span>
                  </div>
                  <div style={{ fontSize: '0.75rem', color: 'var(--tm-text-3)', marginTop: '0.25rem', display: 'flex', alignItems: 'center', gap: '0.3rem', minWidth: 0 }}>
                    <span style={{ minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                      {conv.agentId ? agentName(conv.agentId) : (defaultAgentId ? agentName(defaultAgentId) : (t('chat.no_agent') ?? 'No agent'))}{defaultModel ? ` · ${defaultModel}` : ''} · {conv.messages.length} {t('chat.msgs') ?? 'msgs'}
                    </span>
                    <TimeHint value={lastIso} style={{ flexShrink: 0 }}>{shortTime(lastIso)}</TimeHint>
                  </div>
                </div>
                {canWriteChat && (
                  <button
                    onClick={(e) => { e.stopPropagation(); void deleteConversation(conv.id) }}
                    style={{ background: 'none', border: 'none', color: 'var(--tm-text-3)', cursor: 'pointer', padding: '0.25rem' }}
                  >
                    <TrashCan size={16} />
                  </button>
                )}
              </div>
            </div>
            )
          })}
        </div>
      </div>

      {/* Right panel: active chat */}
      <div className="workspace-main">
        {activeConv ? (
          <>
            {/* Chat header */}
            <div style={{ padding: '0.5rem 1rem', borderBottom: '1px solid var(--tm-border)', background: 'var(--tm-surface)', display: 'flex', alignItems: 'center', gap: '0.75rem', flexShrink: 0 }}>
              <strong style={{ fontSize: '0.875rem' }}>{activeConv.title}</strong>
              {activeConv.agentId && <Tag type="blue" size="sm">{agentName(activeConv.agentId)}</Tag>}
              <Button
                size="sm"
                kind={externalExecution ? 'secondary' : 'ghost'}
                onClick={() => void toggleExternalExecution()}
                title={t('chat.external_execution_hint') ?? 'An explicit external-execution task: the agent gets the stand/workstation tools in this chat. Off by default — the agent stays in its native sandbox.'}
              >
                {externalExecution ? (t('chat.external_execution_on') ?? 'External execution: on') : (t('chat.external_execution') ?? 'External execution: off')}
              </Button>
              {taskChipRows(convTasks[activeConv.id] ?? []).map((ct) => {
                const color = STATUS_COLORS[ct.status] || (ct.status === 'active' ? 'blue' : 'gray')
                const label = ct.task_id.length > 12 ? `${ct.task_id.slice(0, 8)}…` : ct.task_id
                const url = ct.run_id ? runTraceUrl(project, ct.run_id) : null
                const chip = <Tag type={color} size="sm">{label}</Tag>
                return url ? (
                  <a key={ct.task_id} href={url} onClick={(e: React.MouseEvent) => {
                    e.preventDefault()
                    window.history.pushState(null, '', url)
                    window.dispatchEvent(new PopStateEvent('popstate'))
                  }} style={{ textDecoration: 'none' }} title={`${ct.task_id} · ${ct.status}`}>
                    {chip}
                  </a>
                ) : (
                  <span key={ct.task_id} title={`${ct.task_id} · ${ct.status}`}>{chip}</span>
                )
              })}
            </div>

            {/* Chat messages */}
            <div className="workspace-messages-wrap">
              <div className="workspace-messages" ref={messagesRef} onScroll={onMessagesScroll}>
              {activeConv.messages.length === 0 && (
                <div style={{ textAlign: 'center', color: 'var(--tm-text-3)', padding: '3rem 1rem' }}>
                  <Heading>Temporality Agent</Heading>
                  <p>Send a message to start the conversation.</p>
                </div>
              )}
              {activeConv.messages.map((msg, i) => (
                <div key={i} className={msg.role === 'user' ? 'chat-row chat-row-user' : 'chat-row'} style={{ marginBottom: '0.75rem', display: 'flex', justifyContent: msg.role === 'user' ? 'flex-end' : 'flex-start', alignItems: 'flex-end', gap: '0.35rem' }}>
                  {/* Правка своего сообщения (как в десктопе): кнопка на строке
                      пользователя, видна на наведении. Неотправленное (sendError)
                      и строка без id (true legacy без клиентского id) не правятся. */}
                  {msg.role === 'user' && msg.id && !msg.sendError && canWriteChat && editingId !== msg.id && (
                    <button
                      type="button"
                      className="chat-edit-start"
                      onClick={() => startEdit(msg)}
                      disabled={savingEdit}
                      title={t('chat.edit') ?? 'Исправить сообщение и перезапустить разговор с этого шага'}
                      aria-label={t('chat.edit_message') ?? 'Edit message'}
                    >✎</button>
                  )}
                  <div className={msg.role === 'user' ? 'chat-bubble-user' : 'chat-bubble-assistant'}>
                    {/* Thinking digest — компактный прогресс размышлений:
                        живой заголовок (дайджест или нейтральное название) с
                        секундами, раскрытие — полный reasoning хода. */}
                    {(msg.reasoning ?? '') !== '' || (msg.thinkingLabel ?? '') !== '' ? (
                      <ThinkingBlock
                        live={msg.role === 'assistant' && msg.status === 'running'}
                        label={msg.thinkingLabel}
                        reasoning={msg.reasoning}
                        seconds={
                          msg.role === 'assistant' && msg.status === 'running' && msg.content === '' && msg.reasoningAt !== undefined
                            ? Math.max(0, Math.floor((directNowTick - msg.reasoningAt) / 1000))
                            : undefined
                        }
                        labels={{
                          title: t('chat.thinking') ?? 'Thinking',
                          seconds: (s) => t('chat.thinking_seconds', { seconds: String(s) }),
                        }}
                      />
                    ) : null}

                    {msg.role === 'user' && msg.attachments && msg.attachments.length > 0 && (
                      <div className="chat-attachments chat-attachments-sent">
                        {msg.attachments.map((a) => (
                          <span key={a.path} className="chat-attachment-chip" title={a.path}>
                            <span className="chip-name">📎 {a.name}</span>
                            <span className="chip-size">{formatSize(a.size)}</span>
                          </span>
                        ))}
                      </div>
                    )}

                    {editingId === msg.id && msg.role === 'user' ? (
                      // Правка на месте: человек видит, что именно исправляет.
                      <div className="chat-edit">
                        <textarea
                          className="chat-edit-input"
                          value={editingText}
                          rows={3}
                          autoFocus
                          aria-label={t('chat.edit_label') ?? 'Новое текст сообщения'}
                          onChange={(event) => setEditingText(event.target.value)}
                          onKeyDown={(event) => {
                            if (event.key === 'Enter' && !event.shiftKey) {
                              event.preventDefault()
                              void saveEdit(activeConv, i)
                            }
                            if (event.key === 'Escape') cancelEdit()
                          }}
                        />
                        <p className="chat-edit-hint">{t('chat.edit_hint') ?? 'Enter — сохранить и перезапустить разговор с этого шага, Shift+Enter — новая строка, Esc — отмена'}</p>
                        <div className="chat-edit-actions">
                          <button type="button" className="chat-edit-cancel" onClick={cancelEdit} disabled={savingEdit}>{t('chat.edit_cancel')}</button>
                          <button
                            type="button"
                            className="chat-edit-save"
                            disabled={savingEdit || editingText.trim() === '' || editingText.trim() === msg.content}
                            onClick={() => void saveEdit(activeConv, i)}
                          >{savingEdit ? (t('chat.edit_saving') ?? 'Сохранение…') : (t('chat.edit_save') ?? 'Сохранить')}</button>
                        </div>
                      </div>
                    ) : msg.content ? (
                      <Markdown
                        content={linkifyCached(
                          // Presentation fences exist on assistant answers only,
                          // but linkify applies to BOTH roles: a user pasting a
                          // workspace path into their own message gets a working
                          // link too (the old plain-text render never did).
                          msg.role === 'assistant' ? stripPresentationFences(msg.status === 'running' ? stripDispatchMarker(msg.content) : msg.content) : msg.content,
                          project,
                        )}
                        project={project}
                        onFile={onFileLink}
                      />
                    ) : null}

                    {/* «Не удалось доставить» — мессенджер-стайл: ошибка живёт
                        на самой баббле пользователя, с повтором отправки.
                        Ретрай доступен только хвосту диалога: любой более
                        поздний полный send уже унёс этот текст в своём
                        промпте (и снимает плашку на успехе). */}
                    {msg.role === 'user' && msg.sendError && activeConv && (
                      <div
                        className="chat-send-error"
                        style={{
                          marginTop: '0.4rem', display: 'flex', alignItems: 'center', gap: '0.4rem', flexWrap: 'wrap',
                          fontSize: '0.7rem', color: 'var(--tm-danger)',
                          background: 'color-mix(in srgb, var(--tm-danger) 10%, transparent)',
                          border: '1px solid var(--tm-danger)', borderRadius: '6px', padding: '0.25rem 0.5rem',
                        }}
                      >
                        <WarningAltFilled size={13} style={{ flexShrink: 0 }} />
                        <span style={{ fontWeight: 600 }}>{t('chat.send_failed') ?? 'Not delivered'}</span>
                        <span title={msg.sendError} style={{ color: 'var(--tm-text-3)', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', minWidth: 0, maxWidth: '16rem' }}>{msg.sendError}</span>
                        {i === activeConv.messages.length - 1 && canWriteChat && (
                          <button
                            onClick={() => void retrySend(activeConv.id, i)}
                            disabled={loading || uploading}
                            style={{
                              background: 'none', border: '1px solid var(--tm-danger)', borderRadius: '4px',
                              color: 'var(--tm-danger)', cursor: loading || uploading ? 'default' : 'pointer',
                              fontSize: '0.65rem', padding: '0.1rem 0.4rem', display: 'inline-flex', alignItems: 'center', gap: '0.25rem',
                            }}
                            title={t('chat.send_retry_title') ?? 'Resend this message'}
                          >
                            <Restart size={12} />
                            {t('chat.send_retry') ?? 'Retry'}
                          </button>
                        )}
                        <button
                          onClick={() => dismissSendError(activeConv.id, i)}
                          style={{ background: 'none', border: 'none', color: 'var(--tm-text-3)', cursor: 'pointer', fontSize: '0.7rem', padding: '0 0.15rem', lineHeight: 1 }}
                          title={t('chat.send_dismiss_title') ?? 'Hide — the text stays in the history and goes out with the next message'}
                        >✕</button>
                      </div>
                    )}

                    {/* Presentation Engine (docs/presentation-engine.md): the
                        structured visual attached to this answer — from the
                        run's published IR or, on direct turns, extracted from
                        the answer's own ```presentation fence. Actions (§11)
                        land in the interaction handler, which resumes the
                        paused run through the HITL signal. */}
                    {msg.role === 'assistant'
                      ? <BubblePresentation
                          msg={msg}
                          project={project}
                          onFile={(path) => void onFileLink(path)}
                          onInteract={async (presentationID, componentID, target, payload) => {
                            try {
                              await interactWithPresentation(presentationID, { component_id: componentID, target, payload })
                              return true
                            } catch (err) {
                              setError((err as Error).message === 'already answered'
                                ? (t('presentation.already_answered') ?? 'This action was already answered.')
                                : (t('presentation.action_failed') ?? 'Action failed') + ': ' + (err as Error).message)
                              return false
                            }
                          }}
                        />
                      : null}

                    {/* send_file chips: the run delivered a file — download it
                        straight from the chat bubble. */}
                    {msg.role === 'assistant' && (msg.files ?? []).length > 0 && (
                      <div style={{ display: 'flex', gap: '0.35rem', flexWrap: 'wrap', marginTop: '0.4rem' }}>
                        {(msg.files ?? []).map((f) => (
                          <button
                            key={f.path}
                            className="chat-attachment-chip"
                            onClick={() => void onFileLink(f.path)}
                            title={f.path}
                            style={{ cursor: 'pointer', border: '1px solid var(--tm-teal)', background: 'var(--tm-elevated)', borderRadius: '6px', color: 'var(--tm-teal)', fontSize: '0.72rem', padding: '0.25rem 0.6rem' }}
                          >📎 {f.name}</button>
                        ))}
                      </div>
                    )}

                    {/* Mid-run addenda trail the original message (reply-style):
                        the first line is the text, everything amended later
                        stacks below with its timestamp. */}
                    {msg.role === 'user' && (msg.addenda ?? []).length > 0 && (
                      <div style={{ marginTop: '0.5rem', display: 'flex', flexDirection: 'column', gap: '0.35rem' }}>
                        {(msg.addenda ?? []).map((addendum, addendumIndex) => (
                          <div key={addendumIndex} style={{ borderLeft: '2px solid var(--tm-border-strong)', paddingLeft: '0.6rem' }}>
                            <div style={{ fontSize: '0.68rem', color: 'var(--tm-text-3)', display: 'flex', alignItems: 'center', gap: '0.3rem' }}>
                              <span>⤳</span>
                              <span><TimeHint value={new Date(addendum.at).toISOString()}>{t('chat.addendum_at', { time: new Date(addendum.at).toLocaleTimeString() }) ?? `Amended at ${new Date(addendum.at).toLocaleTimeString()}`}</TimeHint></span>
                            </div>
                            {addendum.text && <div style={{ fontSize: '0.82rem', whiteSpace: 'pre-wrap' }}>{addendum.text}</div>}
                            {addendum.attachments && addendum.attachments.length > 0 && (
                              <div style={{ display: 'flex', gap: '0.3rem', flexWrap: 'wrap', marginTop: '0.25rem' }}>
                                {addendum.attachments.map((a) => (
                                  <span key={a.path} className="chat-attachment-chip" title={a.path}>
                                    <span className="chip-name">📎 {a.name}</span>
                                  </span>
                                ))}
                              </div>
                            )}
                          </div>
                        ))}
                      </div>
                    )}

                    {msg.role === 'assistant' && msg.status === 'running' && msg.runId && msg.runId === activeRunningRunId && tokenMetrics && (
                      <div style={{ color: 'var(--tm-muted)', fontSize: '0.72rem', display: 'flex', alignItems: 'center', gap: '0.35rem', marginTop: '0.3rem', minWidth: 0 }}>
                        <span className='spinner' />
                        <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', minWidth: 0 }}>
                          {liveStepParts.join(' · ')}
                        </span>
                      </div>
                    )}

                    {/* Direct-ход в полёте (без рана — ответ приходит напрямую):
                        старый код не рендерил здесь ничего — «маленький пустой
                        балун». Пока текст не пошёл, показываем счётчик секунд;
                        reasoning тем временем стримится в 💭-блок выше.
                        Кнопка STOP (§13.1) обрывает «зациклившуюся» генерацию
                        модели — инцидент 2026-12-05: ход нельзя было
                        остановить из чата. */}
                    {msg.role === 'assistant' && msg.status === 'running' && !msg.runId && (
                      <div style={{ color: 'var(--tm-muted)', fontSize: '0.72rem', display: 'flex', alignItems: 'center', gap: '0.35rem', marginTop: '0.3rem', minWidth: 0 }}>
                        <span className="spinner" />
                        <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', minWidth: 0 }}>
                          {msg.content.trim()
                            ? (t('chat.direct_streaming') ?? 'responding…')
                            : (t('chat.direct_thinking', { sec: String(Math.max(0, Math.floor((directNowTick - msg.timestamp.getTime()) / 1000))) }) ?? 'composing an answer…')}
                        </span>
                        {(() => {
                          let originID: string | undefined
                          for (let j = i - 1; j >= 0; j--) {
                            if (activeConv.messages[j].role === 'user') { originID = activeConv.messages[j].id; break }
                          }
                          return originID ? (
                            <button
                              onClick={() => { void workspaceApi.cancelConversationTurn(activeConv.id, originID!) }}
                              style={{ background: 'none', border: '1px solid var(--tm-danger)', borderRadius: '4px', color: 'var(--tm-danger)', cursor: 'pointer', fontSize: '0.65rem', padding: '0.1rem 0.4rem', marginLeft: 'auto', flexShrink: 0 }}
                              title={t('chat.cancel_turn') ?? 'Остановить этот ход'}
                            >{t('chat.stop') ?? 'Stop'}</button>
                          ) : null
                        })()}
                      </div>
                    )}

                    {msg.role === 'assistant' && msg.runId && msg.status && (
                      <>
                        <DelegationTree project={project} runId={msg.runId} agents={allAgents} live={msg.status === 'running'} />
                        <PlanGraph project={project} runId={msg.runId} agents={allAgents} live={msg.status === 'running'} />
                      </>
                    )}

                    {/* Interactive HITL card: the agent's question and the
                        answer controls ride the same bubble as the run. */}
                    {msg.role === 'assistant' && msg.question && msg.runId && activeConv && (
                      <div style={{ marginTop: msg.content || (msg.streamLines?.length ?? 0) > 0 ? '0.5rem' : 0 }}>
                        <ChatQuestionCard
                          question={msg.question}
                          busy={!!msg.question.busy}
                          locked={!canOperatorChat}
                          runFinished={!!msg.status && msg.status !== 'running'}
                          project={project}
                          runId={msg.runId}
                          onFile={(path) => { void onFileLink(path) }}
                          onAnswer={(response, approved, values, reason) => { void answerQuestion(activeConv.id, msg.runId!, msg.question!, response, approved, values, reason) }}
                        />
                      </div>
                    )}

                    {/* DISPATCH_TASK card retired (docs/conversational-
                        runtime-refactoring.md §12.5): the Lead launches real
                        work itself through start_background_task — the
                        answer carries the reserved Task/Run ids instead of a
                        statement for the user to dispatch. */}

                    {msg.status === 'running' && msg.streamLines && msg.streamLines.length > 0 && (
                      <div style={{ marginTop: msg.content ? '0.5rem' : 0 }}>
                        <ChatStreamLines lines={msg.streamLines} />
                        <div style={{ display: 'flex', alignItems: 'center', gap: '0.4rem', marginTop: '0.25rem' }}>
                          <span className="spinner" />
                          <span className="chat-streaming">{t('chat.streaming') ?? 'streaming…'}</span>
                          {msg.runId && canWriteChat && (
                            <button
                              onClick={() => cancelRun(msg.runId!)}
                              style={{ background: 'none', border: '1px solid var(--tm-danger)', borderRadius: '4px', color: 'var(--tm-danger)', cursor: 'pointer', fontSize: '0.65rem', padding: '0.1rem 0.4rem', marginLeft: 'auto' }}
                              title={t('chat.cancel_run') ?? 'Cancel this run'}
                            >{t('chat.stop') ?? 'Stop'}</button>
                          )}
                          {msg.runId && (
                            /* The trace is a VIEW of the /agents route, not a
                               separate document: navigate in place through
                               the app router (pushState + popstate, the same
                               pattern every internal link uses) — no full
                               page reload, no tab pile-up. The run keeps
                               running server-side; Back returns to the chat
                               and the conversation reloads with its stream
                               resumed. An href stays on the anchor so
                               middle-click / open-in-new-tab still works
                               for those who want a parallel tab. */
                            <a
                              href={runTraceUrl(project, msg.runId)}
                              onClick={(e: React.MouseEvent) => {
                                e.preventDefault()
                                const url = runTraceUrl(project, msg.runId!)
                                window.history.pushState(null, '', url)
                                window.dispatchEvent(new PopStateEvent('popstate'))
                              }}
                              style={{ background: 'none', border: '1px solid var(--tm-border)', borderRadius: '4px', color: 'var(--tm-teal)', textDecoration: 'none', cursor: 'pointer', fontSize: '0.65rem', padding: '0.1rem 0.4rem' }}
                              title={t('chat.trace_title') ?? 'Open the run trace'}
                            >{t('chat.trace') ?? 'Trace'}</a>
                          )}
                        </div>
                      </div>
                    )}

                    {msg.runId && msg.status && msg.status !== 'running' && (
                      <div className={msg.role === 'user' ? 'chat-status chat-status-user' : 'chat-status'}>
                        <Tag type={STATUS_COLORS[msg.status] || 'gray'} size="sm">{msg.status}</Tag>
                        {msg.role === 'assistant' && msg.totals && (
                          <span style={{ color: 'var(--tm-muted)', fontSize: '0.7rem' }}>{msg.totals}</span>
                        )}
                        {msg.role === 'assistant' && msg.taskTotals && (
                          <span style={{ color: 'var(--tm-muted)', fontSize: '0.7rem' }} title={t('chat.task_totals.title') ?? 'Whole-task budget: every run of this task (follow-ups and delegated agents)'}>Σ {msg.taskTotals}</span>
                        )}
                        {/* Error details are the diagnosis of THIS message —
                            they belong next to the failed badge, not among
                            the conversational actions. */}
                        {msg.status === 'failed' && msg.runId && activeConv && (
                          <CallReportButton runId={msg.runId} project={project} onOpen={(event) => setCallReport({ runId: msg.runId!, event })} />
                        )}
                        {/* Conversational actions cluster in the right
                            corner. Branching the LAST message is pointless —
                            the conversation is already at that point and can
                            simply continue — so the branch button stops one
                            message short of the end. */}
                        <span style={{ marginLeft: 'auto', display: 'flex', gap: '0.4rem', alignItems: 'center', flexShrink: 0 }}>
                          {/* Share sits with the other conversational actions in
                              this corner: one square icon, the menu opens above
                              it. The ✓ replaces the label after a copy. */}
                          {msg.role === 'assistant' && msg.content && msg.status !== 'running' && (
                            <span style={{ position: 'relative', display: 'flex' }}>
                              <button
                                type="button"
                                onClick={() => setShareMenu(shareMenu === i ? null : i)}
                                title={t('chat.share') ?? 'Поделиться ответом'}
                                aria-label={t('chat.share') ?? 'Поделиться ответом'}
                                style={{ background: 'none', border: '1px solid var(--tm-border)', borderRadius: '4px', color: shareFlash ? 'var(--tm-teal)' : 'var(--tm-text-2)', cursor: 'pointer', padding: '0.25rem', lineHeight: 0, display: 'flex' }}
                              >{shareFlash ? <Checkmark size={16} /> : <Share size={16} />}</button>
                              {shareMenu === i && (
                                <div style={{ position: 'absolute', bottom: 'calc(100% + 4px)', right: 0, zIndex: 30, background: 'var(--tm-elevated, #1a1a1a)', border: '1px solid var(--tm-border)', borderRadius: '6px', boxShadow: '0 8px 24px rgba(0,0,0,.3)', padding: '0.3rem', display: 'flex', flexDirection: 'column', gap: '0.2rem', minWidth: '13rem', textAlign: 'left' }}>
                                  <button
                                    type="button"
                                    onClick={() => { void copyText(msg.content).then((ok) => { if (ok) flashShare('md') }) }}
                                    style={{ background: 'none', border: 0, color: 'var(--tm-text-2)', cursor: 'pointer', fontSize: '0.75rem', padding: '0.25rem 0.4rem', textAlign: 'left' }}
                                  >📋 {t('chat.share_copy_md') ?? 'Копировать текст (Markdown)'}</button>
                                  {msg.runId && (
                                    <button
                                      type="button"
                                      onClick={() => { void copyText(window.location.origin + runTraceUrl(project, msg.runId!)).then((ok) => { if (ok) flashShare('link') }) }}
                                      style={{ background: 'none', border: 0, color: 'var(--tm-text-2)', cursor: 'pointer', fontSize: '0.75rem', padding: '0.25rem 0.4rem', textAlign: 'left' }}
                                    >🔗 {t('chat.share_copy_link') ?? 'Скопировать ссылку на запуск'}</button>
                                  )}
                                </div>
                              )}
                            </span>
                          )}
                          {activeConv && i < activeConv.messages.length - 1 && canWriteChat && (
                            <button
                              onClick={() => branchConversation(activeConv.id, i)}
                              style={{ background: 'none', border: '1px solid var(--tm-border)', borderRadius: '4px', color: 'var(--tm-teal)', cursor: 'pointer', padding: '0.25rem', lineHeight: 0, display: 'flex' }}
                              title={t('chat.branch_title') ?? 'Branch conversation from this point'}
                              aria-label={t('chat.branch') ?? 'Create branch'}
                            ><Branch size={16} /></button>
                          )}
                          {msg.status === 'failed' && msg.runId && activeConv && canWriteChat && (
                            <button
                              onClick={() => void continueRun(activeConv, msg.runId)}
                              style={{ background: 'none', border: '1px solid var(--tm-border)', borderRadius: '4px', color: 'var(--tm-teal)', cursor: 'pointer', fontSize: '0.7rem', padding: '0.15rem 0.5rem' }}
                              title={t('chat.continue_title') ?? 'Resume the task from where it stopped'}
                            >{t('chat.continue') ?? 'Continue'}</button>
                          )}
                        </span>
                      </div>
                    )}
                  </div>
                </div>
              ))}
              </div>
              {!atBottom && (
                <button
                  className="chat-jump-btn"
                  onClick={jumpToBottom}
                  title={t('chat.scroll_bottom') ?? 'Scroll to bottom'}
                  aria-label={t('chat.scroll_bottom') ?? 'Scroll to bottom'}
                >
                  <ArrowDown size={16} />
                  {unread > 0 && <span className="chat-jump-badge">{unread > 99 ? '99+' : unread}</span>}
                </button>
              )}
            </div>

            {/* Input area */}
            <div className="workspace-input-bar">
              {error && <InlineNotification kind="error" title="Error" subtitle={error} onClose={() => setError('')} lowContrast style={{ marginBottom: '0.5rem' }} />}
              {(attachments.length > 0 || uploading) && (
                <div className="chat-attachments">
                  {attachments.map((a, i) => (
                    <span key={a.path} className="chat-attachment-chip" title={a.path}>
                      <span className="chip-name">{a.name}</span>
                      <span className="chip-size">{formatSize(a.size)}</span>
                      <button
                        onClick={() => setAttachments((prev) => prev.filter((_, j) => j !== i))}
                        title={t('chat.remove_attachment') ?? 'Remove attachment'}
                        aria-label={t('chat.remove_attachment') ?? 'Remove attachment'}
                      >×</button>
                    </span>
                  ))}
                  {uploading && (
                    <span className="chat-attachment-chip chat-attachment-uploading">
                      <span className="spinner" /><span className="chip-name">{t('chat.uploading') ?? 'Uploading…'}</span>
                    </span>
                  )}
                </div>
              )}
              {/* Mid-run messages route into the running run as addenda — the
               * input's placeholder says so (was a separate notice line). */}
              {/* The resize splitter: drag up for a taller writing window
               * (persisted), double-click returns to auto-grow. */}
              <div
                onMouseDown={startInputResize}
                onDoubleClick={resetInputHeight}
                title={t('chat.resize_input') ?? 'Потяните, чтобы растянуть поле ввода; двойной клик — автовысота'}
                style={{ height: '5px', width: '3.5rem', margin: '-5px auto 0.35rem', borderRadius: '3px', cursor: 'ns-resize', background: 'var(--tm-border)', opacity: 0.75 }}
              />
              <div style={{ display: 'flex', gap: '0.75rem', alignItems: 'flex-end' }}>
                <input ref={fileInputRef} type="file" multiple hidden onChange={(e) => void onFilesPicked(e)} />
                <Button
                  kind="ghost"
                  size="md"
                  renderIcon={Attachment}
                  iconDescription={t('chat.attach_file') ?? 'Attach files'}
                  tooltipPosition="top"
                  hasIconOnly
                  onClick={() => fileInputRef.current?.click()}
                  disabled={loading || uploading || !canWriteChat}
                  style={{ marginBottom: '2px', flexShrink: 0 }}
                />
                <div style={{ flex: 1, position: 'relative' }}>
                  <TextArea
                    id="chat-input"
                    labelText=""
                    hideLabel
                    value={inputValue}
                    disabled={!canWriteChat}
                    onChange={(e: React.ChangeEvent<HTMLTextAreaElement>) => {
                      setInputValue(e.target.value)
                      mention.sync(e.target.value, e.target.selectionStart ?? e.target.value.length)
                    }}
                    placeholder={
                      !canWriteChat
                        ? (t('chat.readonly') ?? 'Read-only: sending messages requires the writer role or above')
                        : activeConv.messages.some((m) => m.role === 'assistant' && m.status === 'running' && m.runId)
                          ? (t('chat.placeholder_running') ?? 'Добавится к выполняющемуся запуску как дополнение к задаче…')
                          : (t('chat.placeholder') ?? 'Введите сообщение… (Shift+Enter для новой строки)')
                    }
                    rows={3}
                    ref={chatInputRef}
                    onKeyDown={(e: React.KeyboardEvent<HTMLTextAreaElement>) => {
                      if (mention.onKeyDown(e)) return
                      if (e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); void sendMessage() }
                    }}
                    onKeyUp={() => mention.sync()}
                    onMouseUp={() => mention.sync()}
                    style={{ resize: 'none', minHeight: '72px', maxHeight: inputHeight !== null ? `${inputHeight}px` : '33vh', overflowY: 'auto' }}
                  />
                  {mention.open && (
                    <MentionMenu
                      rows={mention.rows}
                      activeIndex={mention.activeIndex}
                      loading={mention.loading}
                      onSelect={mention.selectRow}
                      onHover={mention.setActiveIndex}
                    />
                  )}
                </div>
                {loading && <span className="spinner" title={t('chat.sending') ?? 'Sending…'} style={{ alignSelf: 'center', flexShrink: 0 }} />}
                <Button renderIcon={Send} onClick={() => void sendMessage()} disabled={loading || uploading || !canWriteChat || (!inputValue.trim() && attachments.length === 0)} style={{ marginBottom: '2px' }}>{t('chat.send') ?? 'Send'}</Button>
              </div>
            </div>
          </>
        ) : (
          <div style={{ flex: 1, display: 'flex', alignItems: 'center', justifyContent: 'center', color: 'var(--tm-text-3)' }}>
            <div style={{ textAlign: 'center' }}>
              <Heading>{t('chat.title') ?? 'Temporality Agent'}</Heading>
              <p style={{ marginTop: '0.5rem' }}>{t('chat.select_conversation') ?? 'Select a conversation or start a new one.'}</p>
              {canWriteChat && <Button renderIcon={Add} onClick={() => { setNewChatAgentId(defaultAgentId ?? allAgents.find((a) => !a.project_id || a.project_id === project)?.id ?? ''); setShowNewChat(true) }} style={{ marginTop: '1rem' }}>{t('new.chat') ?? 'New chat'}</Button>}
            </div>
          </div>
        )}
      </div>

      {/* Inline document preview (workspace file links in answers) */}
      {mediaViewer && <MediaViewer payload={mediaViewer} onClose={closeMediaViewer} />}

      {/* New chat modal */}
      {showNewChat && (
        <AppModal onClose={() => setShowNewChat(false)} panelStyle={{ width: '420px' }}>
            <Heading style={{ fontSize: '1.1rem', marginBottom: '0.75rem' }}>{t('new.conversation') ?? 'New conversation'}</Heading>
            <Select
              id="new-chat-agent"
              labelText={t('chat.agent') ?? 'Agent'}
              value={newChatAgentId}
              onChange={(e: React.ChangeEvent<HTMLSelectElement>) => setNewChatAgentId(e.target.value)}
            >
              {defaultAgentId && (() => {
                const def = allAgents.find((a) => a.id === defaultAgentId)
                if (!def?.provider) return null // a provider-less default agent is not runnable — the hint below explains
                return <SelectItem value="" text={`${t('chat.project_default') ?? 'Project default'} (${def.name})`} />
              })()}
              {allAgents.filter((a) => a.id !== defaultAgentId && a.provider && (!a.project_id || a.project_id === project)).map((a) => <SelectItem key={a.id} value={a.id} text={`${a.name}${a.model ? ` (${a.model})` : ''}`} />)}
            </Select>
            {!defaultAgentId && (
              <p style={{ fontSize: '0.75rem', color: 'var(--tm-text-3)', margin: '0.5rem 0 0' }}>{t('chat.no_default_hint') ?? 'This project has no default agent yet — set one on the Agents page.'}</p>
            )}
            {allAgents.some((a) => !a.provider && a.id !== defaultAgentId && (!a.project_id || a.project_id === project)) && (
              <p style={{ fontSize: '0.75rem', color: 'var(--tm-text-3)', margin: '0.5rem 0 0' }}>
                {t('chat.no_provider_hidden') ?? 'Агенты без указанного провайдера скрыты — укажите провайдер в карточке агента, чтобы выбрать их здесь.'}
              </p>
            )}
            <div className="form-actions">
              <Button kind="secondary" onClick={() => setShowNewChat(false)}>{t('action.cancel') ?? 'Cancel'}</Button>
              <Button onClick={createConversation}>{t('action.create') ?? 'Create'}</Button>
            </div>
        </AppModal>
      )}

      {callReport && (
        <AppModal onClose={() => setCallReport(null)} panelStyle={{ width: '640px' }}>
          <CallReportView event={callReport.event} t={t} />
          <div style={{ display: 'flex', justifyContent: 'flex-end', marginTop: '0.75rem' }}>
            <Button kind="secondary" onClick={() => setCallReport(null)}>{t('action.close') ?? 'Close'}</Button>
          </div>
        </AppModal>
      )}
    </div>
  )
}

/** The «Запрос → Ответ» button for a failed chat run. Self-checking: it
 *  fetches the run's model.call_failed event once and renders only when the
 *  run actually carries one — failures that died of other causes (kernel
 *  restart removed the workflow, turn limits) show no dead button. */
function CallReportButton({ runId, project, onOpen }: {
  runId: string
  project: string
  onOpen: (event: ObservationEvent) => void
}) {
  const { t } = useI18n()
  const [event, setEvent] = useState<ObservationEvent | null>(null)
  const [checked, setChecked] = useState(false)

  useEffect(() => {
    let cancelled = false
    void observationApi.events(project || undefined, undefined, undefined, undefined, { run: runId, type: 'model.call_failed', limit: 5 })
      .then((page) => {
        if (cancelled) return
        const last = page.events[page.events.length - 1]
        if (last) setEvent(last)
        setChecked(true)
      })
      .catch(() => { if (!cancelled) setChecked(true) })
    return () => { cancelled = true }
  }, [runId, project])

  if (!checked || !event) return null
  return (
    <button
      onClick={() => onOpen(event)}
      style={{ background: 'none', border: '1px solid var(--tm-danger)', borderRadius: '4px', color: 'var(--tm-danger)', cursor: 'pointer', fontSize: '0.7rem', padding: '0.15rem 0.5rem' }}
      title={t('runs.call_report_hint') ?? 'The rejected provider call: where and with which token'}
    >{t('runs.call_report') ?? 'Запрос → Ответ'}</button>
  )
}
