package main

// Git-активность агентов на уровне сессии (docs/worksession-improvments.md §6.4).
//
// «Результаты работы агентов должны быть доступны на уровне сессии.
// Пользователь должен понимать: что агент изменил, в какой рабочей копии, в
// какой ветке, какие коммиты создал, какие проверки выполнил.»
//
// Источник — фактические git.* события журнала наблюдений: их пишет граница
// исполнения, когда агент выполняет git-команду (execstream.GitEvents). Здесь
// они выбираются по запускам, связанным с сессией, и складываются в понятную
// картину: команды, ветки, коммиты, затронутые файлы, результат.
//
// Ничего не выдумывается: нет событий — нет активности. Журнал недоступен —
// честная ошибка, а не пустой список, похожий на «агент ничего не делал».

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

// sessionGitEvent — одна git-операция агента в контексте сессии (§6.4).
type sessionGitEvent struct {
	EventID    string    `json:"event_id"`
	OccurredAt time.Time `json:"occurred_at"`
	// RunID — какой агентский цикл это сделал.
	RunID string `json:"run_id,omitempty"`
	// Operation — подкоманда git (commit|checkout|merge|push|...).
	Operation string `json:"operation"`
	// Result — success | failed | conflict.
	Result string `json:"result"`
	// Repository — рабочий каталог, в котором выполнена команда.
	Repository string `json:"repository,omitempty"`
	Branch     string `json:"branch,omitempty"`
	CommitSHA  string `json:"commit_sha,omitempty"`
	Author     string `json:"author,omitempty"`
	// Files — затронутые файлы, если они видны в выводе команды.
	Files []string `json:"files,omitempty"`
	// Command — замаскированная строка команды (содержимое не хранится).
	Command string `json:"command,omitempty"`
	// Inferred — поля, выведенные из аргументов и не подтверждённые выводом.
	Inferred []string `json:"inferred,omitempty"`
}

// sessionGitActivity — git-активность сессии.
type sessionGitActivity struct {
	SessionID string `json:"session_id"`
	Events    []sessionGitEvent `json:"events"`
	// Commits — коммиты, созданные агентами в этой сессии.
	Commits []sessionGitCommit `json:"commits"`
	// Branches — ветки, которых касались агенты.
	Branches []string `json:"branches"`
	// Repositories — рабочие копии, в которых шла работа.
	Repositories []string `json:"repositories"`
	// Files — файлы, которые агенты затронули.
	Files []string `json:"files"`
	// Conflicts — операции, закончившиеся конфликтом: их человек разрешает сам.
	Conflicts []sessionGitEvent `json:"conflicts"`
}

type sessionGitCommit struct {
	SHA       string    `json:"sha"`
	Branch    string    `json:"branch,omitempty"`
	Author    string    `json:"author,omitempty"`
	RunID     string    `json:"run_id,omitempty"`
	Repository string   `json:"repository,omitempty"`
	At        time.Time `json:"at"`
}

// gitEventTypes — какие события журнала считаем git-активностью агента.
var sessionGitEventTypes = strings.Join([]string{
	"git.commit_created", "git.checkout", "git.branch_created", "git.branch_changed",
	"git.diff_available", "git.push", "git.pull", "git.merge", "git.status", "git.diff",
	"git.conflict", "git.operation_failed",
}, ",")

// collectSessionGitActivity собирает git-активность запусков сессии из журнала.
func (d *desktopAPI) collectSessionGitActivity(ctx context.Context, sessionID string) (*sessionGitActivity, int, error) {
	session, err := d.store.GetWorkSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, workspace.ErrNotFound) {
			return nil, http.StatusNotFound, err
		}
		return nil, http.StatusInternalServerError, err
	}
	// Запуски сессии: прямые связи kind=run. Диалоги тоже дают запуски, но
	// сопоставление «диалог → его запуски» требует отдельного прохода, и пока
	// честнее показать то, что связано с сессией явно.
	runIDs := []string{}
	for _, link := range session.Links {
		if link.Kind == "run" && link.RefID != "" {
			runIDs = append(runIDs, link.RefID)
		}
	}
	activity := &sessionGitActivity{SessionID: sessionID, Events: []sessionGitEvent{}, Commits: []sessionGitCommit{}, Branches: []string{}, Repositories: []string{}, Files: []string{}, Conflicts: []sessionGitEvent{}}
	if len(runIDs) == 0 {
		activity.Events = []sessionGitEvent{}
		return activity, http.StatusOK, nil
	}
	if strings.TrimSpace(d.journalURL) == "" {
		return nil, http.StatusBadGateway, errors.New("event journal is not configured")
	}
	events, status, err := d.sessionGitEvents(ctx, session.ProjectID, runIDs)
	if err != nil {
		return nil, status, err
	}
	buildSessionGitActivity(activity, events, runIDs)
	return activity, http.StatusOK, nil
}

