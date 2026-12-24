package main

// Thinking digest — эфемерная суть размышлений (docs/agent-observability.md
// §5.1 механизм C, §5.3 троттлинг): пока модель думает, дешёвый вызов сжимает
// хвост рассуждений в одну фразу на языке пользователя — «о чём модель сейчас
// думает». Лейбл живёт только в TokenBus (как токены, в журнал не попадает) и
// уходит подписчикам token_stream: веб-SSE шлёт событие "label", десктопный
// token_stream несёт поле thinking_label.
//
// Ограничения стоимости и частоты:
//   - скан шины каждые 3 с, но LLM-вызов не чаще thinkingDigestMinInterval;
//   - первый вызов — только когда рассуждение переросло порог осмысленности
//     (короткие размышления дешевле показать как есть);
//   - повторный вызов — только при заметном приросте текста рассуждения;
//   - потолок вызовов на сегмент хода; лейблы генерируются только для ходов
//     с подписчиками (никто не смотрит — никто не платит);
//   - ошибка генерации не влияет на исполнение: лог + фоллбек UI на сырой
//     хвост рассуждений.

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/kernel/llm"
)

const (
	// Скан шины: чаще бессмысленно — лейбл всё равно троттлится.
	thinkingDigestScanInterval = 3 * time.Second
	// Ниже этого порога суть не извлекаем: размышление ещё не сложилось.
	thinkingDigestMinReasoning = 400
	// Повторный вызов — не чаще и только при приросте рассуждения.
	thinkingDigestMinInterval  = 10 * time.Second
	thinkingDigestGrowth       = 600
	// Потолок вызовов на один сегмент хода: длинное размышление (~2 мин)
	// даёт 6–12 обновлений на 10-секундном интервале — 8 хватает.
	thinkingDigestMaxPerTurn = 8
	// Хвост рассуждения и якорь в промпте: больше модели не нужно.
	thinkingDigestTail      = 1200
	thinkingDigestAnchorMax = 300
	// Потолок длины ответа и строки лейбла.
	thinkingDigestMaxTokens  = 64
	thinkingDigestLabelRunes = 120
	thinkingDigestTimeout    = 20 * time.Second
)

const thinkingDigestSystemPrompt = `Ты сжимаешь внутренние размышления ИИ-агента для строки прогресса в интерфейсе наблюдателя. Верни ОДНУ фразу настоящего времени — о чём агент думает сейчас: тема или намерение текущего момента. Правила:
1. Ответ на языке ПОСЛЕДНЕГО СООБЩЕНИЯ ПОЛЬЗОВАТЕЛЯ (якорь); если якорь пуст — по языку размышлений.
2. Не пересказывай цепочку рассуждений и не раскрывай её детали — только суть: «проверяет конфигурацию деплоя», «сравнивает варианты миграции».
3. Не выдумывай факты и не представляй гипотезы как решения.
4. Без кавычек, markdown и точки в конце. Максимум 90 символов.`

// ThinkingDigestDeps — зависимости StartThinkingDigestWorker.
type ThinkingDigestDeps struct {
	Tokens *agent.TokenBus
	// Model — резолвер дешёвой модели (тот же qualityModelClient, что у
	// аннотаций: env-гейтвей или судья установки).
	Model func(ctx context.Context) (*llm.Client, error)
	Log   *slog.Logger
}

// thinkingDigestCompleter — минимальный интерфейс вызова модели: *llm.Client
// удовлетворяет ему, тесты подставляют фейк.
type thinkingDigestCompleter interface {
	Complete(ctx context.Context, messages []llm.Message, tools []llm.ToolDef, options ...llm.Option) (llm.Completion, error)
}

// StartThinkingDigestWorker запускает цикл сжатия размышлений; возвращает
// стоп-функцию. Нулевые зависимости (нет шины или модели) — воркер не
// стартует: дайджест — опциональное улучшение поверх сырых размышлений.
func StartThinkingDigestWorker(ctx context.Context, deps ThinkingDigestDeps) func() {
	if deps.Tokens == nil || deps.Model == nil {
		return func() {}
	}
	w := &thinkingDigestWorker{
		deps:  deps,
		state: map[string]*thinkingDigestState{},
		done:  make(chan struct{}),
	}
	go w.loop(ctx)
	return func() { close(w.done) }
}

type thinkingDigestWorker struct {
	deps  ThinkingDigestDeps
	mu    sync.Mutex
	state map[string]*thinkingDigestState
	done  chan struct{}
	// complete — точка подмены вызова модели в тестах; nil значит «использовать
	// w.complete метод с резолвером из deps».
	completeFn func(ctx context.Context, client thinkingDigestCompleter, anchor, reasoning string) (string, error)
}

// thinkingDigestState — троттлинг на сегмент хода. Ключ — runID шины
// (bgtask-ран или conversation:<hash>:<hash>); смена хода сбрасывает счётчики.
type thinkingDigestState struct {
	turn       int
	lastCall   time.Time
	lastLen    int
	labels     int
	failed     int
	lastBrowse time.Time
}

func (w *thinkingDigestWorker) loop(ctx context.Context) {
	ticker := time.NewTicker(thinkingDigestScanInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.done:
			return
		case <-ticker.C:
			w.tickOnce(ctx)
		}
	}
}

