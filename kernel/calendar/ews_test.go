package calendar

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/Azure/go-ntlmssp"
)

func cannedCalendarItem(uid, subject, start, end, allDay, fbt, calType, location string) string {
	return `<t:CalendarItem>
<t:ItemId Id="` + uid + `-id"/>
<t:Subject>` + subject + `</t:Subject>
<t:Start>` + start + `</t:Start>
<t:End>` + end + `</t:End>
<t:Location><t:DisplayName>` + location + `</t:DisplayName></t:Location>
<t:IsAllDayEvent>` + allDay + `</t:IsAllDayEvent>
<t:LegacyFreeBusyStatus>` + fbt + `</t:LegacyFreeBusyStatus>
<t:CalendarItemType>` + calType + `</t:CalendarItemType>
<t:UID>` + uid + `</t:UID>
</t:CalendarItem>`
}

func cannedFindItemResponse(items string, includesLast string) string {
	return `<?xml version="1.0" encoding="utf-8"?>
<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/" xmlns:t="http://schemas.microsoft.com/exchange/services/2006/types" xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages">
<soap:Body>
<m:FindItemResponse>
<m:ResponseMessages>
<m:FindItemResponseMessage ResponseClass="Success">
<m:ResponseCode>NoError</m:ResponseCode>
<m:RootFolder TotalItemsInView="1" IncludesLastIncompleteRange="` + includesLast + `">
<t:Items>` + items + `</t:Items>
</m:RootFolder>
</m:FindItemResponseMessage>
</m:ResponseMessages>
</m:FindItemResponse>
</soap:Body>
</soap:Envelope>`
}

func emptyFindItemResponse() string {
	return cannedFindItemResponse("", "true")
}

