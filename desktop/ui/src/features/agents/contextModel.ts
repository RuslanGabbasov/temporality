/**
 * Модель контекстной панели диалога (§3.2 плана UX): только то, что относится
 * к текущему потоку и операции — артефакты, ожидающие решения HITL,
 * агенты-собеседники, использованные инструменты и связанные задачи.
 * Чистая функция — покрыта vitest; рендер — в DialogContextPanel.
 */

import type { TimelineItem, TimelineQuestionItem } from "@temporality/ui-core";
import type { AgentTask, Artifact, DialogMessage } from "../../api/types";

export interface ContextDelegation {
  peer: string;
  state: "waiting" | "answered" | "failed";
}

export interface ContextModel {
  /** Артефакты задачи и вложения сообщений (без дублей, известные каталогу). */
  artifacts: Artifact[];
  /** Вопросы HITL, ожидающие решения прямо сейчас. */
  pendingQuestions: TimelineQuestionItem[];
  /** Агенты-собеседники по событиям делегирования. */
  delegations: ContextDelegation[];
  /** Инструменты, использованные в потоке (уникальные имена). */
  tools: string[];
  /** Связанные задачи из сообщений диалога. */
  relatedTaskIds: string[];
}

export function buildContextModel(
  thread: Pick<AgentTask, "id" | "artifact_ids"> | undefined,
  messages: readonly Pick<DialogMessage, "attachment_ids" | "linked_task_ids">[],
  timeline: readonly TimelineItem[],
  artifacts: readonly Artifact[],
): ContextModel {
  const artifactIds: string[] = [];
  const addArtifact = (id: string): void => {
    if (!artifactIds.includes(id)) artifactIds.push(id);
  };
  for (const id of thread?.artifact_ids ?? []) addArtifact(id);
  for (const message of messages) {
    for (const id of message.attachment_ids ?? []) addArtifact(id);
  }
  for (const artifact of artifacts) {
    if (thread !== undefined && artifact.agent_task_id === thread.id) addArtifact(artifact.id);
  }

  const pendingQuestions: TimelineQuestionItem[] = [];
  const delegations = new Map<string, ContextDelegation>();
  const tools: string[] = [];
  for (const item of timeline) {
    if (item.kind === "question" && item.state === "pending") {
      pendingQuestions.push(item);
    } else if (item.kind === "delegation") {
      delegations.set(item.peer, { peer: item.peer, state: item.state });
    } else if (item.kind === "tool" && !tools.includes(item.tool)) {
      tools.push(item.tool);
    }
  }

  const relatedTaskIds: string[] = [];
  for (const message of messages) {
    for (const id of message.linked_task_ids ?? []) {
      if (!relatedTaskIds.includes(id)) relatedTaskIds.push(id);
    }
  }

  return {
    artifacts: artifactIds
      .map((id) => artifacts.find((artifact) => artifact.id === id))
      .filter((artifact): artifact is Artifact => artifact !== undefined),
    pendingQuestions,
    delegations: [...delegations.values()],
    tools,
    relatedTaskIds,
  };
}
