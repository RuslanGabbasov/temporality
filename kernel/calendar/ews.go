package calendar

// Exchange Web Services provider: SOAP 1.1 FindItem with a CalendarView
// (UTC [from, to)) — Exchange expands recurrences server-side, so items map
// 1:1 to concrete occurrences. EWS speaks SOAP 1.1 only: an
// application/soap+xml request is answered with HTTP 415 «…was not the expected
// type 'text/xml'» — after a successful logon, so it looks like an auth
// problem when the two bugs stack. Auth: HTTP Basic for on-prem Exchange, NTLM
// (Negotiate) for on-prem Exchange in an Active Directory domain — the
// «DOMAIN\\user» login; Basic is typically disabled there — or OAuth2 client
// credentials for M365 (token cached in memory until ~2 min before expiry).
//
// Paging note: the EWS schema treats IndexedPageItemView and CalendarView as
// a choice — offset paging cannot be combined with server-side recurrence
// expansion. When Exchange reports truncation (IncludesLastIncompleteRange
// false) the window is therefore split in half and refetched, bounded by a
// request budget (32) and a 1-minute minimum window; MaxEntriesReturned is
// 2000 per request, so at most 64k items per Fetch.

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Azure/go-ntlmssp"
)

const (
	ewsSOAPNS  = "http://schemas.xmlsoap.org/soap/envelope/" // SOAP 1.1 — EWS rejects SOAP 1.2 with HTTP 415
	ewsMsgNS   = "http://schemas.microsoft.com/exchange/services/2006/messages"
	ewsTypesNS = "http://schemas.microsoft.com/exchange/services/2006/types"

	ewsHTTPTimeout = 30 * time.Second
	// ewsMaxEntriesPerRequest is the CalendarView page size; Exchange
	// truncates above it and reports that via IncludesLastIncompleteRange.
	ewsMaxEntriesPerRequest = 2000
	// ewsRequestBudget bounds FindItem requests per Fetch (window splitting).
	ewsRequestBudget = 32
	// ewsMinSplitWindow stops splitting below one minute and accepts the
	// truncation instead of looping.
	ewsMinSplitWindow = time.Minute
)

type ewsProvider struct {
	endpoint string // full .asmx URL
	loc      *time.Location
	client   *http.Client

	authKind      string // "basic" | "ntlm" | "oauth2"
	username      string
	password      string // basic/ntlm password or oauth2 client secret
	tokenURL      string
	oauthClientID string
}

func newEWSProvider(cfg Config) (Provider, error) {
	loc, err := resolveConfigLocation(cfg.Timezone)
	if err != nil {
		return nil, fmt.Errorf("ews: %w", err)
	}
	u, err := url.Parse(strings.TrimSpace(cfg.URL))
	if err != nil {
		// The parse error echoes the raw URL, which may embed credentials.
		return nil, errors.New("ews: некорректный URL EWS")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("ews: неподдерживаемая схема URL %q", u.Scheme)
	}
	if u.Host == "" {
		return nil, errors.New("ews: в URL EWS отсутствует хост")
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/EWS/Exchange.asmx"
	}
	// EWS credentials travel via Authorization only.
	u.User = nil

	kind := strings.ToLower(strings.TrimSpace(cfg.AuthKind))
	switch kind {
	case "":
		kind = "basic"
	case "basic", "ntlm", "oauth2":
	default:
		return nil, fmt.Errorf("ews: неподдерживаемый auth_kind %q", cfg.AuthKind)
	}

	p := &ewsProvider{
		endpoint:      u.String(),
		loc:           loc,
		client:        &http.Client{Timeout: ewsHTTPTimeout},
		authKind:      kind,
		username:      cfg.Username,
		password:      cfg.Password,
		oauthClientID: cfg.OAuthClientID,
	}
	if kind == "ntlm" {
		if cfg.Username == "" {
			return nil, errors.New("ews: для ntlm нужно имя пользователя (DOMAIN\\user)")
		}
		// The Negotiator reads the credentials from SetBasicAuth (never sends
		// Basic unless the server asks and AllowBasicAuth is on), buffers the
		// SOAP body and runs the Type1/Type2/Type3 handshake itself. The
		// "DOMAIN\\user" form is split into user + domain by the library.
		p.client.Transport = ntlmssp.Negotiator{RoundTripper: ewsNTLMTransport()}
	}
	if kind == "oauth2" {
		if strings.TrimSpace(cfg.OAuthTenant) == "" || cfg.OAuthClientID == "" {
			return nil, errors.New("ews: для oauth2 нужны oauth_tenant и oauth_client_id")
		}
		p.tokenURL = ewsTokenEndpoint(strings.TrimSpace(cfg.OAuthTenant))
	}
	return p, nil
}

