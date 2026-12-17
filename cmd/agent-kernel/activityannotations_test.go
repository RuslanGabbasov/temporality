package main

// Тесты LLM-аннотаций Activity (docs/uee-execution-control-fixes.md §7):
// формат события аннотации с related_event_ids, идемпотентность повторной
// обработки тех же событий (детерминированный event_id), throttling §5.3 и
// изоляция ошибок генерации от цикла исполнения (§7.4.6).

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/temporality-project/temporality/kernel/llm"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/observation/activity"
)

// fakeAnnotationJournal — минимальная реализация /v1/observations/events:
// листинг с фильтрами run/type/types/since/state/order/limit и инжест с
// дедупликацией по event_id (та же семантика, что у AppendObservation).
type fakeAnnotationJournal struct {
	mu     sync.Mutex
	events []observation.Event
}

func (j *fakeAnnotationJournal) append(event observation.Event) (string, string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, existing := range j.events {
		if existing.EventID != event.EventID {
			continue
		}
		if existing.Type == event.Type {
			return "repeated", ""
		}
		return "rejected", observation.ErrConflict.Error()
	}
	j.events = append(j.events, event)
	return "accepted", ""
}

func (j *fakeAnnotationJournal) add(events ...observation.Event) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.events = append(j.events, events...)
}

func (j *fakeAnnotationJournal) list(query map[string][]string) []observation.Event {
	j.mu.Lock()
	defer j.mu.Unlock()
	limit := 100
	if raw := query["limit"]; len(raw) > 0 {
		if parsed, err := json.Number(raw[0]).Int64(); err == nil {
			limit = int(parsed)
		}
	}
	types := map[string]bool{}
	if raw := query["types"]; len(raw) > 0 {
		for _, name := range strings.Split(raw[0], ",") {
			if name = strings.TrimSpace(name); name != "" {
				types[name] = true
			}
		}
	}
	single := query["type"]
	runFilter := query["run"]
	since := parseActivityAnnotationTime(queryValue(query, "since"))
	terminalRuns := map[string]bool{}
	for _, event := range j.events {
		if observation.IsTerminalRunEvent(event.Type) {
			terminalRuns[event.Context.Run] = true
		}
	}
	out := make([]observation.Event, 0, len(j.events))
	for _, event := range j.events {
		if len(runFilter) > 0 && event.Context.Run != runFilter[0] {
			continue
		}
		if len(single) > 0 && event.Type != single[0] {
			continue
		}
		if len(types) > 0 && !types[event.Type] {
			continue
		}
		if !since.IsZero() && event.OccurredAt.Before(since) {
			continue
		}
		if queryValue(query, "state") == "running" && (event.Type != "run.started" || terminalRuns[event.Context.Run]) {
			continue
		}
		out = append(out, event)
	}
	// Хронологический порядок журнала; order=desc — обратная страница.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].OccurredAt.Before(out[j-1].OccurredAt); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	if queryValue(query, "order") == "desc" {
		for left, right := 0, len(out)-1; left < right; left, right = left+1, right-1 {
			out[left], out[right] = out[right], out[left]
		}
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return append([]observation.Event(nil), out...)
}

func queryValue(query map[string][]string, key string) string {
	if raw := query[key]; len(raw) > 0 {
		return raw[0]
	}
	return ""
}

func (j *fakeAnnotationJournal) server(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/observations/events":
			events := j.list(r.URL.Query())
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"events": events, "count": len(events)})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/observations/events":
			var input struct {
				Events []observation.Event `json:"events"`
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			results := make([]map[string]any, 0, len(input.Events))
			for _, event := range input.Events {
				status, detail := j.append(event)
				entry := map[string]any{"source_id": event.Source.ID, "event_id": event.EventID, "status": status}
				if detail != "" {
					entry["error"] = detail
				}
				results = append(results, entry)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusMultiStatus)
			_ = json.NewEncoder(w).Encode(map[string]any{"accepted": len(results), "results": results})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// fakeAnnotationModel — OpenAI-совместимый /v1/chat/completions: отвечает
// заданным текстом или ошибкой, считает вызовы.
type fakeAnnotationModel struct {
	mu       sync.Mutex
	calls    int
	response string
	status   int
	prompts  []string
}

func (m *fakeAnnotationModel) server(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&request)
		m.mu.Lock()
		m.calls++
		prompt := ""
		for _, message := range request.Messages {
			prompt += message.Role + ": " + message.Content + "\n"
		}
		m.prompts = append(m.prompts, prompt)
		response, status := m.response, m.status
		m.mu.Unlock()
		if status != 0 && status != http.StatusOK {
			http.Error(w, "model down", status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": response}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
		})
	}))
	t.Cleanup(server.Close)
	return server
}

