/**
 * Семантика решений HITL (матрица паритета H-07..H-09, §5.4):
 * - устаревший запрос объясняется и перечитывается с сервера, без «успеха»;
 * - параллельные запросы не смешиваются (наложение привязано к id);
 * - перед отправкой состояние сверяется с сервером (после reconnect);
 * - решение не считается принятым до серверного ответа.
 */

import { afterEach, describe, expect, it } from "vitest";

import { setDesktopClient } from "../../api/client";
import type { DesktopClient, EventHandler } from "../../api/client";
import type { HITLRequest, HITLRequestWithContext, HitlOutcome } from "../../api/types";
import { waitingStore } from "./store";

function hitlRequest(id: string): HITLRequest {
  return {
    id,
    requester: "agent-1",
    reason: `Запрос ${id}`,
    effect_summary: "эффект",
    affected_resources: [],
    risks: [],
    reviewer_summaries: [],
    risk: "R1",
    created_at: new Date().toISOString(),
    critical: false,
  };
}

interface FakeOptions {
  requests: () => HITLRequestWithContext[];
  respond: (requestId: string) => HitlOutcome | Error;
}

function fakeClient(options: FakeOptions): DesktopClient & { calls: string[] } {
  const calls: string[] = [];
  return {
    calls,
    invoke<T>(cmd: string, args: Record<string, unknown> = {}): Promise<T> {
      calls.push(cmd);
      if (cmd === "list_hitl_requests") return Promise.resolve(options.requests() as T);
      if (cmd === "respond_to_hitl") {
        const decision = (args as { cmd: { decision: { request_id: string } } }).cmd.decision;
        const result = options.respond(decision.request_id);
        return result instanceof Error ? Promise.reject(result) : Promise.resolve(result as T);
      }
      if (cmd === "list_artifacts" || cmd === "list_tasks" || cmd === "list_notifications") {
        return Promise.resolve([] as T);
      }
      return Promise.reject(new Error(`unexpected command: ${cmd}`));
    },
    subscribe(_handler: EventHandler): () => void {
      return () => undefined;
    },
    send(): void {
      // тестам подтверждения не нужны
    },
  };
}

async function decideByRequestId(requestId: string) {
  await waitingStore.refresh();
  const item = waitingStore.getSnapshot().items.find((candidate) => candidate.link?.request_id === requestId);
  if (item === undefined) throw new Error(`waiting item not found: ${requestId}`);
  return waitingStore.decide(item, "approve", {}, "tester");
}

afterEach(() => {
  setDesktopClient(null);
});

describe("H-07: устаревший HITL-запрос", () => {
  it("запрос, уже решённый на сервере, не подтверждается локально", async () => {
    const client = fakeClient({
      requests: () => [{ request: hitlRequest("req-stale-1"), state: "decided" }],
      respond: () => new Error("respond must not be called"),
    });
    setDesktopClient(client);

    const result = await decideByRequestId("req-stale-1");
    expect(result.notice).toBe("stale");
    expect(result.outcome).toBeNull();
    // Решение не отправлялось — состояние уже закрыто сервером.
    expect(client.calls.filter((cmd) => cmd === "respond_to_hitl")).toHaveLength(0);
    expect(waitingStore.getSnapshot().notice).toBe("stale");
  });

  it("ответ stale гонки показывается без «успеха», состояние перечитывается", async () => {
    const client = fakeClient({
      requests: () => [{ request: hitlRequest("req-stale-2"), state: "pending" }],
      respond: (id) => ({
        status: "stale",
        request_id: id,
        state: "decided",
        detail: "the request is already decided",
      }),
    });
    setDesktopClient(client);

    const result = await decideByRequestId("req-stale-2");
    expect(result.outcome?.status).toBe("stale");
    expect(result.notice).toBe("stale");
    // Локального «решено» нет — состояние пришло только от сервера.
    const item = waitingStore.getSnapshot().items.find((candidate) => candidate.link?.request_id === "req-stale-2");
    expect(item?.status_notice).toBe("stale");
  });
});

