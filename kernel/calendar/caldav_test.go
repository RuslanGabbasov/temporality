package calendar

import (
	"bytes"
	"context"
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type multistatusEntry struct {
	href string
	ics  string
}

func cannedMultistatus(entries []multistatusEntry) string {
	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0" encoding="utf-8"?>` + "\n")
	sb.WriteString(`<D:multistatus xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav">` + "\n")
	for _, e := range entries {
		var esc bytes.Buffer
		_ = xml.EscapeText(&esc, []byte(e.ics))
		var hrefEsc bytes.Buffer
		_ = xml.EscapeText(&hrefEsc, []byte(e.href))
		sb.WriteString("<D:response><D:href>" + hrefEsc.String() + "</D:href><D:propstat><D:prop>")
		sb.WriteString("<C:calendar-data>" + esc.String() + "</C:calendar-data>")
		sb.WriteString("</D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>\n")
	}
	sb.WriteString("</D:multistatus>\n")
	return sb.String()
}

func TestCalDAVQueryAndParse(t *testing.T) {
	const calPath = "/remote.php/dav/calendars/user/default/"
	var gotMethod, gotPath, gotDepth, gotAuth string
	var gotBody string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotDepth = r.Header.Get("Depth")
		gotAuth = r.Header.Get("Authorization")
		buf := new(bytes.Buffer)
		_, _ = buf.ReadFrom(r.Body)
		gotBody = buf.String()

		w.WriteHeader(http.StatusMultiStatus)
		_, _ = w.Write([]byte(cannedMultistatus([]multistatusEntry{
			{href: calPath + "rec-1.ics", ics: icsFixture},
		})))
	}))
	defer srv.Close()

	p, err := New(Config{
		Provider: "caldav",
		URL:      srv.URL + calPath,
		Username: "alice", Password: "s3cret",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	events, err := p.Fetch(context.Background(), icsWindowFrom, icsWindowTo)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}

	if gotMethod != "REPORT" {
		t.Errorf("method = %q, want REPORT", gotMethod)
	}
	if gotPath != calPath {
		t.Errorf("path = %q, want %q (full calendar URL path)", gotPath, calPath)
	}
	if gotDepth != "1" {
		t.Errorf("Depth = %q, want 1", gotDepth)
	}
	if user, pass, ok := parseBasicAuthForTest(gotAuth); !ok || user != "alice" || pass != "s3cret" {
		t.Errorf("Authorization = %q, want Basic for alice", gotAuth)
	}
	for _, want := range []string{
		"calendar-query",
		`comp-filter`,
		`name="VCALENDAR"`,
		`name="VEVENT"`,
		"time-range",
		`start="20260301T000000Z"`,
		`end="20260310T000000Z"`,
		"calendar-data",
	} {
		if !strings.Contains(gotBody, want) {
			t.Errorf("REPORT body missing %q:\n%s", want, gotBody)
		}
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
	}
}

func TestCalDAVDigestAuth(t *testing.T) {
	requests := 0
	var authHeader, body2 string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if requests == 1 {
			w.Header().Set("WWW-Authenticate",
				`Digest realm="testrealm", nonce="deadbeef", qop="auth", algorithm=MD5, opaque="op1"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		authHeader = r.Header.Get("Authorization")
		buf := new(bytes.Buffer)
		_, _ = buf.ReadFrom(r.Body)
		body2 = buf.String()
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = w.Write([]byte(cannedMultistatus(nil)))
	}))
	defer srv.Close()

	p, err := New(Config{
		Provider: "caldav",
		URL:      srv.URL + "/cals/x/",
		Username: "alice", Password: "s3cret",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	events, err := p.Fetch(context.Background(), icsWindowFrom, icsWindowTo)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if requests != 2 {
		t.Fatalf("requests = %d, want 2 (Basic attempt + Digest retry)", requests)
	}
	for _, want := range []string{
		`Digest username="alice"`,
		`realm="testrealm"`,
		`nonce="deadbeef"`,
		`uri="/cals/x/"`,
		`qop=auth`,
		`nc=00000001`,
		`cnonce="`,
		`response="`,
		`opaque="op1"`,
		`algorithm=MD5`,
	} {
		if !strings.Contains(authHeader, want) {
			t.Errorf("Digest header missing %q: %s", want, authHeader)
		}
	}
	if !strings.Contains(body2, "calendar-query") {
		t.Errorf("REPORT body not re-sent on Digest retry: %s", body2)
	}
	if len(events) != 0 {
		t.Errorf("want empty result, got %+v", events)
	}
}

func TestCalDAVEmptyMultistatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>` +
			"\n<D:multistatus xmlns:D=\"DAV:\"></D:multistatus>\n"))
	}))
	defer srv.Close()

	p, err := New(Config{Provider: "caldav", URL: srv.URL + "/cals/empty/"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	events, err := p.Fetch(context.Background(), icsWindowFrom, icsWindowTo)
	if err != nil {
		t.Fatalf("Fetch on empty calendar must succeed: %v", err)
	}
	if events == nil || len(events) != 0 {
		t.Fatalf("want empty non-nil slice, got %v", events)
	}
}

func TestCalDAVHTTPErrorMapping(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	p, err := New(Config{Provider: "caldav", URL: srv.URL + "/cals/x/"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = p.Fetch(context.Background(), icsWindowFrom, icsWindowTo)
	if err == nil || !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "доступ запрещён") {
		t.Fatalf("want access-denied error, got %v", err)
	}
}

func TestParseDigestChallenge(t *testing.T) {
	ch, err := parseDigestChallenge(
		`Digest realm="r", nonce="n", algorithm=MD5, qop="auth,auth-int", opaque="o"`)
	if err != nil {
		t.Fatalf("parseDigestChallenge: %v", err)
	}
	if ch.realm != "r" || ch.nonce != "n" || ch.qop != "auth" || ch.opaque != "o" {
		t.Errorf("challenge = %+v", ch)
	}
	if _, err := parseDigestChallenge(`Digest realm="r", algorithm=SHA-256, nonce="n"`); err == nil {
		t.Error("want unsupported-algorithm error")
	}
	if _, err := parseDigestChallenge(`Digest realm="r"`); err == nil {
		t.Error("want missing-nonce error")
	}
}

func TestParseICSDurationVariants(t *testing.T) {
	cases := map[string]time.Duration{
		"PT2H30M": 2*time.Hour + 30*time.Minute,
		"P1W":     7 * 24 * time.Hour,
		"P1DT2H":  26 * time.Hour,
		"-PT15M":  -15 * time.Minute,
		"PT3600S": time.Hour,
		"P3D":     72 * time.Hour,
	}
	for in, want := range cases {
		got, err := parseICSDuration(in)
		if err != nil || got != want {
			t.Errorf("parseICSDuration(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "P", "T2H", "PT", "2H", "P1X"} {
		if _, err := parseICSDuration(bad); err == nil {
			t.Errorf("parseICSDuration(%q) must fail", bad)
		}
	}
}