func (m *fakeAnnotationModel) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func (m *fakeAnnotationModel) lastPrompt() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.prompts) == 0 {
		return ""
	}
	return m.prompts[len(m.prompts)-1]
}

func (m *fakeAnnotationModel) setResponse(response string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.response = response
	m.status = 0
}

func (m *fakeAnnotationModel) setStatus(status int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.status = status
}

type annotationFixture struct {
	journal  *fakeAnnotationJournal
	model    *fakeAnnotationModel
	now      time.Time
	worker   *activityAnnotationWorker
	worker2  func() *activityAnnotationWorker
	baseTime time.Time
}

func newAnnotationFixture(t *testing.T) *annotationFixture {
	t.Helper()
	journal := &fakeAnnotationJournal{}
	journalServer := journal.server(t)
	model := &fakeAnnotationModel{response: `{"annotations":[{"annotation_type":"progress","text":"Читаю src/a.ts","related_event_ids":["evt-2","evt-3"],"related_operation_ids":["op-9"]}]}`}
	modelServer := model.server(t)

	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	fixture := &annotationFixture{journal: journal, model: model, now: base, baseTime: base}
	newWorker := func() *activityAnnotationWorker {
		return newActivityAnnotationWorker(ActivityAnnotationDeps{
			JournalURL: journalServer.URL,
			Model: func(context.Context) (*llm.Client, error) {
				return llm.New(llm.Config{
					BaseURL: modelServer.URL + "/v1",
					Model:   "test-model",
					APIKey:  "test-key",
					Timeout: 5 * time.Second,
				}), nil
			},
			Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
			Now: func() time.Time { return fixture.now },
		})
	}
	fixture.worker = newWorker()
	fixture.worker2 = newWorker
	return fixture
}

func annotationEvent(id, eventType string, at time.Time, run, data string) observation.Event {
	event := observation.Event{
		Schema:     observation.Schema,
		EventID:    id,
		OccurredAt: at,
		Source:     observation.Source{ID: "test", Integration: "test", Version: "1"},
		Context:    observation.Context{Project: "proj-1", Run: run, Task: "task-1"},
		Type:       eventType,
	}
	if data != "" {
		_ = json.Unmarshal([]byte(data), &event.Data)
	}
	return event
}

func seedRunEvents(journal *fakeAnnotationJournal, base time.Time) {
	journal.add(
		annotationEvent("evt-1", "run.started", base, "run-1", `{"task":"Перезапуск demo-сервера"}`),
		annotationEvent("evt-2", "tool.completed", base.Add(time.Minute), "run-1", `{"tool":"read_file","operation_id":"op-9","command":"cat src/a.ts"}`),
		annotationEvent("evt-3", "file.changed", base.Add(2*time.Minute), "run-1", `{"path":"src/a.ts"}`),
	)
}

func (f *annotationFixture) annotationEvents() []observation.Event {
	f.journal.mu.Lock()
	defer f.journal.mu.Unlock()
	var out []observation.Event
	for _, event := range f.journal.events {
		if activity.IsAnnotationEventType(event.Type) {
			out = append(out, event)
		}
	}
	return out
}

