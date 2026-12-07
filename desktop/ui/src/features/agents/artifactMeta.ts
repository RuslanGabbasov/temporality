/**
 * Метаданные артефактов для бейджей (kind, review_state): общий словарь
 * панели артефактов и модалки предпросмотра.
 */

import type { ArtifactKind, ArtifactReviewState } from "../../api/types";
import type { BadgeTone } from "../../design";
import type { MessageKey } from "../../i18n";

export const KIND_TITLES: Record<ArtifactKind, MessageKey> = {
  document: "agents.kind.document",
  report: "agents.kind.report",
  code: "agents.kind.code",
  image: "agents.kind.image",
  table: "agents.kind.table",
  structured_data: "agents.kind.structured_data",
  plan: "agents.kind.plan",
  check_result: "agents.kind.check_result",
  evidence_package: "agents.kind.evidence_package",
};

export const REVIEW_TITLES: Record<ArtifactReviewState, MessageKey> = {
  pending: "agents.reviewState.pending",
  approved: "agents.reviewState.approved",
  rejected: "agents.reviewState.rejected",
  changes_requested: "agents.reviewState.changes_requested",
};

export const REVIEW_TONES: Record<ArtifactReviewState, BadgeTone> = {
  pending: "warning",
  approved: "success",
  rejected: "danger",
  changes_requested: "info",
};
