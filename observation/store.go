package observation

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"
)

var (
	ErrNotFound = errors.New("observation event not found")
	ErrConflict = errors.New("source event ID already exists with different content")
)

func NormalizeLimit(limit int) (int, error) {
	if limit == 0 {
		return 100, nil
	}
	if limit < 1 || limit > 500 {
		return 0, errors.New("limit must be between 1 and 500")
	}
	return limit, nil
}

type Filter struct {
	Project  string
	SourceID string
	EventID  string
	Run      string
	Task     string
	Actor    string
	Type     string
	Since    *time.Time
	Until    *time.Time
	KnownAt  *time.Time
	Limit    int
	// Projects restricts to events whose project_id is one of the listed —
	// the any-of companion to Project used by cross-project listings that a
	// scoped principal sees (docs/activity-scoping.md §5). Empty means no
	// constraint; it never widens anything on its own.
	Projects []string
	// ScopeKind restricts to events whose data.scope_kind matches exactly.
	// Used to load shared (org_unit / organization) knowledge regardless of
	// which project originated it.
	ScopeKind string
	// ScopeIDs restricts to events whose data.scope_id is one of the listed
	// org units; meaningful together with ScopeKind="org_unit".
	ScopeIDs []string
	// KnowledgeIDs restricts to events whose data.knowledge_id is listed;
	// used to pull the full lifecycle of shared knowledge across projects.
	KnowledgeIDs []string
	// Path restricts to events whose data.path matches exactly — the storage
	// page reads file.changed history per path (docs/sandbox-storage.md §7.2).
	// Empty means no constraint; pair it with Type="file.changed".
	Path string
	// Order: "desc" walks the window newest-first (the experience timeline's
	// progressive load paints the newest activity first, then extends into
	// the past). Empty or "asc" — the default chronological order.
	Order string
	// Types is an any-of allow-list on the event type (exact match). The
	// experience timeline uses it to load only its lifecycle vocabulary —
	// supervision verdicts and acks would otherwise fill whole pages of the
	// newest-first window with events the timeline cannot render.
	Types []string
	// Tasks is an any-of allow-list on context.task (exact match) — the
	// companion to the singular Task. The experience timeline's saga filter
	// passes the saga's bound task ids here: the journal then returns only the
	// events of that saga's tasks (delegation children inherit the task, so
	// whole chains come through) instead of the whole project window. Empty
	// means no constraint.
	Tasks []string
	// ActorScope restricts run-carrying events (run_id <> '') to runs whose
	// initiating actor is in the list (docs/activity-scoping.md, the operator
	// visibility model): the journal joins workspace_run's exec_context.actor /
	// authorized_by.user_id. Nil = no restriction (admins, service principals);
	// an empty non-nil slice matches no runs at all.
	ActorScope []string
	// State is a virtual run-state filter — the only supported value is
	// "running": it narrows to run.started events with a non-empty run and no
	// terminal twin (run.completed / run.failed / run.cancelled) for the same
	// run. The runs-list page merges these into its newest-first window so
	// long-lived unfinished runs never fall out of the visible page — terminal
	// statuses are matched server-side, where the whole history is reachable,
	// instead of in a bounded client window. Empty means no constraint.
	State string
}

// TerminalRunEventTypes are the lifecycle events that close a run. The virtual
// State="running" filter (Filter.State) excludes run.started rows whose run
// has any of these twins; the memory store and the SQL predicate must stay in
// agreement — TestObservationEventsStateRunning pins the contract.
var TerminalRunEventTypes = []string{"run.completed", "run.failed", "run.cancelled"}

// IsTerminalRunEvent reports whether the event type closes its run.
func IsTerminalRunEvent(eventType string) bool {
	for _, t := range TerminalRunEventTypes {
		if t == eventType {
			return true
		}
	}
	return false
}

type Page struct {
	Events     []Event `json:"events"`
	NextCursor string  `json:"next_cursor,omitempty"`
}

type Store interface {
	AppendObservation(context.Context, Event) (inserted bool, err error)
	GetObservation(context.Context, string, string) (Event, error)
	ListObservations(context.Context, Filter) ([]Event, error)
	ListObservationPage(context.Context, Filter, string) (Page, error)
	// ProjectionEvents loads a whole filter in ONE query, in cursor order,
	// with no page limit — for the knowledge projection's full replay. The
	// paginated path costs one round trip (plus planning, plus the cursor
	// index's overscan) per 500 rows; on the production stand that was ~190
	// pages × up to 4 scans per recompute ≈ 8 of the 8.8 s cold projection,
	// against 0.5 s for the same rows in a single pass. Implementations apply
	// the same Filter semantics as ListObservationPage minus Order/cursor.
	ProjectionEvents(context.Context, Filter) ([]Event, error)
}