func TestActivityAnnotationWorkerWritesAnnotationWithEvidence(t *testing.T) {
	fixture := newAnnotationFixture(t)
	seedRunEvents(fixture.journal, fixture.baseTime)

	fixture.worker.runTick(context.Background())

	annotations := fixture.annotationEvents()
	if len(annotations) != 1 {
		t.Fatalf("annotations = %d, want 1", len(annotations))
	}
	event := annotations[0]
	// Тип события — annotation.<annotation_type> (словарь §7.3), детерминированный
	// event_id окна — annotation/<run>/<cursor-anchor> (§7.4.7).
	if event.Type != "annotation.progress" {
		t.Fatalf("type = %q, want annotation.progress", event.Type)
	}
	if event.EventID != "annotation/run-1/evt-3" {
		t.Fatalf("event_id = %q, want annotation/run-1/evt-3", event.EventID)
	}
	if event.Context.Run != "run-1" || event.Context.Project != "proj-1" {
		t.Fatalf("context = %+v, want run-1/proj-1", event.Context)
	}
	// Формат аннотации §7.3: все обязательные поля на месте.
	for _, key := range []string{"annotation_id", "run_id", "related_event_ids", "annotation_type", "text",
		"created_at", "model", "model_version", "prompt_version", "generation_status"} {
		if _, ok := event.Data[key]; !ok {
			t.Fatalf("data.%s is required by §7.3", key)
		}
	}
	if got := event.Data["annotation_id"]; got != event.EventID {
		t.Fatalf("annotation_id = %v, want %s", got, event.EventID)
	}
	if got := event.Data["prompt_version"]; got != activityAnnotationPromptVersion {
		t.Fatalf("prompt_version = %v, want %s", got, activityAnnotationPromptVersion)
	}
	if got := event.Data["generation_status"]; got != "ok" {
		t.Fatalf("generation_status = %v, want ok", got)
	}
	if got := event.Data["model"]; got != "test-model" {
		t.Fatalf("model = %v, want test-model", got)
	}
	related, _ := event.Data["related_event_ids"].([]any)
	if len(related) != 2 || related[0] != "evt-2" || related[1] != "evt-3" {
		t.Fatalf("related_event_ids = %v, want [evt-2 evt-3]", related)
	}
	operations, _ := event.Data["related_operation_ids"].([]any)
	if len(operations) != 1 || operations[0] != "op-9" {
		t.Fatalf("related_operation_ids = %v, want [op-9]", operations)
	}
	// Семантическая структура activity (§3.3): источник model — заявление
	// модели ниже фактов runtime (§5.2), evidence = события-основания.
	activityData, _ := event.Data["activity"].(map[string]any)
	if activityData == nil {
		t.Fatal("data.activity is required by the normalizer contract")
	}
	if got := activityData["source"]; got != activity.SourceModel {
		t.Fatalf("activity.source = %v, want %s", got, activity.SourceModel)
	}
	if got := activityData["label"]; got != "Читаю src/a.ts" {
		t.Fatalf("activity.label = %v", got)
	}
	evidence, _ := activityData["evidence"].([]any)
	if len(evidence) != 2 {
		t.Fatalf("activity.evidence = %v, want 2 refs", evidence)
	}
	// Provenance §6.6: честно «выведено моделью», не «подтверждено».
	if got := event.Data["observation_method"]; got != "model" {
		t.Fatalf("observation_method = %v, want model", got)
	}
	if got := event.Data["observation_confidence"]; got != "inferred" {
		t.Fatalf("observation_confidence = %v, want inferred", got)
	}
	// Промпт получает компактный контекст (§7.2): новые события и план, а не
	// весь ledger; Chain of Thought запрещён явно (§7.4.1).
	prompt := fixture.model.lastPrompt()
	for _, want := range []string{"evt-2", "evt-3", "run-1", "chain-of-thought", "related_event_ids"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt must mention %q", want)
		}
	}
}

func TestActivityAnnotationWorkerIsIdempotentAcrossRestarts(t *testing.T) {
	fixture := newAnnotationFixture(t)
	seedRunEvents(fixture.journal, fixture.baseTime)

	fixture.worker.runTick(context.Background())
	if got := len(fixture.annotationEvents()); got != 1 {
		t.Fatalf("annotations after first tick = %d, want 1", got)
	}
	calls := fixture.model.callCount()

	// Новый воркер (потеря состояния после рестарта) восстанавливает курсор
	// из журнала и не аннотирует обработанные события повторно (§7.4.7).
	restarted := fixture.worker2()
	restarted.runTick(context.Background())

	if got := len(fixture.annotationEvents()); got != 1 {
		t.Fatalf("annotations after restart = %d, want 1 (idempotent)", got)
	}
	if got := fixture.model.callCount(); got != calls {
		t.Fatalf("model calls after restart = %d, want %d (no regeneration)", got, calls)
	}

	// Повторный проход того же воркера по тому же окну — тоже без дубликатов.
	restarted.stateFor("run-1").anchorID = ""
	restarted.stateFor("run-1").anchorAt = time.Time{}
	restarted.stateFor("run-1").restored = true
	restarted.stateFor("run-1").lastGenAt = time.Time{}
	restarted.runTick(context.Background())
	if got := len(fixture.annotationEvents()); got != 1 {
		t.Fatalf("annotations after same-window reprocess = %d, want 1", got)
	}
	if got := fixture.model.callCount(); got != calls {
		t.Fatalf("model calls after same-window reprocess = %d, want %d", got, calls)
	}
}

