package workspace

// Предпочтения пользователя при запросе полномочий (Unified Execution
// Environment §6.5 «Повторное использование настроек»): последние
// СОГЛАСОВАННЫЕ ограничения (операции, пути, сетевой доступ, egress-политика,
// срок) по области — среда (target), тип операции (operation) или канал
// (channel). Значение предзаполняет карточку следующего запроса (§7.2) как
// suggested_constraints.
//
// ПРЕДПОЧТЕНИЕ НЕ ЯВЛЯЕТСЯ ДЕЙСТВУЮЩИМ MANDATE (§6.5, §6.4): оно никогда не
// выдаёт доступ, не ускоряет согласование и не превращается в постоянное
// разрешение — только подсказка для формы; решение принимает человек,
// авто-согласование запрещено.
//
// Хранилище: mandate_pref (migrations/workspace/0065_mandate_prefs.*) —
// ключ (user_id, key): у пользователя живёт одно последнее решение по области
// (PutMandatePref перезаписывает предыдущее).
//
// Форма value (JSONB):
//
//	{
//	  "operations": ["shell.exec", "files.read"],
//	  "allowed_paths": ["/srv/app"],
//	  "denied_paths": [],
//	  "network_access": "restricted",
//	  "network_policy": {
//	    "allowed_hosts": ["db.internal", "*.example.com"],
//	    "allowed_ports": [5432],
//	    "denied_hosts": []
//	  },
//	  "expires_in_seconds": 3600,
//	  "workspace_id": "ws-1",
//	  "saved_from_mandate": "mandate-req-…",
//	  "saved_by": "alice",
//	  "saved_at": "2026-12-17T10:00:00Z"
//	}

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Области предпочтений (§6.5): среда, тип операции, канал согласования.
const (
	MandatePrefScopeTarget    = "target"
	MandatePrefScopeOperation = "operation"
	MandatePrefScopeChannel   = "channel"
)

// MandatePref — сохранённое предпочтение пользователя (§6.5). Value —
// одобренные ограничения (см. форму выше); это снимок решения, а не полномочия.
type MandatePref struct {
	UserID    string
	Key       string
	Value     map[string]any
	CreatedAt time.Time
	UpdatedAt time.Time
}

// MandatePrefKey собирает ключ предпочтения ("target:srv-1", "operation:shell.exec",
// "channel:matrix") для GetMandatePref/PutMandatePref.
func MandatePrefKey(scope, id string) (string, error) {
	switch scope {
	case MandatePrefScopeTarget, MandatePrefScopeOperation, MandatePrefScopeChannel:
	default:
		return "", fmt.Errorf("mandate pref scope must be %q, %q or %q",
			MandatePrefScopeTarget, MandatePrefScopeOperation, MandatePrefScopeChannel)
	}
	if strings.TrimSpace(id) == "" {
		return "", errors.New("mandate pref scope id is required")
	}
	return scope + ":" + strings.TrimSpace(id), nil
}

// GetMandatePref читает предпочтение пользователя по ключу области. Отсутствие
// записи — ErrNotFound: «прежних решений нет», это не ошибка карточки (§6.5).
func (s *Store) GetMandatePref(ctx context.Context, userID, key string) (MandatePref, error) {
	if userID == "" || key == "" {
		return MandatePref{}, errors.New("user_id and key are required")
	}
	var pref MandatePref
	var value []byte
	err := s.pool.QueryRow(ctx,
		`SELECT user_id, key, value, created_at, updated_at FROM mandate_pref WHERE user_id = $1 AND key = $2`,
		userID, key).Scan(&pref.UserID, &pref.Key, &value, &pref.CreatedAt, &pref.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return MandatePref{}, ErrNotFound
	}
	if err != nil {
		return MandatePref{}, err
	}
	if len(value) > 0 {
		_ = json.Unmarshal(value, &pref.Value)
	}
	if pref.Value == nil {
		pref.Value = map[string]any{}
	}
	return pref, nil
}

// PutMandatePref сохраняет предпочтение (upsert по (user_id, key)): последнее
// согласованное решение перезаписывает предыдущее. Сбой сохранения не влияет
// на решение — предпочтение лишь подсказка (§6.5).
func (s *Store) PutMandatePref(ctx context.Context, pref MandatePref) error {
	if pref.UserID == "" || pref.Key == "" {
		return errors.New("user_id and key are required")
	}
	if pref.Value == nil {
		pref.Value = map[string]any{}
	}
	encoded, err := json.Marshal(pref.Value)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO mandate_pref (user_id, key, value)
		VALUES ($1, $2, $3)
		ON CONFLICT (user_id, key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`,
		pref.UserID, pref.Key, encoded)
	return err
}
