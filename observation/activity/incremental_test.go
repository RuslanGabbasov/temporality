package activity

// Тесты инкрементального Snapshot (docs/uee-execution-control-fixes.md §8.2):
// инкремент == полный replay (включая пропуски/дубли), восстановление после
// «рестарта», сверка ловит расхождение.

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/observation/memory"
)

// ---------------------------------------------------------------------------
// Тестовая инфраструктура
// ---------------------------------------------------------------------------

// hookedStore — observation.Store поверх memory с управляемыми «глюками»
// инкрементального чтения (дубли страниц, пропуски событий) и счётчиками.
// Полный replay (ProjectionEvents) всегда честный — это контрольный путь.
type hookedStore struct {
	*memory.Store
	mu sync.Mutex
	// duplicateLastOfPage — каждый следующий вызов ListObservationPage
	// возвращает последнее событие предыдущей страницы повторно (перекрытие).
	duplicateLastOfPage bool
	// skipEventIDs — события, «потерянные» инкрементальным чтением (модель
	// потери на границе Snapshot ↔ Stream).
	skipEventIDs map[string]bool
	lastEvent    *observation.Event
	pageCalls    int
	fetched      int
	cursorSeen   []string
}

func (s *hookedStore) ListObservationPage(ctx context.Context, filter observation.Filter, cursor string) (observation.Page, error) {
	s.mu.Lock()
	s.pageCalls++
	s.cursorSeen = append(s.cursorSeen, cursor)
	duplicate := s.duplicateLastOfPage && s.lastEvent != nil && cursor != ""
	last := s.lastEvent
	skip := s.skipEventIDs
	s.mu.Unlock()

	page, err := s.Store.ListObservationPage(ctx, filter, cursor)
	if err != nil {
		return page, err
	}
	kept := make([]observation.Event, 0, len(page.Events)+1)
	if duplicate && last != nil {
		kept = append(kept, *last)
	}
	for _, event := range page.Events {
		if skip[event.EventID] {
			continue
		}
		kept = append(kept, event)
	}
	s.mu.Lock()
	s.fetched += len(kept)
	if len(kept) > 0 {
		eventCopy := kept[len(kept)-1]
		s.lastEvent = &eventCopy
	}
	s.mu.Unlock()
	page.Events = kept
	return page, nil
}

func (s *hookedStore) counters() (pageCalls, fetched int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pageCalls, s.fetched
}

// projectionEvent — тестовое событие журнала одного run.
func projectionEvent(seq int, eventType string, data map[string]any) observation.Event {
	if data == nil {
		data = map[string]any{}
	}
	occurred := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC).Add(time.Duration(seq) * time.Second)
	return observation.Event{
		Schema:     observation.Schema,
		EventID:    fmt.Sprintf("ev-%04d", seq),
		OccurredAt: occurred,
		ReceivedAt: occurred.Add(50 * time.Millisecond),
		Source:     observation.Source{ID: "src-1", Integration: "test"},
		Context:    observation.Context{Project: "proj", Run: "run-1", Task: "task-1"},
		Type:       eventType,
		Data:       data,
	}
}

