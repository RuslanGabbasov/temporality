package main

// LLM-аннотации Activity — механизм B (docs/uee-execution-control-fixes.md §7).
//
// Асинхронный воркер читает новые события рана после курсора, собирает
// компактный контекст (новые события + план/граф + статус Run — не весь
// ledger), вызывает модель с версионированным промптом и записывает
// аннотации в журнал событий производными событиями annotation.<тип> с
// data.activity (тот же формат, что ожидает нормализатор
// observation/activity) и related_event_ids.
//
// Ограничения §7.4:
//   - промпт запрещает Chain of Thought и выдачу гипотез за факты; в журнал
//     попадает только текст аннотации;
//   - каждая аннотация обязана ссылаться на события-основания — аннотации без
//     валидных related_event_ids отбрасываются;
//   - аннотация не может разрешать операции, расширять Mandate или выполнять
//     Intervention — это наблюдение read-only, в UI нет действий от неё;
//   - ошибка генерации не влияет на цикл исполнения: лог + retry с backoff,
//     курсор не двигается до успешной обработки;
//   - идемпотентность: детерминированный event_id «annotation/<run>/<anchor>»
//     и предварительная проверка уже записанной аннотации не дают дубликатов
//     при повторной обработке одних и тех же событий;
//   - лимиты частоты/стоимости: не чаще MinInterval на ран, окно генераций в
//     час, потолок аннотаций и токенов на вызов.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/temporality-project/temporality/kernel/llm"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/observation/activity"
)

const (
	// activityAnnotationPromptVersion — версия промпта (§7.3 prompt_version):
	// меняется вместе с текстом промпта, чтобы аннотации разных версий было
	// видно в журнале.
	activityAnnotationPromptVersion = "activity-annotations/v1"
	activityAnnotationSourceID      = "activity-annotations"
	activityAnnotationIntegration   = "agent-kernel"

	activityAnnotationDefaultPoll          = 20 * time.Second
	activityAnnotationDefaultMinInterval   = 60 * time.Second
	activityAnnotationDefaultBatch         = 40
	activityAnnotationDefaultRunsPerTick   = 8
	activityAnnotationDefaultMaxAnnotation = 3
	activityAnnotationDefaultCallsPerHour  = 60

	activityAnnotationBackoffBase     = 30 * time.Second
	activityAnnotationBackoffMax      = 30 * time.Minute
	activityAnnotationModelTimeout    = 60 * time.Second
	activityAnnotationRecentTerminal  = 15 * time.Minute
	activityAnnotationTextLimit       = 600
	activityAnnotationMaxTokens       = 700
	activityAnnotationWindowOverhang  = 2 * time.Second
	activityAnnotationRestoreLookback = 200
	activityAnnotationContextEventCap = 50
	activityAnnotationOperationIDCap  = 10
	activityAnnotationOperationIDLen  = 120
	activityAnnotationFirstTickDelay  = 5 * time.Second
)

// ActivityAnnotationDeps — зависимости StartActivityAnnotationWorker.
type ActivityAnnotationDeps struct {
	// JournalURL — базовый URL журнала наблюдений (TEMPORALITY_URL): чтение
	// событий и запись аннотаций идут через /v1/observations/events.
	JournalURL string
	// JournalToken — токен журнала на каждый запрос (боевой контур передаёт
	// runJournalBearer/resolveJournalToken — токен ротируется без рестарта).
	JournalToken func() string
	// Model — резолвер модельного клиента (та же цепочка qualityModelClient:
	// env gateway → judge → модель провайдера). nil или ошибка резолва —
	// аннотации честно не генерируются (§7: без заглушек).
	Model func(ctx context.Context) (*llm.Client, error)
	Log   *slog.Logger
	// Locale — язык текстов аннотаций ("ru"/"en"); пустой — "ru".
	Locale string
	// PollInterval — период опроса журнала (default 20s).
	PollInterval time.Duration
	// MinInterval — минимальная пауза между генерациями на ран (§5.3
	// предыдущего ТЗ: «не чаще N секунд на ран», default 60s).
	MinInterval time.Duration
	// MaxBatch — потолок новых событий в одном окне генерации (default 40).
	MaxBatch int
	// MaxRunsPerTick — потолок ранов, обрабатываемых за один проход (default 8).
	MaxRunsPerTick int
	// MaxAnnotations — потолок аннотаций на одну генерацию (default 3).
	MaxAnnotations int
	// MaxCallsPerHour — скользящий часовой бюджет вызовов модели на воркер
	// (§7.4.8 «ограничить стоимость»; 0 → default 60).
	MaxCallsPerHour int
	HTTPClient      *http.Client
	// Now — часы для тестов; nil → time.Now.
	Now func() time.Time
}