// ewsNTLMTransport is the default transport with HTTP/2 switched off.
//
// NTLM is a connection-bound handshake: the server keeps the half-done
// negotiation per TCP connection, so Type 3 must arrive on the very
// connection that carried Type 2. Over HTTP/2 every request is a new stream
// and a front-end that speaks h2 to the client and HTTP/1.1 to Exchange
// (mail.directum.ru: IIS 8.5 behind an h2 terminator) may route them to
// different backends — the NTLM state is lost and every attempt ends in 401,
// indistinguishable from a wrong password. Browsers and curl --ntlm insist on
// HTTP/1.1 for the same reason.
//
// Disabling h2 on a Clone of http.DefaultTransport takes two steps: the clone
// already carries "h2" in TLSClientConfig.NextProtos, and an empty
// TLSNextProto only removes the h2 handler, not the ALPN offer. Left as is, the
// client negotiates h2 over ALPN and then writes HTTP/1.1 into an h2
// connection — the server closes it and the caller sees a bare "EOF".
func ewsNTLMTransport() *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ForceAttemptHTTP2 = false
	tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	tr.TLSClientConfig.NextProtos = []string{"http/1.1"}
	return tr
}

// ewsTokenEndpoint builds the OAuth2 v2 token endpoint for a tenant.
// Package-level so tests can point it at an httptest server.
var ewsTokenEndpoint = func(tenant string) string {
	return "https://login.microsoftonline.com/" + url.PathEscape(tenant) + "/oauth2/v2.0/token"
}

func (p *ewsProvider) Fetch(ctx context.Context, from, to time.Time) ([]Event, error) {
	events := []Event{}
	if !from.Before(to) {
		return events, nil
	}
	budget := ewsRequestBudget
	events, err := p.fetchRange(ctx, from, to, &budget)
	if err != nil {
		return nil, err
	}
	sortEvents(events)
	return events, nil
}

func (p *ewsProvider) fetchRange(ctx context.Context, from, to time.Time, budget *int) ([]Event, error) {
	if *budget <= 0 {
		return nil, nil
	}
	*budget--
	items, truncated, err := p.findItems(ctx, from, to)
	if err != nil {
		return nil, err
	}
	events := p.itemsToEvents(items, from, to)

	if truncated && to.Sub(from) > ewsMinSplitWindow {
		mid := from.Add(to.Sub(from) / 2)
		left, err := p.fetchRange(ctx, from, mid, budget)
		if err != nil {
			return nil, err
		}
		right, err := p.fetchRange(ctx, mid, to, budget)
		if err != nil {
			return nil, err
		}
		return append(left, right...), nil
	}
	return events, nil
}