// projectionJournal — разнообразный журнал: lifecycle, активности, план,
// инструменты, здоровье/аномалии, артефакты, HITL и события разных уровней
// видимости (проверка допусков).
func projectionJournal(n int) []observation.Event {
	kinds := []func(i int) observation.Event{
		func(i int) observation.Event {
			return projectionEvent(i, "run.started", nil)
		},
		func(i int) observation.Event {
			return projectionEvent(i, "activity.started", map[string]any{
				"activity": map[string]any{"id": fmt.Sprintf("act-%d", i), "label": "Работа", "status": "running"},
			})
		},
		func(i int) observation.Event {
			return projectionEvent(i, "plan.step.started", map[string]any{"step_id": fmt.Sprintf("step-%d", i)})
		},
		func(i int) observation.Event {
			return projectionEvent(i, "tool.started", map[string]any{"operation_id": fmt.Sprintf("op-%d", i), "tool": "shell.exec"})
		},
		func(i int) observation.Event {
			return projectionEvent(i, "tool.completed", map[string]any{"operation_id": fmt.Sprintf("op-%d", i), "tool": "shell.exec"})
		},
		func(i int) observation.Event {
			return projectionEvent(i, "health.changed", map[string]any{"status": "degraded", "issues": float64(i % 3), "warnings": float64(i % 2)})
		},
		func(i int) observation.Event {
			return projectionEvent(i, "health.anomaly_detected", map[string]any{"issue_key": fmt.Sprintf("issue-%d", i%4)})
		},
		func(i int) observation.Event {
			return projectionEvent(i, "artifact.created", map[string]any{"artifact_id": fmt.Sprintf("art-%d", i)})
		},
		func(i int) observation.Event {
			return projectionEvent(i, "human.input_required", map[string]any{"request_id": fmt.Sprintf("req-%d", i)})
		},
		func(i int) observation.Event {
			// Служебный шум: виден только с допуском internal+.
			return projectionEvent(i, "storage.snapshot", nil)
		},
		func(i int) observation.Event {
			event := projectionEvent(i, "run.completed", nil)
			event.Data["visibility"] = "restricted"
			return event
		},
	}
	out := make([]observation.Event, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, kinds[i%len(kinds)](i))
	}
	return out
}

func appendAll(t *testing.T, store *hookedStore, events []observation.Event) {
	t.Helper()
	for _, event := range events {
		if _, err := store.AppendObservation(context.Background(), event); err != nil {
			t.Fatalf("append %s: %v", event.EventID, err)
		}
	}
}

// controlSnapshot — контрольный полный replay журнала (§8.2).
func controlSnapshot(t *testing.T, store observation.Store, clearance Clearance) Snapshot {
	t.Helper()
	events, err := store.ProjectionEvents(context.Background(), observation.Filter{Project: "proj", Run: "run-1"})
	if err != nil {
		t.Fatalf("projection events: %v", err)
	}
	return Fold(FilterVisible(NormalizeAll(events), clearance))
}

// ---------------------------------------------------------------------------
// Инкремент == полный replay
// ---------------------------------------------------------------------------

func TestProjectionCacheIncrementalEqualsFullReplay(t *testing.T) {
	store := &hookedStore{Store: memory.New()}
	journal := projectionJournal(120)
	appendAll(t, store, journal)

	cache := NewProjectionCache(WithProjectionVerify(time.Hour, 1000), WithProjectionPageSize(10), WithProjectionMaxRuns(8))
	ctx := context.Background()
	for _, clearance := range []Clearance{ClearanceUser, ClearanceInternal, ClearanceRestricted} {
		got, err := cache.Snapshot(ctx, store, "proj", "run-1", clearance)
		if err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		want := controlSnapshot(t, store, clearance)
		if projectionSnapshotChecksum(got) != projectionSnapshotChecksum(want) {
			t.Fatalf("clearance %d: incremental != full replay\n got: %+v\nwant: %+v", clearance, got, want)
		}
	}
}

func TestProjectionCacheIncrementalStaysEqualWhileJournalGrows(t *testing.T) {
	store := &hookedStore{Store: memory.New()}
	cache := NewProjectionCache(WithProjectionVerify(time.Hour, 1000))
	ctx := context.Background()
	journal := projectionJournal(60)
	for i := 0; i < len(journal); i += 10 {
		appendAll(t, store, journal[i:i+10])
		got, err := cache.Snapshot(ctx, store, "proj", "run-1", ClearanceRestricted)
		if err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		want := controlSnapshot(t, store, ClearanceRestricted)
		if projectionSnapshotChecksum(got) != projectionSnapshotChecksum(want) {
			t.Fatalf("after batch %d: incremental != full replay", i/10)
		}
	}
}

