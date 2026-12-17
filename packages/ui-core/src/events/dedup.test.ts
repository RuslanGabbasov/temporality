/**
 * Правила дедупликации событий (§6.1, §4.3 S-07, §8.1): повторная доставка
 * события не приводит к повторному применению эффекта; пропуск seq инициирует
 * восстановление (SequenceTracker).
 */

import { describe, expect, it } from "vitest";

import { EventDeduplicator, SequenceTracker, createEventDeduplicator } from "./dedup";

describe("EventDeduplicator", () => {
  it("эффект исполняется один раз на ключ", () => {
    const dedup = createEventDeduplicator();
    let effects = 0;
    expect(dedup.apply("run-1|e-1|1", () => (effects += 1))).toBe("applied");
    expect(dedup.apply("run-1|e-1|1", () => (effects += 1))).toBe("duplicate");
    expect(dedup.apply("run-1|e-1|1", () => (effects += 1))).toBe("duplicate");
    expect(effects).toBe(1);
  });

  it("разные события и события разных Run применяются независимо", () => {
    const dedup = new EventDeduplicator();
    expect(dedup.apply("run-1|e-1|1")).toBe("applied");
    expect(dedup.apply("run-1|e-2|2")).toBe("applied");
    expect(dedup.apply("run-2|e-1|1")).toBe("applied");
    expect(dedup.size).toBe(3);
  });

  it("applyEvent берёт ключ из события (event_id + seq, scope=run)", () => {
    const dedup = createEventDeduplicator();
    const event = { event_id: "e-9", seq: 4, run_id: "run-1" };
    expect(dedup.applyEvent(event, undefined, () => {})).toBe("applied");
    expect(dedup.applyEvent({ ...event }, undefined, () => {})).toBe("duplicate");
    expect(dedup.applyEvent(event, "other-run", () => {})).toBe("applied");
  });

  it("крайне старые ключи вытесняются FIFO (потолок памяти)", () => {
    const dedup = createEventDeduplicator({ limit: 16 });
    for (let i = 0; i < 20; i += 1) dedup.apply(`k-${i}`);
    expect(dedup.size).toBeLessThanOrEqual(16);
    expect(dedup.seen("k-0")).toBe(false);
    expect(dedup.seen("k-19")).toBe(true);
  });

  it("reset сбрасывает память (новая подписка — новая история)", () => {
    const dedup = createEventDeduplicator();
    dedup.apply("k");
    dedup.reset();
    expect(dedup.apply("k")).toBe("applied");
  });

  it("пустой ключ не дедуплицируется (идентичность события неизвестна)", () => {
    const dedup = createEventDeduplicator();
    expect(dedup.apply("")).toBe("applied");
    expect(dedup.apply("")).toBe("applied");
  });
});

describe("SequenceTracker", () => {
  it("пропуск последовательности сигнализирует gap — восстановление (п.5)", () => {
    const tracker = new SequenceTracker();
    expect(tracker.observe("run-1", 1)).toBe("first");
    expect(tracker.observe("run-1", 2)).toBe("in_order");
    expect(tracker.observe("run-1", 5)).toBe("gap");
    // Позиция на gap не продвигается — восстановление дозапрашивает с 2.
    expect(tracker.last("run-1")).toBe(2);
    expect(tracker.observe("run-1", 3)).toBe("in_order");
    expect(tracker.observe("run-1", 4)).toBe("in_order");
    expect(tracker.observe("run-1", 5)).toBe("in_order");
  });

  it("повтор seq — duplicate, старые seq не двигают позицию", () => {
    const tracker = new SequenceTracker();
    tracker.observe("run-1", 10);
    expect(tracker.observe("run-1", 10)).toBe("duplicate");
    expect(tracker.observe("run-1", 3)).toBe("duplicate");
    expect(tracker.last("run-1")).toBe(10);
  });

  it("scope-изоляция: потоки разных Run не смешиваются", () => {
    const tracker = new SequenceTracker();
    tracker.observe("run-1", 1);
    expect(tracker.observe("run-2", 1)).toBe("first");
    expect(tracker.observe("run-1", 2)).toBe("in_order");
    expect(tracker.last("run-2")).toBe(1);
  });

  it("accept фиксирует позицию после восстановления", () => {
    const tracker = new SequenceTracker();
    tracker.observe("run-1", 1);
    tracker.accept("run-1", 50);
    expect(tracker.last("run-1")).toBe(50);
    expect(tracker.observe("run-1", 51)).toBe("in_order");
    tracker.reset("run-1");
    expect(tracker.last("run-1")).toBeUndefined();
  });
});
