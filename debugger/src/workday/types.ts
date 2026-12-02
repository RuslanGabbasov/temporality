// Shared UI types for the Personal Work OS areas + re-exports of the frozen
// API contract types (docs/personal-work-os-audit.md §4). Components import
// from here so kernelApi stays the single source of the data vocabulary.

export type {
  WorkTask, WorkTaskInput, WorkTaskPatch, WorkTaskStatus, WorkTaskPriority,
  WorkTaskParticipant, WorkTaskDependency, WorkTaskEvent, WorkTaskRef,
  WorkTaskExpectation, WorkTaskDelegation, WorkProject,
  InboxItem, InboxItemState, InboxClassification,
  InboxProposal, ProposalTask, ProposalField, ProposalLinks,
  ProposalDuplicate, ProposalParticipant, InboxProposalSource, ProposalConfidence,
  Workday, WorkdayDayView, WorkdayWeek, WorkdayFocusItem, WorkdayBlock, WorkdayFree, WorkdayLoad,
  WorkBlockKind, WorkTaskBlock, WorkTaskBlockInput, WorkConflict, WorkTag,
  ReviewRow, ReviewNeedsConfirmation, ReviewChange, ReviewDigest,
  WorkNotification, WorkNotificationKind,
  DelegateHumanInput, DelegateAgentInput, DelegateAgentMode, DelegateAgentResult,
  ReplanProposal, DeadlineType, WorkTaskQuery,
  WorkspaceCalendar, WorkspaceCalendarInput, CalendarProvider, CalendarAuthKind,
  CalendarTestResult, WorkdayCalendarEvent,
} from '../kernelApi'

/** Provenance of a rendered value (§12.4): «факт» / «из контекста» /
 *  «предположение AI». Strings stay accepted so an unknown server-side
 *  source degrades to the model treatment instead of crashing. */
export type AiSource = 'user' | 'context' | 'model'

export type AiConfidence = 'high' | 'medium' | 'low'

export interface AiMeta {
  source: AiSource | string
  confidence?: AiConfidence | string
  justification?: string
}

/** Task-list filter bar state (TaskList.tsx). */
export interface TaskFilters {
  /** Multi-select of statuses; empty = all. */
  statuses: string[]
  /** Quick deadline filters. */
  quick: '' | 'overdue' | 'today' | 'none'
  project: string
  q: string
  /** Multi-select of tags — AND semantics (§7.1). */
  tags: string[]
  /** One participant's tasks (§7.6); empty = everyone. */
  participant: string
  /** «По участникам» grouping mode (§7.6). */
  group: '' | 'participant'
}

export const EMPTY_TASK_FILTERS: TaskFilters = {
  statuses: [], quick: '', project: '', q: '', tags: [], participant: '', group: '',
}
