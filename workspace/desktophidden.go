package workspace

// Скрытые потоки диалогов Desktop (§3.2 редизайна UX): раны и делегирования
// агентам — неизменяемая история, удалить их нельзя, поэтому пользователь
// скрывает поток из списка диалогов (desktop_hidden_dialogs,
// migrations/workspace/0058_desktop_hidden_dialogs.*). Скрытие принадлежит
// пользователю и идемпотентно — повтор лишь подтверждает его.

import (
	"context"
	"errors"
	"strings"
)

// HideDesktopDialog помечает поток диалога пользователя скрытым (архив).
// Повторный вызов ничего не меняет (ON CONFLICT DO NOTHING).
func (s *Store) HideDesktopDialog(ctx context.Context, userID, threadID string) error {
	userID = strings.TrimSpace(userID)
	threadID = strings.TrimSpace(threadID)
	if userID == "" || threadID == "" {
		return errors.New("user id and thread id are required")
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO desktop_hidden_dialogs (user_id, thread_id) VALUES ($1, $2)
		 ON CONFLICT (user_id, thread_id) DO NOTHING`, userID, threadID)
	return err
}

// ListHiddenDesktopDialogs — идентификаторы скрытых потоков пользователя
// (свежие скрытия первыми).
func (s *Store) ListHiddenDesktopDialogs(ctx context.Context, userID string) ([]string, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, errors.New("user id is required")
	}
	rows, err := s.pool.Query(ctx,
		`SELECT thread_id FROM desktop_hidden_dialogs WHERE user_id=$1
		 ORDER BY hidden_at DESC, thread_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var threadID string
		if err := rows.Scan(&threadID); err != nil {
			return nil, err
		}
		out = append(out, threadID)
	}
	return out, rows.Err()
}
