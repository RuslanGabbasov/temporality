package main

// Calendar integration HTTP surface (docs/personal-work-os-audit.md §8.3):
// the user's connected calendars (CalDAV / Exchange EWS / ICS subscriptions)
// as SELF-SCOPED connections with a sealed write-only credential. The routes
// manage connections and drive connection tests; the sync engine that fills
// the busy-occurrence cache lives in calendarloop.go.
//
// Credential rules (the store's contract, §8.1): the password is sealed with
// workspace.SealSecret under KERNEL_SECRET_MASTER_KEY exactly like a secret
// value and NEVER serializes — responses carry has_password only. An ICS
// subscription without credentials works without the master key at all.
//
// The calendar is the source of BUSY-ness only: events are never work items
// and nothing on these routes writes into the task boards.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/kernel/calendar"
	"github.com/temporality-project/temporality/workspace"
)

// calendarStore is the storage surface the calendar routes and sync engine
// need; *workspace.Store satisfies it and tests provide fakes.
type calendarStore interface {
	CreateWorkspaceCalendar(ctx context.Context, c *workspace.WorkspaceCalendar) error
	GetWorkspaceCalendar(ctx context.Context, userID, id string) (*workspace.WorkspaceCalendar, error)
	ListWorkspaceCalendars(ctx context.Context, userID string) ([]workspace.WorkspaceCalendar, error)
	UpdateWorkspaceCalendar(ctx context.Context, c *workspace.WorkspaceCalendar) error
	MarkWorkspaceCalendarSync(ctx context.Context, id string, at time.Time, syncErr string) error
	DeleteWorkspaceCalendar(ctx context.Context, userID, id string) error
	ReplaceWorkspaceCalendarEvents(ctx context.Context, calendarID string, windowStart, windowEnd time.Time, events []workspace.WorkspaceCalendarEvent) error
	ListWorkspaceCalendarEvents(ctx context.Context, userID string, from, to time.Time) ([]workspace.WorkspaceCalendarEvent, error)
	ListUsers(ctx context.Context) ([]workspace.User, error)
	RecordAccessAudit(ctx context.Context, actor, action, entityKind, entityID string, details map[string]any) error
}

var _ calendarStore = (*workspace.Store)(nil)

// calendarProvider mirrors calendar.Provider from kernel/calendar: the
// parallel provider implementation satisfies it structurally. The local copy
// is the seam tests inject fakes through (calendarProviderFactory below).
type calendarProvider interface {
	Fetch(ctx context.Context, from, to time.Time) ([]calendar.Event, error)
}

// calendarProviderFactory builds a provider from a connection's config.
// nil → defaultCalendarProviderFactory (kernel/calendar.New).
type calendarProviderFactory func(calendar.Config) (calendarProvider, error)

func defaultCalendarProviderFactory(cfg calendar.Config) (calendarProvider, error) {
	return calendar.New(cfg)
}

// calendarRoutesDeps carries the wiring; tests inject the provider factory
// and a fake store (the workOSRoutesDeps pattern).
type calendarRoutesDeps struct {
	mux       *http.ServeMux
	gate      *controlplane.Gate
	store     calendarStore
	masterKey []byte
	factory   calendarProviderFactory // optional; nil → calendar.New
	log       *slog.Logger
}

type calendarRoutes struct {
	store     calendarStore
	masterKey []byte
	factory   calendarProviderFactory
	log       *slog.Logger
	engine    *calendarSyncEngine
}

// registerCalendarRoutes mounts the calendar API next to the Work OS routes:
// same gate, same self-scope. The sealed-credential master key is the very
// key the secrets routes receive — storeSecretValue's contract.
func registerCalendarRoutes(mux *http.ServeMux, gate *controlplane.Gate, ws calendarStore,
	masterKey []byte, log *slog.Logger) {
	registerCalendarRoutesWith(calendarRoutesDeps{
		mux: mux, gate: gate, store: ws, masterKey: masterKey, log: log,
	})
}