// ---------------------------------------------------------------------------
// Пропуски и дубли на границе Snapshot ↔ Event Stream
// ---------------------------------------------------------------------------

func TestProjectionCacheSurvivesDuplicatedPages(t *testing.T) {
	store := &hookedStore{Store: memory.New(), duplicateLastOfPage: true}
	journal := projectionJournal(90)
	appendAll(t, store, journal)

	cache := NewProjectionCache(WithProjectionVerify(time.Hour, 1000), WithProjectionPageSize(10))
	got, err := cache.Snapshot(context.Background(), store, "proj", "run-1", ClearanceRestricted)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	want := controlSnapshot(t, store, ClearanceRestricted)
	if projectionSnapshotChecksum(got) != projectionSnapshotChecksum(want) {
		t.Fatalf("duplicated pages must not change the snapshot\n got: %+v\nwant: %+v", got, want)
	}
	stats := cache.Stats()
	if stats.DuplicatesSkipped == 0 {
		t.Fatal("duplicates must be counted and skipped, not applied twice")
	}
}

func TestProjectionCacheReconciliationCatchesLostEvent(t *testing.T) {
	// Инкрементальное чтение «теряет» событие (skipEventIDs), полный replay
	// его видит: сверка обязана поймать расхождение и перестроить проекцию.
	store := &hookedStore{Store: memory.New()}
	journal := projectionJournal(50)
	appendAll(t, store, journal)
	store.mu.Lock()
	store.skipEventIDs = map[string]bool{"ev-0025": true}
	store.mu.Unlock()

	log := &recordingLogger{}
	cache := NewProjectionCache(
		WithProjectionVerify(time.Hour, 1000),
		WithProjectionLog(log.logger()),
	)
	ctx := context.Background()
	// Первое чтение: проекция построена по неполному инкременту.
	if _, err := cache.Snapshot(ctx, store, "proj", "run-1", ClearanceRestricted); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	// Сверка с полным replay ловит потерю.
	diverged, err := cache.ReconcileNow(ctx, store, "proj", "run-1")
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !diverged {
		t.Fatal("reconciliation must catch the lost event")
	}
	if log.count("projection drift detected") == 0 {
		t.Fatal("divergence must be logged")
	}
	stats := cache.Stats()
	if stats.Divergences == 0 || stats.FullRebuilds == 0 {
		t.Fatalf("stats must record the rebuild, got %+v", stats)
	}
	// После rebuild инкремент снова равен полному replay'ю (полный replay —
	// контрольный способ восстановления).
	got, err := cache.Snapshot(ctx, store, "proj", "run-1", ClearanceRestricted)
	if err != nil {
		t.Fatalf("snapshot after rebuild: %v", err)
	}
	want := controlSnapshot(t, store, ClearanceRestricted)
	if projectionSnapshotChecksum(got) != projectionSnapshotChecksum(want) {
		t.Fatalf("after rebuild incremental != full replay\n got: %+v\nwant: %+v", got, want)
	}
}

func TestProjectionCacheReconciliationCatchesInjectedDrift(t *testing.T) {
	// Прямая порча инкрементального состояния (битый checkpoint, космический
	// сбой) — сверка обязана перестроить из журнала.
	store := &hookedStore{Store: memory.New()}
	appendAll(t, store, projectionJournal(20))
	cache := NewProjectionCache(WithProjectionVerify(time.Hour, 1000), WithProjectionLog((&recordingLogger{}).logger()))
	ctx := context.Background()
	projection, err := cache.ensure(ctx, store, "proj", "run-1")
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	projection.mu.Lock()
	projection.streamChecksum ^= 0xdeadbeef // порча состояния
	projection.mu.Unlock()

	diverged, err := cache.ReconcileNow(ctx, store, "proj", "run-1")
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !diverged {
		t.Fatal("reconciliation must catch the corrupted checksum")
	}
	got, err := cache.Snapshot(ctx, store, "proj", "run-1", ClearanceRestricted)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	want := controlSnapshot(t, store, ClearanceRestricted)
	if projectionSnapshotChecksum(got) != projectionSnapshotChecksum(want) {
		t.Fatal("rebuild must restore the full-replay answer")
	}
}

