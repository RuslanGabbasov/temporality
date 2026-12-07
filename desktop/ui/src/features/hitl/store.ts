/**
 * Общий стейт Waiting for Me (§6.5): единый источник для экрана и счётчика
 * sidebar (`usePendingDecisionsCount`). Решения применяются оптимистично и
 * продублированы командами транспорта.
 */

import { useEffect, useSyncExternalStore } from "react";

import type { Artifact, HITLDecisionKind } from "../../api/types";
import { buildWaitingItems, countNeedsAction, type WaitingItem } from "./aggregate";
import {
  completeTask,
  decideRequest,
  deferRequest,
  loadWaitingData,
  markNoticeRead,
  reviewArtifactQuick,
} from "./api";
import { makeDecision, type DecisionDraft, type HitlItem } from "./logic";

/** Локальные наложения поверх серверных данных (решения в dev/mock-режиме). */
interface Overlay {
  resolved?: boolean;
  deferred_until?: string;
  hidden?: boolean;
}

export interface WaitingState {
  loading: boolean;
  items: WaitingItem[];
  error?: string;
}

const EMPTY_STATE: WaitingState = { loading: true, items: [] };

class WaitingStore {
  private listeners = new Set<() => void>();
  private state: WaitingState = EMPTY_STATE;
  private overlays = new Map<string, Overlay>();
  private hitlByRequest = new Map<string, HitlItem>();
  private artifactsById = new Map<string, Artifact>();
  private loading?: Promise<void>;

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => this.listeners.delete(listener);
  };

  getSnapshot = (): WaitingState => this.state;

  /** Идемпотентная первая загрузка при подписке на стейт. */
  ensureLoaded(): void {
    if (!this.loading) this.loading = this.refresh();
  }

  async refresh(): Promise<void> {
    try {
      const data = await loadWaitingData();
      this.hitlByRequest = new Map(
        data.hitl.filter((item) => item.request != null).map((item) => [item.request.id, item]),
      );
      this.artifactsById = new Map((data.artifacts ?? []).map((artifact) => [artifact.id, artifact]));
      const items = buildWaitingItems(data, new Date(), { includeResolved: true })
        .map((item) => {
          const overlay = this.overlays.get(item.id);
          if (!overlay) return item;
          return {
            ...item,
            resolved: overlay.resolved ?? item.resolved,
            deferred_until: overlay.deferred_until ?? item.deferred_until,
          };
        })
        .filter((item) => !this.overlays.get(item.id)?.hidden);
      this.setState({ loading: false, items });
    } catch (err) {
      this.setState({
        loading: false,
        items: [],
        error: err instanceof Error ? err.message : String(err),
      });
    }
  }

  /**
   * Решение пользователя (§8.4): Approve / Reject / Request Changes / Ask Agent /
   * Grant Scoped Permission / Revoke Permission. Применяется оптимистично.
   */
  async decide(
    item: WaitingItem,
    kind: HITLDecisionKind,
    draft: DecisionDraft,
    decidedBy: string,
  ): Promise<void> {
    this.patch(item.id, { resolved: true });

    const requestId = item.link?.request_id;
    const hitl = requestId ? this.hitlByRequest.get(requestId) : undefined;
    if (hitl) {
      await decideRequest(makeDecision(hitl.request, kind, draft, decidedBy, new Date()));
    } else if (item.kind === "artifact_review" && item.link?.artifact_id) {
      const artifact = this.artifactsById.get(item.link.artifact_id);
      if (artifact) {
        const action =
          kind === "approve" ? "approve" : kind === "reject" ? "reject" : "request_changes";
        await reviewArtifactQuick(artifact, action);
      }
    } else if (item.kind === "obligation" && item.link?.task_id) {
      await completeTask(item.link.task_id);
    } else if (item.kind === "notice" && item.link?.notification_id) {
      await markNoticeRead(item.link.notification_id);
    }
    await this.refresh();
  }

  /** Отложить решение (§8.5): срок возврата в работу считается клиентом. */
  async defer(item: WaitingItem, until: Date): Promise<void> {
    this.patch(item.id, { deferred_until: until.toISOString(), resolved: false });
    if (item.link?.request_id) await deferRequest(item.link.request_id);
    await this.refresh();
  }

  private patch(id: string, patch: Overlay): void {
    const current = this.overlays.get(id) ?? {};
    this.overlays.set(id, { ...current, ...patch });
  }

  private setState(next: WaitingState): void {
    this.state = next;
    for (const listener of this.listeners) listener();
  }
}

export const waitingStore = new WaitingStore();

/** Состояние Waiting for Me для экрана. */
export function useWaitingState(): WaitingState {
  const state = useSyncExternalStore(waitingStore.subscribe, waitingStore.getSnapshot);
  useEffect(() => {
    waitingStore.ensureLoaded();
  }, []);
  return state;
}

/**
 * Число ожидающих участия пользователя — счётчик sidebar (§19.6).
 * Отложенные (§8.5) и решённые элементы в счёт не входят.
 */
export function usePendingDecisionsCount(): number {
  const state = useWaitingState();
  return countNeedsAction(state.items);
}

export type { HitlItem };