func registerCalendarRoutesWith(deps calendarRoutesDeps) {
	factory := deps.factory
	if factory == nil {
		factory = defaultCalendarProviderFactory
	}
	engine := newCalendarSyncEngine(deps.store, deps.masterKey, factory, deps.log)
	// The workday's first-view lazy sync trigger runs through the default
	// engine (calendarloop.go).
	calendarSyncDefault.Store(engine)
	r := &calendarRoutes{store: deps.store, masterKey: deps.masterKey, factory: factory, log: deps.log, engine: engine}
	mux, gate := deps.mux, deps.gate

	// ---- Connections (§8.3) ----

	mux.HandleFunc("GET /v1/dashboard/calendars", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		calendars, err := r.store.ListWorkspaceCalendars(req.Context(), userID)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		if calendars == nil {
			calendars = []workspace.WorkspaceCalendar{}
		}
		writeJSON(w, 200, map[string]any{"calendars": calendars})
	})

	mux.HandleFunc("POST /v1/dashboard/calendars", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		var in calendarInput
		if err := decodeJSON(w, req, &in); err != nil {
			writeError(w, 400, err)
			return
		}
		cal := &workspace.WorkspaceCalendar{
			ID:       "cal-" + shortID(),
			UserID:   userID,
			Enabled:  true,
			AuthKind: workspace.CalendarAuthBasic,
		}
		if err := applyCalendarInput(cal, &in, true); err != nil {
			writeError(w, 422, err)
			return
		}
		if err := r.sealCalendarPassword(cal, &in); err != nil {
			writeError(w, 422, err)
			return
		}
		if err := r.store.CreateWorkspaceCalendar(req.Context(), cal); err != nil {
			writeError(w, 500, err)
			return
		}
		cal.HasPassword = len(cal.PasswordCiphertext) > 0
		_ = r.store.RecordAccessAudit(req.Context(), userID, "calendar.created", "workspace_calendar", cal.ID,
			map[string]any{"name": cal.Name, "provider": cal.Provider})
		writeJSON(w, 201, map[string]any{"calendar": cal})
	})

	mux.HandleFunc("PATCH /v1/dashboard/calendars/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		cal, err := r.store.GetWorkspaceCalendar(req.Context(), userID, req.PathValue("id"))
		if err != nil {
			writeCalendarStoreError(w, err)
			return
		}
		var in calendarInput
		if err := decodeJSON(w, req, &in); err != nil {
			writeError(w, 400, err)
			return
		}
		if err := applyCalendarInput(cal, &in, false); err != nil {
			writeError(w, 422, err)
			return
		}
		if err := r.sealCalendarPassword(cal, &in); err != nil {
			writeError(w, 422, err)
			return
		}
		if err := r.store.UpdateWorkspaceCalendar(req.Context(), cal); err != nil {
			writeCalendarStoreError(w, err)
			return
		}
		cal.HasPassword = len(cal.PasswordCiphertext) > 0
		_ = r.store.RecordAccessAudit(req.Context(), userID, "calendar.updated", "workspace_calendar", cal.ID,
			map[string]any{"name": cal.Name, "provider": cal.Provider})
		writeJSON(w, 200, map[string]any{"calendar": cal})
	})

	mux.HandleFunc("DELETE /v1/dashboard/calendars/{id}", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		if err := r.store.DeleteWorkspaceCalendar(req.Context(), userID, req.PathValue("id")); err != nil {
			writeCalendarStoreError(w, err)
			return
		}
		_ = r.store.RecordAccessAudit(req.Context(), userID, "calendar.deleted", "workspace_calendar", req.PathValue("id"), nil)
		writeJSON(w, 200, map[string]any{"deleted": true})
	})

	// ---- Connection test (§8.3): connectivity only, NOTHING is persisted ----

	mux.HandleFunc("POST /v1/dashboard/calendars/{id}/test", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleReader) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		var in calendarInput
		if err := decodeJSON(w, req, &in); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, 400, err)
			return
		}
		// The id may point at a STORED connection (fields fall back to it) or
		// at a not-yet-saved one (the body then carries every field).
		var cal *workspace.WorkspaceCalendar
		stored, err := r.store.GetWorkspaceCalendar(req.Context(), userID, req.PathValue("id"))
		switch {
		case err == nil:
			cal = stored
		case errors.Is(err, workspace.ErrNotFound):
			if in.URL == nil || strings.TrimSpace(*in.URL) == "" {
				// Nothing stored, nothing supplied — an unknown (or foreign)
				// id must read as not-found, never as a probe oracle.
				writeError(w, 404, workspace.ErrNotFound)
				return
			}
			cal = &workspace.WorkspaceCalendar{ID: req.PathValue("id"), UserID: userID, AuthKind: workspace.CalendarAuthBasic}
		default:
			writeError(w, 500, err)
			return
		}
		if err := applyCalendarInput(cal, &in, false); err != nil {
			writeError(w, 422, err)
			return
		}
		message, sample, ok := r.testCalendar(req.Context(), cal, &in)
		writeJSON(w, 200, map[string]any{"ok": ok, "message": message, "sample": sample})
	})

	// ---- Sync now (§8.3): the cache refresh runs inline, the outcome lands
	// in last_sync_at/last_sync_error on the returned row ----

	mux.HandleFunc("POST /v1/dashboard/calendars/{id}/sync", func(w http.ResponseWriter, req *http.Request) {
		if !gate.Allow(w, req, controlplane.RoleWriter) {
			return
		}
		userID := requestUserID(req)
		if userID == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		cal, err := r.store.GetWorkspaceCalendar(req.Context(), userID, req.PathValue("id"))
		if err != nil {
			writeCalendarStoreError(w, err)
			return
		}
		// A failed sync is an answer, not a route error: the engine records it
		// in last_sync_error and the fresh row is what the UI renders.
		_ = r.engine.SyncCalendarNow(req.Context(), cal)
		fresh, err := r.store.GetWorkspaceCalendar(req.Context(), userID, cal.ID)
		if err != nil {
			writeCalendarStoreError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"calendar": fresh})
	})
}

