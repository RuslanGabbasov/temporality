package workspace

// Watch — подписка пользователя на определённую область событий
// (Execution Control Plane, docs/execution-control-plane.md §3.9, §13):
// Run, Execution Target, Workspace, Mandate, тип событий или уровень риска.
// Подписка не изменяет полномочия и не влияет на исполнение (§3.9) — она
// определяет, какие события требуют доставки уведомлений пользователю
// (Watch Service, §15.1).
//
// CRUD — строго self-scope: пользователь управляет только своими подписками.
// Хранилище: workspace_watch (migrations/workspace/0064_alerts_watches.*).

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Области действия Watch (§13.1): Run, Execution Target, Workspace, Mandate,
// тип событий, уровень риска.
const (
	WatchScopeRun       = "run"
	WatchScopeTarget    = "target"
	WatchScopeWorkspace = "workspace"
	WatchScopeMandate   = "mandate"
	WatchScopeEventType = "event_type"
	WatchScopeRisk      = "risk"
)

// Способы доставки уведомлений (§13.4): внутренние, Matrix, desktop.
const (
	WatchChannelInApp   = "in_app"
	WatchChannelMatrix  = "matrix"
	WatchChannelDesktop = "desktop"
)

// Режимы агрегации (§13.2): немедленно или сводкой (digest) — «не следует
// отправлять пользователю каждое информационное событие» (§13.4).
const (
	WatchAggregationImmediate = "immediate"
	WatchAggregationDigest    = "digest"
)

