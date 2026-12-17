package agent

// Тесты потоковой передачи вывода (docs/uee-execution-control-fixes.md §9.2):
// длительная операция, несколько подписчиков, медленный клиент, потеря и
// восстановление, большой объём, завершение во время переподключения.

import (
	"strings"
	"testing"
)

// recordedFrame — записанный emit-фрейм StreamConsole.
type recordedFrame struct {
	Event   string
	Payload map[string]any
}

// streamFrames прогоняет подписчика через полный контракт потока (§9.1) и
// возвращает записанное (фреймы вывода, маркеры потери, done).
func streamFrames(c *Console, sub ConsoleSubscription) []recordedFrame {
	out := []recordedFrame{}
	StreamConsole(sub,
		func() (ConsoleState, bool) { return c.Snapshot("proj", "op-1") },
		func(event string, payload map[string]any) {
			out = append(out, recordedFrame{Event: event, Payload: payload})
		})
	return out
}

func dataSeq(frame recordedFrame) int64 {
	value, _ := frame.Payload["seq"].(int64)
	return value
}

func TestConsoleStreamResumesWithoutLossOrDuplicates(t *testing.T) {
	c := newTestConsole(1<<20, 1000)
	for i := 1; i <= 5; i++ {
		c.Write("proj", "op-1", "stdout", []byte(strings.Repeat("x", 3)))
	}
	// «Переподключение» с курсора 2: чанки 3..5 приходят ровно один раз.
	sub, ok := c.SubscribeFrom("proj", "op-1", 2)
	if !ok {
		t.Fatal("subscribe must attach")
	}
	c.Write("proj", "op-1", "stderr", []byte("live"))
	c.Done("proj", "op-1", 0)
	frames := streamFrames(c, sub)
	seqs := []int64{}
	for _, frame := range frames {
		if frame.Event == "dropped" {
			t.Fatalf("без потерь маркеров быть не должно: %+v", frame)
		}
		if frame.Event == "done" {
			continue
		}
		seq := dataSeq(frame)
		if seq <= 2 {
			t.Fatalf("дубли до курсора недопустимы: %+v", frame)
		}
		seqs = append(seqs, seq)
	}
	want := []int64{3, 4, 5, 6}
	if len(seqs) != len(want) {
		t.Fatalf("seq = %v, want %v", seqs, want)
	}
	for i := range want {
		if seqs[i] != want[i] {
			t.Fatalf("seq = %v, want %v", seqs, want)
		}
	}
	last := frames[len(frames)-1]
	if last.Event != "done" || last.Payload["last_seq"].(int64) != 6 {
		t.Fatalf("done несёт финальный cursor: %+v", last)
	}
}

func TestConsoleStreamEvictedReplayMarksGap(t *testing.T) {
	// Большой объём: replay-лог вытесняет ранние чанки, подписчик со старым
	// курсором получает честный маркер потери (§9.1), а не тихую дыру.
	c := newTestConsole(1<<20, 1000)
	c.replay = 8 // бюджет replay: последние 2 чанка по 4 байта
	for i := 1; i <= 6; i++ {
		c.Write("proj", "op-1", "stdout", []byte("abcd"))
	}
	sub, ok := c.SubscribeFrom("proj", "op-1", 1)
	if !ok {
		t.Fatal("subscribe must attach")
	}
	c.Done("proj", "op-1", 0)
	frames := streamFrames(c, sub)
	if len(frames) != 4 {
		t.Fatalf("frames = %+v, want gap + 2 чанка + done", frames)
	}
	gap := frames[0]
	if gap.Event != "dropped" || gap.Payload["from_seq"].(int64) != 2 || gap.Payload["to_seq"].(int64) != 4 {
		t.Fatalf("первый фрейм — маркер потери 2..4, got %+v", gap)
	}
	if dataSeq(frames[1]) != 5 || dataSeq(frames[2]) != 6 {
		t.Fatalf("после маркера идут оставшиеся чанки: %+v", frames)
	}
}