describe("H-08: параллельные HITL-запросы не смешиваются", () => {
  it("каждое решение привязано к своему id", async () => {
    const client = fakeClient({
      requests: () => [
        { request: hitlRequest("req-parallel-a"), state: "pending" },
        { request: hitlRequest("req-parallel-b"), state: "pending" },
      ],
      respond: (id) =>
        id === "req-parallel-b"
          ? { status: "applied", request_id: id }
          : { status: "stale", request_id: id, detail: "closed" },
    });
    setDesktopClient(client);

    const [first, second] = await Promise.all([
      decideByRequestId("req-parallel-a"),
      decideByRequestId("req-parallel-b"),
    ]);
    expect(first.outcome?.request_id).toBe("req-parallel-a");
    expect(first.outcome?.status).toBe("stale");
    expect(second.outcome?.request_id).toBe("req-parallel-b");
    expect(second.outcome?.status).toBe("applied");

    const items = waitingStore.getSnapshot().items;
    const itemA = items.find((candidate) => candidate.link?.request_id === "req-parallel-a");
    const itemB = items.find((candidate) => candidate.link?.request_id === "req-parallel-b");
    // Наложение «решено» — только у подтверждённого запроса (§5.4).
    expect(itemB?.resolved).toBe(true);
    expect(itemA?.resolved).toBe(false);
  });
});

describe("совместная обработка запросов (§9.5)", () => {
  it("отказ называет участника, который разобрал запрос раньше", async () => {
    const client = fakeClient({
      requests: () => [{ request: hitlRequest("req-team"), state: "pending" }],
      respond: (id) => ({
        status: "stale",
        request_id: id,
        state: "decided",
        reason: "already_decided",
        answered_by: "carol",
        answered_at: "2026-12-26T11:55:00Z",
      }),
    });
    setDesktopClient(client);

    const result = await decideByRequestId("req-team");
    expect(result.notice).toBe("stale");
    const item = waitingStore.getSnapshot().items.find((candidate) => candidate.link?.request_id === "req-team");
    // Карточка знает, кто закрыл вопрос, и может сказать это человеку.
    expect(item?.resolved_by).toBe("carol");
    expect(item?.status_notice).toBe("stale");
  });

  it("разобранный коллегой запрос приходит из сервера с его именем", async () => {
    const answered = { ...hitlRequest("req-answered"), answered_by: "bob", answered_at: "2026-12-26T11:00:00Z" };
    const client = fakeClient({
      requests: () => [{ request: answered, state: "decided" }],
      respond: () => new Error("respond must not be called"),
    });
    setDesktopClient(client);

    await waitingStore.refresh();
    const item = waitingStore
      .getSnapshot()
      .items.find((candidate) => candidate.link?.request_id === "req-answered");
    expect(item?.resolved).toBe(true);
    expect(item?.resolved_by).toBe("bob");
  });
});

describe("H-09: сверка с сервером до подтверждения", () => {
  it("перед отправкой состояние перечитывается с сервера", async () => {
    const client = fakeClient({
      requests: () => [{ request: hitlRequest("req-reconcile"), state: "pending" }],
      respond: (id) => ({ status: "applied", request_id: id }),
    });
    setDesktopClient(client);

    await decideByRequestId("req-reconcile");
    const firstList = client.calls.indexOf("list_hitl_requests");
    const respond = client.calls.indexOf("respond_to_hitl");
    expect(firstList).toBeGreaterThanOrEqual(0);
    expect(respond).toBeGreaterThan(firstList);
    // Сверка до отправки: список читается и после решения (обновление).
    expect(client.calls.filter((cmd) => cmd === "list_hitl_requests").length).toBeGreaterThanOrEqual(2);
  });

  it("решение не помечается принятым при недоступном сервере — ответ не потерян", async () => {
    const client = fakeClient({
      requests: () => [{ request: hitlRequest("req-unavailable"), state: "pending" }],
      respond: () => new Error("server is down"),
    });
    setDesktopClient(client);

    const result = await decideByRequestId("req-unavailable");
    expect(result.outcome?.status).toBe("unavailable");
    const item = waitingStore
      .getSnapshot()
      .items.find((candidate) => candidate.link?.request_id === "req-unavailable");
    expect(item?.resolved).toBe(false);
    // Пользователь может повторить решение: карточка остаётся открытой.
    expect(item?.submitting).toBeFalsy();
  });
});