// tickOnce — один скан шины: сжатие + чистка состояния усохших ключей.
func (w *thinkingDigestWorker) tickOnce(ctx context.Context) {
	runs := w.deps.Tokens.ReasoningRuns(thinkingDigestMinReasoning)
	seen := map[string]bool{}
	for _, run := range runs {
		seen[run.RunID] = true
		w.compress(ctx, run)
	}
	w.mu.Lock()
	now := time.Now()
	for key, st := range w.state {
		if !seen[key] && now.Sub(st.lastBrowse) > 2*thinkingDigestScanInterval {
			delete(w.state, key)
		}
	}
	w.mu.Unlock()
}

func (w *thinkingDigestWorker) compress(ctx context.Context, run agent.ReasoningRun) {
	w.mu.Lock()
	st, ok := w.state[run.RunID]
	if !ok {
		st = &thinkingDigestState{}
		w.state[run.RunID] = st
	}
	st.lastBrowse = time.Now()
	if st.turn != run.Turn {
		// Новый сегмент хода: счётчики заново, лейбл шина уже сбросила.
		st.turn, st.lastCall, st.lastLen, st.labels, st.failed = run.Turn, time.Time{}, 0, 0, 0
	}
	if st.labels >= thinkingDigestMaxPerTurn {
		w.mu.Unlock()
		return
	}
	if !st.lastCall.IsZero() {
		if now := time.Now(); now.Sub(st.lastCall) < thinkingDigestMinInterval || len(run.Reasoning)-st.lastLen < thinkingDigestGrowth {
			w.mu.Unlock()
			return
		}
	}
	st.lastCall = time.Now()
	st.lastLen = len(run.Reasoning)
	st.labels++
	model := w.deps.Model
	completeFn := w.completeFn
	w.mu.Unlock()

	var label string
	var err error
	if completeFn != nil {
		label, err = completeFn(ctx, nil, run.Anchor, run.Reasoning)
	} else {
		label, err = w.generate(ctx, model, run.Anchor, run.Reasoning)
	}
	if err != nil {
		w.mu.Lock()
		st.failed++
		w.mu.Unlock()
		if w.deps.Log != nil {
			w.deps.Log.Debug("thinking digest: generation failed", "key", run.RunID, "turn", run.Turn, "error", err.Error())
		}
		return
	}
	if label == "" {
		return
	}
	w.deps.Tokens.PublishLabel(run.RunID, run.Turn, label)
}

// generate — один дешёвый вызов сжатия; пустая строка значит «модель не
// дала осмысленной фразы». purpose отделяет токены дайджеста от живых ходов.
func (w *thinkingDigestWorker) generate(ctx context.Context, resolve func(context.Context) (*llm.Client, error), anchor, reasoning string) (string, error) {
	client, err := resolve(ctx)
	if err != nil {
		return "", err
	}
	if client == nil {
		return "", errThinkingDigestNoModel
	}
	return w.complete(ctx, client, anchor, reasoning)
}

// complete — вызов модели с собранным промптом и санитайзингом ответа.
func (w *thinkingDigestWorker) complete(ctx context.Context, client thinkingDigestCompleter, anchor, reasoning string) (string, error) {
	callCtx, cancel := context.WithTimeout(llm.WithUsagePurpose(ctx, "thinking_digest"), thinkingDigestTimeout)
	defer cancel()
	prompt := strings.NewReplacer("\r", "").Replace(reasoning)
	if runes := []rune(prompt); len(runes) > thinkingDigestTail {
		prompt = string(runes[len(runes)-thinkingDigestTail:])
	}
	user := "Размышления (хвост):\n" + prompt
	if anchor != "" {
		user = "Последнее сообщение пользователя: " + clipThinkingDigest(anchor, thinkingDigestAnchorMax) + "\n\n" + user
	}
	completion, err := client.Complete(callCtx, []llm.Message{
		{Role: "system", Content: thinkingDigestSystemPrompt},
		{Role: "user", Content: user},
	}, nil, llm.WithMaxTokens(thinkingDigestMaxTokens))
	if err != nil {
		return "", err
	}
	return sanitizeThinkingDigest(completion.Content), nil
}

func clipThinkingDigest(text string, max int) string {
	text = strings.TrimSpace(strings.NewReplacer("\r", "", "\n", " ").Replace(text))
	if runes := []rune(text); len(runes) > max {
		return string(runes[:max]) + "…"
	}
	return text
}

// sanitizeThinkingDigest чистит ответ модели: одна строка без markdown-мусора,
// укороченная до потолка. Пустой результат — «лейбла нет», UI покажет фоллбек.
func sanitizeThinkingDigest(text string) string {
	text = strings.TrimSpace(text)
	text = strings.Trim(text, "\"`“”«»*")
	// Многострочный ответ — берём первую содержательную строку: лейбл один.
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r", ""), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		line = strings.TrimPrefix(line, "- ")
		line = strings.TrimPrefix(line, "* ")
		line = strings.TrimSuffix(line, ".")
		if runes := []rune(line); len(runes) > thinkingDigestLabelRunes {
			line = string(runes[:thinkingDigestLabelRunes])
			if r, _ := utf8.DecodeLastRuneInString(line); r != 0 {
				line += "…"
			}
		}
		return line
	}
	return ""
}

var errThinkingDigestNoModel = errors.New("thinking digest: model resolver returned no client")
