package workspace

// Calendar integration storage (docs/personal-work-os.md §6.4): the user's
// connected calendars (CalDAV / Exchange EWS / ICS subscriptions) and the
// cache of concrete busy events the sync loop pulls. Strictly per-user: every
// read filters by user_id; the sealed credential never leaves the store.
//
// The calendar is the source of BUSY-ness only — cached events are read-only
// for the organizer and are never work items.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Calendar provider and auth vocabularies.
const (
	CalendarProviderCalDAV = "caldav" // RFC 4791: iCloud, Google, Nextcloud, Zimbra, SOGo, …
	CalendarProviderEWS    = "ews"    // Exchange Web Services: on-prem Exchange / M365
	CalendarProviderICS    = "ics"    // iCalendar subscription URL — universal fallback

	CalendarAuthBasic  = "basic"
	CalendarAuthNTLM   = "ntlm"   // on-prem Exchange in an AD domain: «DOMAIN\\user»
	CalendarAuthOAuth2 = "oauth2"
)

var calendarProviders = map[string]bool{
	CalendarProviderCalDAV: true, CalendarProviderEWS: true, CalendarProviderICS: true,
}

// NormalizeCalendarProvider folds unknown values to caldav.
func NormalizeCalendarProvider(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case CalendarProviderEWS, "exchange":
		return CalendarProviderEWS
	case CalendarProviderICS, "ical", "icalendar", "webcal":
		return CalendarProviderICS
	default:
		return CalendarProviderCalDAV
	}
}

// NormalizeCalendarAuth folds unknown values to basic. OAuth2 is the M365
// path (client credentials); NTLM is the on-prem AD-domain path; everything
// else is Basic/Digest.
func NormalizeCalendarAuth(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case CalendarAuthOAuth2:
		return CalendarAuthOAuth2
	case CalendarAuthNTLM:
		return CalendarAuthNTLM
	}
	return CalendarAuthBasic
}

// WorkspaceCalendar is one connected calendar. The sealed credential (the
// Basic password or the OAuth2 client secret) is write-only: it never
// serializes and is read only by the sync boundary.
type WorkspaceCalendar struct {
	ID                  string     `json:"id"`
	UserID              string     `json:"user_id"`
	Name                string     `json:"name"`
	Provider            string     `json:"provider"` // caldav | ews | ics
	URL                 string     `json:"url"`
	Username            string     `json:"username,omitempty"`
	AuthKind            string     `json:"auth_kind"` // basic | ntlm | oauth2
	OAuthTenant         string     `json:"oauth_tenant,omitempty"`
	OAuthClientID       string     `json:"oauth_client_id,omitempty"`
	PasswordCiphertext  []byte     `json:"-"`
	PasswordNonce       []byte     `json:"-"`
	HasPassword         bool       `json:"has_password"`
	Timezone            string     `json:"timezone"`
	Enabled             bool       `json:"enabled"`
	SyncIntervalMinutes int        `json:"sync_interval_minutes"`
	LastSyncAt          *time.Time `json:"last_sync_at,omitempty"`
	LastSyncError       string     `json:"last_sync_error,omitempty"`
	CreatedAt           time.Time  `json:"created_at"`
	UpdatedAt           time.Time  `json:"updated_at"`
}

