package activity

// Инкрементальный Snapshot (docs/uee-execution-control-fixes.md §8.2):
// checkpoint-механизм поверх журнала событий — последний обработанный
// sequence/cursor, версия проекции, применение только новых событий,
// восстановление после рестарта и периодическая сверка с полным replay.
//
// Роли сторон (§8.1):
//   - Event Ledger (observation.Store) — источник фактов, единственный авторитет;
//   - ProjectionCache — производная проекция (кэш): события применяются один
//     раз (дедупликация по event_id), позиция строго монотонна (курсор
//     журнала), поэтому переход «Snapshot ↔ Event Stream» не теряет и не
//     дублирует события;
//   - полный replay (Fold поверх всех событий журнала) остаётся контрольным
//     способом: периодическая сверка сравнивает инкремент с полным проходом,
//     расхождение → полный rebuild + предупреждение в журнале (§8.2).
//
// Персист checkpoint: интерфейс CheckpointStore (реализация — файловая,
// включается env TEMPORALITY_PROJECTION_CHECKPOINT_DIR, либо store, который
// сам его реализует). Без БД/файлов кэш работает полностью в памяти:
// рестарт = честный полный rebuild из журнала.

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/temporality-project/temporality/observation"
)

// ProjectionFormatVersion — версия формата checkpoint-состояния проекции
// («версия проекции», §8.2). Несовпадение версии = честный полный rebuild:
// старый checkpoint не читается через изменённую свёртку.
const ProjectionFormatVersion = 1

// ProjectionCacheStats — честные счётчики подсистемы (§16 метрики):
// сколько раз проекция обновлялась инкрементально, сколько раз строилась
// заново и сколько сверок нашло расхождение.
type ProjectionCacheStats struct {
	// Refreshes — проходов инкрементального применения новых событий.
	Refreshes int64 `json:"refreshes"`
	// AppliedEvents — событий, применённых инкрементально.
	AppliedEvents int64 `json:"applied_events"`
	// DuplicatesSkipped — дублей, отброшенных на границе Snapshot ↔ Stream.
	DuplicatesSkipped int64 `json:"duplicates_skipped"`
	// FullRebuilds — полных перестроек проекции из журнала.
	FullRebuilds int64 `json:"full_rebuilds"`
	// Reconciliations — сверок с полным replay.
	Reconciliations int64 `json:"reconciliations"`
	// Divergences — сверок, нашедших расхождение (каждая ведёт к rebuild).
	Divergences int64 `json:"divergences"`
	// Invalidations — сбросов проекции по новым событиям (поздние вставки).
	Invalidations int64 `json:"invalidations"`
	// CheckpointsSaved / CheckpointsRestored — персист checkpoint.
	CheckpointsSaved    int64 `json:"checkpoints_saved"`
	CheckpointsRestored int64 `json:"checkpoints_restored"`
	// CheckpointsRejected — checkpoint с несовпавшей контрольной суммой или
	// версией формата (прочитан не был, проекция перестроена из журнала).
	CheckpointsRejected int64 `json:"checkpoints_rejected"`
	// StoreReads / StoreEvents — обращений к журналу и событий, из него
	// прочитанных (индикатор того, что кэш реально берёт нагрузку на себя).
	StoreReads  int64 `json:"store_reads"`
	StoreEvents int64 `json:"store_events"`
	// SnapshotRequests / SnapshotServedCached — запросов снапшота и тех, что
	// отданы без применения новых событий (тёплая проекция).
	SnapshotRequests     int64 `json:"snapshot_requests"`
	SnapshotServedCached int64 `json:"snapshot_served_cached"`
}

// ---------------------------------------------------------------------------
// Checkpoint (персист производной проекции)
// ---------------------------------------------------------------------------

// ProjectionCheckpoint — персистимое состояние одной проекции (§8.2):
// позиция в журнале (курсор + последний sequence), версия проекции, события
// проекции и контрольная сумма потока для проверки целостности.
type ProjectionCheckpoint struct {
	FormatVersion int    `json:"format_version"`
	Project       string `json:"project"`
	Run           string `json:"run"`
	// Cursor — observation.EncodeCursor последнего применённого события
	// журнала; продолжение инкремента читает только то, что после него.
	Cursor string `json:"cursor"`
	// LastSeq — последний обработанный sequence (позиция проекции).
	LastSeq int `json:"last_seq"`
	// StreamChecksum — контрольная сумма потока применённых событий:
	// ловит потерю/дублирование при восстановлении.
	StreamChecksum uint64    `json:"stream_checksum"`
	SavedAt        time.Time `json:"saved_at"`
	// Events — нормализованные события проекции (производные данные; журнал
	// остаётся источником фактов, checkpoint пересобираем из него в любой
	// момент). Сохраняются, чтобы рестарт не платил полный replay.
	Events []Event `json:"events"`
}