// calendarInput is the write-only request shape of §8.3. Password is
// write-only: absent (nil) = unchanged, "" = CLEAR the stored credential,
// non-empty = seal a new one. The same shape drives the pre-save test body.
type calendarInput struct {
	Name                *string `json:"name"`
	Provider            *string `json:"provider"`
	URL                 *string `json:"url"`
	Username            *string `json:"username"`
	Password            *string `json:"password"`
	AuthKind            *string `json:"auth_kind"`
	OAuthTenant         *string `json:"oauth_tenant"`
	OAuthClientID       *string `json:"oauth_client_id"`
	Timezone            *string `json:"timezone"`
	Enabled             *bool   `json:"enabled"`
	SyncIntervalMinutes *int    `json:"sync_interval_minutes"`
}

const calendarSyncIntervalMin = 5
const calendarSyncIntervalMax = 1440

// clampCalendarInterval pins the sync cadence to the §8.1 bounds.
func clampCalendarInterval(n int) int {
	if n < calendarSyncIntervalMin {
		return calendarSyncIntervalMin
	}
	if n > calendarSyncIntervalMax {
		return calendarSyncIntervalMax
	}
	return n
}

// applyCalendarInput folds a request into one row. required (create / pre-save
// test) demands name and url up front; on PATCH only the supplied fields move.
func applyCalendarInput(cal *workspace.WorkspaceCalendar, in *calendarInput, required bool) error {
	if in == nil {
		return nil
	}
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" {
			return errors.New("name must not be empty")
		}
		cal.Name = name
	} else if required && strings.TrimSpace(cal.Name) == "" {
		return errors.New("name is required")
	}
	if in.URL != nil {
		url := strings.TrimSpace(*in.URL)
		if url == "" {
			return errors.New("url must not be empty")
		}
		cal.URL = url
	} else if required && strings.TrimSpace(cal.URL) == "" {
		return errors.New("url is required")
	}
	if in.Provider != nil {
		cal.Provider = workspace.NormalizeCalendarProvider(*in.Provider)
	} else if required {
		cal.Provider = workspace.NormalizeCalendarProvider(cal.Provider)
	}
	if in.AuthKind != nil {
		cal.AuthKind = workspace.NormalizeCalendarAuth(*in.AuthKind)
	}
	if in.Username != nil {
		cal.Username = strings.TrimSpace(*in.Username)
	}
	if in.OAuthTenant != nil {
		cal.OAuthTenant = strings.TrimSpace(*in.OAuthTenant)
	}
	if in.OAuthClientID != nil {
		cal.OAuthClientID = strings.TrimSpace(*in.OAuthClientID)
	}
	if in.Timezone != nil {
		cal.Timezone = strings.TrimSpace(*in.Timezone)
	}
	if in.Enabled != nil {
		cal.Enabled = *in.Enabled
	}
	if in.SyncIntervalMinutes != nil {
		cal.SyncIntervalMinutes = clampCalendarInterval(*in.SyncIntervalMinutes)
	}
	return nil
}

// sealCalendarPassword applies the write-only password semantics: nil → the
// stored sealed credential stays (the store's COALESCE contract), "" → the
// credential is cleared, non-empty → sealed under the master key. Sealing
// without KERNEL_SECRET_MASTER_KEY is an actionable 422 — but only when a
// password actually arrives (ICS without credentials stays key-less).
func (r *calendarRoutes) sealCalendarPassword(cal *workspace.WorkspaceCalendar, in *calendarInput) error {
	if in == nil || in.Password == nil {
		// Absent = unchanged: the loaded sealed bytes pass through untouched
		// (the store's COALESCE keeps them, has_password keeps its value).
		return nil
	}
	if *in.Password == "" {
		// Explicit clear: non-nil empty payloads overwrite the sealed bytes.
		cal.PasswordCiphertext, cal.PasswordNonce = []byte{}, []byte{}
		return nil
	}
	ciphertext, nonce, err := sealCalendarSecret(r.masterKey, *in.Password)
	if err != nil {
		return err
	}
	cal.PasswordCiphertext, cal.PasswordNonce = ciphertext, nonce
	return nil
}