// findItems performs one FindItem call and reports whether Exchange
// truncated the result set.
func (p *ewsProvider) findItems(ctx context.Context, from, to time.Time) (items []ewsCalendarItem, truncated bool, err error) {
	reqBody, err := p.buildFindItem(from, to)
	if err != nil {
		return nil, false, err
	}

	do := func() (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(reqBody))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "text/xml; charset=utf-8")
		req.Header.Set("SOAPAction", `"http://schemas.microsoft.com/exchange/services/2006/messages/FindItem"`)
		if err := p.authorize(ctx, req); err != nil {
			return nil, err
		}
		return p.client.Do(req)
	}

	resp, err := do()
	if err != nil {
		return nil, false, mapRequestError("ews", err)
	}

	// A stale cached OAuth2 token: drop it and retry once.
	if resp.StatusCode == http.StatusUnauthorized && p.authKind == "oauth2" {
		resp.Body.Close()
		ewsOAuthTokens.invalidate(p.tokenURL, p.oauthClientID)
		resp, err = do()
		if err != nil {
			return nil, false, mapRequestError("ews", err)
		}
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, false, mapRequestError("ews", err)
	}

	if resp.StatusCode/100 != 2 {
		if fault := parseSOAPFault(body); fault != nil {
			return nil, false, fault
		}
		return nil, false, mapRequestError("ews", &httpStatusError{code: resp.StatusCode})
	}
	if fault := parseSOAPFault(body); fault != nil {
		return nil, false, fault
	}

	return parseFindItemResponse(body)
}

func (p *ewsProvider) authorize(ctx context.Context, req *http.Request) error {
	if p.authKind == "oauth2" {
		tok, err := ewsOAuthTokens.get(ctx, p.client, p.tokenURL, p.oauthClientID, p.password)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		return nil
	}
	// basic: sent as-is. ntlm: the Negotiator transport strips this header on
	// the wire and runs the NTLM handshake with these credentials instead.
	req.SetBasicAuth(p.username, p.password)
	return nil
}

// ---------------------------------------------------------------------------
// SOAP 1.1 request

type ewsEnvelope struct {
	XMLName xml.Name `xml:"http://schemas.xmlsoap.org/soap/envelope/ Envelope"`
	Body    ewsBody  `xml:"http://schemas.xmlsoap.org/soap/envelope/ Body"`
}

type ewsBody struct {
	FindItem ewsFindItem `xml:"http://schemas.microsoft.com/exchange/services/2006/messages FindItem"`
}

type ewsFindItem struct {
	XMLName         xml.Name         `xml:"http://schemas.microsoft.com/exchange/services/2006/messages FindItem"`
	Traversal       string           `xml:"Traversal,attr"`
	ItemShape       ewsItemShape     `xml:"http://schemas.microsoft.com/exchange/services/2006/messages ItemShape"`
	CalendarView    ewsCalendarView  `xml:"http://schemas.microsoft.com/exchange/services/2006/messages CalendarView"`
	ParentFolderIds ewsParentFolders `xml:"http://schemas.microsoft.com/exchange/services/2006/messages ParentFolderIds"`
}

type ewsItemShape struct {
	BaseShape            string             `xml:"http://schemas.microsoft.com/exchange/services/2006/types BaseShape"`
	AdditionalProperties ewsAdditionalProps `xml:"http://schemas.microsoft.com/exchange/services/2006/types AdditionalProperties"`
}

type ewsAdditionalProps struct {
	FieldURIs []ewsFieldURI `xml:"http://schemas.microsoft.com/exchange/services/2006/types FieldURI"`
}

type ewsFieldURI struct {
	FieldURI string `xml:"FieldURI,attr"`
}

type ewsCalendarView struct {
	StartDate          string `xml:"StartDate,attr"`
	EndDate            string `xml:"EndDate,attr"`
	MaxEntriesReturned int    `xml:"MaxEntriesReturned,attr"`
}

type ewsParentFolders struct {
	Distinguished ewsDistinguishedFolder `xml:"http://schemas.microsoft.com/exchange/services/2006/types DistinguishedFolderId"`
}

type ewsDistinguishedFolder struct {
	ID string `xml:"Id,attr"`
}

// ewsTimeFormat is EWS "date with UTC time": YYYY-MM-DDTHH:MM:SSZ.
const ewsTimeFormat = "2006-01-02T15:04:05Z"