func TestEWSNTLMHandshake(t *testing.T) {
	// An on-prem Exchange in an AD domain answers Basic with 401 and only
	// offers NTLM (what mail.directum.ru does): the Negotiator must run the
	// Type1/Type2/Type3 handshake and never leak the Basic header on the wire.
	challenge := ntlmType2Challenge("DIRECTUM")
	var mu sync.Mutex
	var seenAuth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		mu.Lock()
		seenAuth = append(seenAuth, auth)
		mu.Unlock()
		switch {
		case strings.HasPrefix(auth, "NTLM "):
			raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(auth, "NTLM "))
			if err != nil || len(raw) < 12 {
				t.Errorf("bad NTLM message %q", auth)
			}
			// Type 1 (negotiate) → return the challenge; Type 3 (authenticate) → in.
			if len(raw) >= 12 && binary.LittleEndian.Uint32(raw[8:12]) == 1 {
				w.Header().Set("WWW-Authenticate", "NTLM "+base64.StdEncoding.EncodeToString(challenge))
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = io.ReadAll(r.Body)
			_, _ = w.Write([]byte(cannedFindItemResponse(
				cannedCalendarItem("ews-ntlm", "Встреча", "2026-03-02T09:00:00Z", "2026-03-02T10:00:00Z", "false", "Busy", "Single", ""), "true")))
		default:
			// No/Basic auth: 401 offering NTLM only — Basic is NOT accepted.
			w.Header().Set("WWW-Authenticate", "NTLM")
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer srv.Close()

	p, err := New(Config{
		Provider: "ews", URL: srv.URL, AuthKind: "ntlm",
		Username: `DIRECTUM\\gabbasov_ri`, Password: "s3cret",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	events, err := p.Fetch(context.Background(), icsWindowFrom, icsWindowTo)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(events) != 1 || events[0].Title != "Встреча" {
		t.Fatalf("got %+v, want the one meeting", events)
	}

	mu.Lock()
	defer mu.Unlock()
	// Anonymous → NTLM Type1 → NTLM Type3. No Basic header ever.
	if len(seenAuth) != 3 {
		t.Fatalf("requests seen = %d (%q), want 3 (anon, negotiate, authenticate)", len(seenAuth), seenAuth)
	}
	if seenAuth[0] != "" {
		t.Errorf("first request must be anonymous, got %q", seenAuth[0])
	}
	for _, a := range seenAuth[1:] {
		if !strings.HasPrefix(a, "NTLM ") {
			t.Errorf("expected NTLM authorization, got %q", a)
		}
	}
}

// ntlmType2Challenge builds a minimal valid NTLMSSP CHALLENGE (Type 2) with a
// UTF-16LE target name — enough for the client to answer with Type 3.
func ntlmType2Challenge(target string) []byte {
	name := utf16.Encode([]rune(target))
	nameBytes := make([]byte, len(name)*2)
	for i, u := range name {
		binary.LittleEndian.PutUint16(nameBytes[i*2:], u)
	}
	const flags = 0x00000001 // NTLMSSP_NEGOTIATE_UNICODE
	buf := make([]byte, 48, 48+len(nameBytes))
	copy(buf, "NTLMSSP\x00")
	binary.LittleEndian.PutUint32(buf[8:], 2) // MessageType: CHALLENGE
	putVarField(buf[12:], len(nameBytes), 48)
	binary.LittleEndian.PutUint32(buf[20:], flags)
	copy(buf[24:32], []byte("chalng01")) // ServerChallenge
	// buf[32:40] reserved; buf[40:48] TargetInfo varField stays zero (none)
	return append(buf, nameBytes...)
}

func putVarField(b []byte, n int, offset uint32) {
	binary.LittleEndian.PutUint16(b[0:], uint16(n))
	binary.LittleEndian.PutUint16(b[2:], uint16(n))
	binary.LittleEndian.PutUint32(b[4:], offset)
}

func TestEWSNTLMRefusesEmptyUsername(t *testing.T) {
	if _, err := New(Config{Provider: "ews", URL: "https://mail.example.com/EWS/Exchange.asmx", AuthKind: "ntlm"}); err == nil {
		t.Fatal("ntlm without a username must fail at New")
	}
}

// NTLM needs HTTP/1.1 end to end. Both halves matter: the Clone of the default
// transport still advertises h2 via ALPN, and dropping only the h2 handler
// makes the client write HTTP/1.1 into an h2 connection (EOF on the wire).
func TestEWSNTLMTransportDisablesHTTP2(t *testing.T) {
	tr := ewsNTLMTransport()
	if tr.ForceAttemptHTTP2 {
		t.Error("ForceAttemptHTTP2 must be off")
	}
	if _, ok := tr.TLSNextProto["h2"]; ok {
		t.Error("TLSNextProto must not have an h2 handler")
	}
	for _, p := range tr.TLSClientConfig.NextProtos {
		if p == "h2" {
			t.Fatalf("ALPN still offers h2: %v", tr.TLSClientConfig.NextProtos)
		}
	}
	// The provider must actually use it, not a bare Negotiator.
	p, err := New(Config{Provider: "ews", URL: "https://mail.example.com/EWS/Exchange.asmx", AuthKind: "ntlm", Username: `DOM\u`})
	if err != nil {
		t.Fatal(err)
	}
	neg, ok := p.(*ewsProvider).client.Transport.(ntlmssp.Negotiator)
	if !ok {
		t.Fatalf("transport is %T, want ntlmssp.Negotiator", p.(*ewsProvider).client.Transport)
	}
	if _, ok := neg.RoundTripper.(*http.Transport); !ok {
		t.Fatalf("Negotiator.RoundTripper is %T, want *http.Transport — nil falls back to h2-enabled http.DefaultTransport", neg.RoundTripper)
	}
	if neg.AllowBasicAuth {
		t.Error("Basic must stay off: the password must not be sent in clear")
	}
}

// An h2-capable front end (what mail.directum.ru is) must see the whole NTLM
// handshake over HTTP/1.1 — the server binds the negotiation to the connection.
func TestEWSNTLMHandshakeForcesHTTP11(t *testing.T) {
	challenge := ntlmType2Challenge("DIRECTUM")
	var mu sync.Mutex
	var protos []string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		protos = append(protos, r.Proto)
		mu.Unlock()
		if !strings.HasPrefix(r.Header.Get("Authorization"), "NTLM ") {
			w.Header().Set("WWW-Authenticate", "NTLM")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(r.Header.Get("Authorization"), "NTLM "))
		if err != nil || len(raw) < 12 {
			http.Error(w, "bad ntlm", http.StatusBadRequest)
			return
		}
		if binary.LittleEndian.Uint32(raw[8:12]) == 1 { // Type 1 → challenge
			w.Header().Set("WWW-Authenticate", "NTLM "+base64.StdEncoding.EncodeToString(challenge))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = w.Write([]byte(emptyFindItemResponse()))
	}))
	srv.EnableHTTP2 = true // the server WOULD speak h2 if the client offered it
	srv.StartTLS()
	defer srv.Close()

	p, err := New(Config{Provider: "ews", URL: srv.URL, AuthKind: "ntlm", Username: `DIRECTUM\gabbasov_ri`, Password: "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	// Trust the self-signed test certificate; the h2 settings stay untouched.
	neg := p.(*ewsProvider).client.Transport.(ntlmssp.Negotiator)
	neg.RoundTripper.(*http.Transport).TLSClientConfig.RootCAs = srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs

	if _, err := p.Fetch(context.Background(), icsWindowFrom, icsWindowTo); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(protos) != 3 {
		t.Fatalf("requests seen = %d (%v), want 3 (anon, negotiate, authenticate)", len(protos), protos)
	}
	for _, pr := range protos {
		if pr != "HTTP/1.1" {
			t.Fatalf("handshake ran over %s, want HTTP/1.1 only (%v)", pr, protos)
		}
	}
}

func TestEWSFetchBasic(t *testing.T) {
	var gotPath, gotCT, gotAction, gotAuth, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotCT = r.Header.Get("Content-Type")
		gotAction = r.Header.Get("SOAPAction")
		gotAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		gotBody = string(raw)

		items :=
			cannedCalendarItem("ews-rec", "Еженедельная встреча", "2026-03-02T09:00:00Z", "2026-03-02T10:00:00Z", "false", "Busy", "Occurrence", "Переговорная 1") +
				cannedCalendarItem("ews-free", "Свободное окно", "2026-03-03T12:00:00Z", "2026-03-03T13:00:00Z", "false", "Free", "Single", "") +
				cannedCalendarItem("ews-day", "День без планов", "2026-03-05T00:00:00Z", "2026-03-06T00:00:00Z", "true", "NoData", "Single", "")
		_, _ = w.Write([]byte(cannedFindItemResponse(items, "true")))
	}))
	defer srv.Close()

	// Bare host: /EWS/Exchange.asmx must be appended.
	p, err := New(Config{
		Provider: "ews", URL: srv.URL,
		Username: `CORP\alice`, Password: "s3cret",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	events, err := p.Fetch(context.Background(), icsWindowFrom, icsWindowTo)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}

	if gotPath != "/EWS/Exchange.asmx" {
		t.Errorf("path = %q, want /EWS/Exchange.asmx", gotPath)
	}
	// EWS is SOAP 1.1 only: an application/soap+xml request is answered with
	// HTTP 415 after a successful logon.
	if !strings.HasPrefix(gotCT, "text/xml") {
		t.Errorf("Content-Type = %q, want text/xml (SOAP 1.1)", gotCT)
	}
	if !strings.Contains(gotAction, "FindItem") {
		t.Errorf("SOAPAction = %q, want FindItem", gotAction)
	}
	if !strings.Contains(gotBody, `<Envelope xmlns="http://schemas.xmlsoap.org/soap/envelope/"`) {
		t.Errorf("request is not a SOAP 1.1 envelope:\n%s", gotBody)
	}
	if user, pass, ok := parseBasicAuthForTest(gotAuth); !ok || user != `CORP\alice` || pass != "s3cret" {
		t.Errorf("Authorization = %q, want Basic for CORP\\alice", gotAuth)
	}
	for _, want := range []string{
		`Traversal="Shallow"`,
		`<BaseShape`,
		`Default`,
		`FieldURI="calendar:Start"`,
		`FieldURI="calendar:LegacyFreeBusyStatus"`,
		`FieldURI="calendar:UID"`,
		`CalendarView`,
		`StartDate="2026-03-01T00:00:00Z"`,
		`EndDate="2026-03-10T00:00:00Z"`,
		`MaxEntriesReturned="2000"`,
		`DistinguishedFolderId`,
		`Id="calendar"`,
	} {
		if !strings.Contains(gotBody, want) {
			t.Errorf("SOAP body missing %q:\n%s", want, gotBody)
		}
	}

	if len(events) != 3 {
		t.Fatalf("got %d events, want 3: %+v", len(events), events)
	}
	assertStarts(t, events, []string{
		"2026-03-02T09:00:00Z",
		"2026-03-03T12:00:00Z",
		"2026-03-05T00:00:00Z",
	})
	if !events[0].Recurring || events[0].Title != "Еженедельная встреча" ||
		events[0].Location != "Переговорная 1" || !events[0].Busy {
		t.Errorf("recurring item mapped wrong: %+v", events[0])
	}
	if events[1].Busy || events[1].Recurring {
		t.Errorf("Free/Single item must be non-busy, non-recurring: %+v", events[1])
	}
	if !events[2].AllDay || events[2].Busy {
		t.Errorf("all-day NoData item mapped wrong: %+v", events[2])
	}
	if want := mustTime(t, "2026-03-06T00:00:00Z"); !events[2].End.Equal(want) {
		t.Errorf("all-day end = %s, want exclusive %s", events[2].End, want)
	}
}

func TestEWSUnqualifiedTimesUseConfigZone(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		items := cannedCalendarItem("mailwall", "Стена почтового ящика", "2026-03-02T09:00:00", "", "false", "Busy", "Single", "")
		_, _ = w.Write([]byte(cannedFindItemResponse(items, "true")))
	}))
	defer srv.Close()

	p, err := New(Config{
		Provider: "ews", URL: srv.URL + "/EWS/Exchange.asmx",
		AuthKind: "basic", Timezone: "Europe/Moscow",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	events, err := p.Fetch(context.Background(), icsWindowFrom, icsWindowTo)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}
	if want := mustTime(t, "2026-03-02T06:00:00Z"); !events[0].Start.Equal(want) {
		t.Errorf("start = %s, want %s (Moscow wall 09:00)", events[0].Start, want)
	}
	// End missing → +1h timed fallback.
	if want := mustTime(t, "2026-03-02T07:00:00Z"); !events[0].End.Equal(want) {
		t.Errorf("end = %s, want %s (+1h fallback)", events[0].End, want)
	}
}