// StartActivityAnnotationWorker запускает асинхронный цикл аннотаций (§7.2):
// чтение новых событий ранов после курсора, сборка компактного контекста,
// вызов модели и запись аннотаций в журнал. Цикл живёт до отмены ctx; ни
// одна ошибка генерации не влияет на исполнение ранов — воркер только читает
// журнал и пишет производные события.
func StartActivityAnnotationWorker(ctx context.Context, deps ActivityAnnotationDeps) {
	worker := newActivityAnnotationWorker(deps)
	go worker.loop(ctx)
}

type activityAnnotationWorker struct {
	journalURL     string
	journalToken   func() string
	model          func(ctx context.Context) (*llm.Client, error)
	client         *http.Client
	log            *slog.Logger
	locale         string
	pollInterval   time.Duration
	minInterval    time.Duration
	maxBatch       int
	maxRunsPerTick int
	maxAnnotations int
	maxCallsHour   int
	now            func() time.Time

	mu   sync.Mutex
	runs map[string]*annotationRunState
	// calls — времена генераций за последний час (бюджет стоимости §7.4.8).
	calls []time.Time
}

// annotationRunState — курсор и состояние обработки одного рана.
type annotationRunState struct {
	// restored — курсор восстановлен из уже записанных аннотаций рана
	// (перезапуск воркера/ядра не начинает аннотировать историю заново).
	restored bool
	// anchorID/anchorAt — последнее событие, покрытое аннотацией (курсор).
	anchorID string
	anchorAt time.Time
	// lastGenAt — время последней генерации (throttling §5.3).
	lastGenAt time.Time
	// nextTryAt/failures — backoff после ошибки генерации (§7.4.6).
	nextTryAt time.Time
	failures  int
}

type annotationRunRef struct {
	runID   string
	project string
	task    string
}

func newActivityAnnotationWorker(deps ActivityAnnotationDeps) *activityAnnotationWorker {
	log := deps.Log
	if log == nil {
		log = slog.Default()
	}
	client := deps.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	now := deps.Now
	if now == nil {
		now = time.Now
	}
	locale := strings.TrimSpace(deps.Locale)
	if locale == "" {
		locale = "ru"
	}
	return &activityAnnotationWorker{
		journalURL:     strings.TrimRight(strings.TrimSpace(deps.JournalURL), "/"),
		journalToken:   deps.JournalToken,
		model:          deps.Model,
		client:         client,
		log:            log,
		locale:         locale,
		pollInterval:   positiveDuration(deps.PollInterval, activityAnnotationDefaultPoll),
		minInterval:    positiveDuration(deps.MinInterval, activityAnnotationDefaultMinInterval),
		maxBatch:       positiveInt(deps.MaxBatch, activityAnnotationDefaultBatch),
		maxRunsPerTick: positiveInt(deps.MaxRunsPerTick, activityAnnotationDefaultRunsPerTick),
		maxAnnotations: positiveInt(deps.MaxAnnotations, activityAnnotationDefaultMaxAnnotation),
		maxCallsHour:   positiveInt(deps.MaxCallsPerHour, activityAnnotationDefaultCallsPerHour),
		now:            now,
		runs:           map[string]*annotationRunState{},
	}
}

func positiveDuration(value, fallback time.Duration) time.Duration {
	if value > 0 {
		return value
	}
	return fallback
}

func positiveInt(value, fallback int) int {
	if value > 0 {
		return value
	}
	return fallback
}

func (w *activityAnnotationWorker) loop(ctx context.Context) {
	// Первый проход — с задержкой: дать ранам накопить события после старта.
	select {
	case <-ctx.Done():
		return
	case <-time.After(activityAnnotationFirstTickDelay):
	}
	w.runTickSafe(ctx)
	ticker := time.NewTicker(w.pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.runTickSafe(ctx)
		}
	}
}

// runTickSafe — проход, который нельзя ронять: паника одного рана не должна
// глушить тикер (та же страховка, что у orphan sweep).
func (w *activityAnnotationWorker) runTickSafe(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			w.log.Warn("activity annotations: tick panic", "panic", r)
		}
	}()
	w.runTick(ctx)
}

func (w *activityAnnotationWorker) runTick(ctx context.Context) {
	if w.journalURL == "" || ctx.Err() != nil {
		return
	}
	runs, err := w.discoverRuns(ctx)
	if err != nil {
		w.log.Warn("activity annotations: discover runs", "error", err)
		return
	}
	sort.Slice(runs, func(i, j int) bool {
		left, right := w.stateFor(runs[i].runID), w.stateFor(runs[j].runID)
		if !left.lastGenAt.Equal(right.lastGenAt) {
			return left.lastGenAt.Before(right.lastGenAt)
		}
		return runs[i].runID < runs[j].runID
	})
	for _, ref := range runs {
		if ctx.Err() != nil {
			return
		}
		w.runTickProcessRunSafe(ctx, ref)
	}
}

func (w *activityAnnotationWorker) runTickProcessRunSafe(ctx context.Context, ref annotationRunRef) {
	defer func() {
		if r := recover(); r != nil {
			w.log.Warn("activity annotations: run panic", "run", ref.runID, "panic", r)
		}
	}()
	w.processRun(ctx, ref)
}