func TestConsoleStreamCursorAheadContinuesLive(t *testing.T) {
	c := newTestConsole(1<<20, 1000)
	c.Write("proj", "op-1", "stdout", []byte("one"))
	// Клиент «впереди» реестра (курсор больше реального): никаких ложных
	// маркеров — поток продолжается с новыми чанками.
	sub, ok := c.SubscribeFrom("proj", "op-1", 10)
	if !ok {
		t.Fatal("subscribe must attach")
	}
	c.Write("proj", "op-1", "stdout", []byte("two"))
	c.Done("proj", "op-1", 0)
	frames := streamFrames(c, sub)
	// done + «two» — без маркеров и без ложных дублей.
	if len(frames) != 2 {
		t.Fatalf("frames = %+v, want новый чанк + done", frames)
	}
	if frames[0].Event != "stdout" || frames[0].Payload["chunk"] != "two" {
		t.Fatalf("frames = %+v", frames)
	}
}

func TestConsoleSlowConsumerGetsInBandDropMarker(t *testing.T) {
	// Медленный клиент: буфер подписчика переполняется, чанки дропаются
	// (§9.1 «ограничение буфера медленного потребителя»); как только буфер
	// освобождается, подписчик получает адресный Gap-маркер потери.
	c := newTestConsole(1<<20, 1000)
	sub, ok := c.Subscribe("proj", "op-1", true)
	if !ok {
		t.Fatal("subscribe must attach")
	}
	for i := 0; i < consoleSubBuffer+10; i++ {
		c.Write("proj", "op-1", "stdout", []byte("x"))
	}
	// Потребитель «проснулся» и освободил место (2 чанка уже получены).
	<-sub.Events
	<-sub.Events
	// Следующий чанк ставит в очередь маркер потери перед своими данными.
	c.Write("proj", "op-1", "stdout", []byte("after"))
	c.Done("proj", "op-1", 0)

	// Поток продолжается с позиции 2 — как это делает клиент после
	// частичного чтения (§9.1 «продолжение с cursor/sequence»).
	resumed := ConsoleSubscription{Events: sub.Events, Cancel: sub.Cancel, FromSeq: 2}
	frames := streamFrames(c, resumed)
	sawGap := false
	for _, frame := range frames {
		if frame.Event != "dropped" {
			continue
		}
		sawGap = true
		from := frame.Payload["from_seq"].(int64)
		to := frame.Payload["to_seq"].(int64)
		if to != consoleSubBuffer+10 {
			t.Fatalf("маркер должен покрывать все потерянные чанки до %d: %+v", consoleSubBuffer+10, frame)
		}
		if from <= 2 {
			t.Fatalf("маркер начинается после доставленного: %+v", frame)
		}
		if frame.Payload["dropped"].(int64) != to-from+1 {
			t.Fatalf("счётчик маркера = %v, want %d", frame.Payload["dropped"], to-from+1)
		}
	}
	if !sawGap {
		t.Fatalf("потеря должна быть помечена, frames: %+v", frames)
	}
}

func TestConsoleStreamTrailingLossMarkedBeforeDone(t *testing.T) {
	// Хвостовые потери (последние чанки не влезли в буфер до самого конца)
	// добираются маркером перед done-фреймом — клиент узнаёт о потере до
	// финального события жизненного цикла.
	c := newTestConsole(1<<20, 1000)
	sub, _ := c.Subscribe("proj", "op-1", true)
	total := consoleSubBuffer + 5
	for i := 0; i < total; i++ {
		c.Write("proj", "op-1", "stdout", []byte("y"))
	}
	c.Done("proj", "op-1", 0)
	frames := streamFrames(c, sub)
	last := frames[len(frames)-1]
	penultimate := frames[len(frames)-2]
	if last.Event != "done" || last.Payload["last_seq"].(int64) != int64(total) {
		t.Fatalf("done несёт финальный cursor: %+v", last)
	}
	if penultimate.Event != "dropped" || penultimate.Payload["to_seq"].(int64) != int64(total) {
		t.Fatalf("хвостовая потеря маркируется перед done: %+v", penultimate)
	}
	// Баланс честный: доставлено + потеряно = написано.
	delivered, lost := int64(0), int64(0)
	for _, frame := range frames {
		switch frame.Event {
		case "dropped":
			lost += frame.Payload["dropped"].(int64)
		case "stdout", "stderr":
			delivered++
		}
	}
	if delivered+lost != int64(total) {
		t.Fatalf("доставлено %d + потеряно %d != %d", delivered, lost, total)
	}
}

