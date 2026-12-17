package agent

// Потоковая передача вывода операции (docs/uee-execution-control-fixes.md §9.1):
// контракт чанков, sequence и честных маркеров потери живёт здесь, рядом с
// реестром; HTTP/SSE-слой (consoleapi.go) только сериализует фреймы.

// ForwardConsoleFrames разбирает канал подписчика и отдаёт фреймы потребителю
// (SSE, WS-мост): stdout/stderr — с sequence, потеря чанков (медленный
// потребитель — разрыв sequence в live-потоке; вытесненный replay — Gap-маркер
// реестра) превращается во фрейм dropped {"from_seq","to_seq","dropped"} до
// того, как потребитель увидит данные после дыры (§9.1 «отображение потери
// части вывода»). Возвращает последнюю доставленную позицию — по ней слой
// выше добирает хвостовые потери до done-фрейма (StreamConsole).
func ForwardConsoleFrames(sub ConsoleSubscription, emit func(event string, payload map[string]any)) int64 {
	lastSeq := sub.FromSeq
	for chunk := range sub.Events {
		switch {
		case chunk.Gap:
			// Маркер потери из реестра (вытесненный replay / дропы
			// медленного потребителя): диапазон адресный.
			emit("dropped", map[string]any{
				"from_seq": chunk.GapFrom, "to_seq": chunk.GapTo,
				"dropped": chunk.GapTo - chunk.GapFrom + 1,
			})
			lastSeq = chunk.GapTo
		case chunk.Seq > lastSeq+1:
			// Разрыв в live-потоке: фреймы потеряны буфером подписчика.
			emit("dropped", map[string]any{
				"from_seq": lastSeq + 1, "to_seq": chunk.Seq - 1,
				"dropped": chunk.Seq - lastSeq - 1,
			})
			emit(chunk.Stream, map[string]any{"chunk": chunk.Chunk, "seq": chunk.Seq})
			lastSeq = chunk.Seq
		default:
			emit(chunk.Stream, map[string]any{"chunk": chunk.Chunk, "seq": chunk.Seq})
			lastSeq = chunk.Seq
		}
	}
	return lastSeq
}

// StreamConsole — полный контракт потока операции (§9.1):
//
//   - stdout/stderr — терминальный вывод с sequence;
//   - dropped — честные маркеры потери части вывода (включая хвостовые потери
//     медленного потребителя между последним доставленным sequence и концом);
//   - done — событие жизненного цикла операции: код выхода и финальный cursor
//     (last_seq), с которого продолжает клиент.
//
// Разделение вывода и жизненного цикла (§9.1): данные и служебные фреймы не
// смешиваются — потребитель рисует их в разных местах.
func StreamConsole(sub ConsoleSubscription, snapshot func() (ConsoleState, bool), emit func(event string, payload map[string]any)) {
	lastSeq := ForwardConsoleFrames(sub, emit)
	state, ok := snapshot()
	if ok {
		if state.LastSeq > lastSeq {
			// Хвостовые потери: буфер подписчика был полон до самого конца.
			emit("dropped", map[string]any{
				"from_seq": lastSeq + 1, "to_seq": state.LastSeq,
				"dropped": state.LastSeq - lastSeq,
			})
		}
		payload := map[string]any{"last_seq": state.LastSeq}
		if state.ExitCode != nil {
			payload["exit_code"] = *state.ExitCode
		}
		emit("done", payload)
		return
	}
	emit("done", map[string]any{"last_seq": lastSeq})
}