// discoverRuns — активные раны (run.started без терминального двойника) и
// недавно завершённые (последний итог — это тоже результат, §7.3 result).
func (w *activityAnnotationWorker) discoverRuns(ctx context.Context) ([]annotationRunRef, error) {
	active, err := w.listEvents(ctx, url.Values{
		"types": {"run.started"},
		"state": {"running"},
		"order": {"desc"},
		"limit": {"200"},
	})
	if err != nil {
		return nil, err
	}
	since := w.now().UTC().Add(-activityAnnotationRecentTerminal).Format(time.RFC3339Nano)
	finished, err := w.listEvents(ctx, url.Values{
		"types": {strings.Join(observation.TerminalRunEventTypes, ",")},
		"since": {since},
		"order": {"desc"},
		"limit": {"200"},
	})
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	runs := make([]annotationRunRef, 0, len(active)+len(finished))
	for _, group := range [][]observation.Event{active, finished} {
		for _, event := range group {
			runID := strings.TrimSpace(event.Context.Run)
			if runID == "" || seen[runID] {
				continue
			}
			seen[runID] = true
			runs = append(runs, annotationRunRef{
				runID:   runID,
				project: strings.TrimSpace(event.Context.Project),
				task:    strings.TrimSpace(event.Context.Task),
			})
		}
	}
	return runs, nil
}

func (w *activityAnnotationWorker) stateFor(runID string) *annotationRunState {
	w.mu.Lock()
	defer w.mu.Unlock()
	state, ok := w.runs[runID]
	if !ok {
		state = &annotationRunState{}
		w.runs[runID] = state
	}
	return state
}

// reserveCall — бюджет генераций (§7.4.8 «ограничить частоту и стоимость»):
// скользящее окно часа; исчерпанный бюджет просто пропускает проход.
func (w *activityAnnotationWorker) reserveCall() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	cutoff := now.Add(-time.Hour)
	kept := w.calls[:0]
	for _, at := range w.calls {
		if at.After(cutoff) {
			kept = append(kept, at)
		}
	}
	w.calls = kept
	if len(w.calls) >= w.maxCallsHour {
		return false
	}
	w.calls = append(w.calls, now)
	return true
}

// processRun — одно окно обработки рана: чтение новых событий после курсора,
// идемпотентная генерация и запись аннотаций. Ошибки — лог + backoff, без
// влияния на исполнение (§7.4.6).
func (w *activityAnnotationWorker) processRun(ctx context.Context, ref annotationRunRef) {
	state := w.stateFor(ref.runID)
	if !state.restored {
		w.restoreCursor(ctx, ref.runID, state)
	}
	now := w.now()
	if now.Before(state.nextTryAt) {
		return
	}
	// Throttling §5.3: не чаще MinInterval на ран — накопившиеся события
	// обрабатываются одним окном, а не на каждый токен.
	if !state.lastGenAt.IsZero() && now.Sub(state.lastGenAt) < w.minInterval {
		return
	}
	batch, err := w.fetchNewEvents(ctx, ref.runID, state)
	if err != nil {
		w.noteFailure(ref.runID, state, fmt.Errorf("read run events: %w", err))
		return
	}
	if len(batch) == 0 {
		return
	}
	anchor := batch[len(batch)-1]
	anchorID := anchor.EventID
	anchorAt := anchor.OccurredAt

	// Идемпотентность (§7.4.7): повторная обработка тех же событий (в том
	// числе после потери состояния) не создаёт дубликатов — детерминированный
	// event_id окна уже стоит в журнале.
	already, err := w.annotationExists(ctx, ref.runID, anchorID)
	if err != nil {
		w.noteFailure(ref.runID, state, fmt.Errorf("idempotency probe: %w", err))
		return
	}
	if already {
		w.advance(state, anchorID, anchorAt)
		return
	}
	client, err := w.resolveModel(ctx)
	if err != nil {
		// Модель недоступна — аннотации честно не генерируются (§7: без
		// заглушек), ран живёт своей жизнью.
		w.noteFailure(ref.runID, state, fmt.Errorf("resolve model: %w", err))
		return
	}

	prompt, err := w.buildPrompt(ctx, ref, state, batch)
	if err != nil {
		w.noteFailure(ref.runID, state, fmt.Errorf("build context: %w", err))
		return
	}
	// Бюджет генераций (§7.4.8 «стоимость») списывается только перед реальным
	// вызовом модели — отказы резолва и контекста его не тратят.
	if !w.reserveCall() {
		w.log.Debug("activity annotations: hourly call budget exhausted", "run", ref.runID)
		return
	}
	// purpose — тот же маркер, что withSupervisorPurpose ставит для фоновых
	// вызовов: токены аннотаций не смешиваются с расходом живых ходов агента.
	callCtx, cancel := context.WithTimeout(llm.WithUsagePurpose(ctx, "activity_annotations"), activityAnnotationModelTimeout)
	completion, err := client.Complete(callCtx, []llm.Message{
		{Role: "system", Content: activityAnnotationSystemPrompt(w.locale, w.maxAnnotations)},
		{Role: "user", Content: prompt.user},
	}, nil, llm.WithMaxTokens(activityAnnotationMaxTokens))
	cancel()
	if err != nil {
		w.noteFailure(ref.runID, state, fmt.Errorf("model call: %w", err))
		return
	}
	raw, err := parseActivityAnnotations(completion.Content)
	if err != nil {
		w.noteFailure(ref.runID, state, fmt.Errorf("parse annotations: %w", err))
		return
	}
	annotations := sanitizeActivityAnnotations(raw, prompt.knownIDs, w.maxAnnotations)
	if len(annotations) == 0 {
		// Модель честно не нашла что сказать — окно обработано без аннотации.
		w.advance(state, anchorID, anchorAt)
		w.markGenerated(state)
		return
	}
	modelName := client.Model()
	provider := client.Provider()
	for index, annotation := range annotations {
		event := activityAnnotationEvent(ref, annotation, anchorID, anchorAt, index, modelName, provider, prompt.runStatus, w.now().UTC())
		if err := event.Validate(); err != nil {
			w.noteFailure(ref.runID, state, fmt.Errorf("annotation event: %w", err))
			return
		}
		if err := w.appendEvent(ctx, event); err != nil {
			if errors.Is(err, errAnnotationConflict) {
				// Кто-то уже записал аннотацию этого окна (гонка процессов):
				// дубликат не создаётся, курсор переходит дальше.
				w.log.Info("activity annotations: window already annotated", "run", ref.runID, "anchor", anchorID)
				break
			}
			w.noteFailure(ref.runID, state, fmt.Errorf("append annotation: %w", err))
			return
		}
	}
	w.advance(state, anchorID, anchorAt)
	w.markGenerated(state)
}