// sealCalendarSecret seals one credential exactly like a secret value.
func sealCalendarSecret(masterKey []byte, password string) ([]byte, []byte, error) {
	if masterKey == nil {
		return nil, nil, errors.New("укажите KERNEL_SECRET_MASTER_KEY: пароль календаря нельзя сохранить без мастер-ключа секретов")
	}
	ciphertext, nonce, err := workspace.SealSecret(masterKey, []byte(password))
	if err != nil {
		return nil, nil, fmt.Errorf("seal calendar password: %w", err)
	}
	return ciphertext, nonce, nil
}

// testCalendar runs the connection test over a tiny window (now−1d..now+2d):
// body fields override the stored row, the stored password is unsealed only
// when the body carries none. NEVER persists anything.
func (r *calendarRoutes) testCalendar(ctx context.Context, cal *workspace.WorkspaceCalendar, in *calendarInput) (string, int, bool) {
	cfg := calendar.Config{
		Provider:      workspace.NormalizeCalendarProvider(cal.Provider),
		URL:           cal.URL,
		Username:      cal.Username,
		AuthKind:      workspace.NormalizeCalendarAuth(cal.AuthKind),
		OAuthTenant:   cal.OAuthTenant,
		OAuthClientID: cal.OAuthClientID,
		Timezone:      cal.Timezone,
	}
	switch {
	case in != nil && in.Password != nil:
		cfg.Password = *in.Password // explicit body value ("" = no credential)
	case len(cal.PasswordCiphertext) > 0:
		if r.masterKey == nil {
			return "укажите KERNEL_SECRET_MASTER_KEY: сохранённый пароль календаря нельзя расшифровать", 0, false
		}
		plaintext, err := workspace.OpenSecret(r.masterKey, cal.PasswordCiphertext, cal.PasswordNonce)
		if err != nil {
			return fmt.Sprintf("не удалось расшифровать сохранённый пароль: %s", truncateRunes(err.Error(), 300)), 0, false
		}
		cfg.Password = string(plaintext)
	}
	provider, err := r.factory(cfg)
	if err != nil {
		return calendarTestMessage(err), 0, false
	}
	now := time.Now().UTC()
	events, err := provider.Fetch(ctx, now.Add(-24*time.Hour), now.Add(48*time.Hour))
	if err != nil {
		msg := calendarTestMessage(err)
		// The most common EWS misconfiguration: an on-prem Exchange in an AD
		// domain (login «DOMAIN\\user») answers 401 to Basic because only
		// NTLM/Negotiate is enabled for EWS. Name the fix, not just the symptom.
		if cfg.Provider == workspace.CalendarProviderEWS && strings.Contains(strings.ToLower(err.Error()), "401") {
			switch cfg.AuthKind {
			case workspace.CalendarAuthBasic:
				msg += " — сервер не принимает Basic: для доменного логина (DOMAIN\\user) выберите авторизацию NTLM"
			case workspace.CalendarAuthNTLM:
				// go-ntlmssp folds every internal handshake failure into the server's
				// bare 401, so a wrong password and an unresolvable domain look the
				// same from here. The domain part of the login is the usual culprit.
				msg += " — NTLM отклонил вход. Проверьте домен в логине (DOMAIN\\user): это домен AD сервера Exchange, он может отличаться от домена входа ADFS; попробуйте также UPN (user@домен). Не пробуйте много раз подряд — учётку заблокирует AD"
			}
		}
		return msg, 0, false
	}
	return "подключение успешно", len(events), true
}

// calendarTestMessage maps provider failures to the §8.3 phrasing and always
// carries the raw error (truncated) so misconfigurations stay debuggable.
func calendarTestMessage(err error) string {
	raw := truncateRunes(err.Error(), 300)
	text := strings.ToLower(err.Error())
	switch {
	case strings.Contains(text, "401") || strings.Contains(text, "403") ||
		strings.Contains(text, "unauthorized") || strings.Contains(text, "forbidden") ||
		strings.Contains(text, "auth") || strings.Contains(text, "credential") ||
		strings.Contains(text, "password") || strings.Contains(text, "login"):
		return "неверные учётные данные или нет доступа: " + raw
	case strings.Contains(text, "connect") || strings.Contains(text, "dial") ||
		strings.Contains(text, "timeout") || strings.Contains(text, "network") ||
		strings.Contains(text, "refused") || strings.Contains(text, "unreachable") ||
		strings.Contains(text, "dns") || strings.Contains(text, "tls") ||
		strings.Contains(text, "eof") || strings.Contains(text, "reset"):
		return "не удалось подключиться: " + raw
	default:
		return raw
	}
}

// writeCalendarStoreError maps the store's not-found to 404 (self-scope:
// another user's id must never read as anything else).
func writeCalendarStoreError(w http.ResponseWriter, err error) {
	if errors.Is(err, workspace.ErrNotFound) {
		writeError(w, 404, err)
		return
	}
	writeError(w, 500, err)
}

// truncateRunes caps a string by runes so Cyrillic messages are never cut
// mid-character.
func truncateRunes(s string, limit int) string {
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit])
}