// ---------------------------------------------------------------------------
// Payload offload и retention (docs/uee-execution-control-fixes.md §8.1, §8.3)
// ---------------------------------------------------------------------------

// Event Ledger хранит факты отдельно от крупных данных: большие stdout/stderr,
// diff и содержимое артефактов не лежат в основной записи события (§8.1) — они
// выносятся в content-addressed blob-хранилище, а событие несёт контролируемую
// ссылку (payload_ref). Факты событий неизменяемы: при очистке старых тел
// событие остаётся, а ссылка честно превращается в маркер payload_evicted (§8.3
// «нельзя удалять исходные события, от которых зависит обязательный аудит или
// восстановление состояния» — удаляются только крупные тела).
const (
	// Категории крупных данных (§8.3: Terminal Output, Diff, Артефакты).
	PayloadCategoryTerminalOutput = "terminal_output"
	PayloadCategoryDiff           = "diff"
	PayloadCategoryArtifact       = "artifact"
)

// PayloadInlineLimit — строки короче лимита остаются в записи события:
// offload покрывает только крупные тела, мелкие поля не усложняют чтение.
const PayloadInlineLimit = 4096

// Имена полей маркера ссылки в data события. Маркер — JSON-объект с
// payload_ref; после вытеснения тела к нему добавляется payload_evicted=true.
const (
	PayloadRefKey      = "payload_ref"
	PayloadBytesKey    = "payload_bytes"
	PayloadCategoryKey = "payload_category"
	PayloadEvictedKey  = "payload_evicted"
)

// Blob — тело крупного payload вне записи события. Ref — контент-адрес
// (sha256 от незапакованных байт): одинаковые diff/вывод хранятся один раз
// (дедупликация, §8.3). Один ref — одно тело и одна категория retention
// (категория первого писателя): тело, общее для нескольких событий/ключей,
// живёт по одному сроку.
type Blob struct {
	Ref      string
	Content  []byte
	Category string
}

// PayloadRef — контролируемая ссылка на тело payload в data события.
type PayloadRef struct {
	Ref      string
	Bytes    int64
	Category string
	Evicted  bool
}

// payloadKeyCategories — ключи data, чьи крупные строки выносятся из записи
// события, и их категории retention (§8.3).
var payloadKeyCategories = map[string]string{
	"stdout":          PayloadCategoryTerminalOutput,
	"stderr":          PayloadCategoryTerminalOutput,
	"output":          PayloadCategoryTerminalOutput,
	"tail":            PayloadCategoryTerminalOutput,
	"body":            PayloadCategoryTerminalOutput,
	"console":         PayloadCategoryTerminalOutput,
	"diff":            PayloadCategoryDiff,
	"patch":           PayloadCategoryDiff,
	"content":         PayloadCategoryArtifact,
	"artifact_content": PayloadCategoryArtifact,
}