func (w *activityAnnotationWorker) resolveModel(ctx context.Context) (*llm.Client, error) {
	if w.model == nil {
		return nil, errors.New("no model configured")
	}
	client, err := w.model(ctx)
	if err != nil {
		return nil, err
	}
	if client == nil {
		return nil, errors.New("model resolver returned no client")
	}
	return client, nil
}

func (w *activityAnnotationWorker) advance(state *annotationRunState, anchorID string, anchorAt time.Time) {
	state.anchorID = anchorID
	state.anchorAt = anchorAt
	state.failures = 0
	state.nextTryAt = time.Time{}
}

func (w *activityAnnotationWorker) markGenerated(state *annotationRunState) {
	state.lastGenAt = w.now()
}

// noteFailure — лог + экспоненциальный backoff (§7.4.6: ошибка генерации не
// влияет на цикл исполнения; повтор — только через backoff).
func (w *activityAnnotationWorker) noteFailure(runID string, state *annotationRunState, err error) {
	state.failures++
	backoff := activityAnnotationBackoffBase << (state.failures - 1)
	if backoff > activityAnnotationBackoffMax || backoff <= 0 {
		backoff = activityAnnotationBackoffMax
	}
	state.nextTryAt = w.now().Add(backoff)
	w.log.Warn("activity annotations: generation failed (retries with backoff, execution unaffected)",
		"run", runID, "attempt", state.failures, "backoff", backoff, "error", err)
}

// fetchNewEvents — окно новых событий рана после курсора (§7.2: «новые
// события после предыдущего cursor», не весь ledger). Аннотации самого
// воркера окном не считаются: это производные события, а не факты исполнения.
func (w *activityAnnotationWorker) fetchNewEvents(ctx context.Context, runID string, state *annotationRunState) ([]observation.Event, error) {
	query := url.Values{
		"run":   {runID},
		"order": {"asc"},
		"limit": {strconv.Itoa(w.maxBatch + 2)},
	}
	if !state.anchorAt.IsZero() {
		query.Set("since", state.anchorAt.Add(-activityAnnotationWindowOverhang).Format(time.RFC3339Nano))
	}
	events, err := w.listEvents(ctx, query)
	if err != nil {
		return nil, err
	}
	events = trimToAfterAnchor(events, state.anchorID, state.anchorAt)
	facts := make([]observation.Event, 0, len(events))
	for _, event := range events {
		if activity.IsAnnotationEventType(event.Type) {
			continue
		}
		facts = append(facts, event)
		if len(facts) == w.maxBatch {
			break
		}
	}
	return facts, nil
}

// trimToAfterAnchor отрезает события до и включая курсор: повторная страница
// с перекрытием (since с захватом секунды) не попадает в контекст заново.
func trimToAfterAnchor(events []observation.Event, anchorID string, anchorAt time.Time) []observation.Event {
	if anchorID == "" {
		return events
	}
	for index, event := range events {
		if event.EventID == anchorID {
			return events[index+1:]
		}
	}
	kept := make([]observation.Event, 0, len(events))
	for _, event := range events {
		if event.OccurredAt.After(anchorAt) {
			kept = append(kept, event)
		}
	}
	return kept
}