// CheckpointStore — персист checkpoint-маркеров проекций (§8.2 «восстановление
// после рестарта»). Опционален: без него кэш живёт в памяти, а рестарт
// восстанавливает проекции полным replay'ем (тоже корректно, просто дороже).
type CheckpointStore interface {
	SaveProjectionCheckpoint(ctx context.Context, checkpoint ProjectionCheckpoint) error
	LoadProjectionCheckpoint(ctx context.Context, project, run string) (ProjectionCheckpoint, bool, error)
}

// FileCheckpointStore — checkpoint на диске (по одному JSON-файлу на проекцию,
// атомарная запись через rename). Включается env
// TEMPORALITY_PROJECTION_CHECKPOINT_DIR; подходит и без БД.
type FileCheckpointStore struct {
	dir string
}

// NewFileCheckpointStore — checkpoint-хранилище в каталоге dir.
func NewFileCheckpointStore(dir string) *FileCheckpointStore {
	return &FileCheckpointStore{dir: dir}
}

// CheckpointStoreFromEnv — checkpoint-хранилище из env; nil, если каталог не
// задан (кэш остаётся чисто in-memory).
func CheckpointStoreFromEnv() CheckpointStore {
	dir := strings.TrimSpace(os.Getenv("TEMPORALITY_PROJECTION_CHECKPOINT_DIR"))
	if dir == "" {
		return nil
	}
	return NewFileCheckpointStore(dir)
}

func (f *FileCheckpointStore) path(project, run string) string {
	sum := fnv.New64a()
	_, _ = sum.Write([]byte(project + "\x00" + run))
	name := fmt.Sprintf("projection-%s-%x.json", sanitizeCheckpointPart(project), sum.Sum64())
	return filepath.Join(f.dir, name)
}

func sanitizeCheckpointPart(value string) string {
	out := make([]rune, 0, len(value))
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			out = append(out, r)
		default:
			out = append(out, '_')
		}
	}
	if len(out) > 40 {
		out = out[:40]
	}
	return string(out)
}