// ---------------------------------------------------------------------------
// Восстановление после «рестарта»
// ---------------------------------------------------------------------------

// memoryCheckpointStore — CheckpointStore в памяти (модель персиста в БД).
type memoryCheckpointStore struct {
	mu          sync.Mutex
	saves       int
	loads       int
	checkpoints map[string]ProjectionCheckpoint
}

func newMemoryCheckpointStore() *memoryCheckpointStore {
	return &memoryCheckpointStore{checkpoints: map[string]ProjectionCheckpoint{}}
}

func (m *memoryCheckpointStore) SaveProjectionCheckpoint(_ context.Context, checkpoint ProjectionCheckpoint) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.saves++
	m.checkpoints[checkpoint.Project+"\x00"+checkpoint.Run] = checkpoint
	return nil
}

func (m *memoryCheckpointStore) LoadProjectionCheckpoint(_ context.Context, project, run string) (ProjectionCheckpoint, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loads++
	checkpoint, ok := m.checkpoints[project+"\x00"+run]
	return checkpoint, ok, nil
}

func TestProjectionCacheRestoresAfterRestartFromCheckpoint(t *testing.T) {
	store := &hookedStore{Store: memory.New()}
	journal := projectionJournal(40)
	appendAll(t, store, journal)
	persist := newMemoryCheckpointStore()
	ctx := context.Background()

	// «До рестарта»: проекция построена и сохранена в checkpoint.
	cache1 := NewProjectionCache(WithProjectionVerify(time.Hour, 1000), WithProjectionCheckpoints(persist))
	if _, err := cache1.Snapshot(ctx, store, "proj", "run-1", ClearanceRestricted); err != nil {
		t.Fatalf("snapshot before restart: %v", err)
	}
	cache1.saveCheckpoint(ctx, mustProjection(t, cache1, store), projectionKey{"proj", "run-1"})

	// «Рестарт»: новый кэш (память пуста), тот же checkpoint-store.
	cache2 := NewProjectionCache(WithProjectionVerify(time.Hour, 1000), WithProjectionCheckpoints(persist))
	_, fetchedBefore := store.counters()
	got, err := cache2.Snapshot(ctx, store, "proj", "run-1", ClearanceRestricted)
	if err != nil {
		t.Fatalf("snapshot after restart: %v", err)
	}
	want := controlSnapshot(t, store, ClearanceRestricted)
	if projectionSnapshotChecksum(got) != projectionSnapshotChecksum(want) {
		t.Fatalf("restored snapshot != full replay\n got: %+v\nwant: %+v", got, want)
	}
	if cache2.Stats().CheckpointsRestored == 0 {
		t.Fatal("the checkpoint must be restored after the restart")
	}
	_, fetchedAfter := store.counters()
	if fetchedAfter != fetchedBefore {
		t.Fatalf("restore must not re-read history from the journal (fetched %d → %d events)", fetchedBefore, fetchedAfter)
	}

	// Новые события после рестарта применяются инкрементально с курсора.
	appendAll(t, store, projectionJournal(50)[40:])
	got, err = cache2.Snapshot(ctx, store, "proj", "run-1", ClearanceRestricted)
	if err != nil {
		t.Fatalf("snapshot after growth: %v", err)
	}
	want = controlSnapshot(t, store, ClearanceRestricted)
	if projectionSnapshotChecksum(got) != projectionSnapshotChecksum(want) {
		t.Fatal("incremental continuation after restore != full replay")
	}
}

