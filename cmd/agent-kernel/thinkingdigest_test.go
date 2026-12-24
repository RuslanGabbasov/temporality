package main

// Тесты thinking digest: сжатие по порогам и троттлингу, санитайзинг ответа,
// промпт с якорем языка, устойчивость к ошибкам модели (§5.3).

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/kernel/llm"
)

// fakeDigestCompleter перехватывает вызов модели: фиксирует промпт, отдаёт
// заготовленный ответ или ошибку.
type fakeDigestCompleter struct {
	calls     int
	lastSys   string
	lastUser  string
	content   string
	err       error
	maxTokens int
}

func (f *fakeDigestCompleter) Complete(ctx context.Context, messages []llm.Message, tools []llm.ToolDef, options ...llm.Option) (llm.Completion, error) {
	f.calls++
	if len(messages) > 0 {
		f.lastSys = messages[0].Content
		f.lastUser = messages[len(messages)-1].Content
	}
	if f.err != nil {
		return llm.Completion{}, f.err
	}
	return llm.Completion{Content: f.content}, nil
}

func TestSanitizeThinkingDigest(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"  сравнивает варианты миграции  ", "сравнивает варианты миграции"},
		{"\"проверяет конфигурацию деплоя.\"", "проверяет конфигурацию деплоя"},
		{"- читает логи nginx", "читает логи nginx"},
		{"первая строка\nвторая строка", "первая строка"},
		{"", ""},
		{"   \n\n  ", ""},
	}
	for _, tc := range cases {
		if got := sanitizeThinkingDigest(tc.in); got != tc.want {
			t.Errorf("sanitize(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	got := sanitizeThinkingDigest(strings.Repeat("ы", 300))
	if runes := len([]rune(got)); runes > thinkingDigestLabelRunes+1 {
		t.Errorf("sanitize long = %d runes, want ≤ %d+1 (ellipsis)", runes, thinkingDigestLabelRunes)
	}
}

func TestClipThinkingDigest(t *testing.T) {
	if got := clipThinkingDigest("строка1\nстрока2\r\nстрока3", 20); len([]rune(got)) > 21 {
		t.Errorf("clip = %q (%d runes), want ≤ 20+ellipsis", got, len([]rune(got)))
	}
	if got := clipThinkingDigest("короткий", 20); got != "короткий" {
		t.Errorf("clip short = %q", got)
	}
}

func newTestDigestWorker(bus *agent.TokenBus, fake *fakeDigestCompleter) *thinkingDigestWorker {
	return &thinkingDigestWorker{
		deps: ThinkingDigestDeps{
			Tokens: bus,
			Model: func(ctx context.Context) (*llm.Client, error) {
				return nil, nil
			},
		},
		completeFn: func(ctx context.Context, client thinkingDigestCompleter, anchor, reasoning string) (string, error) {
			completion, err := fake.Complete(ctx, []llm.Message{{Role: "system"}, {Role: "user", Content: anchor + "|" + reasoning}}, nil)
			if err != nil {
				return "", err
			}
			return sanitizeThinkingDigest(completion.Content), nil
		},
		state: map[string]*thinkingDigestState{},
		done:  make(chan struct{}),
	}
}

// TestThinkingDigestCompressLifecycle — первый вызов по порогу, повторный
// только по приросту и интервалу, смена хода сбрасывает троттлинг, потолок
// на сегмент, лейбл публикуется в шину.
func TestThinkingDigestCompressLifecycle(t *testing.T) {
	bus := agent.NewTokenBus()
	_, _, cancel := bus.Subscribe("run-x")
	defer cancel()
	fake := &fakeDigestCompleter{content: "сравнивает варианты миграции"}
	w := newTestDigestWorker(bus, fake)
	long := strings.Repeat("размышление о миграции ", 60) // > 400 символов
	// Шина должна знать текущий ход: в реальности рассуждение приходит дельтами
	// до первого вызова воркера (порог 400 символов).
	bus.Publish("run-x", 1, "", long)

	// Первый вызов: лейбл уходит в шину.
	w.compress(context.Background(), agent.ReasoningRun{RunID: "run-x", Turn: 1, Reasoning: long})
	if fake.calls != 1 {
		t.Fatalf("calls = %d, want 1", fake.calls)
	}
	if _, snapshot, _ := bus.Subscribe("run-x"); snapshot.Label == "" {
		t.Fatal("published label missing from bus snapshot")
	}

	// Без прироста повторного вызова нет.
	w.compress(context.Background(), agent.ReasoningRun{RunID: "run-x", Turn: 1, Reasoning: long})
	if fake.calls != 1 {
		t.Fatalf("no-growth rerun: calls = %d, want still 1", fake.calls)
	}

	// Прирост есть, но интервал не прошёл (lastCall только что).
	w.compress(context.Background(), agent.ReasoningRun{RunID: "run-x", Turn: 1, Reasoning: long + strings.Repeat("ещё ", 300)})
	if fake.calls != 1 {
		t.Fatalf("interval rerun: calls = %d, want still 1", fake.calls)
	}

	// Смена хода сбрасывает троттлинг и счётчик лейблов.
	w.compress(context.Background(), agent.ReasoningRun{RunID: "run-x", Turn: 2, Reasoning: long})
	if fake.calls != 2 {
		t.Fatalf("turn change: calls = %d, want 2", fake.calls)
	}

	// Промпт несёт якорь и рассуждение (фейк пишет их в user как "anchor|reasoning");
	// интервал троттлинга симулируем прошедшим временем.
	if st, ok := w.state["run-x"]; ok {
		st.lastCall = time.Now().Add(-time.Minute)
	}
	w.compress(context.Background(), agent.ReasoningRun{RunID: "run-x", Turn: 2, Anchor: "перенеси базу", Reasoning: long + strings.Repeat("проверяю конфиги ", 60)})
	if fake.calls != 3 {
		t.Fatalf("anchor call: calls = %d, want 3", fake.calls)
	}
	if !strings.HasPrefix(fake.lastUser, "перенеси базу|") {
		t.Fatalf("prompt lost anchor: %q", fake.lastUser[:min(40, len(fake.lastUser))])
	}
}

// TestThinkingDigestModelError — ошибка модели не влияет на цикл: состояние
// продвигается (троттлинг работает), лейбл не публикуется.
func TestThinkingDigestModelError(t *testing.T) {
	bus := agent.NewTokenBus()
	_, _, cancel := bus.Subscribe("run-x")
	defer cancel()
	fake := &fakeDigestCompleter{err: context.DeadlineExceeded}
	w := newTestDigestWorker(bus, fake)
	long := strings.Repeat("размышление ", 60)

	w.compress(context.Background(), agent.ReasoningRun{RunID: "run-x", Turn: 1, Reasoning: long})
	st := w.state["run-x"]
	if st.labels != 1 || st.failed != 1 {
		t.Fatalf("after failed compress: labels=%d failed=%d, want 1/1", st.labels, st.failed)
	}
	_, snapshot, _ := bus.Subscribe("run-x")
	if snapshot.Label != "" {
		t.Fatalf("failed generation published label %q", snapshot.Label)
	}
}

// TestThinkingDigestDirectTurn — прямой ход диалога (turn 0: весь ход живёт
// одним сегментом шины) получает лейбл наравне с ранами; фильтр хода в шине
// исключал такие ходы молча (инцидент 2026-12-24: в чате дайджест не являлся).
func TestThinkingDigestDirectTurn(t *testing.T) {
	key := conversationTokenStreamKey("conv-1", "msg-1")
	bus := agent.NewTokenBus()
	ch, _, cancel := bus.Subscribe(key)
	defer cancel()
	fake := &fakeDigestCompleter{content: "читает историю переписки"}
	w := newTestDigestWorker(bus, fake)
	long := strings.Repeat("размышление о запросе ", 60)
	// Как в рантайме: рассуждение публикуется с ходом 0 до вызова воркера.
	bus.Publish(key, 0, "", long)

	runs := bus.ReasoningRuns(thinkingDigestMinReasoning)
	if len(runs) != 1 || runs[0].Turn != 0 {
		t.Fatalf("reasoning runs = %+v, want the turn-0 conversation run", runs)
	}
	w.compress(context.Background(), runs[0])
	if fake.calls != 1 {
		t.Fatalf("calls = %d, want 1", fake.calls)
	}
	_, snapshot, _ := bus.Subscribe(key)
	if snapshot.Label == "" {
		t.Fatal("direct-turn label missing from bus snapshot")
	}
	// PublishLabel с ходом 0 обязан совпасть с сегментом и уйти подписчику.
	bus.PublishLabel(key, 0, "повторный лейбл")
	bus.Publish(key, 0, "ещё текст", "") // будит канал подписчика
	var gotLabel bool
	for i := 0; i < 8 && !gotLabel; i++ {
		select {
		case ev := <-ch:
			gotLabel = ev.Type == "label" && ev.Label == "повторный лейбл"
		case <-time.After(time.Second):
			t.Fatal("label event did not reach the subscriber")
		}
	}
	if !gotLabel {
		t.Fatal("label event missing from subscriber channel")
	}
}

// TestThinkingDigestTurnCap — потолок вызовов на один сегмент хода.
func TestThinkingDigestTurnCap(t *testing.T) {
	bus := agent.NewTokenBus()
	fake := &fakeDigestCompleter{content: "лейбл"}
	w := newTestDigestWorker(bus, fake)
	long := strings.Repeat("размышление ", 60)
	for i := 0; i < thinkingDigestMaxPerTurn+3; i++ {
		// Между вызовами «прошло время и рассуждение выросло», но счётчик
		// лейблов ведёт сам воркер — кап обязан остановить его на потолке.
		if st, ok := w.state["run-x"]; ok {
			st.lastCall = time.Now().Add(-time.Minute)
			st.lastLen = 0
		}
		w.compress(context.Background(), agent.ReasoningRun{RunID: "run-x", Turn: 1, Reasoning: long})
	}
	if st := w.state["run-x"]; st.labels != thinkingDigestMaxPerTurn {
		t.Fatalf("cap: labels=%d, want %d", st.labels, thinkingDigestMaxPerTurn)
	}
	if fake.calls != thinkingDigestMaxPerTurn {
		t.Fatalf("cap: calls=%d, want %d", fake.calls, thinkingDigestMaxPerTurn)
	}
}

// TestThinkingDigestCompletePromptShape — реальный complete(): якорь в
// промпте, хвост рассуждения обрезан до потолка, санитайзинг применён.
func TestThinkingDigestCompletePromptShape(t *testing.T) {
	w := &thinkingDigestWorker{deps: ThinkingDigestDeps{}}
	fake := &fakeDigestCompleter{content: "  проверяет конфигурацию деплоя.  "}
	anchor := strings.Repeat("я", thinkingDigestAnchorMax+50)
	tail := strings.Repeat("х", thinkingDigestTail+500)

	label, err := w.complete(context.Background(), fake, anchor, tail)
	if err != nil {
		t.Fatalf("complete error: %v", err)
	}
	if label != "проверяет конфигурацию деплоя" {
		t.Fatalf("label = %q", label)
	}
	if !strings.Contains(fake.lastUser, "Последнее сообщение пользователя:") {
		t.Fatalf("prompt lost anchor header: %q", fake.lastUser[:min(80, len(fake.lastUser))])
	}
	if runes := len([]rune(fake.lastUser)); runes > thinkingDigestAnchorMax+thinkingDigestTail+100 {
		t.Fatalf("prompt too long: %d runes", runes)
	}
	if fake.maxTokens != 0 {
		t.Fatalf("unexpected maxTokens echo: %d", fake.maxTokens)
	}
}

// TestThinkingDigestStartNoDeps — без шины или модели воркер не стартует
// (нулевые зависимости — no-op стоп-функция).
func TestThinkingDigestStartNoDeps(t *testing.T) {
	if stop := StartThinkingDigestWorker(context.Background(), ThinkingDigestDeps{}); stop == nil {
		t.Fatal("nil stop func")
	}
	if stop := StartThinkingDigestWorker(context.Background(), ThinkingDigestDeps{
		Tokens: agent.NewTokenBus(),
		Model: func(ctx context.Context) (*llm.Client, error) {
			return nil, nil
		},
	}); stop == nil {
		t.Fatal("nil stop func with deps")
	}
}
