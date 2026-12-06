import { describe, expect, it } from "vitest";

import type { CalendarEvent, TimeBlock } from "../../api/types";

import { collectSources, filterBySources, sourceColor, LOCAL_CALENDAR_ID } from "./sources";

function event(id: string, calendarId: string, system?: string): CalendarEvent {
  const event: CalendarEvent = {
    id,
    title: id,
    start: "2026-01-05T10:00:00.000Z",
    end: "2026-01-05T11:00:00.000Z",
    all_day: false,
    calendar_id: calendarId,
    attendees: [],
    recurring: false,
  };
  if (system) event.source = { system, external_id: id };
  return event;
}

function block(id: string, calendarId?: string): TimeBlock {
  const block: TimeBlock = {
    id,
    title: id,
    start: "2026-01-05T12:00:00.000Z",
    end: "2026-01-05T13:00:00.000Z",
    focus: false,
  };
  if (calendarId) block.calendar_id = calendarId;
  return block;
}

describe("sources: multi-calendar", () => {
  it("собирает источники из событий и блоков, сохраняя различие систем", () => {
    const sources = collectSources(
      [event("e1", "work", "google"), event("e2", "personal", "m365")],
      [block("b1"), block("b2", "work")],
    );
    expect(sources.map((source) => source.id)).toEqual([LOCAL_CALENDAR_ID, "personal", "work"]);
    const work = sources.find((source) => source.id === "work")!;
    expect(work.system).toBe("google");
    expect(work.eventsCount).toBe(1);
    expect(work.blocksCount).toBe(1);
    expect(sources.find((source) => source.id === LOCAL_CALENDAR_ID)!.system).toBe("local");
  });

  it("цвет источника детерминирован и берётся из палитры", () => {
    expect(sourceColor("work")).toBe(sourceColor("work"));
    expect(sourceColor("work")).toMatch(/^var\(--cal-[1-8]\)$/);
    expect(sourceColor("")).toMatch(/^var\(--cal-[1-8]\)$/);
  });

  it("filterBySources фильтрует по видимым источникам, null — показать всё", () => {
    const events = [event("e1", "work"), event("e2", "personal")];
    expect(filterBySources(events, null)).toHaveLength(2);
    expect(filterBySources(events, new Set(["work"]))).toHaveLength(1);
    expect(filterBySources(events, new Set())).toHaveLength(0);

    const blocks = [block("b1"), block("b2", "work")];
    const visible = new Set([LOCAL_CALENDAR_ID]);
    const filtered = filterBySources(blocks, visible);
    expect(filtered.map((item) => item.id)).toEqual(["b1"]);
  });
});