// WorkspaceCalendarEvent is one cached occurrence (recurring events are
// expanded at sync time). Read-only for the organizer.
type WorkspaceCalendarEvent struct {
	ID         string    `json:"id"`
	CalendarID string    `json:"calendar_id"`
	UID        string    `json:"uid,omitempty"`
	Title      string    `json:"title"`
	Location   string    `json:"location,omitempty"`
	Start      time.Time `json:"start"`
	End        time.Time `json:"end"`
	AllDay     bool      `json:"all_day"`
	Busy       bool      `json:"busy"`
	Recurring  bool      `json:"recurring"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// CalendarEventID is the deterministic occurrence id (calendar + uid + start):
// a re-sync produces the same rows, so replace-and-insert is idempotent.
func CalendarEventID(calendarID, uid string, start time.Time) string {
	sum := sha256.Sum256([]byte(calendarID + "\x00" + uid + "\x00" + start.UTC().Format(time.RFC3339)))
	return "ce-" + hex.EncodeToString(sum[:8])
}

const workspaceCalendarColumns = `id, user_id, name, provider, url, username, auth_kind,
	oauth_tenant, oauth_client_id, password_ciphertext, password_nonce, timezone, enabled,
	sync_interval_minutes, last_sync_at, last_sync_error, created_at, updated_at`

func scanWorkspaceCalendar(row pgx.Row) (*WorkspaceCalendar, error) {
	var c WorkspaceCalendar
	err := row.Scan(&c.ID, &c.UserID, &c.Name, &c.Provider, &c.URL, &c.Username, &c.AuthKind,
		&c.OAuthTenant, &c.OAuthClientID, &c.PasswordCiphertext, &c.PasswordNonce, &c.Timezone,
		&c.Enabled, &c.SyncIntervalMinutes, &c.LastSyncAt, &c.LastSyncError, &c.CreatedAt, &c.UpdatedAt)
	if err != nil {
		return nil, err
	}
	c.HasPassword = len(c.PasswordCiphertext) > 0
	return &c, nil
}

func scanWorkspaceCalendars(rows pgx.Rows) ([]WorkspaceCalendar, error) {
	result := []WorkspaceCalendar{}
	for rows.Next() {
		var c WorkspaceCalendar
		if err := rows.Scan(&c.ID, &c.UserID, &c.Name, &c.Provider, &c.URL, &c.Username, &c.AuthKind,
			&c.OAuthTenant, &c.OAuthClientID, &c.PasswordCiphertext, &c.PasswordNonce, &c.Timezone,
			&c.Enabled, &c.SyncIntervalMinutes, &c.LastSyncAt, &c.LastSyncError, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		c.HasPassword = len(c.PasswordCiphertext) > 0
		result = append(result, c)
	}
	return result, rows.Err()
}

// CreateWorkspaceCalendar stores a new connection (credential sealed by the
// caller with workspace.SealSecret).
func (s *Store) CreateWorkspaceCalendar(ctx context.Context, c *WorkspaceCalendar) error {
	now := time.Now().UTC()
	c.CreatedAt, c.UpdatedAt = now, now
	c.Provider = NormalizeCalendarProvider(c.Provider)
	c.AuthKind = NormalizeCalendarAuth(c.AuthKind)
	if c.SyncIntervalMinutes <= 0 {
		c.SyncIntervalMinutes = 15
	}
	if c.Timezone == "" {
		c.Timezone = "UTC"
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO workspace_calendar (id, user_id, name, provider, url, username, auth_kind,
			oauth_tenant, oauth_client_id, password_ciphertext, password_nonce, timezone, enabled,
			sync_interval_minutes, last_sync_at, last_sync_error, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, NULL, '', $15, $16)`,
		c.ID, c.UserID, c.Name, c.Provider, c.URL, c.Username, c.AuthKind,
		c.OAuthTenant, c.OAuthClientID, c.PasswordCiphertext, c.PasswordNonce, c.Timezone,
		c.Enabled, c.SyncIntervalMinutes, c.CreatedAt, c.UpdatedAt)
	return err
}

