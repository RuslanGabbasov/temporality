import { describe, expect, it } from "vitest";

import {
  appendDelta,
  cancelStream,
  completeStream,
  failStream,
  idleStream,
  isBusy,
  isComplete,
  revealStep,
  startReveal,
  waitingStream,
} from "./streaming";

describe("streaming", () => {
  it("shows waiting indicator after send", () => {
    const state = waitingStream();
    expect(state.phase).toBe("waiting");
    expect(isBusy(state)).toBe(true);
  });

  it("reveals full reply progressively (visual streaming)", () => {
    let state = startReveal("hello world");
    expect(state.shown).toBe("");
    state = revealStep(state, 5);
    expect(state.shown).toBe("hello");
    state = revealStep(state, 100);
    expect(state.shown).toBe("hello world");
    expect(isComplete(state)).toBe(true);
    expect(completeStream(state).phase).toBe("done");
  });

  it("does not overshoot the full text", () => {
    let state = startReveal("ab");
    state = revealStep(state, 10);
    expect(state.shown).toBe("ab");
    const same = revealStep(state, 10);
    expect(same).toBe(state);
  });

  it("appends deltas for incremental server streams", () => {
    let state = waitingStream();
    state = appendDelta(state, "part1 ");
    state = appendDelta(state, "part2");
    expect(state.shown).toBe("part1 part2");
    expect(state.phase).toBe("streaming");
    expect(isComplete(state)).toBe(false);
  });

  it("captures failures", () => {
    const state = failStream("transport unavailable");
    expect(state.phase).toBe("error");
    expect(state.error).toBe("transport unavailable");
    expect(isBusy(state)).toBe(false);
  });

  it("user cancel closes the stream to a terminal state", () => {
    const state = cancelStream(revealStep(startReveal("hello world"), 5));
    expect(state.phase).toBe("done");
    expect(state.shown).toBe("hello");
    expect(isBusy(state)).toBe(false);
    // Ожидание тоже закрывается — индикатор не висит после остановки.
    expect(cancelStream(waitingStream()).phase).toBe("done");
  });

  it("idle stream is not busy", () => {
    expect(isBusy(idleStream())).toBe(false);
  });
});