// Watch — сущность подписки (§3.9, §13.2). ScopeRef — идентификатор объекта
// или паттерн (суффиксный `*`); EventTypes сужает типы событий (пусто — все);
// MinSeverity — минимальный уровень важности (словарь AlertSeverity);
// ExpiresAt — срок действия (пусто — бессрочно).
type Watch struct {
	ID          string
	OwnerID     string
	Name        string
	ScopeType   string
	ScopeRef    string
	EventTypes  []string
	MinSeverity string
	Channels    []string
	ExpiresAt   *time.Time
	Aggregation string
	Enabled     bool
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

var watchScopes = map[string]bool{
	WatchScopeRun: true, WatchScopeTarget: true, WatchScopeWorkspace: true,
	WatchScopeMandate: true, WatchScopeEventType: true, WatchScopeRisk: true,
}

var watchChannels = map[string]bool{
	WatchChannelInApp: true, WatchChannelMatrix: true, WatchChannelDesktop: true,
}

// WatchScopeKnown / WatchChannelKnown — словари §13.1/§13.4.
func WatchScopeKnown(scope string) bool     { return watchScopes[scope] }
func WatchChannelKnown(channel string) bool { return watchChannels[channel] }

// NormalizeWatchSeverity приводит уровень важности к словарю AlertSeverity
// (§12.2): алиасы событийного словаря info/warning честно маппятся на
// informational/attention.
func NormalizeWatchSeverity(severity string) string {
	switch strings.ToLower(strings.TrimSpace(severity)) {
	case AlertSeverityCritical:
		return AlertSeverityCritical
	case AlertSeverityAttention, "warning":
		return AlertSeverityAttention
	case AlertSeverityInformational, "info":
		return AlertSeverityInformational
	default:
		return ""
	}
}

// ValidateWatch — требования §13.2 к подписке: имя, известная область,
// словари важности/каналов/агрегации и непустые идентификаторы объектов.
func ValidateWatch(w Watch) error {
	if strings.TrimSpace(w.ID) == "" {
		return errors.New("watch id is required")
	}
	if strings.TrimSpace(w.OwnerID) == "" {
		return errors.New("watch owner_id is required")
	}
	if strings.TrimSpace(w.Name) == "" {
		return errors.New("watch name is required")
	}
	if !WatchScopeKnown(w.ScopeType) {
		return errors.New("watch scope_type must be run, target, workspace, mandate, event_type or risk")
	}
	switch w.ScopeType {
	case WatchScopeRun, WatchScopeTarget, WatchScopeMandate, WatchScopeEventType:
		if strings.TrimSpace(w.ScopeRef) == "" {
			return errors.New("watch scope_ref is required for scope " + w.ScopeType)
		}
	}
	if w.MinSeverity != "" && NormalizeWatchSeverity(w.MinSeverity) == "" {
		return errors.New("watch min_severity must be critical, attention or informational")
	}
	if len(w.Channels) == 0 {
		return errors.New("watch channels must not be empty")
	}
	for _, channel := range w.Channels {
		if !WatchChannelKnown(channel) {
			return errors.New("watch channel must be in_app, matrix or desktop")
		}
	}
	switch w.Aggregation {
	case "", WatchAggregationImmediate, WatchAggregationDigest:
	default:
		return errors.New("watch aggregation must be immediate or digest")
	}
	for i, eventType := range w.EventTypes {
		if strings.TrimSpace(eventType) == "" {
			return errors.New("watch event_types[" + itoa(i) + "] must not be empty")
		}
	}
	return nil
}

// normalizeWatchDefaults заполняет значения по умолчанию (§13.2): минимальная
// важность informational, канал in_app, агрегация immediate.
func normalizeWatchDefaults(w *Watch) {
	w.Name = strings.TrimSpace(w.Name)
	w.ScopeType = strings.TrimSpace(w.ScopeType)
	w.ScopeRef = strings.TrimSpace(w.ScopeRef)
	if w.MinSeverity == "" {
		w.MinSeverity = AlertSeverityInformational
	} else {
		w.MinSeverity = NormalizeWatchSeverity(w.MinSeverity)
	}
	if len(w.Channels) == 0 {
		w.Channels = []string{WatchChannelInApp}
	}
	if w.Aggregation == "" {
		w.Aggregation = WatchAggregationImmediate
	}
	// Типы событий — нормализованные строки без дублей.
	seen := map[string]bool{}
	types := make([]string, 0, len(w.EventTypes))
	for _, eventType := range w.EventTypes {
		eventType = strings.TrimSpace(eventType)
		if eventType == "" || seen[eventType] {
			continue
		}
		seen[eventType] = true
		types = append(types, eventType)
	}
	if len(types) == 0 {
		types = []string{}
	}
	w.EventTypes = types
}

const watchColumns = `id, owner_id, name, scope_type, scope_ref, event_types,
	min_severity, channels, expires_at, aggregation, enabled, created_at, updated_at`

func scanWatch(scanner interface{ Scan(dest ...any) error }) (Watch, error) {
	var w Watch
	var eventTypes, channels []byte
	var expiresAt *time.Time
	err := scanner.Scan(&w.ID, &w.OwnerID, &w.Name, &w.ScopeType, &w.ScopeRef, &eventTypes,
		&w.MinSeverity, &channels, &expiresAt, &w.Aggregation, &w.Enabled,
		&w.CreatedAt, &w.UpdatedAt)
	if err != nil {
		return w, err
	}
	if len(eventTypes) > 0 {
		_ = json.Unmarshal(eventTypes, &w.EventTypes)
	}
	if len(channels) > 0 {
		_ = json.Unmarshal(channels, &w.Channels)
	}
	if w.EventTypes == nil {
		w.EventTypes = []string{}
	}
	if w.Channels == nil {
		w.Channels = []string{}
	}
	w.ExpiresAt = expiresAt
	return w, nil
}

// CreateWatch создаёт подписку владельца (§13.1). ID назначает вызывающий.
func (s *Store) CreateWatch(ctx context.Context, w *Watch) error {
	if w == nil {
		return errors.New("watch is required")
	}
	normalizeWatchDefaults(w)
	if err := ValidateWatch(*w); err != nil {
		return err
	}
	eventTypes, err := json.Marshal(w.EventTypes)
	if err != nil {
		return err
	}
	channels, err := json.Marshal(w.Channels)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	w.CreatedAt, w.UpdatedAt = now, now
	_, err = s.pool.Exec(ctx,
		`INSERT INTO workspace_watch
		   (id, owner_id, name, scope_type, scope_ref, event_types, min_severity,
		    channels, expires_at, aggregation, enabled, created_at, updated_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
		w.ID, w.OwnerID, w.Name, w.ScopeType, w.ScopeRef, eventTypes, w.MinSeverity,
		channels, w.ExpiresAt, w.Aggregation, w.Enabled, w.CreatedAt, w.UpdatedAt)
	return err
}

// GetWatch — подписка владельца по id (self-scope, §16.2).
func (s *Store) GetWatch(ctx context.Context, ownerID, id string) (Watch, error) {
	row := s.pool.QueryRow(ctx,
		`SELECT `+watchColumns+` FROM workspace_watch WHERE id = $1 AND owner_id = $2`, id, ownerID)
	w, err := scanWatch(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return w, ErrNotFound
	}
	return w, err
}

// ListWatches — все подписки владельца (self-scope), новые первыми.
func (s *Store) ListWatches(ctx context.Context, ownerID string) ([]Watch, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+watchColumns+` FROM workspace_watch WHERE owner_id = $1
		 ORDER BY created_at DESC`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Watch{}
	for rows.Next() {
		item, err := scanWatch(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// ListEnabledWatches — включённые подписки всех владельцев, действующие на
// момент at (Watch Service §15.1: подбор уведомлений требует инвентаря
// подписок). CRUD — self-scope (§16.2), этот метод только для движка.
func (s *Store) ListEnabledWatches(ctx context.Context, at time.Time) ([]Watch, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+watchColumns+` FROM workspace_watch
		 WHERE enabled = TRUE AND (expires_at IS NULL OR expires_at > $1)
		 ORDER BY created_at DESC`, at.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Watch{}
	for rows.Next() {
		item, err := scanWatch(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// UpdateWatch обновляет подписку владельца (self-scope). Обновляются все
// настраиваемые поля (§13.2); чужая подписка не находится (ErrNotFound).
func (s *Store) UpdateWatch(ctx context.Context, ownerID string, w Watch) (Watch, error) {
	current, err := s.GetWatch(ctx, ownerID, w.ID)
	if err != nil {
		return Watch{}, err
	}
	updated := current
	updated.Name = w.Name
	updated.ScopeType = w.ScopeType
	updated.ScopeRef = w.ScopeRef
	updated.EventTypes = w.EventTypes
	updated.MinSeverity = w.MinSeverity
	updated.Channels = w.Channels
	updated.ExpiresAt = w.ExpiresAt
	updated.Aggregation = w.Aggregation
	updated.Enabled = w.Enabled
	normalizeWatchDefaults(&updated)
	if err := ValidateWatch(updated); err != nil {
		return Watch{}, err
	}
	eventTypes, err := json.Marshal(updated.EventTypes)
	if err != nil {
		return Watch{}, err
	}
	channels, err := json.Marshal(updated.Channels)
	if err != nil {
		return Watch{}, err
	}
	updated.UpdatedAt = time.Now().UTC()
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_watch SET
		   name = $3, scope_type = $4, scope_ref = $5, event_types = $6,
		   min_severity = $7, channels = $8, expires_at = $9, aggregation = $10,
		   enabled = $11, updated_at = $12
		 WHERE id = $1 AND owner_id = $2`,
		updated.ID, ownerID, updated.Name, updated.ScopeType, updated.ScopeRef, eventTypes,
		updated.MinSeverity, channels, updated.ExpiresAt, updated.Aggregation,
		updated.Enabled, updated.UpdatedAt)
	if err != nil {
		return Watch{}, err
	}
	if tag.RowsAffected() == 0 {
		return Watch{}, ErrNotFound
	}
	return updated, nil
}

// DeleteWatch удаляет подписку владельца (self-scope). Идемпотентно только
// в смысле отсутствия эффекта для чужой подписки — повтор получает ErrNotFound.
func (s *Store) DeleteWatch(ctx context.Context, ownerID, id string) error {
	tag, err := s.pool.Exec(ctx,
		`DELETE FROM workspace_watch WHERE id = $1 AND owner_id = $2`, id, ownerID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