func TestProjectionCacheRestartWithoutCheckpointStillCorrect(t *testing.T) {
	// Без персиста (memory-store, честный in-memory режим): рестарт =
	// полный rebuild из журнала — и результат тот же.
	store := &hookedStore{Store: memory.New()}
	appendAll(t, store, projectionJournal(30))
	ctx := context.Background()
	cache := NewProjectionCache(WithProjectionVerify(time.Hour, 1000))
	got, err := cache.Snapshot(ctx, store, "proj", "run-1", ClearanceUser)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	want := controlSnapshot(t, store, ClearanceUser)
	if projectionSnapshotChecksum(got) != projectionSnapshotChecksum(want) {
		t.Fatal("in-memory cache must equal full replay")
	}
}

func TestProjectionCacheRejectsTamperedCheckpoint(t *testing.T) {
	store := &hookedStore{Store: memory.New()}
	appendAll(t, store, projectionJournal(15))
	persist := newMemoryCheckpointStore()
	ctx := context.Background()

	cache1 := NewProjectionCache(WithProjectionVerify(time.Hour, 1000), WithProjectionCheckpoints(persist))
	if _, err := cache1.Snapshot(ctx, store, "proj", "run-1", ClearanceRestricted); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	cache1.saveCheckpoint(ctx, mustProjection(t, cache1, store), projectionKey{"proj", "run-1"})

	// Порча checkpoint: потеря события → контрольная сумма не сойдётся.
	persist.mu.Lock()
	checkpoint := persist.checkpoints["proj\x00run-1"]
	checkpoint.Events = checkpoint.Events[:len(checkpoint.Events)-1]
	persist.checkpoints["proj\x00run-1"] = checkpoint
	persist.mu.Unlock()

	cache2 := NewProjectionCache(WithProjectionVerify(time.Hour, 1000), WithProjectionCheckpoints(persist))
	got, err := cache2.Snapshot(ctx, store, "proj", "run-1", ClearanceRestricted)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	want := controlSnapshot(t, store, ClearanceRestricted)
	if projectionSnapshotChecksum(got) != projectionSnapshotChecksum(want) {
		t.Fatal("a tampered checkpoint must fall back to the full rebuild")
	}
	if cache2.Stats().CheckpointsRejected == 0 {
		t.Fatal("the tampered checkpoint must be counted as rejected")
	}
}

func TestProjectionCacheRejectsForeignFormatVersion(t *testing.T) {
	store := &hookedStore{Store: memory.New()}
	appendAll(t, store, projectionJournal(10))
	persist := newMemoryCheckpointStore()
	ctx := context.Background()
	cache1 := NewProjectionCache(WithProjectionVerify(time.Hour, 1000), WithProjectionCheckpoints(persist))
	if _, err := cache1.Snapshot(ctx, store, "proj", "run-1", ClearanceRestricted); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	cache1.saveCheckpoint(ctx, mustProjection(t, cache1, store), projectionKey{"proj", "run-1"})

	persist.mu.Lock()
	checkpoint := persist.checkpoints["proj\x00run-1"]
	checkpoint.FormatVersion = ProjectionFormatVersion + 1
	persist.checkpoints["proj\x00run-1"] = checkpoint
	persist.mu.Unlock()

	cache2 := NewProjectionCache(WithProjectionVerify(time.Hour, 1000), WithProjectionCheckpoints(persist))
	if _, err := cache2.Snapshot(ctx, store, "proj", "run-1", ClearanceRestricted); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if cache2.Stats().CheckpointsRejected == 0 {
		t.Fatal("a foreign projection format version must not be read")
	}
}

func TestFileCheckpointStoreRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "checkpoints")
	persist := NewFileCheckpointStore(dir)
	ctx := context.Background()
	checkpoint := ProjectionCheckpoint{
		FormatVersion:  ProjectionFormatVersion,
		Project:        "proj",
		Run:            "run-1",
		Cursor:         "cursor-1",
		LastSeq:        3,
		StreamChecksum: 42,
		SavedAt:        time.Now().UTC(),
		Events:         []Event{{EventID: "a", RunID: "run-1", Sequence: 1, Type: "run.started", Timestamp: time.Now().UTC(), Source: "runtime", Visibility: VisibilityUser}},
	}
	if err := persist.SaveProjectionCheckpoint(ctx, checkpoint); err != nil {
		t.Fatalf("save: %v", err)
	}
	got, found, err := persist.LoadProjectionCheckpoint(ctx, "proj", "run-1")
	if err != nil || !found {
		t.Fatalf("load: found=%v err=%v", found, err)
	}
	if got.Cursor != checkpoint.Cursor || got.LastSeq != 3 || got.StreamChecksum != 42 || len(got.Events) != 1 {
		t.Fatalf("checkpoint round trip mismatch: %+v", got)
	}
	if _, found, err := persist.LoadProjectionCheckpoint(ctx, "proj", "other"); err != nil || found {
		t.Fatalf("missing checkpoint must read as absent, found=%v err=%v", found, err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("checkpoint dir: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Инвалидация по новым событиям (поздние вставки)
// ---------------------------------------------------------------------------

func TestProjectionCacheInvalidatesOnLateInsert(t *testing.T) {
	store := &hookedStore{Store: memory.New()}
	appendAll(t, store, projectionJournal(20))
	cache := NewProjectionCache(WithProjectionVerify(time.Hour, 1000))
	ctx := context.Background()
	if _, err := cache.Snapshot(ctx, store, "proj", "run-1", ClearanceRestricted); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	// Поздняя вставка: occurred_at РАНЬше позиции курсора проекции — курсорное
	// продолжение такое событие не увидит, проекция обязана сброситься.
	late := projectionEvent(3, "artifact.created", map[string]any{"artifact_id": "late-art"})
	late.EventID = "ev-late"
	late.ReceivedAt = time.Now().UTC()
	if _, err := store.AppendObservation(ctx, late); err != nil {
		t.Fatalf("append late: %v", err)
	}
	cache.NotifyAppended(late)
	if cache.Stats().Invalidations == 0 {
		t.Fatal("a late insert must invalidate the cached projection")
	}
	got, err := cache.Snapshot(ctx, store, "proj", "run-1", ClearanceRestricted)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	want := controlSnapshot(t, store, ClearanceRestricted)
	if projectionSnapshotChecksum(got) != projectionSnapshotChecksum(want) {
		t.Fatal("after invalidation the snapshot must match full replay again")
	}
}

// ---------------------------------------------------------------------------
// Логгер-записыватель и помощники
// ---------------------------------------------------------------------------

// recordingLogger — журнал с подсчётом сообщений (сверка обязана логировать).
type recordingLogger struct {
	mu   sync.Mutex
	msgs []string
}

// recordingHandler — slog-handler, собирающий сообщения в recordingLogger.
type recordingHandler struct{ sink *recordingLogger }

func (h recordingHandler) Enabled(_ context.Context, _ slog.Level) bool { return true }
func (h recordingHandler) Handle(_ context.Context, r slog.Record) error {
	h.sink.record(r.Message)
	return nil
}
func (h recordingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h recordingHandler) WithGroup(string) slog.Handler      { return h }

func (r *recordingLogger) logger() *slog.Logger { return slog.New(recordingHandler{sink: r}) }

func (r *recordingLogger) record(msg string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, msg)
}

func (r *recordingLogger) count(substr string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, msg := range r.msgs {
		if strings.Contains(msg, substr) {
			n++
		}
	}
	return n
}

func mustProjection(t *testing.T, cache *ProjectionCache, store observation.Store) *runProjection {
	t.Helper()
	projection, err := cache.ensure(context.Background(), store, "proj", "run-1")
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	return projection
}