func TestActivityAnnotationWorkerThrottlesPerRunAndMovesCursor(t *testing.T) {
	fixture := newAnnotationFixture(t)
	seedRunEvents(fixture.journal, fixture.baseTime)

	fixture.worker.runTick(context.Background())
	if got := fixture.model.callCount(); got != 1 {
		t.Fatalf("model calls = %d, want 1", got)
	}

	// Новые события в пределах MinInterval не запускают генерацию (§5.3:
	// «не чаще N секунд на ран», «не на каждый токен»).
	fixture.journal.add(annotationEvent("evt-4", "tool.completed", fixture.baseTime.Add(3*time.Minute), "run-1", `{"tool":"run_command","operation_id":"op-10"}`))
	fixture.now = fixture.now.Add(20 * time.Second)
	fixture.worker.runTick(context.Background())
	if got := fixture.model.callCount(); got != 1 {
		t.Fatalf("model calls inside throttle window = %d, want 1", got)
	}

	// После интервала накопившиеся события обрабатываются одним окном;
	// аннотация ссылается на события-основания этого окна.
	fixture.model.setResponse(`{"annotations":[{"annotation_type":"summary","text":"Файл src/a.ts обновлён","related_event_ids":["evt-3","evt-4"]}]}`)
	fixture.now = fixture.now.Add(2 * time.Minute)
	fixture.worker.runTick(context.Background())
	if got := fixture.model.callCount(); got != 2 {
		t.Fatalf("model calls after interval = %d, want 2", got)
	}
	annotations := fixture.annotationEvents()
	if len(annotations) != 2 {
		t.Fatalf("annotations = %d, want 2", len(annotations))
	}
	if annotations[1].EventID != "annotation/run-1/evt-4" {
		t.Fatalf("second window anchor = %q, want annotation/run-1/evt-4", annotations[1].EventID)
	}
	// Курсор переехал на последнее событие окна.
	state := fixture.worker.stateFor("run-1")
	if state.anchorID != "evt-4" {
		t.Fatalf("cursor anchor = %q, want evt-4", state.anchorID)
	}
}

func TestActivityAnnotationWorkerGenerationFailureIsolatedAndRetried(t *testing.T) {
	fixture := newAnnotationFixture(t)
	seedRunEvents(fixture.journal, fixture.baseTime)

	// Ошибка генерации (§7.4.6): модель ответила не-JSON — ничего не пишется,
	// цикл живёт, курсор не двигается.
	fixture.model.setResponse("никакого JSON — сплошная проза")
	fixture.worker.runTick(context.Background())
	if got := len(fixture.annotationEvents()); got != 0 {
		t.Fatalf("annotations after parse failure = %d, want 0", got)
	}
	state := fixture.worker.stateFor("run-1")
	if state.anchorID != "" {
		t.Fatalf("cursor must not advance on failure, got %q", state.anchorID)
	}
	if state.failures == 0 {
		t.Fatal("failure must be recorded for backoff")
	}

	// Retry с backoff: в пределах backoff повторных вызовов нет.
	calls := fixture.model.callCount()
	fixture.now = fixture.now.Add(10 * time.Second)
	fixture.worker.runTick(context.Background())
	if got := fixture.model.callCount(); got != calls {
		t.Fatalf("model calls before backoff expiry = %d, want %d (no retry storm)", got, calls)
	}

	// После backoff окно обрабатывается заново — успех сбрасывает backoff.
	fixture.model.setResponse(`{"annotations":[{"annotation_type":"result","text":"Работа завершена","related_event_ids":["evt-3"]}]}`)
	fixture.now = fixture.now.Add(2 * time.Minute)
	fixture.worker.runTick(context.Background())
	if got := len(fixture.annotationEvents()); got != 1 {
		t.Fatalf("annotations after retry = %d, want 1", got)
	}
	if state.failures != 0 || !state.nextTryAt.IsZero() {
		t.Fatalf("backoff must reset after success: failures=%d nextTry=%v", state.failures, state.nextTryAt)
	}
}

func TestActivityAnnotationWorkerWithoutModelGeneratesNothing(t *testing.T) {
	fixture := newAnnotationFixture(t)
	seedRunEvents(fixture.journal, fixture.baseTime)

	// Модель недоступна — аннотации честно не генерируются (§7: без заглушек),
	// ран и цикл исполнения не затронуты.
	fixture.worker.model = func(context.Context) (*llm.Client, error) {
		return nil, errors.New("model is not configured")
	}
	fixture.worker.runTick(context.Background())
	if got := len(fixture.annotationEvents()); got != 0 {
		t.Fatalf("annotations without a model = %d, want 0", got)
	}
	if got := fixture.model.callCount(); got != 0 {
		t.Fatalf("model calls = %d, want 0", got)
	}
	state := fixture.worker.stateFor("run-1")
	if state.anchorID != "" {
		t.Fatalf("cursor must not advance, got %q", state.anchorID)
	}
}