// ComputePayloadRef — контент-адрес тела: sha256 незапакованных байт.
// Детерминирован: повторная та же строка даёт ту же ссылку (дедуп).
func ComputePayloadRef(content []byte) string {
	sum := sha256.Sum256(content)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// SplitPayloads выносит крупные строки payload из data события в blob'и,
// заменяя их маркером-ссылкой. Функция чистая и идемпотентная: вход не
// изменяется, уже вынесенные ссылки проходят насквозь. Порядок blob'ов
// детерминирован (сортировка по ключу).
func SplitPayloads(event Event) (Event, []Blob) {
	data := make(map[string]any, len(event.Data))
	for key, value := range event.Data {
		data[key] = value
	}
	blobs := make([]Blob, 0, 2)
	keys := make([]string, 0, len(data))
	for key := range data {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		category, isPayload := payloadKeyCategories[key]
		if !isPayload {
			continue
		}
		if _, ok := ParsePayloadRef(data[key]); ok {
			continue // уже ссылка (повторный split)
		}
		text, ok := data[key].(string)
		if !ok || len(text) < PayloadInlineLimit {
			continue
		}
		content := []byte(text)
		ref := ComputePayloadRef(content)
		blobs = append(blobs, Blob{Ref: ref, Content: content, Category: category})
		data[key] = PayloadRefValue(PayloadRef{Ref: ref, Bytes: int64(len(content)), Category: category})
	}
	event.Data = data
	return event, blobs
}

// ParsePayloadRef распознаёт маркер-ссылку среди значений data.
func ParsePayloadRef(value any) (PayloadRef, bool) {
	object, ok := value.(map[string]any)
	if !ok {
		return PayloadRef{}, false
	}
	ref, _ := object[PayloadRefKey].(string)
	if ref == "" {
		return PayloadRef{}, false
	}
	parsed := PayloadRef{Ref: ref}
	parsed.Bytes, _ = object[PayloadBytesKey].(int64)
	if raw, ok := object[PayloadBytesKey].(float64); ok {
		parsed.Bytes = int64(raw)
	}
	parsed.Category, _ = object[PayloadCategoryKey].(string)
	parsed.Evicted, _ = object[PayloadEvictedKey].(bool)
	return parsed, true
}

// PayloadRefValue строит значение data для ссылки: живой маркер или честный
// маркер вытесненного тела (payload_evicted, §8.3).
func PayloadRefValue(ref PayloadRef) map[string]any {
	value := map[string]any{
		PayloadRefKey:      ref.Ref,
		PayloadBytesKey:    ref.Bytes,
		PayloadCategoryKey: ref.Category,
	}
	if ref.Evicted {
		value[PayloadEvictedKey] = true
	}
	return value
}

// PayloadRefs собирает уникальные ссылки события (для пакетной выборки тел).
func PayloadRefs(event Event) []string {
	seen := make(map[string]bool, 2)
	refs := make([]string, 0, 2)
	for _, value := range event.Data {
		parsed, ok := ParsePayloadRef(value)
		if !ok || seen[parsed.Ref] {
			continue
		}
		seen[parsed.Ref] = true
		refs = append(refs, parsed.Ref)
	}
	return refs
}

// HydratePayloads восстанавливает тела payload из blob-хранилища: живая
// ссылка снова становится строкой (потребители видят те же данные, что и без
// offload), отсутствующее или вытесненное тело превращается в маркер
// payload_evicted — честную dangling-ссылку, а не тихую потерю. resolve
// получает пакет ссылок и возвращает только живые тела.
func HydratePayloads(event Event, resolve func(refs []string) (map[string][]byte, error)) (Event, error) {
	refs := PayloadRefs(event)
	if len(refs) == 0 {
		return event, nil
	}
	alive, err := resolve(refs)
	if err != nil {
		return event, err
	}
	data := make(map[string]any, len(event.Data))
	for key, value := range event.Data {
		data[key] = value
	}
	for key, value := range event.Data {
		parsed, ok := ParsePayloadRef(value)
		if !ok {
			continue
		}
		content, found := alive[parsed.Ref]
		if !found {
			parsed.Evicted = true
			data[key] = PayloadRefValue(parsed)
			continue
		}
		data[key] = string(content)
	}
	event.Data = data
	return event, nil
}

// HydrateEvents пакетно восстанавливает тела для страницы событий: одна
// выборка ссылок вместо запроса на событие.
func HydrateEvents(events []Event, resolve func(refs []string) (map[string][]byte, error)) error {
	all := make([]string, 0, 4)
	seen := make(map[string]bool, 4)
	for _, event := range events {
		for _, ref := range PayloadRefs(event) {
			if !seen[ref] {
				seen[ref] = true
				all = append(all, ref)
			}
		}
	}
	if len(all) == 0 {
		return nil
	}
	alive, err := resolve(all)
	if err != nil {
		return err
	}
	for i := range events {
		hydrated, err := HydratePayloads(events[i], func([]string) (map[string][]byte, error) { return alive, nil })
		if err != nil {
			return err
		}
		events[i] = hydrated
	}
	return nil
}

// NormalizePayloadMarkers приводит маркеры вытесненных тел к виду живой
// ссылки — для сравнения идемпотентной повторной доставки: событие не
// считается изменившимся от того, что его тело успели вытеснить (факты-то те
// же). Сравнение фактов — SameEventFacts.
func NormalizePayloadMarkers(event Event) Event {
	data := make(map[string]any, len(event.Data))
	for key, value := range event.Data {
		if parsed, ok := ParsePayloadRef(value); ok {
			parsed.Evicted = false
			data[key] = PayloadRefValue(parsed)
			continue
		}
		data[key] = value
	}
	event.Data = data
	return event
}

// SameEventFacts сравнивает два события по нормализованным фактам:
// маркеры вытеснения не участвуют (см. NormalizePayloadMarkers).
func SameEventFacts(a, b Event) bool {
	left, errLeft := json.Marshal(NormalizePayloadMarkers(a))
	right, errRight := json.Marshal(NormalizePayloadMarkers(b))
	return errLeft == nil && errRight == nil && bytes.Equal(left, right)
}

// ProtectedEventPrefixes — типы событий-фактов, от которых зависят обязательный
// аудит и восстановление состояний (§8.3). Свип retention не удаляет такие
// события целиком никогда: даже при заданном сроке фактов остаются только
// вытесненные тела (payload_evicted), сами факты — нет.
var ProtectedEventPrefixes = []string{
	"run.", "execution.", "mandate.", "session.", "target.", "intervention.",
	"tool.", "file.", "storage.", "audit.", "auth.", "workspace.", "project.",
	"org.", "team.", "human.", "hitl.", "supervision.", "alert.", "watch.",
	"delegation.", "saga.", "knowledge.", "hint.", "skill.", "agent.",
	"artifact.", "user.", "policy.", "secret.",
}

// IsProtectedEventType — относится ли тип события к неприкосновенным фактам.
func IsProtectedEventType(eventType string) bool {
	for _, prefix := range ProtectedEventPrefixes {
		if strings.HasPrefix(eventType, prefix) {
			return true
		}
	}
	return false
}

// IsDerivedEventType — производное событие (LLM-аннотации и т.п.):
// пересчитываемые данные, допустимые к удалению целиком (§8.3 «LLM-аннотации |
// возможность удаления производных данных»).
func IsDerivedEventType(eventType string, derivedPrefixes []string) bool {
	if IsProtectedEventType(eventType) {
		return false
	}
	for _, prefix := range derivedPrefixes {
		if prefix != "" && strings.HasPrefix(eventType, prefix) {
			return true
		}
	}
	return false
}

// PayloadStore — опциональная поверхность blob-хранилища для retention-свипа
// (реализуют postgres- и memory-хранилища; интерфейс не входит в Store, чтобы
// не ломать существующие имплементации).
type PayloadStore interface {
	// CompressPayloadBlobs запаковывает gzip'ом тела старше cutoff (шаг
	// компрессии §8.3); возвращает число запакованных.
	CompressPayloadBlobs(ctx context.Context, olderThan time.Time) (int64, error)
	// EvictPayloadBlobs вытесняет тела категории старше cutoff: факт события
	// остаётся, ссылка становится payload_evicted.
	EvictPayloadBlobs(ctx context.Context, category string, olderThan time.Time) (int64, error)
	// EvictOldestPayloadBlobs вытесняет старейшие живые тела, пока суммарный
	// размер хранилища не станет ≤ maxBytes (квота §8.3).
	EvictOldestPayloadBlobs(ctx context.Context, maxBytes int64) (int64, error)
	// GCPayloadBlobs вытесняет осиротевшие тела (на них не ссылается ни одно
	// хранимое событие).
	GCPayloadBlobs(ctx context.Context) (int64, error)
	// PayloadStoreBytes — текущий объём живых тел.
	PayloadStoreBytes(ctx context.Context) (int64, error)
}

// EventRetentionStore — опциональная поверхность построчного retention.
type EventRetentionStore interface {
	// DeleteDerivedEvents удаляет производные события (аннотации) старше
	// cutoff; защищённые факты не удаляются даже при совпадении префиксов.
	DeleteDerivedEvents(ctx context.Context, derivedPrefixes []string, olderThan time.Time, batchSize int) (int64, error)
	// DeleteExpiredFacts удаляет незащищённые факты старше cutoff (вызывается
	// только при явно заданном сроке фактов; защищённые — никогда).
	DeleteExpiredFacts(ctx context.Context, olderThan time.Time, batchSize int) (int64, error)
	// PurgeProjectData — явное удаление данных проекта (удаление проекта/
	// тенанта, §8.3): события проекта и осиротевшие тела; при keepAuditFacts
	// защищённые факты остаются до истечения их compliance-срока.
	PurgeProjectData(ctx context.Context, project string, keepAuditFacts bool) (events int64, blobs int64, err error)
}
