import { describe, expect, it } from "vitest";

import {
  applyToken,
  cancelStream,
  completeStream,
  failStream,
  isBusy,
  waitingStream,
} from "./streaming";

describe("streaming", () => {
  it("shows waiting indicator after send", () => {
    const state = waitingStream();
    expect(state.phase).toBe("waiting");
    expect(isBusy(state)).toBe(true);
  });

  it("applies token deltas with replace semantics", () => {
    let state = waitingStream();
    state = applyToken(state, { turn: 1, kind: "snapshot", text: "part1 " });
    expect(state.phase).toBe("streaming");
    expect(state.shown).toBe("part1 ");
    state = applyToken(state, { turn: 1, kind: "delta", text: "part1 part2" });
    expect(state.shown).toBe("part1 part2");
  });

  it("a newer turn starts a new text segment", () => {
    let state = applyToken(waitingStream(), { turn: 1, kind: "delta", text: "первый ход" });
    state = applyToken(state, { turn: 2, kind: "snapshot", text: "втор" });
    expect(state.shown).toBe("втор");
    expect(state.turn).toBe(2);
  });

  it("ignores stale chunks of an older turn", () => {
    const state = applyToken(waitingStream(), { turn: 2, kind: "delta", text: "новый" });
    expect(applyToken(state, { turn: 1, kind: "delta", text: "старый" })).toBe(state);
  });

  it("done chunk closes the stream keeping the final text", () => {
    const state = applyToken(waitingStream(), { turn: 1, kind: "done", text: "готово" });
    expect(state.phase).toBe("done");
    expect(state.shown).toBe("готово");
    expect(isBusy(state)).toBe(false);
  });

  it("несёт живые размышления и текущий инструмент до первого текста", () => {
    let state = applyToken(waitingStream(), {
      turn: 1,
      kind: "delta",
      text: "",
      reasoning: "сначала проверю конфиг",
      tool: "run_command",
      args: "ls -la",
    });
    expect(state.reasoning).toBe("сначала проверю конфиг");
    expect(state.tool).toBe("run_command");
    expect(state.args).toBe("ls -la");
    state = applyToken(state, { turn: 1, kind: "delta", text: "Нашёл причину" });
    expect(state.shown).toBe("Нашёл причину");
    // Смена хода сбрасывает и размышления, и инструмент.
    state = applyToken(state, { turn: 2, kind: "snapshot", text: "второй ход" });
    expect(state.reasoning).toBeUndefined();
    expect(state.tool).toBeUndefined();
  });

  it("captures failures", () => {
    const state = failStream("transport unavailable");
    expect(state.phase).toBe("error");
    expect(state.error).toBe("transport unavailable");
    expect(isBusy(state)).toBe(false);
  });

  it("terminal states ignore later deltas", () => {
    const done = completeStream(applyToken(waitingStream(), { turn: 1, kind: "delta", text: "текст" }));
    expect(done.phase).toBe("done");
    expect(applyToken(done, { turn: 1, kind: "delta", text: "ещё" })).toBe(done);
  });

  it("user cancel closes the stream to a terminal state", () => {
    const streamed = applyToken(waitingStream(), { turn: 1, kind: "delta", text: "hello" });
    const state = cancelStream(streamed);
    expect(state.phase).toBe("done");
    expect(state.shown).toBe("hello");
    expect(isBusy(state)).toBe(false);
    // Ожидание тоже закрывается — индикатор не висит после остановки.
    expect(cancelStream(waitingStream()).phase).toBe("done");
  });
});

