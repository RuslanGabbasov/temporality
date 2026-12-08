/**
 * @temporality/ui-core — общая компонентная база клиентов (web + desktop):
 * бизнес-логика, пользовательское поведение, форматирование. Визуализация —
 * в приложениях через их ui-kit и дизайн-токены (см. README).
 */

export { compactTokens, formatDuration, pluralT, type TranslateFn } from "./format";
export {
  chatFragmentLine,
  formatStreamEvent,
  pseudoToolLabel,
  squashQuestion,
  toolArgDetail,
  type ChatStreamLine,
} from "./chat/streamEvents";
export {
  buildTimeline,
  groupTimeline,
  type QuestionState,
  type TimelineActivityItem,
  type TimelineDelegationItem,
  type TimelineItem,
  type TimelineMessageItem,
  type TimelineMessageLike,
  type TimelineNode,
  type TimelineQuestionItem,
  type TimelineToolItem,
  type ToolCallState,
} from "./chat/timeline";
export {
  blockSignature,
  diffMarkdown,
  diffWords,
  segmentMarkdown,
  type DiffRow,
  type DiffRowKind,
  type MarkdownDiff,
  type MdBlock,
  type MdBlockKind,
  type WordChange,
  type WordOp,
} from "./markdownDiff";
export { diffText } from "./textDiff";
export { previewKind, type PreviewKind } from "./artifact";
export {
  isInternalHref,
  normalizeBlockquoteTable,
  parseArtifactRef,
  parseOutline,
  resolveHeadingEls,
  splitMermaidSegments,
  type MarkdownSegment,
  type OutlineHeading,
} from "./document";
export {
  normalizeErDiagram,
  readableOnFill,
  repairFlowchartIds,
} from "./mermaid";
export {
  DIALOG_KIND_TURN,
  DIALOG_KIND_TURN_FAILED,
  splitDialog,
  type DialogActivityItem,
  type DialogMessageLike,
} from "./dialog";
export {
  AGENT_ACTIVE_STATUSES,
  AGENT_STATUS_TONE,
  GOAL_STATUS_TONE,
  PRIORITY_TONE,
  REVIEW_STATE_TONE,
  TASK_STATUS_TONE,
  type Tone,
} from "./status";
