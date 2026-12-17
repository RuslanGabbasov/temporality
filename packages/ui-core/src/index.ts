/**
 * @temporality/ui-core — общая компонентная база клиентов (web + desktop):
 * бизнес-логика, пользовательское поведение, форматирование. Визуализация —
 * в приложениях через их ui-kit и дизайн-токены (см. README).
 */

export { compactTokens, formatDuration, pluralT, type TranslateFn } from "./format";
export {
  chatFragmentLine,
  formatStreamEvent,
  isLocalExecutionTool,
  LOCAL_EXECUTION_TOOLS,
  pseudoToolLabel,
  squashQuestion,
  toolArgDetail,
  type ChatStreamLine,
} from "./chat/streamEvents";
export {
  ChatQuestionCard,
  type ChatQuestionCardProps,
  type ChatQuestionData,
} from "./chat/questionCard";
export {
  ChatToolRow,
  displayToolName,
  type ChatToolRowLabels,
  type ChatToolRowProps,
} from "./chat/toolRow";
export {
  ChatEventFeed,
  type ChatEventFeedProps,
} from "./chat/feed";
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
} from "./document/segments";
export {
  ARTIFACT_MENTION_RE,
  FILES_URL_PREFIX,
  artifactIdFromHref,
  footnoteIndex,
  footnoteReferenceOrder,
  linkifyArtifactMentions,
  linkifyWorkspacePaths,
  parseFootnotes,
  pathFromFilesUrl,
  referencedArtifactIds,
  stripArtifactMentions,
  type ArtifactRefInfo,
  type ArtifactRefResolver,
  type FootnoteDef,
} from "./document/links";
export {
  BodyLinkHintView,
  useArtifactBodyLinks,
  type BodyLinkHint,
} from "./document/bodyLinks";
export {
  MarkdownBody,
  MarkdownTable,
  type MarkdownBodySlots,
  type MarkdownTextProps,
} from "./document/markdown";
export {
  OutlineTree,
  type OutlineIconProps,
  type OutlineTreeProps,
} from "./document/outline";
export {
  ANNOTATION_KINDS,
  annotationKindPriority,
  findAnnotationMark,
  focusAnnotationRange,
  highlightAnnotationRange,
  locateQuoteOffset,
  setActiveAnnotationMarks,
  stripAnnotationHighlights,
  type AnnotationAnchor,
  type AnnotationKind,
  type AnnotationRecord,
} from "./document/annotations";
export { useArtifactBodyDecorations } from "./document/decorations";
export {
  useFragmentNoteMenu,
  type FragmentNoteDraft,
  type FragmentNoteMenu,
} from "./document/noteMenu";
export {
  AnnotationList,
  AnnotationNotePopover,
  FragmentNotePopup,
  fragmentNoteFields,
  useAnnotationNoteAnchor,
  type AnnotationPopoverAnchor,
} from "./document/notes";
export {
  EVENT_CATALOG,
  EVENT_GROUPS,
  eventInfo,
  localizedEventGroups,
  type CatalogLocale,
  type EventGroupMeta,
  type EventMeta,
} from "./trace/catalog";
export {
  ACTIVITY_FEED_FILTERS,
  ANNOTATION_TYPES,
  activityAnnotationOf,
  activityCategoryLabel,
  activityCategoryOf,
  activityFeedBucket,
  activityStatusLabel,
  isAnnotationEvent,
  semanticSteps,
  type ActivityAnnotation,
  type ActivityAnnotationType,
  type ActivityEvent,
  type ActivityFeedFilter,
  type ActivityHealth,
  type ActivityInfo,
  type ActivityProgress,
  type ActivitySnapshot,
  type ActivityTarget,
  type ActivityVisibility,
  type ExecutionGraphData,
  type ExecutionHealth,
  type FocusMapData,
  type FocusOperation,
  type FocusTarget,
  type GraphEdge,
  type GraphNode,
  type HealthAnomaly,
  type HealthIssue,
  type HealthMetrics,
  type SemanticStep,
  type SupervisorFinding,
  type SupervisorReport,
} from "./activity/model";
export {
  SUMMARY_MIN_INTERVAL_MS,
  SUMMARY_MIN_NEW_EVENTS,
  UI_UPDATE_MIN_INTERVAL_MS,
  describeActivityEvent,
  isCriticalActivityEvent,
  shouldRefreshSummary,
  shouldUpdateUI,
  summarizeActivity,
  type ActivitySummary,
} from "./activity/semantic";
export {
  ExecutionGraphPanel,
  type ExecutionGraphLabels,
} from "./activity/graph";
export {
  ExecutionHealthPanel,
  FocusMapPanel,
  type ExecutionHealthLabels,
  type FocusMapLabels,
} from "./activity/panels";
export {
  SupervisorPanel,
  type SupervisorLabels,
} from "./activity/supervisor";
export {
  ActivityFeed,
  ActivityView,
  CurrentActivity,
  ProgressIndicator,
  SemanticStepper,
  type ActivityConnectionState,
  type ActivityViewLabels,
  type ActivityViewProps,
} from "./activity/view";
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
// Presentation Engine: единый рендер Presentation IR (компоненты, диаграммы,
// схема слотов платформы) — см. ./presentation/view.tsx и README.
export {
  MarkdownWithPresentations,
  PresentationBlock,
  PresentationView,
  SlotsProvider,
  erMermaid,
  mindmapMermaid,
  sanitizeMindmapLabel,
  splitMarkdownBlocks,
  translitId,
  type MindNodeIR,
  type PresentationAction,
  type PresentationComponent,
  type PresentationDocument,
  type PresentationFormProps,
  type PresentationFormSchema,
  type PresentationFormFieldSchema,
  type PresentationImageProps,
  type PresentationInteract,
  type PresentationMarkdownProps,
  type PresentationMermaidProps,
  type PresentationNotificationProps,
  type PresentationSlots,
  type PresentationTagProps,
  type PresentationTone,
} from "./presentation/view";
export {
  HeatmapView,
  HistogramView,
  RadarView,
  SankeyView,
  ScatterView,
  SwimlaneView,
  TreemapView,
  routeSwimlaneEdge,
  swArrowPoints,
  type SwimlaneGeom,
  type SwimlaneRect,
} from "./presentation/viz";
