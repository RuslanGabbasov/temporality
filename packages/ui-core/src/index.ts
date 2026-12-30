/**
 * @temporality/ui-core — общая компонентная база клиентов (web + desktop):
 * бизнес-логика, пользовательское поведение, форматирование. Визуализация —
 * в приложениях через их ui-kit и дизайн-токены (см. README).
 */

export { compactTokens, formatDuration, pluralT, type TranslateFn } from "./format";
// Единая модель событий потока и правила дедупликации (docs/web-desktop-parity.md
// §4.3, §6.1): устойчивый ключ события (event_id + seq), курсор восстановления,
// однократное применение UI-эффекта. Общий контракт web и desktop.
export {
  TERMINAL_RUN_EVENTS,
  compareEventCursors,
  eventCursor,
  eventKey,
  eventSeq,
  formatEventCursor,
  parseEventCursor,
  type EventCursor,
  type StreamEventLike,
} from "./events/types";
export {
  EventDeduplicator,
  SequenceTracker,
  createEventDeduplicator,
  type EventApplyOutcome,
  type EventDeduplicatorOptions,
  type SequenceOutcome,
} from "./events/dedup";
export {
  StreamRecovery,
  type EventsLostInfo,
  type StreamConnectionMode,
  type StreamRecoveryOptions,
} from "./events/recovery";
// Единый словарь жизненного цикла Run / Tool Operation / HITL (§4.2 R-02,
// §6.1 «форматирование статусов»): типы, константы и лейблы RU/EN,
// согласованные с серверными состояниями.
export {
  HITL_DECISIONS,
  HITL_DECISION_LABELS,
  HITL_OPEN_STATUSES,
  HITL_QUESTION_STATE_LABELS,
  HITL_STATE_LABELS,
  RUN_ACTIVE_STATUSES,
  RUN_STATUS_LABELS,
  RUN_STATUS_TONE,
  RUN_SUCCESS_STATUSES,
  RUN_TERMINAL_STATUSES,
  TOOL_OPERATION_LABELS,
  TOOL_OPERATION_TERMINAL_STATUSES,
  hitlAcceptsDecision,
  hitlDecisionLabel,
  hitlProtocolState,
  hitlQuestionState,
  hitlQuestionStateLabel,
  hitlStateLabel,
  isRunActive,
  isRunTerminal,
  isToolOperationTerminal,
  normalizeRunStatus,
  runStatusLabel,
  runStatusTone,
  toolOperationStatusLabel,
  type HitlProtocolState,
  type HitlQuestionState,
  type HitlRequestStatus,
  type LocalizedLabel,
  type RunStatus,
  type ToolOperationStatus,
} from "./lifecycle";
// Общая модель ошибок (§5 «Error Model»): типизированные коды + локализуемые
// сообщения для отказа авторизации, устаревшей команды и ошибок сервера.
export {
  ERROR_CODE_LABELS,
  clientErrorFromException,
  describeError,
  errorLabel,
  isStaleRequest,
  parseErrorBody,
  parseErrorResponse,
  type ClientErrorCode,
  type ClientErrorModel,
} from "./errors";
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
// Расшифровка ответа HITL-решения: JSON полномочий («сырой JSON» в чате —
// жалоба H-10) → человекочитаемый текст; plain-text проходит как есть.
export { describeDecisionResponse } from "./chat/decisionResponse";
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
// Превью вызовов инструментов в трассе: общий маппинг «событие → картинка /
// фрагмент файла» и общий рендер, у каждого клиента — свой загрузчик и лампа.
export {
  tracePreviewKey,
  tracePreviewOf,
  type TraceImageRef,
  type TracePreviewEventLike,
  type TracePreviewRequest,
} from "./trace/preview";
export {
  TracePreviewView,
  type TracePreviewLabels,
  type TracePreviewViewProps,
} from "./trace/previewView";
// Вывод вызова инструмента: общий ANSI-разбор (цвета, жирность, вырезание
// не-SGR-экранировок), классификация тела (JSON / документ / консоль) и
// общий рендер — подсветка и markdown-стек приходят с платформы.
export {
  ANSI_HEX,
  ansiSegmentColor,
  parseAnsiSegments,
  stripAnsi,
  xterm256Color,
  type AnsiColorName,
  type AnsiSegment,
} from "./trace/ansi";
export {
  classifyOutput,
  consoleRole,
  exitCodeOf,
  parseConsoleLines,
  prettyJson,
  type ConsoleLine,
  type ConsoleRole,
  type OutputKind,
} from "./trace/toolOutput";
export {
  ToolOutputView,
  type ToolOutputLabels,
  type ToolOutputViewProps,
} from "./trace/toolOutputView";
// Живая панель консоли run_command: модель (лимиты хвоста, сводка фреймов,
// чистые решения) и общий рендер. Транспорт, подписи и буфер обмена приходят
// с платформы — у неё своя сеть и свой язык.
export {
  CONSOLE_BYTE_LIMIT,
  CONSOLE_LINE_LIMIT,
  appendTail,
  applyConsoleFrame,
  consoleCopyText,
  consoleDroppedBytes,
  consoleDroppedLines,
  consoleStateFromTail,
  consoleTailShort,
  consoleURI,
  emptyConsoleState,
  emptyTailBuffer,
  shouldAutoScroll,
  unescapeOnce,
  type ConsoleFrame,
  type ConsoleState,
  type ConsoleTailPayload,
  type ConsoleTransport,
  type TailBuffer,
} from "./trace/console";
export {
  ConsolePanel,
  type ConsolePanelLabels,
  type ConsolePanelProps,
} from "./trace/consolePanel";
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
