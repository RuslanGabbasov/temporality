/**
 * Общий стейт Waiting for Me (§6.5): единый источник для экрана и счётчика
 * sidebar (`usePendingDecisionsCount`). Решения НЕ применяются оптимистично
 * (§5.4): состояние меняется только после серверного ответа; устаревший
 * запрос (H-07) объясняется пользователю и перечитывается с сервера, а
 * параллельные запросы не смешиваются (H-08: наложение привязано к id).
 */

import { useEffect, useSyncExternalStore } from "react";

import type { Artifact, HITLDecisionKind, HitlOutcome } from "../../api/types";
import { buildWaitingItems, countNeedsAction, type WaitingItem } from "./aggregate";
import {
  completeTask,
  deferRequest,
  loadWaitingData,
  markNoticeRead,
  respondRequest,
  reviewArtifactQuick,
} from "./api";
import { makeDecision, type DecisionDraft, type HitlItem } from "./logic";

/**
 * Итог действия пользователя для показа в UI (H-07..H-09): исход решения,
 * понятный текст и признак «состояние обновлено с сервера».
 */
export interface DecisionResult {
  /** Итог операции; null — действие вне HITL (артефакт/обязательство/уведомление). */
  outcome: HitlOutcome | null;
  /** Причина не-успеха для уведомления (локализуется экраном). */
  notice: DecisionNoticeKind | null;
}

export type DecisionNoticeKind =
  | "applied"
  | "stale"
  | "missing"
  | "queued"
  | "unavailable"
  | "deferred"
  | "failed";

/** Локальные наложения поверх серверных данных (отправка, решения вне HITL). */
interface Overlay {
  resolved?: boolean;
  deferred_until?: string;
  hidden?: boolean;
  /** Решение отправляется: карточка занята, успех ещё не подтверждён. */
  submitting?: boolean;
  /** Отправлено и ждёт восстановления связи (НЕ «решено», §5.4). */
  awaiting_sync?: boolean;
  /** Последняя причина устаревшего/недоступного действия — для карточки. */
  notice?: DecisionNoticeKind;
  /**
   * Кто уже разобрал запрос (§9.5 «совместная обработка»): приходит в отказе
   * сервера, когда ответ отправлен на запрос, закрытый другим участником.
   */
  resolved_by?: string;
}

export interface WaitingState {
  loading: boolean;
  items: WaitingItem[];
  error?: string;
  /** Последний итог действия пользователя (для баннера экрана). */
  notice: DecisionNoticeKind | null;
}