func TestConsoleStreamLongOperationKeepsOrderAndSeparatesLifecycle(t *testing.T) {
	// Длительная операция: чанки stdout/stderr чередуются, порядок и
	// нумерация сохраняются, done — отдельное событие жизненного цикла
	// (§9.1 «разделение терминального вывода и событий жизненного цикла»).
	c := newTestConsole(1<<20, 1000)
	sub, _ := c.Subscribe("proj", "op-1", true)
	for i := 0; i < 100; i++ {
		stream := "stdout"
		if i%2 == 1 {
			stream = "stderr"
		}
		c.Write("proj", "op-1", stream, []byte("chunk"))
	}
	c.Done("proj", "op-1", 3)
	frames := streamFrames(c, sub)
	if len(frames) != 101 {
		t.Fatalf("frames = %d, want 100 + done", len(frames))
	}
	for i, frame := range frames[:100] {
		if dataSeq(frame) != int64(i+1) {
			t.Fatalf("frame[%d].seq = %v", i, frame.Payload["seq"])
		}
		if frame.Event != "stdout" && frame.Event != "stderr" {
			t.Fatalf("терминальный вывод не смешивается с жизненным циклом: %+v", frame)
		}
	}
	done := frames[100]
	if done.Event != "done" || done.Payload["exit_code"].(int) != 3 || done.Payload["last_seq"].(int64) != 100 {
		t.Fatalf("done = %+v", done)
	}
}

func TestConsoleStreamMultipleSubscribers(t *testing.T) {
	// Несколько подписчиков (§9.2): оба получают одинаковый поток с sequence.
	c := newTestConsole(1<<20, 1000)
	a, _ := c.Subscribe("proj", "op-1", true)
	b, _ := c.SubscribeFrom("proj", "op-1", 0)
	for i := 1; i <= 3; i++ {
		c.Write("proj", "op-1", "stdout", []byte("z"))
	}
	c.Done("proj", "op-1", 0)
	for name, sub := range map[string]ConsoleSubscription{"a": a, "b": b} {
		frames := streamFrames(c, sub)
		seqs := []int64{}
		for _, frame := range frames {
			if frame.Event == "stdout" {
				seqs = append(seqs, dataSeq(frame))
			}
		}
		if len(seqs) != 3 || seqs[0] != 1 || seqs[2] != 3 {
			t.Fatalf("подписчик %s: seq = %v", name, seqs)
		}
	}
}

func TestConsoleStreamCompletionDuringReconnectDeliversTailAndDone(t *testing.T) {
	// Завершение операции во время переподключения (§9.2): клиент вернулся
	// после done — получает недостающий хвост и done с кодом выхода.
	c := newTestConsole(1<<20, 1000)
	c.Write("proj", "op-1", "stdout", []byte("first"))
	c.Write("proj", "op-1", "stdout", []byte("second"))
	c.Done("proj", "op-1", 7)

	sub, ok := c.SubscribeFrom("proj", "op-1", 1)
	if !ok {
		t.Fatal("subscribe must attach")
	}
	frames := streamFrames(c, sub)
	if len(frames) != 2 {
		t.Fatalf("frames = %+v, want хвост + done", frames)
	}
	if frames[0].Payload["chunk"] != "second" || dataSeq(frames[0]) != 2 {
		t.Fatalf("хвост = %+v", frames[0])
	}
	if frames[1].Event != "done" || frames[1].Payload["exit_code"].(int) != 7 || frames[1].Payload["last_seq"].(int64) != 2 {
		t.Fatalf("done = %+v", frames[1])
	}
}

func TestConsoleSnapshotExposesStreamCursor(t *testing.T) {
	// Snapshot при открытии Live View (§9.1) несёт cursor потока, с которого
	// продолжается подписка.
	c := newTestConsole(1<<20, 1000)
	c.Write("proj", "op-1", "stdout", []byte("a"))
	c.Write("proj", "op-1", "stderr", []byte("b"))
	state, ok := c.Snapshot("proj", "op-1")
	if !ok {
		t.Fatal("snapshot must resolve")
	}
	if state.LastSeq != 2 || state.OldestSeq != 1 || state.DroppedChunks != 0 {
		t.Fatalf("cursor snapshot: %+v", state)
	}
	c.replay = 2
	c.Write("proj", "op-1", "stdout", []byte("ccc"))
	state, _ = c.Snapshot("proj", "op-1")
	if state.DroppedChunks == 0 || state.OldestSeq == 0 {
		t.Fatalf("вытеснение replay должно быть видно в snapshot: %+v", state)
	}
}
