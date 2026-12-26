/**
 * Общая компонентная база (единая кодовая база логики, поведения и
 * компонентов): строки задач и поручений, семантика статусов, тела
 * артефактов, лента диалога. Экраны только компонуют эти блоки;
 * визуализация — примитивы ui-kit и дизайн-токены.
 */

import "./shared.css";

export {
  AGENT_STATUS_TONE,
  GOAL_STATUS_TONE,
  PRIORITY_LABEL,
  PRIORITY_TONE,
  REVIEW_STATE_TONE,
  TASK_STATUS_LABEL,
  TASK_STATUS_TONE,
} from "./tones";
export { TaskRow } from "./TaskRow";
export type { TaskRowProps } from "./TaskRow";
export { FolderSuggest, folderTokenAtEnd } from "./FolderSuggest";
export type { FolderSuggestion, FolderSuggestProps } from "./FolderSuggest";
export { AgentTaskRow } from "./AgentTaskRow";
export type { AgentTaskRowProps } from "./AgentTaskRow";
export { ConfirmDialog } from "./ConfirmDialog";
export type { ConfirmDialogProps } from "./ConfirmDialog";
export { ArtifactBody, previewKind } from "./ArtifactBody";
export type { PreviewKind } from "./ArtifactBody";
export { DocumentOutline, ChevronIcon } from "./DocumentOutline";
export { FragmentNotePopup, NOTE_KIND_KEYS } from "./FragmentNotes";
export { RichDiff } from "./RichDiff";
export { KIND_TITLES, REVIEW_TITLES, REVIEW_TONES } from "./artifactMeta";
export { splitDialog } from "./dialogActivity";
export type { DialogActivityItem } from "./dialogActivity";
