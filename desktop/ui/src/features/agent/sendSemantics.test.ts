import { describe, expect, it } from "vitest";

import {
  isActiveRun,
  resolveSendAction,
  resolveStopActions,
  runIdsForThread,
  type RunTarget,
} from "./sendSemantics";

const runs: RunTarget[] = [
  { run_id: "run-a", title: "Разработка", project: "proj", status: "running" },
  { run_id: "run-b", title: "Отчёт", project: "proj", status: "completed" },
];

describe("resolveSendAction — три разные операции (C-04/R-05)", () => {
  it("сообщение идёт в Conversation даже при активном Run", () => {
    const resolution = resolveSendAction({
      mode: "message",
      threadId: "thread-1",
      text: "просто сообщение",
      targetRunId: "run-a",
      runs,
    });
    expect(resolution).toEqual({ ok: true, decision: { op: "send_message" } });
  });

  it("инструкция адресована явно выбранному активному Run", () => {
    const resolution = resolveSendAction({
      mode: "instruction",
      threadId: "thread-1",
      text: "добавь пункт",
      targetRunId: "run-a",
      runs,
    });
    expect(resolution).toEqual({
      ok: true,
      decision: { op: "add_run_instruction", runId: "run-a", project: "proj" },
    });
  });

  it("инструкция без адресата отклоняется, а не уходит «в никуда»", () => {
    const resolution = resolveSendAction({
      mode: "instruction",
      threadId: "thread-1",
      text: "добавь пункт",
      runs,
    });
    expect(resolution).toEqual({ ok: false, reason: "no_target_run" });
  });

  it("инструкция завершённому Run отклоняется локально (сервер ответил бы stale)", () => {
    const resolution = resolveSendAction({
      mode: "instruction",
      threadId: "thread-1",
      text: "ещё раз",
      targetRunId: "run-b",
      runs,
    });
    expect(resolution).toEqual({ ok: false, reason: "run_not_active" });
  });

  it("новый Run — отдельная операция, не сообщение и не инструкция", () => {
    const resolution = resolveSendAction({
      mode: "start_run",
      threadId: "thread-1",
      text: "сделай отчёт",
      targetRunId: "run-a",
      runs,
    });
    expect(resolution).toEqual({ ok: true, decision: { op: "start_run" } });
  });

  it("пустой текст и отсутствие потока отклоняются", () => {
    expect(
      resolveSendAction({ mode: "message", threadId: "t", text: "   ", runs }),
    ).toEqual({ ok: false, reason: "empty" });
    expect(resolveSendAction({ mode: "message", text: "x", runs })).toEqual({
      ok: false,
      reason: "no_thread",
    });
  });

  it("isActiveRun различает живые и завершённые статусы", () => {
    expect(isActiveRun({ status: "running" })).toBe(true);
    expect(isActiveRun({ status: "blocked" })).toBe(true);
    expect(isActiveRun({ status: "completed" })).toBe(false);
    expect(isActiveRun({ status: "cancelled" })).toBe(false);
    expect(isActiveRun({ status: "failed" })).toBe(false);
  });
});

describe("resolveStopActions — прерывание хода ≠ остановка Run (R-06)", () => {
  it("ход диалога можно прервать, Run при этом не затрагивается", () => {
    expect(
      resolveStopActions({ streamOrigin: "conversation", threadHasRun: false, hasActiveRun: true }),
    ).toEqual({ canCancelTurn: true, canStopRun: true });
    expect(
      resolveStopActions({ streamOrigin: "conversation", threadHasRun: false, hasActiveRun: false }),
    ).toEqual({ canCancelTurn: true, canStopRun: false });
  });

  it("для потока-Run прерывание недоступно — только остановка Run (безопасность fallback)", () => {
    expect(
      resolveStopActions({ streamOrigin: "conversation", threadHasRun: true, hasActiveRun: true }),
    ).toEqual({ canCancelTurn: false, canStopRun: true });
    expect(
      resolveStopActions({ streamOrigin: "run", threadHasRun: false, hasActiveRun: true }),
    ).toEqual({ canCancelTurn: false, canStopRun: true });
  });

  it("без активной работы действий нет", () => {
    expect(resolveStopActions({ threadHasRun: false, hasActiveRun: false })).toEqual({
      canCancelTurn: false,
      canStopRun: false,
    });
  });
});

describe("runIdsForThread", () => {
  it("собирает раны из correlation_id сообщений", () => {
    expect(
      runIdsForThread("thread-1", [
        { correlation_id: "run-a" },
        {},
        { correlation_id: "run-a" },
        { correlation_id: "run-c" },
      ]),
    ).toEqual(["run-a", "run-c"]);
  });

  it("без потока — пусто", () => {
    expect(runIdsForThread(undefined, [{ correlation_id: "run-a" }])).toEqual([]);
  });
});