// restoreCursor — восстановление курсора из журнала (§7.4.7): детерминированный
// event_id аннотации несёт cursor_anchor/cursor_at, повторная обработка тех же
// событий после рестарта продолжается с того же места.
func (w *activityAnnotationWorker) restoreCursor(ctx context.Context, runID string, state *annotationRunState) {
	state.restored = true
	events, err := w.listEvents(ctx, url.Values{
		"run":   {runID},
		"types": {activityAnnotationTypesQuery()},
		"order": {"desc"},
		"limit": {"50"},
	})
	if err != nil {
		w.log.Warn("activity annotations: cursor restore", "run", runID, "error", err)
		return
	}
	for _, event := range events {
		anchor := event.Data["cursor_anchor"]
		anchorID, _ := anchor.(string)
		anchorID = strings.TrimSpace(anchorID)
		if anchorID == "" {
			continue
		}
		state.anchorID = anchorID
		if at := parseActivityAnnotationTime(event.Data["cursor_at"]); !at.IsZero() {
			state.anchorAt = at
		} else {
			state.anchorAt = event.OccurredAt
		}
		return
	}
}

// annotationExists — проверка идемпотентности: окно с данным cursor-anchor уже
// аннотировано (детерминированный event_id, §7.4.7).
func (w *activityAnnotationWorker) annotationExists(ctx context.Context, runID, anchorID string) (bool, error) {
	base := activityAnnotationEventID(runID, anchorID, 0)
	events, err := w.listEvents(ctx, url.Values{
		"run":   {runID},
		"types": {activityAnnotationTypesQuery()},
		"order": {"desc"},
		"limit": {strconv.Itoa(activityAnnotationRestoreLookback)},
	})
	if err != nil {
		return false, err
	}
	for _, event := range events {
		if event.EventID == base || strings.HasPrefix(event.EventID, base+"/") {
			return true, nil
		}
	}
	return false, nil
}

func activityAnnotationTypesQuery() string {
	quoted := make([]string, 0, len(activity.AnnotationTypes))
	for _, annotationType := range activity.AnnotationTypes {
		quoted = append(quoted, activity.AnnotationEventType(annotationType))
	}
	return strings.Join(quoted, ",")
}

var errAnnotationConflict = errors.New("annotation event already recorded")

func (w *activityAnnotationWorker) appendEvent(ctx context.Context, event observation.Event) error {
	payload, err := json.Marshal(map[string]any{"events": []observation.Event{event}})
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, w.journalURL+"/v1/observations/events", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	if token := w.currentToken(); token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := w.client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 200))
		return fmt.Errorf("journal ingest rejected: %s %s", response.Status, strings.TrimSpace(string(body)))
	}
	// Инжест отвечает постатейно (207 на частичный отказ): повтор уже
	// записанного события (repeated) и конфликт содержимого (rejected) не
	// должны выглядеть как успех записи нового события — дубликаты не
	// создаются, окно считается обработанным (§7.4.7).
	var outcome struct {
		Results []struct {
			EventID string `json:"event_id"`
			Status  string `json:"status"`
			Error   string `json:"error"`
		} `json:"results"`
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return err
	}
	if len(body) > 0 {
		_ = json.Unmarshal(body, &outcome)
	}
	for _, entry := range outcome.Results {
		if entry.EventID != event.EventID {
			continue
		}
		switch entry.Status {
		case "accepted", "":
			return nil
		case "repeated":
			return errAnnotationConflict
		default:
			if entry.Error == observation.ErrConflict.Error() {
				// Событие с тем же event_id уже записано другим содержимым:
				// дубликат не создаётся, окно уже аннотировано.
				return errAnnotationConflict
			}
			return fmt.Errorf("annotation ingest entry %s: %s", entry.Status, entry.Error)
		}
	}
	return nil
}

func (w *activityAnnotationWorker) currentToken() string {
	if w.journalToken == nil {
		return ""
	}
	return strings.TrimSpace(w.journalToken())
}