func (f *FileCheckpointStore) SaveProjectionCheckpoint(_ context.Context, checkpoint ProjectionCheckpoint) error {
	if err := os.MkdirAll(f.dir, 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(checkpoint)
	if err != nil {
		return err
	}
	final := f.path(checkpoint.Project, checkpoint.Run)
	temp := final + ".tmp"
	if err := os.WriteFile(temp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(temp, final)
}

func (f *FileCheckpointStore) LoadProjectionCheckpoint(_ context.Context, project, run string) (ProjectionCheckpoint, bool, error) {
	data, err := os.ReadFile(f.path(project, run))
	if errors.Is(err, os.ErrNotExist) {
		return ProjectionCheckpoint{}, false, nil
	}
	if err != nil {
		return ProjectionCheckpoint{}, false, err
	}
	var checkpoint ProjectionCheckpoint
	if err := json.Unmarshal(data, &checkpoint); err != nil {
		return ProjectionCheckpoint{}, false, err
	}
	return checkpoint, true, nil
}

// ---------------------------------------------------------------------------
// ProjectionCache
// ---------------------------------------------------------------------------

type projectionKey struct {
	project string
	run     string
}

// runProjection — производная проекция одного run: нормализованные события
// журнала (применены ровно один раз), инкрементальная свёртка по допускам и
// позиция в журнале.
//
// Порядок захвата замков в кэше: сначала mu проекции, затем statsMu.
// Замок кэша (ProjectionCache.mu) никогда не удерживается вместе с замком
// проекции.
type runProjection struct {
	mu sync.Mutex
	// events — нормализованные события в порядке журнала (sequence 1..N).
	events []Event
	// states — инкрементальная свёртка по допуску читателя (§14): снапшот
	// читателя считается за O(1) поверх своего состояния.
	states map[Clearance]*FoldState
	// applied — дедупликация по позиции журнала (курсору): дубль между
	// страницами/снапшотом и потоком не применяется дважды. Ключ — именно
	// позиция (occurred_at, received_at, source_id, event_id), а не только
	// event_id: журнал дедуплицирует по паре (source, event_id), и одинаковые
	// event_id разных источников — разные события.
	applied map[string]bool
	// cursor — EncodeCursor последнего применённого события журнала.
	cursor string
	// streamChecksum — контрольная сумма потока (projectionStreamChecksumStep).
	streamChecksum uint64
	// updatesSinceVerify / lastVerify — расписание сверки с полным replay.
	updatesSinceVerify int
	lastVerify         time.Time
	// lastRefreshApplied — сколько новых событий применил последний refresh
	// (0 = тёплая проекция, отдана без изменений).
	lastRefreshApplied int
	// restored — состояние пришло из checkpoint, а не из журнала.
	restored bool
	// touched — LRU-отметка (под ProjectionCache.mu).
	touched time.Time
}

func newRunProjection() *runProjection {
	states := map[Clearance]*FoldState{}
	for _, clearance := range []Clearance{ClearanceUser, ClearanceInternal, ClearanceRestricted} {
		states[clearance] = NewFoldState()
	}
	return &runProjection{
		events:  []Event{},
		states:  states,
		applied: map[string]bool{},
	}
}

// resetLocked заменяет содержимое проекции свежим состоянием. Замок и LRU-
// отметка не трогаются: *projection = *fresh скопировал бы мьютекс и сломал
// defer-unlock.
func (p *runProjection) resetLocked() {
	fresh := newRunProjection()
	p.events = fresh.events
	p.states = fresh.states
	p.applied = fresh.applied
	p.cursor = fresh.cursor
	p.streamChecksum = 0
	p.updatesSinceVerify = 0
	p.lastRefreshApplied = 0
	p.restored = false
}

// applyOne применяет одно нормализованное событие ко всем состояниям свёртки.
// Дедупликацией владеет вызывающий (маркер позиции журнала в p.applied).
func (p *runProjection) applyOne(event Event) {
	p.events = append(p.events, event)
	for clearance, state := range p.states {
		if event.VisibleTo(clearance) {
			state.Apply(event)
		}
	}
	p.streamChecksum = projectionStreamChecksumStep(p.streamChecksum, event)
}

// projectionStreamChecksumStep — контрольная сумма идентичности потока событий
// (sequence + event_id + type): потеря или дублирование события меняет сумму
// независимо от содержимого data.
func projectionStreamChecksumStep(sum uint64, event Event) uint64 {
	hash := fnv.New64a()
	var scratch [8]byte
	binary.BigEndian.PutUint64(scratch[:], uint64(event.Sequence))
	_, _ = hash.Write(scratch[:])
	_, _ = hash.Write([]byte(event.EventID))
	_, _ = hash.Write([]byte{0})
	_, _ = hash.Write([]byte(event.Type))
	return sum ^ hash.Sum64()
}

// ProjectionCacheOptions — настройки кэша (env с дефолтами, по образцу
// retention: значение всегда есть, опечатка в env не валит процесс).
type ProjectionCacheOptions struct {
	// Checkpoints — персист checkpoint; nil = только память.
	Checkpoints CheckpointStore
	// VerifyInterval — периодичность сверки с полным replay по времени.
	VerifyInterval time.Duration
	// VerifyEvery — периодичность сверки по числу обновлений.
	VerifyEvery int
	// MaxRuns — сколько проекций держать в памяти (LRU).
	MaxRuns int
	// PageSize — размер страницы инкрементального чтения журнала.
	PageSize int
	// Now — часы (тесты).
	Now func() time.Time
	// Log — журнал предупреждений о расхождениях.
	Log *slog.Logger
}

// ProjectionCacheOption — функциональная опция конфигурации.
type ProjectionCacheOption func(*ProjectionCacheOptions)

// WithProjectionCheckpoints подключает персист checkpoint-маркеров.
func WithProjectionCheckpoints(store CheckpointStore) ProjectionCacheOption {
	return func(o *ProjectionCacheOptions) { o.Checkpoints = store }
}

// WithProjectionVerify задаёт периодичность сверки с полным replay.
func WithProjectionVerify(interval time.Duration, every int) ProjectionCacheOption {
	return func(o *ProjectionCacheOptions) {
		o.VerifyInterval = interval
		o.VerifyEvery = every
	}
}

// WithProjectionMaxRuns ограничивает число кэшируемых проекций.
func WithProjectionMaxRuns(max int) ProjectionCacheOption {
	return func(o *ProjectionCacheOptions) { o.MaxRuns = max }
}

// WithProjectionPageSize задаёт размер страницы чтения журнала.
func WithProjectionPageSize(size int) ProjectionCacheOption {
	return func(o *ProjectionCacheOptions) { o.PageSize = size }
}

// WithProjectionClock подменяет часы (тесты).
func WithProjectionClock(now func() time.Time) ProjectionCacheOption {
	return func(o *ProjectionCacheOptions) { o.Now = now }
}

// WithProjectionLog задаёт журнал предупреждений.
func WithProjectionLog(log *slog.Logger) ProjectionCacheOption {
	return func(o *ProjectionCacheOptions) { o.Log = log }
}

// projectionEnvDuration читает длительность из env с дефолтом (опечатка или
// пустое значение — дефолт).
func projectionEnvDuration(key string, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		return fallback
	}
	return value
}

func projectionEnvInt(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		return fallback
	}
	return value
}