func (p *ewsProvider) buildFindItem(from, to time.Time) ([]byte, error) {
	env := ewsEnvelope{Body: ewsBody{FindItem: ewsFindItem{
		Traversal: "Shallow",
		ItemShape: ewsItemShape{
			BaseShape: "Default",
			AdditionalProperties: ewsAdditionalProps{FieldURIs: []ewsFieldURI{
				{FieldURI: "item:Subject"},
				{FieldURI: "calendar:Start"},
				{FieldURI: "calendar:End"},
				{FieldURI: "calendar:Duration"},
				{FieldURI: "calendar:Location"},
				{FieldURI: "calendar:IsAllDayEvent"},
				{FieldURI: "calendar:LegacyFreeBusyStatus"},
				{FieldURI: "calendar:CalendarItemType"},
				{FieldURI: "calendar:UID"},
			}},
		},
		CalendarView: ewsCalendarView{
			StartDate:          from.UTC().Format(ewsTimeFormat),
			EndDate:            to.UTC().Format(ewsTimeFormat),
			MaxEntriesReturned: ewsMaxEntriesPerRequest,
		},
		ParentFolderIds: ewsParentFolders{
			Distinguished: ewsDistinguishedFolder{ID: "calendar"},
		},
	}}}

	buf, err := xml.Marshal(env)
	if err != nil {
		return nil, fmt.Errorf("ews: не удалось собрать SOAP-запрос: %w", err)
	}
	return append([]byte(xml.Header), buf...), nil
}

// ---------------------------------------------------------------------------
// SOAP response

type ewsRespEnvelope struct {
	Body ewsRespBody `xml:"Body"`
}

type ewsRespBody struct {
	FindItemResponse *ewsFindItemResponse `xml:"FindItemResponse"`
	Fault            *ewsFault            `xml:"Fault"`
}

type ewsFindItemResponse struct {
	ResponseMessages *struct {
		Messages []ewsFindItemRespMessage `xml:"FindItemResponseMessage"`
	} `xml:"ResponseMessages"`
}

type ewsFindItemRespMessage struct {
	ResponseClass string         `xml:"ResponseClass,attr"`
	ResponseCode  string         `xml:"ResponseCode"`
	MessageText   string         `xml:"MessageText"`
	RootFolder    *ewsRootFolder `xml:"RootFolder"`
}

type ewsRootFolder struct {
	IncludesLastIncompleteRange string `xml:"IncludesLastIncompleteRange,attr"`
	Items                       *struct {
		CalendarItems []ewsCalendarItem `xml:"CalendarItem"`
	} `xml:"Items"`
}

type ewsCalendarItem struct {
	ItemID struct {
		ID string `xml:"Id,attr"`
	} `xml:"ItemId"`
	Subject              string      `xml:"Subject"`
	Start                string      `xml:"Start"`
	End                  string      `xml:"End"`
	Duration             string      `xml:"Duration"`
	Location             ewsLocation `xml:"Location"`
	IsAllDayEvent        string      `xml:"IsAllDayEvent"`
	LegacyFreeBusyStatus string      `xml:"LegacyFreeBusyStatus"`
	CalendarItemType     string      `xml:"CalendarItemType"`
	UID                  string      `xml:"UID"`
}

type ewsLocation struct {
	DisplayName string `xml:"DisplayName"`
	Text        string `xml:",chardata"`
}

func (l ewsLocation) String() string {
	if l.DisplayName != "" {
		return l.DisplayName
	}
	return strings.TrimSpace(l.Text)
}

type ewsFault struct {
	Code *struct {
		Value   string `xml:"Value"`
		Subcode *struct {
			Value string `xml:"Value"`
		} `xml:"Subcode"`
	} `xml:"Code"`
	Reason *struct {
		Text string `xml:"Text"`
	} `xml:"Reason"`
	// Fault detail in both shapes: SOAP 1.2 <soap:Detail> and the SOAP 1.1
	// <detail> (lower-case in the spec). encoding/xml matches the local name
	// case-sensitively, so one field cannot cover both.
	Detail   *ewsFaultDetail `xml:"Detail"`
	Detail11 *ewsFaultDetail `xml:"detail"`
	// SOAP 1.1 fallbacks.
	FaultCode   string `xml:"faultcode"`
	FaultString string `xml:"faultstring"`
}