const EMPTY_STATE: WaitingState = { loading: true, items: [], notice: null };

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
            submitting: overlay.submitting ?? item.submitting,
            awaiting_sync: overlay.awaiting_sync ?? item.awaiting_sync,
            status_notice: overlay.notice ?? item.status_notice,
            resolved_by: overlay.resolved_by ?? item.resolved_by,
          };
        })
        .filter((item) => !this.overlays.get(item.id)?.hidden);
      this.setState({ ...this.state, loading: false, items });
    } catch (err) {
      this.setState({
        ...this.state,
        loading: false,
        items: [],
        error: err instanceof Error ? err.message : String(err),
      });
    }
  }

  /** Сбросить уведомление экрана (пользователь закрыл баннер). */
  clearNotice(): void {
    this.setState({ ...this.state, notice: null });
  }

  /**
   * Решение пользователя (§8.4, H-07..H-09): сначала сверка с сервером
   * (перечитываем состояние — запрос мог быть решён/отменён, пока клиент был
   * офлайн), затем отправка. Успех фиксируется только по серверному ответу;
   * устаревший запрос не «подтверждается» — он перечитывается и объясняется.
   */
  async decide(
    item: WaitingItem,
    kind: HITLDecisionKind,
    draft: DecisionDraft,
    decidedBy: string,
  ): Promise<DecisionResult> {
    const requestId = item.link?.request_id;
    const hitl = requestId ? this.hitlByRequest.get(requestId) : undefined;

    if (!hitl) {
      return this.decideOther(item, kind);
    }
    const hitlRequestId = hitl.request.id;

    // H-09: сверка состояния с сервером перед отправкой — после reconnect
    // карточка могла устареть; повторная отправка безопасна (сервер идемпотентен).
    this.patch(item.id, { submitting: true, notice: undefined });
    await this.refresh();
    const fresh = this.hitlByRequest.get(hitlRequestId);
    if (fresh === undefined || !["pending", "deferred", "expired"].includes(fresh.state)) {
      this.patch(item.id, { submitting: false, notice: fresh === undefined ? "missing" : "stale" });
      await this.refresh();
      const notice: DecisionNoticeKind = fresh === undefined ? "missing" : "stale";
      this.setState({ ...this.state, notice });
      return { outcome: null, notice };
    }

    let outcome: HitlOutcome;
    try {
      outcome = await respondRequest(
        makeDecision(fresh.request, kind, draft, decidedBy, new Date()),
      );
    } catch {
      outcome = {
        status: "unavailable",
        request_id: hitlRequestId,
        detail: "decision command failed",
      };
    }

    const overlay: Overlay = { submitting: false, notice: undefined };
    switch (outcome.status) {
      case "applied":
        overlay.resolved = true;
        overlay.awaiting_sync = false;
        break;
      case "queued":
        // Решение сохранено в offline-очереди, но НЕ принято (§5.4).
        overlay.awaiting_sync = true;
        break;
      case "stale":
      case "missing":
        // Состояние запроса читается с сервера заново — без локального «успеха».
        // §9.5: отказ называет участника, который разобрал запрос раньше,
        // поэтому карточка объясняет не только «устарело», но и кем закрыто.
        overlay.notice = outcome.status;
        overlay.resolved_by = outcome.answered_by;
        break;
      default:
        overlay.notice = "unavailable";
        break;
    }
    this.patch(item.id, overlay);
    await this.refresh();
    const notice: DecisionNoticeKind =
      outcome.status === "applied" ? "applied" : (outcome.status as DecisionNoticeKind);
    this.setState({ ...this.state, notice });
    return { outcome, notice };
  }

  /** Решения вне HITL: артефакты, обязательства, уведомления. */
  private async decideOther(item: WaitingItem, kind: HITLDecisionKind): Promise<DecisionResult> {
    this.patch(item.id, { submitting: true });
    try {
      if (item.kind === "artifact_review" && item.link?.artifact_id) {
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
      this.patch(item.id, { submitting: false, resolved: true, notice: undefined });
      await this.refresh();
      this.setState({ ...this.state, notice: "applied" });
      return { outcome: null, notice: "applied" };
    } catch {
      this.patch(item.id, { submitting: false, notice: "failed" });
      await this.refresh();
      this.setState({ ...this.state, notice: "failed" });
      return { outcome: null, notice: "failed" };
    }
  }

  /**
   * Отложить решение (§8.5): срок возврата в работу считается клиентом;
   * просрочка не разрешает запрос автоматически. Применяется после
   * серверного подтверждения (§5.4).
   */
  async defer(item: WaitingItem, until: Date): Promise<DecisionResult> {
    this.patch(item.id, { submitting: true });
    const requestId = item.link?.request_id;
    if (requestId) {
      const ok = await deferRequest(requestId).catch(() => false);
      if (!ok) {
        this.patch(item.id, { submitting: false, notice: "failed" });
        this.setState({ ...this.state, notice: "failed" });
        return { outcome: null, notice: "failed" };
      }
    }
    this.patch(item.id, {
      submitting: false,
      deferred_until: until.toISOString(),
      resolved: false,
      notice: undefined,
    });
    await this.refresh();
    this.setState({ ...this.state, notice: "deferred" });
    return { outcome: null, notice: "deferred" };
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

// --- Имена в терминах рабочего места (§5.3 ТЗ next-ux-refactoring2) ---------
//
// Очередь внимания — тот же единый стор, что и был: второй источник правды о
// запросах человеку завёл бы дублирование. Здесь только новые имена, которыми
// пользуется рабочее место.

export const useAttentionState = useWaitingState;
export const useAttentionCount = usePendingDecisionsCount;
