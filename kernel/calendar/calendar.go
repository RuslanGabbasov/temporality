// Package calendar is the read-only calendar connectivity layer of Personal
// Work OS (docs/personal-work-os.md §6.4, audit §9): it turns a connected
// calendar (RFC 4791 CalDAV — iCloud/Google/Nextcloud/Zimbra/SOGO/…, Exchange
// Web Services — on-prem Exchange/M365, or a plain iCalendar subscription
// URL) into CONCRETE busy occurrences for a time window.
//
// Design rules:
//   - Read-only. The calendar is the source of BUSY-ness, never of work: the
//     organizer never writes back and never treats events as tasks. Writing is
//     a separate opt-in capability (EventWriter, ewscreate.go) used by the
//     assistant's create_meeting — sync itself never writes.
//   - Concrete occurrences only. Recurring events are expanded inside the
//     requested window ([from, to)) — callers never see RRULEs.
//   - Credentials never leave the kernel boundary: the caller resolves the
//     sealed credential and hands it in Config; nothing is logged or echoed.
package calendar

import (
	"context"
	"errors"
	"strings"
	"time"
)

// Event is one concrete occurrence overlapping the requested window.
type Event struct {
	UID      string
	Title    string
	Location string
	Start    time.Time
	End      time.Time
	AllDay   bool
	// Busy is false for transparent events (ICS TRANSP:TRANSPARENT, EWS
	// Free/NoData): they render as free time, not as occupancy.
	Busy bool
	// Recurring marks an occurrence produced by recurrence expansion.
	Recurring bool
}

// Config is one connection's provider configuration. Password carries the
// Basic/Digest password (caldav/ews) or the OAuth2 client secret (ews).
type Config struct {
	Provider string // caldav | ews | ics
	URL      string
	Username string
	Password string
	// AuthKind selects the EWS auth: basic (on-prem) or oauth2 (M365 client
	// credentials). CalDAV/ICS use Basic/Digest or no auth.
	AuthKind      string
	OAuthTenant   string
	OAuthClientID string
	// Timezone is the IANA fallback zone for floating times and a hint for
	// Windows/unknown TZIDs (UTC when empty).
	Timezone string
}

// Provider fetches concrete occurrences overlapping [from, to). The call is
// allowed to return occurrences that merely overlap the window edges.
type Provider interface {
	Fetch(ctx context.Context, from, to time.Time) ([]Event, error)
}

// ErrUnsupportedProvider is returned by New for an unknown provider value.
var ErrUnsupportedProvider = errors.New("unsupported calendar provider")

// ValidateConfig checks the fields a provider cannot work without.
func ValidateConfig(cfg Config) error {
	if cfg.URL == "" {
		return errors.New("calendar url is required")
	}
	return nil
}

// New builds the provider for a config. Implemented per provider in
// caldav.go (RFC 4791 REPORT calendar-query), ews.go (Exchange FindItem with
// a CalendarView — Exchange expands recurrences server-side) and ics.go
// (subscription fetch + iCalendar parsing with recurrence expansion).
func New(cfg Config) (Provider, error) {
	if err := ValidateConfig(cfg); err != nil {
		return nil, err
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Provider)) {
	case "caldav":
		return newCalDAVProvider(cfg)
	case "ews", "exchange":
		return newEWSProvider(cfg)
	case "ics", "ical", "icalendar", "webcal":
		return newICSProvider(cfg)
	default:
		return nil, ErrUnsupportedProvider
	}
}