type ewsFaultDetail struct {
	ResponseCode string `xml:"ResponseCode"`
	MessageText  string `xml:"MessageText"`
	// SOAP 1.1 faults carry e:Message instead of MessageText.
	Message string `xml:"Message"`
}

func parseFindItemResponse(body []byte) (items []ewsCalendarItem, truncated bool, err error) {
	var env ewsRespEnvelope
	if err := xml.Unmarshal(body, &env); err != nil {
		return nil, false, fmt.Errorf("ews: не удалось разобрать ответ сервера: %w", err)
	}
	if env.Body.FindItemResponse == nil || env.Body.FindItemResponse.ResponseMessages == nil {
		return nil, false, errors.New("ews: сервер вернул пустой FindItemResponse")
	}
	truncated = false
	seen := false
	for _, msg := range env.Body.FindItemResponse.ResponseMessages.Messages {
		if !strings.EqualFold(msg.ResponseClass, "Success") {
			code := msg.ResponseCode
			if code == "" {
				code = msg.ResponseClass
			}
			return nil, false, fmt.Errorf("ews: сервер вернул ошибку %s: %s", code, msg.MessageText)
		}
		if msg.RootFolder == nil {
			continue
		}
		seen = true
		if strings.EqualFold(msg.RootFolder.IncludesLastIncompleteRange, "false") {
			truncated = true
		}
		if msg.RootFolder.Items != nil {
			items = append(items, msg.RootFolder.Items.CalendarItems...)
		}
	}
	if !seen {
		return nil, false, errors.New("ews: в ответе нет RootFolder")
	}
	return items, truncated, nil
}

func parseSOAPFault(body []byte) error {
	var env ewsRespEnvelope
	if err := xml.Unmarshal(body, &env); err != nil {
		return nil
	}
	f := env.Body.Fault
	if f == nil {
		return nil
	}
	reason := f.FaultString
	code := f.FaultCode
	if f.Reason != nil && f.Reason.Text != "" {
		reason = f.Reason.Text
	}
	if f.Code != nil {
		code = f.Code.Value
		if f.Code.Subcode != nil && f.Code.Subcode.Value != "" {
			code += "/" + f.Code.Subcode.Value
		}
	}
	detail := f.Detail
	if detail == nil {
		// Same payload, different SOAP version: fold the 1.1 detail into one shape.
		detail = f.Detail11
	}
	if detail != nil {
		if detail.ResponseCode != "" {
			code += " " + detail.ResponseCode
		}
		if detail.MessageText != "" {
			reason = detail.MessageText
		} else if detail.Message != "" {
			reason = detail.Message
		}
	}
	if reason == "" {
		reason = "SOAP fault"
	}
	return fmt.Errorf("ews: сервер Exchange вернул ошибку SOAP (%s): %s", code, reason)
}

// ---------------------------------------------------------------------------
// item → Event

func (p *ewsProvider) itemsToEvents(items []ewsCalendarItem, from, to time.Time) []Event {
	events := []Event{}
	for _, it := range items {
		ev, ok := p.itemToEvent(it)
		if !ok || !eventOverlaps(ev, from, to) {
			continue
		}
		events = append(events, ev)
	}
	return events
}

