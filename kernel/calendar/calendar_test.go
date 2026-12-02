package calendar

import (
	"errors"
	"testing"
)

func TestNewDispatcher(t *testing.T) {
	cases := []struct {
		provider string
		wantOK   bool
	}{
		{"caldav", true},
		{"ews", true},
		{"ics", true},
		{"CalDAV", true},   // case-insensitive
		{"exchange", true}, // workspace.NormalizeCalendarProvider aliases
		{"webcal", true},
		{"icalendar", true},
		{"", false},
		{"smtp", false},
	}
	for _, tc := range cases {
		cfg := Config{Provider: tc.provider, URL: "https://example.com/calendar/"}
		if tc.provider == "ics" || tc.provider == "webcal" || tc.provider == "icalendar" {
			cfg.URL = "https://example.com/feed.ics"
		}
		p, err := New(cfg)
		if tc.wantOK {
			if err != nil || p == nil {
				t.Errorf("New(%q) = %v, %v; want provider", tc.provider, p, err)
			}
			continue
		}
		if tc.provider == "" {
			// Empty provider is normalized to caldav by the kernel, but New
			// itself must not guess: expect ErrUnsupportedProvider.
			if !errors.Is(err, ErrUnsupportedProvider) {
				t.Errorf("New(%q) err = %v, want ErrUnsupportedProvider", tc.provider, err)
			}
			continue
		}
		if !errors.Is(err, ErrUnsupportedProvider) {
			t.Errorf("New(%q) err = %v, want ErrUnsupportedProvider", tc.provider, err)
		}
	}
}

func TestValidateConfigAndTimezone(t *testing.T) {
	if err := ValidateConfig(Config{Provider: "ics"}); err == nil {
		t.Error("want missing-URL error")
	}

	_, err := New(Config{Provider: "ics", URL: "https://example.com/f.ics", Timezone: "Nope/Nope"})
	if err == nil {
		t.Error("want invalid-timezone error")
	}

	_, err = New(Config{Provider: "ews", URL: "https://mail.example.com", AuthKind: "oauth2"})
	if err == nil {
		t.Error("want missing oauth fields error")
	}

	_, err = New(Config{Provider: "ews", URL: "https://mail.example.com", AuthKind: "kerberos"})
	if err == nil {
		t.Error("want unsupported auth_kind error")
	}

	_, err = New(Config{Provider: "caldav", URL: "ftp://example.com/cal/"})
	if err == nil {
		t.Error("want unsupported scheme error")
	}

	if _, err := New(Config{Provider: "ews", URL: "https://mail.example.com", Timezone: "Europe/Moscow"}); err != nil {
		t.Errorf("valid ews config rejected: %v", err)
	}
}