func TestActivityAnnotationWorkerDropsAnnotationsWithoutEvidence(t *testing.T) {
	fixture := newAnnotationFixture(t)
	seedRunEvents(fixture.journal, fixture.baseTime)

	// §7.4.2–7.4.3: ссылки на события-основания обязательны; гипотезы без
	// фактов и неизвестные типы не проходят в журнал.
	fixture.model.setResponse(`{"annotations":[
		{"annotation_type":"progress","text":"Кажется, всё сломалось навсегда"},
		{"annotation_type":"summary","text":"Читаю файл","related_event_ids":["evt-missing"]},
		{"annotation_type":"chain_of_thought","text":"размышления","related_event_ids":["evt-2"]},
		{"annotation_type":"","text":"","related_event_ids":["evt-2"]}
	]}`)
	fixture.worker.runTick(context.Background())

	if got := len(fixture.annotationEvents()); got != 0 {
		t.Fatalf("annotations = %d, want 0 (all dropped: no evidence/unknown type/empty)", got)
	}
	// Окно считается обработанным: валидных аннотаций нет, повторов не будет.
	state := fixture.worker.stateFor("run-1")
	if state.anchorID != "evt-3" {
		t.Fatalf("cursor anchor = %q, want evt-3", state.anchorID)
	}
}

func TestActivityAnnotationWorkerHourlyCallBudget(t *testing.T) {
	fixture := newAnnotationFixture(t)
	seedRunEvents(fixture.journal, fixture.baseTime)
	fixture.worker.maxCallsHour = 1

	fixture.worker.runTick(context.Background())
	if got := fixture.model.callCount(); got != 1 {
		t.Fatalf("model calls = %d, want 1", got)
	}

	// Второе окно в пределах часа не выходит на модель (§7.4.8 «стоимость»).
	fixture.journal.add(annotationEvent("evt-4", "tool.completed", fixture.baseTime.Add(3*time.Minute), "run-1", `{"tool":"run_command"}`))
	fixture.now = fixture.now.Add(2 * time.Minute)
	fixture.worker.runTick(context.Background())
	if got := fixture.model.callCount(); got != 1 {
		t.Fatalf("model calls beyond hourly budget = %d, want 1", got)
	}
}

func TestSanitizeActivityAnnotationsKeepsOnlyFactual(t *testing.T) {
	known := map[string]bool{"evt-1": true, "evt-2": true}
	got := sanitizeActivityAnnotations([]activityAnnotationRaw{
		{AnnotationType: "progress", Text: "Работаю над задачей", RelatedEventIDs: []string{"evt-1", "evt-1", "evt-nope"}},
		{AnnotationType: "decision_context", Text: "Переходим к тестам", RelatedEventIDs: []string{"evt-2"}, RelatedOperationIDs: []string{"op-1", "op-1", ""}},
		{AnnotationType: "result", Text: "   ", RelatedEventIDs: []string{"evt-2"}},
		{AnnotationType: "warning", Text: "Без оснований"},
	}, known, 3)
	if len(got) != 2 {
		t.Fatalf("kept %d annotations, want 2", len(got))
	}
	if len(got[0].RelatedEventIDs) != 1 || got[0].RelatedEventIDs[0] != "evt-1" {
		t.Fatalf("related_event_ids = %v, want [evt-1] (dedup + unknown dropped)", got[0].RelatedEventIDs)
	}
	if len(got[1].RelatedOperationIDs) != 1 || got[1].RelatedOperationIDs[0] != "op-1" {
		t.Fatalf("related_operation_ids = %v, want [op-1]", got[1].RelatedOperationIDs)
	}
}

func TestActivityAnnotationEventIDIsDeterministicAndSafe(t *testing.T) {
	if got := activityAnnotationEventID("run-1", "evt-3", 0); got != "annotation/run-1/evt-3" {
		t.Fatalf("first = %q", got)
	}
	if got := activityAnnotationEventID("run-1", "evt-3", 1); got != "annotation/run-1/evt-3/2" {
		t.Fatalf("second = %q", got)
	}
	if got := activityAnnotationEventID("run-1", "we ird/id", 0); got != "annotation/run-1/we-ird-id" {
		t.Fatalf("sanitized = %q", got)
	}
	if a, b := activityAnnotationEventID("run-1", "evt-3", 0), activityAnnotationEventID("run-1", "evt-3", 0); a != b {
		t.Fatalf("event id must be deterministic: %q != %q", a, b)
	}
}