// GetWorkspaceCalendar returns one OWN connection; another user's id is
// not-found (never leaks existence).
func (s *Store) GetWorkspaceCalendar(ctx context.Context, userID, id string) (*WorkspaceCalendar, error) {
	c, err := scanWorkspaceCalendar(s.pool.QueryRow(ctx,
		`SELECT `+workspaceCalendarColumns+` FROM workspace_calendar WHERE id = $1 AND user_id = $2`, id, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

// ListWorkspaceCalendars returns the caller's connections, newest first.
func (s *Store) ListWorkspaceCalendars(ctx context.Context, userID string) ([]WorkspaceCalendar, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+workspaceCalendarColumns+` FROM workspace_calendar WHERE user_id = $1
		 ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanWorkspaceCalendars(rows)
}

// UpdateWorkspaceCalendar rewrites one OWN connection (the sealed credential
// columns are preserved unless the caller set them — the handlers seal only
// when a password arrives in the request).
func (s *Store) UpdateWorkspaceCalendar(ctx context.Context, c *WorkspaceCalendar) error {
	c.UpdatedAt = time.Now().UTC()
	c.Provider = NormalizeCalendarProvider(c.Provider)
	c.AuthKind = NormalizeCalendarAuth(c.AuthKind)
	tag, err := s.pool.Exec(ctx,
		`UPDATE workspace_calendar SET name = $3, provider = $4, url = $5, username = $6,
			auth_kind = $7, oauth_tenant = $8, oauth_client_id = $9,
			password_ciphertext = COALESCE($10, password_ciphertext),
			password_nonce = COALESCE($11, password_nonce),
			timezone = $12, enabled = $13, sync_interval_minutes = $14, updated_at = $15
		 WHERE id = $1 AND user_id = $2`,
		c.ID, c.UserID, c.Name, c.Provider, c.URL, c.Username, c.AuthKind,
		c.OAuthTenant, c.OAuthClientID, c.PasswordCiphertext, c.PasswordNonce,
		c.Timezone, c.Enabled, c.SyncIntervalMinutes, c.UpdatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// MarkWorkspaceCalendarSync records the sync outcome (timestamp + error).
func (s *Store) MarkWorkspaceCalendarSync(ctx context.Context, id string, at time.Time, syncErr string) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE workspace_calendar SET last_sync_at = $2, last_sync_error = $3 WHERE id = $1`,
		id, at, syncErr)
	return err
}

// DeleteWorkspaceCalendar removes one OWN connection with its cached events.
func (s *Store) DeleteWorkspaceCalendar(ctx context.Context, userID, id string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `DELETE FROM workspace_calendar WHERE id = $1 AND user_id = $2`, id, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if _, err := tx.Exec(ctx, `DELETE FROM workspace_calendar_event WHERE calendar_id = $1`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ReplaceWorkspaceCalendarEvents swaps the cached occurrences of one calendar
// inside the sync window: stale occurrences vanish (moved/cancelled meetings),
// re-syncs are idempotent (deterministic occurrence ids).
func (s *Store) ReplaceWorkspaceCalendarEvents(ctx context.Context, calendarID string, windowStart, windowEnd time.Time, events []WorkspaceCalendarEvent) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx,
		`DELETE FROM workspace_calendar_event WHERE calendar_id = $1 AND start_at >= $2 AND start_at < $3`,
		calendarID, windowStart, windowEnd); err != nil {
		return err
	}
	now := time.Now().UTC()
	for i := range events {
		e := &events[i]
		if e.ID == "" {
			e.ID = CalendarEventID(calendarID, e.UID, e.Start)
		}
		e.UpdatedAt = now
		if _, err := tx.Exec(ctx,
			`INSERT INTO workspace_calendar_event (id, calendar_id, uid, title, location, start_at, end_at,
				all_day, busy, recurring, updated_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
			 ON CONFLICT (id) DO UPDATE SET title = $4, location = $5, start_at = $6, end_at = $7,
				all_day = $8, busy = $9, recurring = $10, updated_at = $11`,
			e.ID, calendarID, e.UID, e.Title, e.Location, e.Start, e.End, e.AllDay, e.Busy, e.Recurring, e.UpdatedAt); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// ListWorkspaceCalendarEvents returns the busy occurrences of the caller's
// ENABLED calendars overlapping [from, to) — the «Мой день» timeline reads
// one day or one week per query.
func (s *Store) ListWorkspaceCalendarEvents(ctx context.Context, userID string, from, to time.Time) ([]WorkspaceCalendarEvent, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT e.id, e.calendar_id, e.uid, e.title, e.location, e.start_at, e.end_at,
			e.all_day, e.busy, e.recurring, e.updated_at
		 FROM workspace_calendar_event e JOIN workspace_calendar c ON c.id = e.calendar_id
		 WHERE c.user_id = $1 AND c.enabled = true AND e.start_at < $3 AND e.end_at > $2
		 ORDER BY e.start_at`, userID, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []WorkspaceCalendarEvent{}
	for rows.Next() {
		var e WorkspaceCalendarEvent
		if err := rows.Scan(&e.ID, &e.CalendarID, &e.UID, &e.Title, &e.Location, &e.Start, &e.End,
			&e.AllDay, &e.Busy, &e.Recurring, &e.UpdatedAt); err != nil {
			return nil, err
		}
		result = append(result, e)
	}
	return result, rows.Err()
}
