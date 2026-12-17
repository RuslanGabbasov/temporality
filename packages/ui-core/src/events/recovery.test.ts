/**
 * Восстановление потока (§4.3 S-04/S-08/S-10): продолжение с курсора,
 * отсутствие дублей, честная фиксация пропуска tail-окном.
 */

import { describe, expect, it } from "vitest";

import { StreamRecovery, type EventsLostInfo } from "./recovery";

const at = (second: number, id: string) => ({
  event_id: id,
  occurred_at: `2026-12-07T10:00:0${second}Z`,
  type: "tool.started",
});

describe("StreamRecovery", () => {
  it("курсор двигается и печатается для ?after= (S-08)", () => {
    const recovery = new StreamRecovery();
    expect(recovery.resumeParam()).toBe("");
    recovery.begin("tail");
    recovery.observe(at(0, "e-1"));
    recovery.observe(at(1, "e-2"));
    expect(recovery.lastCursor()).toEqual({ occurredAt: "2026-12-07T10:00:01Z", eventId: "e-2" });
    expect(recovery.resumeParam()).toBe("2026-12-07T10:00:01Z|e-2");
  });

  it("reconnect продолжает с последней позиции — пропусков и дублей нет (S-04)", () => {
    const losses: EventsLostInfo[] = []
    const recovery = new StreamRecovery({ onEventsLost: (lost) => losses.push(lost) });
    recovery.begin("tail");
    recovery.observe(at(0, "e-1"));
    // Обрыв связи; восстановление с курсора — сервер шлёт ровно пропущенные.
    recovery.begin("resume");
    recovery.observe(at(1, "e-2"));
    recovery.observe(at(2, "e-3"));
    expect(losses).toEqual([]);
    expect(recovery.resumeParam()).toBe("2026-12-07T10:00:02Z|e-3");
  });

  it("tail-окно, перепрыгнувшее позицию, честно фиксирует потерю (S-04/S-10)", () => {
    const losses: EventsLostInfo[] = []
    const recovery = new StreamRecovery({ onEventsLost: (lost) => losses.push(lost) });
    recovery.begin("tail");
    recovery.observe(at(0, "e-1"));
    recovery.observe(at(1, "e-2"));
    // Долгий обрыв; вернуться можно только окном последних событий, и оно
    // начинается ПОСЛЕ последней доставленной позиции — события потеряны.
    recovery.begin("tail");
    recovery.observe(at(9, "e-9"));
    expect(losses).toHaveLength(1);
    expect(losses[0].after.eventId).toBe("e-2");
    expect(losses[0].before.eventId).toBe("e-9");
  });

  it("перекрытие tail-окна (дубли) — потери нет", () => {
    const losses: EventsLostInfo[] = []
    const recovery = new StreamRecovery({ onEventsLost: (lost) => losses.push(lost) });
    recovery.begin("tail");
    recovery.observe(at(1, "e-2"));
    recovery.begin("tail");
    // Окно перекрывает уже доставленные события — ничего не потеряно.
    recovery.observe(at(0, "e-1"));
    recovery.observe(at(1, "e-2"));
    recovery.observe(at(2, "e-3"));
    expect(losses).toEqual([]);
    expect(recovery.resumeParam()).toBe("2026-12-07T10:00:02Z|e-3");
  });

  it("seed-курсор вызывающего (REST-снапшот) продолжает поток с его позиции", () => {
    const recovery = new StreamRecovery({
      after: { occurredAt: "2026-12-07T10:00:00Z", eventId: "e-1" },
    });
    // Клиент запрашивает события после позиции снапшота — сервер шлёт
    // ровно пропущенные события (resume), пропусков нет.
    recovery.begin("resume");
    expect(recovery.resumeParam()).toBe("2026-12-07T10:00:00Z|e-1");
    recovery.observe(at(1, "e-2"));
    expect(recovery.resumeParam()).toBe("2026-12-07T10:00:01Z|e-2");
  });

  it("tail-восстановление поверх seed-курсора тоже честно фиксирует пропуск", () => {
    const losses: EventsLostInfo[] = [];
    const recovery = new StreamRecovery({
      after: { occurredAt: "2026-12-07T10:00:00Z", eventId: "e-1" },
      onEventsLost: (lost) => losses.push(lost),
    });
    recovery.begin("tail");
    recovery.observe(at(9, "e-9"));
    expect(losses).toHaveLength(1);
    expect(losses[0].after.eventId).toBe("e-1");
    expect(losses[0].before.eventId).toBe("e-9");
  });

  it("маркеры без позиции курсор не двигают и пропуском не считаются", () => {
    const losses: EventsLostInfo[] = [];
    const recovery = new StreamRecovery({ onEventsLost: (lost) => losses.push(lost) });
    recovery.begin("tail");
    recovery.observe(at(0, "e-1"));
    recovery.begin("tail");
    // Маркер stream.replayed — не событие: он не двигает курсор и не считается
    // первым кадром окна (окно перекрывает курсор — потери нет).
    recovery.observe({ type: "stream.replayed" });
    recovery.observe(at(0, "e-1"));
    recovery.observe(at(1, "e-2"));
    expect(losses).toEqual([]);
    expect(recovery.resumeParam()).toBe("2026-12-07T10:00:01Z|e-2");
  });
});