func TestEWSOAuth2TokenCached(t *testing.T) {
	restoreTokenEndpoint(t)

	var tokenHits atomic.Int32
	tokSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenHits.Add(1)
		if err := r.ParseForm(); err != nil {
			t.Errorf("token form: %v", err)
		}
		if got := r.PostForm.Get("grant_type"); got != "client_credentials" {
			t.Errorf("grant_type = %q", got)
		}
		if got := r.PostForm.Get("client_id"); got != "cid-1" {
			t.Errorf("client_id = %q", got)
		}
		if got := r.PostForm.Get("client_secret"); got != "shhh" {
			t.Errorf("client_secret = %q", got)
		}
		if got := r.PostForm.Get("scope"); got != "https://outlook.office365.com/.default" {
			t.Errorf("scope = %q", got)
		}
		_, _ = w.Write([]byte(`{"access_token":"tok-1","expires_in":3600}`))
	}))
	defer tokSrv.Close()
	ewsTokenEndpoint = func(tenant string) string {
		if tenant != "contoso.onmicrosoft.com" {
			t.Errorf("tenant = %q", tenant)
		}
		return tokSrv.URL + "/token"
	}

	var bearerHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer tok-1" {
			t.Errorf("Authorization = %q, want Bearer tok-1", got)
		}
		bearerHits.Add(1)
		_, _ = w.Write([]byte(emptyFindItemResponse()))
	}))
	defer srv.Close()

	p, err := New(Config{
		Provider: "ews", URL: srv.URL,
		AuthKind: "oauth2", OAuthTenant: "contoso.onmicrosoft.com",
		OAuthClientID: "cid-1", Password: "shhh",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for i := 0; i < 2; i++ {
		if _, err := p.Fetch(context.Background(), icsWindowFrom, icsWindowTo); err != nil {
			t.Fatalf("Fetch %d: %v", i, err)
		}
	}
	if got := tokenHits.Load(); got != 1 {
		t.Errorf("token endpoint hits = %d, want 1 (cached across Fetch calls)", got)
	}
	if got := bearerHits.Load(); got != 2 {
		t.Errorf("EWS requests = %d, want 2", got)
	}
}

func TestEWSOAuth2RetryOn401(t *testing.T) {
	restoreTokenEndpoint(t)

	var tokenHits atomic.Int32
	tokSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := tokenHits.Add(1)
		_, _ = w.Write([]byte(`{"access_token":"tok-` + string(rune('0'+n)) + `","expires_in":3600}`))
	}))
	defer tokSrv.Close()
	ewsTokenEndpoint = func(tenant string) string { return tokSrv.URL + "/token" }

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer tok-1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(emptyFindItemResponse()))
	}))
	defer srv.Close()

	p, err := New(Config{
		Provider: "ews", URL: srv.URL,
		AuthKind: "oauth2", OAuthTenant: "t",
		OAuthClientID: "cid-1", Password: "shhh",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := p.Fetch(context.Background(), icsWindowFrom, icsWindowTo); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if got := tokenHits.Load(); got != 2 {
		t.Errorf("token hits = %d, want 2 (invalidate + retry on 401)", got)
	}
}

func TestEWSFaultAndHTTPErrors(t *testing.T) {
	t.Run("soap-fault", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<soap:Envelope xmlns:soap="http://www.w3.org/2003/05/soap-envelope" xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages">
<soap:Body><soap:Fault>
<soap:Code><soap:Value>soap:Sender</soap:Value><soap:Subcode><soap:Value>m:ErrorInvalidRequest</soap:Value></soap:Subcode></soap:Code>
<soap:Reason><soap:Text xml:lang="en-US">The specified request is invalid.</soap:Text></soap:Reason>
<soap:Detail><m:ResponseCode>ErrorInvalidRequest</m:ResponseCode></soap:Detail>
</soap:Fault></soap:Body></soap:Envelope>`))
		}))
		defer srv.Close()

		p, err := New(Config{Provider: "ews", URL: srv.URL})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		_, err = p.Fetch(context.Background(), icsWindowFrom, icsWindowTo)
		if err == nil || !strings.Contains(err.Error(), "ErrorInvalidRequest") ||
			!strings.Contains(err.Error(), "The specified request is invalid.") {
			t.Fatalf("want SOAP fault error, got %v", err)
		}
	})

	t.Run("soap11-fault", func(t *testing.T) {
		// What Exchange answers to a SOAP 1.1 request it dislikes (HTTP 500):
		// the 1.1 fault layout — faultcode/faultstring/detail, no Code/Reason.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/" xmlns:e="http://schemas.microsoft.com/exchange/services/2006/types">
<soap:Body><soap:Fault>
<faultcode>soap:Client</faultcode>
<faultstring>The request failed schema validation.</faultstring>
<detail><e:ResponseCode>ErrorSchemaValidation</e:ResponseCode><e:Message>The request failed schema validation: location.</e:Message></detail>
</soap:Fault></soap:Body></soap:Envelope>`))
		}))
		defer srv.Close()

		p, err := New(Config{Provider: "ews", URL: srv.URL})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		_, err = p.Fetch(context.Background(), icsWindowFrom, icsWindowTo)
		if err == nil || !strings.Contains(err.Error(), "ErrorSchemaValidation") ||
			!strings.Contains(err.Error(), "schema validation") {
			t.Fatalf("want SOAP 1.1 fault error, got %v", err)
		}
	})

	t.Run("http-401-mapped", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer srv.Close()
		p, err := New(Config{Provider: "ews", URL: srv.URL})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		_, err = p.Fetch(context.Background(), icsWindowFrom, icsWindowTo)
		if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "доступ запрещён") {
			t.Fatalf("want access-denied error, got %v", err)
		}
	})

	t.Run("response-message-error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<soap:Envelope xmlns:soap="http://www.w3.org/2003/05/soap-envelope" xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages">
<soap:Body><m:FindItemResponse><m:ResponseMessages>
<m:FindItemResponseMessage ResponseClass="Error">
<m:ResponseCode>ErrorCalendarFolderNotFound</m:ResponseCode>
<m:MessageText>The specified calendar folder was not found.</m:MessageText>
</m:FindItemResponseMessage></m:ResponseMessages></m:FindItemResponse></soap:Body></soap:Envelope>`))
		}))
		defer srv.Close()
		p, err := New(Config{Provider: "ews", URL: srv.URL})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		_, err = p.Fetch(context.Background(), icsWindowFrom, icsWindowTo)
		if err == nil || !strings.Contains(err.Error(), "ErrorCalendarFolderNotFound") {
			t.Fatalf("want response-code error, got %v", err)
		}
	})
}

// TestEWSTruncationSplit exercises the truncation-driven window splitting:
// the server reports IncludesLastIncompleteRange=false for spans over 2h and
// serves complete data only for ≤2h spans.
func TestEWSTruncationSplit(t *testing.T) {
	viewRe := regexp.MustCompile(`(StartDate|EndDate)="([^"]+)"`)
	var requests atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		raw, _ := io.ReadAll(r.Body)
		m := viewRe.FindAllStringSubmatch(string(raw), -1)
		var start, end time.Time
		for _, g := range m {
			v, err := time.Parse("2006-01-02T15:04:05Z", g[2])
			if err != nil {
				t.Errorf("bad view bound %q: %v", g[2], err)
				continue
			}
			if g[1] == "StartDate" {
				start = v
			} else {
				end = v
			}
		}
		item := func(at time.Time) string {
			return cannedCalendarItem(
				"split-"+at.Format("1504"), "Элемент",
				at.Format("2006-01-02T15:04:05Z"), at.Add(30*time.Minute).Format("2006-01-02T15:04:05Z"),
				"false", "Busy", "Single", "")
		}
		if end.Sub(start) > 2*time.Hour {
			_, _ = w.Write([]byte(cannedFindItemResponse(item(start.Add(15*time.Minute)), "false")))
			return
		}
		_, _ = w.Write([]byte(cannedFindItemResponse(
			item(start.Add(15*time.Minute))+item(start.Add(45*time.Minute)), "true")))
	}))
	defer srv.Close()

	p, err := New(Config{Provider: "ews", URL: srv.URL})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	from := mustTime(t, "2026-03-02T10:00:00Z")
	to := mustTime(t, "2026-03-02T18:00:00Z")
	events, err := p.Fetch(context.Background(), from, to)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	// 8h → 2 × 4h → 4 × 2h complete windows, two items each.
	if len(events) != 8 {
		t.Fatalf("got %d events, want 8 from split pagination: %+v", len(events), events)
	}
	if got := requests.Load(); got != 7 {
		t.Errorf("FindItem requests = %d, want 7 (3 truncated + 4 complete)", got)
	}
}

func restoreTokenEndpoint(t *testing.T) {
	t.Helper()
	old := ewsTokenEndpoint
	t.Cleanup(func() { ewsTokenEndpoint = old })
	// The package-level cache must not leak between tests.
	ewsOAuthTokens.mu.Lock()
	ewsOAuthTokens.entries = map[string]ewsTokenEntry{}
	ewsOAuthTokens.mu.Unlock()
	t.Cleanup(func() {
		ewsOAuthTokens.mu.Lock()
		ewsOAuthTokens.entries = map[string]ewsTokenEntry{}
		ewsOAuthTokens.mu.Unlock()
	})
}