func (w *activityAnnotationWorker) listEvents(ctx context.Context, query url.Values) ([]observation.Event, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, w.journalURL+"/v1/observations/events?"+query.Encode(), nil)
	if err != nil {
		return nil, err
	}
	if token := w.currentToken(); token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := w.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 200))
		return nil, fmt.Errorf("journal list rejected: %s %s", response.Status, strings.TrimSpace(string(body)))
	}
	var page struct {
		Events []observation.Event `json:"events"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(&page); err != nil {
		return nil, err
	}
	return page.Events, nil
}

// ── Контекст для модели (§7.2) ─────────────────────────────────────────────

// activityAnnotationPromptEvent — компактное представление события для
// промпта: id/тип/время + однострочная сводка (без сырых тел и без CoT).
type activityAnnotationPromptEvent struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	At   string `json:"at"`
	Op   string `json:"op,omitempty"`
	Text string `json:"text,omitempty"`
}

type activityAnnotationPrompt struct {
	user     string
	knownIDs map[string]bool
	// runStatus — статус Run на момент генерации (§7.2): уходит в data.activity
	// аннотации, чтобы заявление модели не противоречило факту статуса.
	runStatus string
}

func (w *activityAnnotationWorker) buildPrompt(ctx context.Context, ref annotationRunRef, state *annotationRunState, batch []observation.Event) (activityAnnotationPrompt, error) {
	// Структура плана/графа/артефактов и статус Run — отдельными узкими
	// запросами (§7.2: не весь ledger, только релевантный контекст).
	structure, err := w.listEvents(ctx, url.Values{
		"run": {ref.runID},
		"types": {"plan.created,plan.updated,plan.step.started,plan.step.completed,plan.step.failed," +
			"plan.step.skipped,node.created,node.updated,node.completed,node.failed,edge.created,edge.removed," +
			"artifact.created,artifact.updated,artifact.validated"},
		"order": {"asc"},
		"limit": {strconv.Itoa(activityAnnotationContextEventCap)},
	})
	if err != nil {
		return activityAnnotationPrompt{}, err
	}
	lifecycle, err := w.listEvents(ctx, url.Values{
		"run":   {ref.runID},
		"types": {"run.started,run.paused,run.resumed,run.completed,run.failed,run.cancelled"},
		"order": {"asc"},
		"limit": {"20"},
	})
	if err != nil {
		return activityAnnotationPrompt{}, err
	}
	runStatus := activityAnnotationRunStatus(lifecycle)

	knownIDs := map[string]bool{}
	promptEvents := func(events []observation.Event) []activityAnnotationPromptEvent {
		out := make([]activityAnnotationPromptEvent, 0, len(events))
		for _, event := range events {
			knownIDs[event.EventID] = true
			out = append(out, activityAnnotationPromptEvent{
				ID:   event.EventID,
				Type: event.Type,
				At:   event.OccurredAt.UTC().Format(time.RFC3339),
				Op:   activityAnnotationDataString(event.Data, "operation_id"),
				Text: activityAnnotationEventSummary(event),
			})
		}
		return out
	}

	payload := map[string]any{
		"run": map[string]any{
			"id":     ref.runID,
			"task":   ref.task,
			"status": runStatus,
		},
		"plan":       promptEvents(structure),
		"new_events": promptEvents(batch),
	}
	if started := activityAnnotationFirstAt(lifecycle); !started.IsZero() {
		payload["run"].(map[string]any)["started_at"] = started.UTC().Format(time.RFC3339)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return activityAnnotationPrompt{}, err
	}
	return activityAnnotationPrompt{
		user:      "Run activity context:\n" + string(encoded),
		knownIDs:  knownIDs,
		runStatus: runStatus,
	}, nil
}

func activityAnnotationRunStatus(lifecycle []observation.Event) string {
	status := "running"
	for _, event := range lifecycle {
		switch event.Type {
		case "run.paused":
			status = "paused"
		case "run.resumed", "run.started":
			status = "running"
		case "run.completed":
			status = "completed"
		case "run.failed":
			status = "failed"
		case "run.cancelled":
			status = "cancelled"
		}
	}
	return status
}

func activityAnnotationFirstAt(events []observation.Event) time.Time {
	for _, event := range events {
		if event.Type == "run.started" {
			return event.OccurredAt
		}
	}
	if len(events) > 0 {
		return events[0].OccurredAt
	}
	return time.Time{}
}

// activityAnnotationEventSummary — однострочная сводка события для промпта:
// ресурс/инструмент + короткий результат. Сырые тела (stdout/diff/контент
// артефактов) не передаются: §7.2 «компактный контекст», §7.4 «без CoT».
func activityAnnotationEventSummary(event observation.Event) string {
	parts := make([]string, 0, 3)
	head := ""
	for _, key := range []string{"title", "label", "question", "tool", "command", "path", "repository", "host", "executable", "artifact_id"} {
		if value := activityAnnotationDataString(event.Data, key); value != "" {
			head = value
			break
		}
	}
	if host := activityAnnotationDataString(event.Data, "host"); host != "" {
		if port := activityAnnotationDataNumber(event.Data, "port"); port > 0 {
			head = host + ":" + strconv.FormatInt(port, 10)
		}
	}
	if head != "" {
		parts = append(parts, head)
	}
	if status := activityAnnotationDataString(event.Data, "status"); status != "" {
		parts = append(parts, status)
	}
	if code := activityAnnotationDataNumber(event.Data, "exit_code"); code != 0 {
		parts = append(parts, "exit="+strconv.FormatInt(code, 10))
	}
	for _, key := range []string{"error", "result", "summary"} {
		if value := activityAnnotationDataString(event.Data, key); value != "" {
			parts = append(parts, value)
			break
		}
	}
	summary := strings.Join(parts, " · ")
	if len(summary) > 200 {
		summary = summary[:200] + "…"
	}
	return summary
}

func activityAnnotationDataString(data map[string]any, key string) string {
	value, _ := data[key].(string)
	return strings.TrimSpace(value)
}

func activityAnnotationDataNumber(data map[string]any, key string) int64 {
	switch value := data[key].(type) {
	case float64:
		return int64(value)
	case int:
		return int64(value)
	case int64:
		return value
	case json.Number:
		parsed, _ := value.Int64()
		return parsed
	}
	return 0
}

func parseActivityAnnotationTime(value any) time.Time {
	raw, _ := value.(string)
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	if at, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return at
	}
	return time.Time{}
}

// ── Промпт (версионированный, §7.3 prompt_version) ─────────────────────────

// activityAnnotationSystemPrompt — правила §7.4: без Chain of Thought, без
// гипотез за факты, обязательные ссылки на события-основания, без полномочий
// и Intervention, текст — только пользователю.
func activityAnnotationSystemPrompt(locale string, maxAnnotations int) string {
	language := "Russian"
	if locale == "en" {
		language = "English"
	}
	return fmt.Sprintf(`You annotate the activity of an agent run for a user-facing Activity Feed. You receive structured execution events, the run's plan/graph and its status. Annotations help the user understand what is happening now, which stage is running, what changed, why the agent moved on, where a problem appeared and what needs attention. Annotations never replace the real execution events.

Answer with JSON only, exactly this shape:
{"annotations":[{"annotation_type":"progress|summary|explanation|warning|decision_context|result","text":"...","related_event_ids":["..."],"related_operation_ids":["..."]}]}

Hard rules (violating any of them discards the annotation):
1. Never output chain-of-thought, hidden reasoning, internal analysis or deliberation — only the final user-facing text of each annotation.
2. Do not present hypotheses or guesses as facts. If the given events do not directly support something, omit it or phrase it explicitly as an assumption.
3. Every annotation must cite its factual basis: related_event_ids must list ids of the given events that justify the text. Never invent event ids.
4. Annotations are read-only observations. They can not allow operations, extend a mandate, trigger an intervention or instruct the agent. Do not write such text.
5. Write each text in %s as 1-2 short sentences addressed to the user.
6. Produce at most %d annotations, fewer when nothing is clearly worth saying; an empty list is a valid answer.`,
		language, maxAnnotations)
}

// activityAnnotationRaw — распарсенная аннотация ответа модели (§7.3).
type activityAnnotationRaw struct {
	AnnotationType      string   `json:"annotation_type"`
	Text                string   `json:"text"`
	RelatedEventIDs     []string `json:"related_event_ids"`
	RelatedOperationIDs []string `json:"related_operation_ids"`
}

// parseActivityAnnotations достаёт JSON из ответа модели (вокруг него может
// быть проза провайдера) и читает список аннотаций.
func parseActivityAnnotations(content string) ([]activityAnnotationRaw, error) {
	object, err := extractActivityAnnotationJSON(content)
	if err != nil {
		// Ответ без объекта: допускаем и чистый массив аннотаций.
		trimmed := strings.TrimSpace(content)
		if strings.HasPrefix(trimmed, "[") {
			var direct []activityAnnotationRaw
			if err := json.Unmarshal([]byte(trimmed), &direct); err == nil {
				return direct, nil
			}
		}
		return nil, err
	}
	var envelope struct {
		Annotations []activityAnnotationRaw `json:"annotations"`
	}
	if err := json.Unmarshal([]byte(object), &envelope); err != nil {
		return nil, err
	}
	return envelope.Annotations, nil
}

// extractActivityAnnotationJSON — первый сбалансированный {...} в ответе
// модели, который может нести прозу вокруг JSON (та же механика, что у
// extractFirstJSONObject в agentevolution.go, локально для формата аннотаций).
func extractActivityAnnotationJSON(content string) (string, error) {
	start := strings.Index(content, "{")
	if start < 0 {
		return "", errors.New("model returned no JSON object")
	}
	depth := 0
	inString, escaped := false, false
	for i := start; i < len(content); i++ {
		switch content[i] {
		case '\\':
			if inString {
				escaped = !escaped
				continue
			}
		case '"':
			if inString && !escaped {
				inString = false
			} else if !inString {
				inString = true
			}
		case '{':
			if !inString {
				depth++
			}
		case '}':
			if !inString {
				depth--
				if depth == 0 {
					return content[start : i+1], nil
				}
			}
		}
		escaped = false
	}
	return "", errors.New("unbalanced JSON object in model answer")
}

// sanitizeActivityAnnotations — проверка §7.4: только известные типы, только
// непустой текст, только ссылки на реальные события-основания (аннотация без
// них отбрасывается — «ссылки на события-основания обязательны»).
func sanitizeActivityAnnotations(raw []activityAnnotationRaw, knownIDs map[string]bool, max int) []activityAnnotationRaw {
	out := make([]activityAnnotationRaw, 0, len(raw))
	for _, annotation := range raw {
		if len(out) >= max {
			break
		}
		annotationType := strings.TrimSpace(annotation.AnnotationType)
		valid := false
		for _, known := range activity.AnnotationTypes {
			if annotationType == known {
				valid = true
				break
			}
		}
		if !valid {
			continue
		}
		text := strings.TrimSpace(annotation.Text)
		if text == "" {
			continue
		}
		if runes := []rune(text); len(runes) > activityAnnotationTextLimit {
			text = strings.TrimSpace(string(runes[:activityAnnotationTextLimit])) + "…"
		}
		related := make([]string, 0, len(annotation.RelatedEventIDs))
		seen := map[string]bool{}
		for _, id := range annotation.RelatedEventIDs {
			id = strings.TrimSpace(id)
			if id == "" || seen[id] || !knownIDs[id] {
				continue
			}
			seen[id] = true
			related = append(related, id)
		}
		if len(related) == 0 {
			continue
		}
		operations := make([]string, 0, activityAnnotationOperationIDCap)
		seenOp := map[string]bool{}
		for _, id := range annotation.RelatedOperationIDs {
			id = strings.TrimSpace(id)
			if id == "" || seenOp[id] || len(id) > activityAnnotationOperationIDLen {
				continue
			}
			seenOp[id] = true
			operations = append(operations, id)
			if len(operations) == activityAnnotationOperationIDCap {
				break
			}
		}
		annotation.AnnotationType = annotationType
		annotation.Text = text
		annotation.RelatedEventIDs = related
		annotation.RelatedOperationIDs = operations
		out = append(out, annotation)
	}
	return out
}

// ── Формат события аннотации (§7.3) ───────────────────────────────────────

// activityAnnotationEventID — детерминированный event_id окна
// (§7.4.7 «повторная обработка тех же событий должна быть идемпотентной»):
// annotation/<run>/<cursor-anchor>, следующие аннотации окна — с /2, /3.
func activityAnnotationEventID(runID, anchorID string, index int) string {
	base := "annotation/" + runID + "/" + sanitizeActivityAnnotationID(anchorID)
	if index <= 0 {
		return base
	}
	return base + "/" + strconv.Itoa(index+1)
}

func sanitizeActivityAnnotationID(value string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(value) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '_', r == '-', r == ':':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	if trimmed := strings.Trim(b.String(), "-"); trimmed != "" {
		return trimmed
	}
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:8])
}

// activityAnnotationEvent — событие аннотации в журнале: observation.Event с
// data.activity (нормализатор observation/activity поднимет его в поле
// Activity с источником model) и полями аннотации §7.3. Событие — только
// наблюдение: никаких разрешений, Mandate и Intervention (§7.4.4–7.4.5).
func activityAnnotationEvent(ref annotationRunRef, annotation activityAnnotationRaw, anchorID string, anchorAt time.Time, index int, modelName, provider, runStatus string, created time.Time) observation.Event {
	eventID := activityAnnotationEventID(ref.runID, anchorID, index)
	relatedIDs := append([]string(nil), annotation.RelatedEventIDs...)
	data := map[string]any{
		"annotation_id":          eventID,
		"run_id":                 ref.runID,
		"annotation_type":        annotation.AnnotationType,
		"text":                   annotation.Text,
		"related_event_ids":      relatedIDs,
		"created_at":             created.Format(time.RFC3339Nano),
		"model":                  modelName,
		"model_version":          modelName,
		"provider":               provider,
		"prompt_version":         activityAnnotationPromptVersion,
		"generation_status":      "ok",
		"cursor_anchor":          anchorID,
		"cursor_at":              anchorAt.UTC().Format(time.RFC3339Nano),
		"observation_method":     "model",
		"observation_confidence": "inferred",
		"visibility":             string(activity.VisibilityUser),
		"activity": map[string]any{
			"id":       eventID,
			"category": activity.AnnotationCategory(annotation.AnnotationType),
			"label":    annotation.Text,
			"status":   activityAnnotationStatusFor(runStatus),
			"source":   activity.SourceModel,
			"evidence": relatedIDs,
		},
	}
	if len(annotation.RelatedOperationIDs) > 0 {
		data["related_operation_ids"] = append([]string(nil), annotation.RelatedOperationIDs...)
	}
	return observation.Event{
		Schema:     observation.Schema,
		EventID:    eventID,
		OccurredAt: created,
		Source:     observation.Source{ID: activityAnnotationSourceID, Integration: activityAnnotationIntegration, Version: "1"},
		Context: observation.Context{
			Project: ref.project,
			Run:     ref.runID,
			Task:    ref.task,
			Actor:   observation.Actor{ID: activityAnnotationSourceID, Type: "system"},
		},
		Type: activity.AnnotationEventType(annotation.AnnotationType),
		Data: data,
	}
}

// activityAnnotationStatusFor — статус активности аннотации честно следует
// статусу Run (§5.2: заявление модели не опровергает факты).
func activityAnnotationStatusFor(runStatus string) string {
	switch runStatus {
	case "completed", "failed", "cancelled", "paused":
		return runStatus
	default:
		return activity.StatusRunning
	}
}