describe("streaming: происхождение хода (R-06)", () => {
  it("ход диалога помечается conversation и не смешивается с ходом Run", () => {
    const conversation = applyToken(waitingStream(), {
      turn: 1,
      kind: "delta",
      text: "x",
      run_id: "conversation:conv-1:msg-1",
    });
    expect(conversation.origin).toBe("conversation");

    const run = applyToken(waitingStream("run", "run-7"), {
      turn: 1,
      kind: "delta",
      text: "y",
      run_id: "run-7",
    });
    expect(run.origin).toBe("run");
    expect(run.originId).toBe("run-7");
  });

  it("смена источника потока обновляет происхождение хода", () => {
    let state = applyToken(waitingStream("conversation"), {
      turn: 1,
      kind: "delta",
      text: "a",
      run_id: "conversation:conv-1:msg-1",
    });
    state = applyToken(state, { turn: 2, kind: "snapshot", text: "b", run_id: "run-2" });
    expect(state.origin).toBe("run");
    expect(state.originId).toBe("run-2");
  });

  it("восстановление после завершения сохраняет показанное", () => {
    let state = applyToken(waitingStream("run", "run-1"), { turn: 1, kind: "delta", text: "текст" });
    state = cancelStream(state);
    expect(state.phase).toBe("done");
    expect(state.shown).toBe("текст");
    state = applyToken(state, { turn: 2, kind: "delta", text: "после закрытия" });
    expect(state.shown).toBe("текст");
    expect(completeStream(state).phase).toBe("done");
  });
});

describe("streaming: thinking digest (метка размышлений)", () => {
  it("метка приходит отдельным событием kind=label и держится в рамках хода", () => {
    let state = applyToken(waitingStream(), {
      turn: 1,
      kind: "delta",
      text: "",
      reasoning: "изучаю конфигурацию",
    });
    expect(state.reasoningAt).toBeDefined();
    state = applyToken(state, {
      turn: 1,
      kind: "label",
      text: "",
      thinking_label: "Проверяю настройки сборки",
    });
    expect(state.label).toBe("Проверяю настройки сборки");
    // Дельты без лейбла и без reasoning его не стирают.
    state = applyToken(state, { turn: 1, kind: "delta", text: "Частично готово" });
    expect(state.label).toBe("Проверяю настройки сборки");
    expect(state.reasoning).toBeUndefined();
    expect(state.shown).toBe("Частично готово");
  });

  it("пустой лейбл в чанке не затирает предыдущий в рамках хода", () => {
    let state = applyToken(waitingStream(), {
      turn: 1,
      kind: "label",
      text: "",
      thinking_label: "Ищу причину",
    });
    expect(state.label).toBe("Ищу причину");
    state = applyToken(state, { turn: 1, kind: "delta", text: "x", thinking_label: "" });
    expect(state.label).toBe("Ищу причину");
  });

  it("смена хода сбрасывает лейбл и счётчик секунд рассуждения", () => {
    let state = applyToken(waitingStream(), {
      turn: 1,
      kind: "delta",
      text: "",
      reasoning: "первый ход думает",
    });
    state = applyToken(state, { turn: 1, kind: "label", text: "", thinking_label: "Мысль №1" });
    expect(state.label).toBe("Мысль №1");
    expect(state.reasoningAt).toBeDefined();
    // Смена хода без нового reasoning: и лейбл, и счётчик сброшены.
    state = applyToken(state, { turn: 2, kind: "snapshot", text: "" });
    expect(state.label).toBeUndefined();
    expect(state.reasoningAt).toBeUndefined();
    // Первый непустой reasoning нового хода запускает счётчик заново.
    state = applyToken(state, { turn: 2, kind: "delta", text: "", reasoning: "второй ход" });
    expect(state.reasoningAt).toBeDefined();
  });

  it("рассуждение куммулятивно: reasoningAt фиксируется на первом непустом", () => {
    let state = applyToken(waitingStream(), {
      turn: 1,
      kind: "delta",
      text: "",
      reasoning: "шаг 1",
    });
    const at = state.reasoningAt;
    expect(at).toBeDefined();
    state = applyToken(state, {
      turn: 1,
      kind: "delta",
      text: "",
      reasoning: "шаг 1 шаг 2",
    });
    expect(state.reasoning).toBe("шаг 1 шаг 2");
    expect(state.reasoningAt).toBe(at);
  });
});
