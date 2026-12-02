package calendar

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// icsFixture exercises recurrence expansion and Busy flags end to end.
const icsFixture = `BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//test//EN
BEGIN:VEVENT
UID:rec-1
DTSTART:20260302T090000Z
DTEND:20260302T100000Z
RRULE:FREQ=DAILY;COUNT=3
SUMMARY:Синхронизация
END:VEVENT
BEGIN:VEVENT
UID:free-1
DTSTART:20260303T120000Z
DTEND:20260303T130000Z
TRANSP:TRANSPARENT
SUMMARY:Свободно
END:VEVENT
END:VCALENDAR
`

var icsWindowFrom = mustTimeInTests("2026-03-01T00:00:00Z")
var icsWindowTo = mustTimeInTests("2026-03-10T00:00:00Z")

func mustTimeInTests(s string) time.Time {
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return v
}

func TestICSFetchParses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/calendar")
		_, _ = w.Write([]byte(icsFixture))
	}))
	defer srv.Close()

	p, err := New(Config{Provider: "ics", URL: srv.URL + "/feed.ics"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	events, err := p.Fetch(context.Background(), icsWindowFrom, icsWindowTo)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}

	assertStarts(t, events, []string{
		"2026-03-02T09:00:00Z",
		"2026-03-03T09:00:00Z",
		"2026-03-03T12:00:00Z",
		"2026-03-04T09:00:00Z",
	})
	for _, ev := range events {
		if ev.UID == "rec-1" && !ev.Recurring {
			t.Errorf("recurring occurrence not marked Recurring: %+v", ev)
		}
		if ev.UID == "free-1" {
			if ev.Busy {
				t.Errorf("TRANSPARENT event must be non-busy: %+v", ev)
			}
			if ev.Recurring {
				t.Errorf("single event must not be Recurring: %+v", ev)
			}
		} else if !ev.Busy {
			t.Errorf("default event must be busy: %+v", ev)
		}
	}
}

func TestICSAuthFromConfig(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(icsFixture))
	}))
	defer srv.Close()

	p, err := New(Config{
		Provider: "ics", URL: srv.URL + "/feed.ics",
		Username: "alice", Password: "s3cret",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := p.Fetch(context.Background(), icsWindowFrom, icsWindowTo); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	user, pass, ok := parseBasicAuthForTest(gotAuth)
	if !ok || user != "alice" || pass != "s3cret" {
		t.Errorf("Authorization = %q, want Basic for alice", gotAuth)
	}
}

func TestICSAuthFromURLNotDoubled(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(icsFixture))
	}))
	defer srv.Close()

	// Credentials embedded in the subscription URL win and are sent exactly
	// once; the config fields must not override them.
	p, err := New(Config{
		Provider: "ics",
		URL:      "http://bob:hunter2@" + strings.TrimPrefix(srv.URL, "http://") + "/feed.ics",
		Username: "alice", Password: "s3cret",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := p.Fetch(context.Background(), icsWindowFrom, icsWindowTo); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	user, pass, ok := parseBasicAuthForTest(gotAuth)
	if !ok || user != "bob" || pass != "hunter2" {
		t.Errorf("Authorization = %q, want Basic for URL-embedded bob", gotAuth)
	}
}

func TestICSErrors(t *testing.T) {
	t.Run("http-500-wrapped", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "boom", http.StatusInternalServerError)
		}))
		defer srv.Close()
		p, err := New(Config{Provider: "ics", URL: srv.URL + "/feed.ics"})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		_, err = p.Fetch(context.Background(), icsWindowFrom, icsWindowTo)
		if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
			t.Fatalf("want HTTP 500 error, got %v", err)
		}
	})

	t.Run("http-401-mapped", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer srv.Close()
		p, err := New(Config{Provider: "ics", URL: srv.URL + "/feed.ics"})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		_, err = p.Fetch(context.Background(), icsWindowFrom, icsWindowTo)
		if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "доступ запрещён") {
			t.Fatalf("want access-denied error, got %v", err)
		}
	})

	t.Run("oversized-body-rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(strings.Repeat("x", icsMaxBody+1)))
		}))
		defer srv.Close()
		p, err := New(Config{Provider: "ics", URL: srv.URL + "/feed.ics"})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		_, err = p.Fetch(context.Background(), icsWindowFrom, icsWindowTo)
		if err == nil || !strings.Contains(err.Error(), "слишком большой") {
			t.Fatalf("want size-limit error, got %v", err)
		}
	})

	t.Run("canceled-context", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(icsFixture))
		}))
		defer srv.Close()
		p, err := New(Config{Provider: "ics", URL: srv.URL + "/feed.ics"})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err = p.Fetch(ctx, icsWindowFrom, icsWindowTo)
		if err == nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("want canceled error, got %v", err)
		}
	})
}

func TestICSEmptyBodyIsEmptySlice(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("BEGIN:VCALENDAR\nVERSION:2.0\nEND:VCALENDAR\n"))
	}))
	defer srv.Close()

	p, err := New(Config{Provider: "ics", URL: srv.URL + "/feed.ics"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	events, err := p.Fetch(context.Background(), icsWindowFrom, icsWindowTo)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if events == nil || len(events) != 0 {
		t.Fatalf("want empty non-nil slice, got %v", events)
	}
}

func TestICSWebcalRewriteAndValidation(t *testing.T) {
	p, err := New(Config{Provider: "ics", URL: "webcal://example.com/feed.ics"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if got := p.(*icsProvider).url; got != "https://example.com/feed.ics" {
		t.Errorf("webcal URL = %q, want https rewrite", got)
	}

	p, err = New(Config{Provider: "ics", URL: "http://example.com/feed.ics"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if got := p.(*icsProvider).url; got != "http://example.com/feed.ics" {
		t.Errorf("http URL = %q, must be kept as-is", got)
	}

	if _, err := New(Config{Provider: "ics", URL: "ftp://example.com/feed.ics"}); err == nil {
		t.Error("want scheme validation error")
	}
	if _, err := New(Config{Provider: "ics", URL: "example.com/feed.ics"}); err == nil {
		t.Error("want missing-scheme error")
	}
}

// parseBasicAuthForTest decodes a Basic Authorization header value.
func parseBasicAuthForTest(v string) (user, pass string, ok bool) {
	const prefix = "Basic "
	if !strings.HasPrefix(v, prefix) {
		return "", "", false
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(v, prefix))
	if err != nil {
		return "", "", false
	}
	user, pass, ok = strings.Cut(string(decoded), ":")
	return user, pass, ok
}