// sessionGitEvents читает git.* события журнала по проекту и оставляет те,
// что относятся к запускам сессии.
func (d *desktopAPI) sessionGitEvents(ctx context.Context, project string, runIDs []string) ([]observation.Event, int, error) {
	wanted := make(map[string]bool, len(runIDs))
	for _, id := range runIDs {
		wanted[id] = true
	}
	var collected []observation.Event
	cursor := ""
	for page := 0; page < 20; page++ {
		events, next, status, err := d.journalPage(ctx, project, sessionGitEventTypes, cursor)
		if err != nil {
			return nil, status, err
		}
		for _, event := range events {
			if wanted[event.Context.Run] {
				collected = append(collected, event)
			}
		}
		if next == "" {
			break
		}
		cursor = next
	}
	return collected, http.StatusOK, nil
}

// journalPage — одна страница журнала событий.
func (d *desktopAPI) journalPage(ctx context.Context, project, eventTypes, cursor string) ([]observation.Event, string, int, error) {
	query := fmt.Sprintf("%s/v1/observations/events?project=%s&types=%s&limit=500",
		strings.TrimRight(d.journalURL, "/"), url.QueryEscape(project), url.QueryEscape(eventTypes))
	if cursor != "" {
		query += "&cursor=" + url.QueryEscape(cursor)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, query, nil)
	if err != nil {
		return nil, "", http.StatusInternalServerError, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, "", http.StatusBadGateway, err
	}
	defer response.Body.Close()
	var page struct {
		Events     []observation.Event `json:"events"`
		NextCursor string              `json:"next_cursor"`
	}
	if err := json.NewDecoder(response.Body).Decode(&page); err != nil {
		return nil, "", http.StatusBadGateway, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, "", http.StatusBadGateway, fmt.Errorf("journal answered %d", response.StatusCode)
	}
	return page.Events, page.NextCursor, http.StatusOK, nil
}

// buildSessionGitActivity складывает события в картину работы агентов (§6.4).
func buildSessionGitActivity(activity *sessionGitActivity, events []observation.Event, runIDs []string) {
	wanted := make(map[string]bool, len(runIDs))
	for _, id := range runIDs {
		wanted[id] = true
	}
	seenBranch := map[string]bool{}
	seenRepo := map[string]bool{}
	seenFile := map[string]bool{}
	seenCommit := map[string]bool{}
	// Журнал отдаёт события страницами: порядок задаём по времени факта.
	sorted := append([]observation.Event{}, events...)
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && sorted[j].OccurredAt.Before(sorted[j-1].OccurredAt); j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	for _, event := range sorted {
		if !wanted[event.Context.Run] {
			continue
		}
		data := event.Data
		entry := sessionGitEvent{
			EventID:    event.EventID,
			OccurredAt: event.OccurredAt,
			RunID:      event.Context.Run,
			Operation:  sessionGitString(data, "git_command"),
			Result:     sessionGitString(data, "result"),
			Repository: sessionGitString(data, "repository"),
			Branch:     sessionGitString(data, "branch"),
			CommitSHA:  sessionGitString(data, "commit_sha"),
			Author:     sessionGitString(data, "author"),
			Command:    sessionGitString(data, "command"),
			Files:      sessionGitStrings(data, "files"),
			Inferred:   sessionGitStrings(data, "inferred_fields"),
		}
		if entry.Operation == "" {
			// Тип события словаря тоже называет операцию: git.commit_created → commit.
			entry.Operation = strings.TrimPrefix(event.Type, "git.")
		}
		activity.Events = append(activity.Events, entry)

		if entry.Branch != "" && !seenBranch[entry.Branch] {
			seenBranch[entry.Branch] = true
			activity.Branches = append(activity.Branches, entry.Branch)
		}
		if entry.Repository != "" && !seenRepo[entry.Repository] {
			seenRepo[entry.Repository] = true
			activity.Repositories = append(activity.Repositories, entry.Repository)
		}
		for _, file := range entry.Files {
			if !seenFile[file] {
				seenFile[file] = true
				activity.Files = append(activity.Files, file)
			}
		}
		// Коммит — отдельный факт: агент его создал, и человек должен видеть SHA.
		if entry.CommitSHA != "" && !seenCommit[entry.CommitSHA] {
			seenCommit[entry.CommitSHA] = true
			activity.Commits = append(activity.Commits, sessionGitCommit{
				SHA: entry.CommitSHA, Branch: entry.Branch, Author: entry.Author,
				RunID: entry.RunID, Repository: entry.Repository, At: entry.OccurredAt,
			})
		}
		// Конфликт — это работа, которую агент не может закончить сам.
		if entry.Result == "conflict" {
			activity.Conflicts = append(activity.Conflicts, entry)
		}
	}
}

func sessionGitString(data map[string]any, key string) string {
	value, _ := data[key].(string)
	return strings.TrimSpace(value)
}

func sessionGitStrings(data map[string]any, key string) []string {
	raw, ok := data[key]
	if !ok || raw == nil {
		return nil
	}
	switch typed := raw.(type) {
	case []string:
		return typed
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if text, ok := item.(string); ok && strings.TrimSpace(text) != "" {
				out = append(out, text)
			}
		}
		return out
	}
	return nil
}