func (p *ewsProvider) itemToEvent(it ewsCalendarItem) (Event, bool) {
	start, err := parseEWSTime(it.Start, p.loc)
	if err != nil {
		return Event{}, false
	}
	allDay := parseEWSBool(it.IsAllDayEvent)

	var end time.Time
	if it.End != "" {
		end, err = parseEWSTime(it.End, p.loc)
		if err != nil {
			return Event{}, false
		}
	} else if it.Duration != "" {
		d, derr := parseICSDuration(strings.TrimSpace(it.Duration))
		if derr != nil {
			return Event{}, false
		}
		end = start.Add(d)
	} else if allDay {
		end = start.AddDate(0, 0, 1)
	} else {
		end = start.Add(time.Hour)
	}
	if end.Before(start) {
		end = start
	}

	title := strings.TrimSpace(it.Subject)
	if title == "" {
		title = unnamedEventTitle
	}
	uid := strings.TrimSpace(it.UID)
	if uid == "" {
		uid = it.ItemID.ID
	}

	return Event{
		UID:       uid,
		Title:     title,
		Location:  it.Location.String(),
		Start:     start,
		End:       end,
		AllDay:    allDay,
		Busy:      ewsBusy(it.LegacyFreeBusyStatus),
		Recurring: ewsRecurring(it.CalendarItemType),
	}, true
}

// ewsBusy maps LegacyFreeBusyStatus (enum values in parentheses):
// Free(0)/NoData(4) are transparent, Tentative(1)/Busy(2)/OOF(3) are
// occupied; unknown or missing values are conservatively treated as busy.
func ewsBusy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "free", "nodata", "0", "4":
		return false
	default:
		return true
	}
}

// ewsRecurring marks occurrences produced by server-side series expansion.
func ewsRecurring(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "occurrence", "recurringoccurrence", "exception":
		return true
	default:
		return false
	}
}

func parseEWSBool(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1":
		return true
	}
	return false
}

// parseEWSTime parses EWS timestamps: UTC ("…Z" or with offset) or
// unqualified mailbox wall time, which falls back to Config.Timezone.
func parseEWSTime(s string, fallback *time.Location) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, errors.New("пустая дата")
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	base := s
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	if t, err := time.ParseInLocation("2006-01-02T15:04:05", base, fallback); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation("2006-01-02", base, fallback); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("неверная дата %q", s)
}

// ---------------------------------------------------------------------------
// OAuth2 client-credentials token cache

type ewsTokenCache struct {
	mu      sync.Mutex
	entries map[string]ewsTokenEntry
}

type ewsTokenEntry struct {
	token  string
	expiry time.Time
}

var ewsOAuthTokens = &ewsTokenCache{entries: map[string]ewsTokenEntry{}}

func (c *ewsTokenCache) key(tokenURL, clientID string) string {
	return tokenURL + "\x00" + clientID
}

func (c *ewsTokenCache) invalidate(tokenURL, clientID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, c.key(tokenURL, clientID))
}

// get returns a cached token or fetches a new one. Cached tokens are kept
// until ~2 min before expiry.
func (c *ewsTokenCache) get(ctx context.Context, client *http.Client, tokenURL, clientID, secret string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	k := c.key(tokenURL, clientID)
	if e, ok := c.entries[k]; ok && time.Now().Before(e.expiry.Add(-2*time.Minute)) {
		return e.token, nil
	}

	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {clientID},
		"client_secret": {secret},
		"scope":         {"https://outlook.office365.com/.default"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("oauth2: некорректный token endpoint: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := client.Do(req)
	if err != nil {
		return "", mapRequestError("oauth2", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", mapRequestError("oauth2", err)
	}
	if resp.StatusCode/100 != 2 {
		return "", mapRequestError("oauth2", &httpStatusError{code: resp.StatusCode})
	}

	var tok struct {
		AccessToken string      `json:"access_token"`
		ExpiresIn   json.Number `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tok); err != nil || tok.AccessToken == "" {
		return "", errors.New("oauth2: token endpoint вернул некорректный ответ")
	}
	ttl := time.Hour
	if secs, err := strconv.Atoi(string(tok.ExpiresIn)); err == nil && secs > 0 {
		ttl = time.Duration(secs) * time.Second
	}
	c.entries[k] = ewsTokenEntry{token: tok.AccessToken, expiry: time.Now().Add(ttl)}
	return tok.AccessToken, nil
}