// ProjectionCache — инкрементальные проекции Activity UI (§8.2). Один кэш на
// процесс; конкурентные запросы к одному run сериализуются замком проекции,
// к разным run идут параллельно.
type ProjectionCache struct {
	mu         sync.Mutex
	entries    map[projectionKey]*runProjection
	opts       ProjectionCacheOptions
	checkpoint CheckpointStore

	statsMu sync.Mutex
	stats   ProjectionCacheStats
}

// NewProjectionCache строит кэш с дефолтами из env:
//
//	TEMPORALITY_PROJECTION_CHECKPOINT_DIR — каталог checkpoint (пусто = память);
//	TEMPORALITY_PROJECTION_VERIFY_INTERVAL — период сверки с полным replay (5m);
//	TEMPORALITY_PROJECTION_VERIFY_EVERY — сверка каждые N обновлений (64);
//	TEMPORALITY_PROJECTION_CACHE_RUNS — сколько run держать в памяти (256).
func NewProjectionCache(opts ...ProjectionCacheOption) *ProjectionCache {
	options := ProjectionCacheOptions{
		Checkpoints:    CheckpointStoreFromEnv(),
		VerifyInterval: projectionEnvDuration("TEMPORALITY_PROJECTION_VERIFY_INTERVAL", 5*time.Minute),
		VerifyEvery:    projectionEnvInt("TEMPORALITY_PROJECTION_VERIFY_EVERY", 64),
		MaxRuns:        projectionEnvInt("TEMPORALITY_PROJECTION_CACHE_RUNS", 256),
		Now:            time.Now,
		Log:            slog.Default(),
	}
	for _, opt := range opts {
		opt(&options)
	}
	if options.VerifyEvery <= 0 {
		options.VerifyEvery = 64
	}
	if options.MaxRuns <= 0 {
		options.MaxRuns = 256
	}
	if options.PageSize <= 0 {
		options.PageSize = 500
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.Log == nil {
		options.Log = slog.Default()
	}
	return &ProjectionCache{
		entries:    map[projectionKey]*runProjection{},
		opts:       options,
		checkpoint: options.Checkpoints,
	}
}

// projectionPageSize — размер страницы чтения журнала инкрементом.
func (c *ProjectionCache) projectionPageSize() int {
	if c.opts.PageSize > 0 {
		return c.opts.PageSize
	}
	return 500
}

// Stats — снимок счётчиков подсистемы (§16).
func (c *ProjectionCache) Stats() ProjectionCacheStats {
	c.statsMu.Lock()
	defer c.statsMu.Unlock()
	return c.stats
}

func (c *ProjectionCache) count(fn func(*ProjectionCacheStats)) {
	c.statsMu.Lock()
	defer c.statsMu.Unlock()
	fn(&c.stats)
}

// Invalidate сбрасывает проекцию run (например, по новым событиям, которые
// могли встать в журнале раньше позиции курсора).
func (c *ProjectionCache) Invalidate(project, run string) {
	c.mu.Lock()
	_, ok := c.entries[projectionKey{project, run}]
	if ok {
		delete(c.entries, projectionKey{project, run})
	}
	c.mu.Unlock()
	if ok {
		c.count(func(s *ProjectionCacheStats) { s.Invalidations++ })
	}
}

// NotifyAppended — хук инвалидации по новым событиям (§8.2): событие,
// вставляемое в журнал ПОСЛЕ того, как проекция прошла его позицию (поздняя
// вставка с ранним occurred_at), не будет увидено курсорным продолжением —
// такая проекция сбрасывается немедленно, следующий читатель перестроит её
// полным replay'ем. Нормальное (настоящее) событие продолжения ничего не
// стоит: следующий инкремент подхватит его с курсора.
func (c *ProjectionCache) NotifyAppended(events ...observation.Event) {
	for _, ev := range events {
		if ev.Context.Project == "" || ev.Context.Run == "" {
			continue
		}
		key := projectionKey{ev.Context.Project, ev.Context.Run}
		c.mu.Lock()
		projection, ok := c.entries[key]
		c.mu.Unlock()
		if !ok {
			continue
		}
		projection.mu.Lock()
		stale := false
		if projection.cursor != "" {
			cursor, err := observation.DecodeCursor(projection.cursor)
			if err == nil && cursor != nil && !observation.AfterCursor(ev, *cursor) {
				// Событие встало в журнале не после позиции проекции.
				stale = true
			}
		}
		projection.mu.Unlock()
		if stale {
			c.Invalidate(ev.Context.Project, ev.Context.Run)
		}
	}
}

// entry возвращает (создавая и восстанавливая) проекцию run.
func (c *ProjectionCache) entry(ctx context.Context, project, run string) *runProjection {
	key := projectionKey{project, run}
	c.mu.Lock()
	projection, ok := c.entries[key]
	if ok {
		projection.touched = c.opts.Now()
		c.mu.Unlock()
		return projection
	}
	projection = newRunProjection()
	projection.touched = c.opts.Now()
	c.entries[key] = projection
	var evicted *runProjection
	var evictedKey projectionKey
	if len(c.entries) > c.opts.MaxRuns {
		var oldestKey projectionKey
		var oldestAt time.Time
		for candidateKey, candidate := range c.entries {
			if oldestAt.IsZero() || candidate.touched.Before(oldestAt) {
				oldestKey, oldestAt = candidateKey, candidate.touched
			}
		}
		if oldestKey != key {
			evicted = c.entries[oldestKey]
			evictedKey = oldestKey
			delete(c.entries, oldestKey)
		}
	}
	c.mu.Unlock()
	// Checkpoint вытесненной проекции — вне замков кэша (см. порядок замков).
	if evicted != nil {
		c.saveCheckpoint(ctx, evicted, evictedKey)
	}
	// Восстановление после рестарта (§8.2): checkpoint есть — продолжаем с его
	// курсора; нет — первый refresh перестроит проекцию полным проходом.
	c.restoreCheckpoint(ctx, projection, project, run)
	return projection
}

func (c *ProjectionCache) restoreCheckpoint(ctx context.Context, projection *runProjection, project, run string) {
	if c.checkpoint == nil {
		return
	}
	checkpoint, found, err := c.checkpoint.LoadProjectionCheckpoint(ctx, project, run)
	if err != nil {
		c.opts.Log.Warn("projection checkpoint load failed; rebuilding from journal", "project", project, "run", run, "error", err)
		c.count(func(s *ProjectionCacheStats) { s.CheckpointsRejected++ })
		return
	}
	if !found {
		return
	}
	if checkpoint.FormatVersion != ProjectionFormatVersion {
		// Версия проекции сменилась: старое состояние не читаем через новую
		// свёртку — честный полный rebuild.
		c.count(func(s *ProjectionCacheStats) { s.CheckpointsRejected++ })
		return
	}
	projection.mu.Lock()
	defer projection.mu.Unlock()
	if projection.restored || len(projection.events) > 0 {
		return // параллельный refresh уже начал перестроение
	}
	for _, event := range checkpoint.Events {
		projection.applyOne(event)
	}
	projection.cursor = checkpoint.Cursor
	projection.restored = true
	if projection.streamChecksum != checkpoint.StreamChecksum {
		// Контрольная сумма потока разошлась с сохранённой — checkpoint
		// повреждён или журнал изменился: откатываемся в полный rebuild.
		c.opts.Log.Warn("projection checkpoint checksum mismatch; rebuilding from journal", "project", project, "run", run)
		projection.resetLocked()
		c.count(func(s *ProjectionCacheStats) { s.CheckpointsRejected++ })
		return
	}
	c.count(func(s *ProjectionCacheStats) { s.CheckpointsRestored++ })
}

// saveCheckpoint пишет checkpoint проекции (перед вытеснением или по расписанию).
func (c *ProjectionCache) saveCheckpoint(ctx context.Context, projection *runProjection, key projectionKey) {
	if c.checkpoint == nil {
		return
	}
	projection.mu.Lock()
	checkpoint := ProjectionCheckpoint{
		FormatVersion:  ProjectionFormatVersion,
		Project:        key.project,
		Run:            key.run,
		Cursor:         projection.cursor,
		LastSeq:        len(projection.events),
		StreamChecksum: projection.streamChecksum,
		SavedAt:        c.opts.Now(),
		Events:         append([]Event(nil), projection.events...),
	}
	projection.mu.Unlock()
	if err := c.checkpoint.SaveProjectionCheckpoint(ctx, checkpoint); err != nil {
		c.opts.Log.Warn("projection checkpoint save failed", "project", key.project, "run", key.run, "error", err)
		return
	}
	c.count(func(s *ProjectionCacheStats) { s.CheckpointsSaved++ })
}

// refresh применяет новые события журнала к проекции. Ошибка чтения журнала
// возвращается вызывающему (проекция остаётся прежней — честнее показать
// ошибку, чем устаревший снапшот без пометки).
func (c *ProjectionCache) refresh(ctx context.Context, store observation.Store, project, run string, projection *runProjection) error {
	projection.mu.Lock()
	defer projection.mu.Unlock()
	wasEmpty := len(projection.events) == 0
	applied := 0
	// Инкрементальное применение: читаем только то, что после курсора.
	filter := observation.Filter{Project: project, Run: run, Limit: c.projectionPageSize()}
	cursor := projection.cursor
	readPages := 0
	for {
		page, err := store.ListObservationPage(ctx, filter, cursor)
		c.count(func(s *ProjectionCacheStats) { s.StoreReads++; s.StoreEvents += int64(len(page.Events)) })
		if err != nil {
			return fmt.Errorf("load events for projection: %w", err)
		}
		readPages++
		for _, raw := range page.Events {
			next := observation.EncodeCursor(raw)
			if projection.applied[next] {
				// Дубль (перекрытие страниц, повторная доставка): применять
				// нельзя — иначе Snapshot разойдётся с полным replay'ем.
				c.count(func(s *ProjectionCacheStats) { s.DuplicatesSkipped++ })
				cursor = next
				continue
			}
			event := Normalize(raw, len(projection.events)+1)
			projection.applyOne(event)
			projection.applied[next] = true
			cursor = next
			applied++
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
		if readPages > 10000 {
			// Страховка от зацикленного курсора: не подвешиваем запрос навечно.
			return errors.New("projection refresh: event paging exceeded sanity limit")
		}
	}
	projection.cursor = cursor
	projection.restored = false
	projection.lastRefreshApplied = applied
	c.count(func(s *ProjectionCacheStats) {
		s.Refreshes++
		s.AppliedEvents += int64(applied)
	})
	if wasEmpty {
		// Свежая проекция только что перестроена полным проходом по журналу —
		// это и есть контрольный replay: сверку по расписанию можно отложить.
		projection.lastVerify = c.opts.Now()
		projection.updatesSinceVerify = 0
	} else {
		projection.updatesSinceVerify++
	}
	return nil
}

// verify — периодическая сверка инкремента с полным replay (§8.2 «периодическая
// сверка»): контрольная сумма потока + полная свёртка сравниваются с тем, что
// даёт честный проход по журналу. Расхождение → полный rebuild + предупреждение.
func (c *ProjectionCache) verify(ctx context.Context, store observation.Store, project, run string, projection *runProjection) {
	full, err := store.ProjectionEvents(ctx, observation.Filter{Project: project, Run: run})
	if err != nil {
		c.opts.Log.Warn("projection reconciliation skipped: journal read failed", "project", project, "run", run, "error", err)
		return
	}
	c.count(func(s *ProjectionCacheStats) { s.Reconciliations++; s.StoreReads++; s.StoreEvents += int64(len(full)) })
	fullNormalized := NormalizeAll(full)

	projection.mu.Lock()
	defer projection.mu.Unlock()
	projection.updatesSinceVerify = 0
	projection.lastVerify = c.opts.Now()

	expectedChecksum := uint64(0)
	for _, event := range fullNormalized {
		expectedChecksum = projectionStreamChecksumStep(expectedChecksum, event)
	}
	match := expectedChecksum == projection.streamChecksum && len(fullNormalized) == len(projection.events)
	if match {
		for _, clearance := range []Clearance{ClearanceUser, ClearanceInternal, ClearanceRestricted} {
			expected := Fold(FilterVisible(fullNormalized, clearance))
			got := projection.states[clearance].Snapshot()
			if projectionSnapshotChecksum(expected) != projectionSnapshotChecksum(got) {
				match = false
				break
			}
		}
	}
	if match {
		return
	}
	// Расхождение инкремента с контрольным полным replay'ем: полный rebuild
	// (§8.2 — полный replay остаётся контрольным способом восстановления).
	c.opts.Log.Warn("projection drift detected; full rebuild from journal",
		"project", project, "run", run,
		"events_incremental", len(projection.events), "events_full", len(fullNormalized))
	projection.resetLocked()
	for _, event := range fullNormalized {
		projection.applyOne(event)
	}
	if last := len(fullNormalized) - 1; last >= 0 {
		projection.cursor = observation.EncodeCursor(full[last])
	}
	projection.lastVerify = c.opts.Now()
	c.count(func(s *ProjectionCacheStats) { s.Divergences++; s.FullRebuilds++ })
}

// due — пора ли запускать периодическую сверку (по числу обновлений или по
// времени: без новых событий журнал всё ещё может измениться — retention).
func (c *ProjectionCache) due(projection *runProjection) bool {
	if projection.updatesSinceVerify >= c.opts.VerifyEvery {
		return true
	}
	return c.opts.Now().Sub(projection.lastVerify) >= c.opts.VerifyInterval
}

// ensure приводит проекцию в актуальность и выполняет плановую сверку.
func (c *ProjectionCache) ensure(ctx context.Context, store observation.Store, project, run string) (*runProjection, error) {
	projection := c.entry(ctx, project, run)
	if err := c.refresh(ctx, store, project, run, projection); err != nil {
		return nil, err
	}
	projection.mu.Lock()
	due := c.due(projection)
	projection.mu.Unlock()
	if due {
		c.verify(ctx, store, project, run, projection)
	}
	return projection, nil
}

// Events — нормализованные события run (проекция, применённая ровно один раз).
// Возвращаемый срез — внутренний: читатель не должен его мутировать
// (фильтрация по допуску делает собственные копии).
func (c *ProjectionCache) Events(ctx context.Context, store observation.Store, project, run string) ([]Event, error) {
	projection, err := c.ensure(ctx, store, project, run)
	if err != nil {
		return nil, err
	}
	projection.mu.Lock()
	defer projection.mu.Unlock()
	return projection.events, nil
}

// Snapshot — инкрементальный Activity Snapshot читателя (§8.2): состояние
// свёртки по допуску читателя (§14) отдаётся за O(1), новые события применяются
// только на записи.
func (c *ProjectionCache) Snapshot(ctx context.Context, store observation.Store, project, run string, clearance Clearance) (Snapshot, error) {
	c.count(func(s *ProjectionCacheStats) { s.SnapshotRequests++ })
	projection, err := c.ensure(ctx, store, project, run)
	if err != nil {
		return Snapshot{}, err
	}
	projection.mu.Lock()
	defer projection.mu.Unlock()
	state, ok := projection.states[clearance]
	if !ok {
		state = projection.states[ClearanceRestricted]
	}
	if projection.lastRefreshApplied == 0 {
		c.count(func(s *ProjectionCacheStats) { s.SnapshotServedCached++ })
	}
	return state.Snapshot(), nil
}

// ReconcileNow — принудительная сверка с полным replay (контрольный способ
// проверки, §8.2). Возвращает true, если инкремент разошёлся с журналом.
func (c *ProjectionCache) ReconcileNow(ctx context.Context, store observation.Store, project, run string) (bool, error) {
	projection, err := c.ensure(ctx, store, project, run)
	if err != nil {
		return false, err
	}
	before := c.Stats().Divergences
	c.verify(ctx, store, project, run, projection)
	return c.Stats().Divergences > before, nil
}

// projectionSnapshotChecksum — контрольная сумма снапшота (каноничный JSON,
// детерминированный порядок полей структуры).
func projectionSnapshotChecksum(snapshot Snapshot) uint64 {
	data, err := json.Marshal(snapshot)
	if err != nil {
		return 0
	}
	hash := fnv.New64a()
	_, _ = hash.Write(data)
	return hash.Sum64()
}
