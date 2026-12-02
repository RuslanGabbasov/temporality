package calendar

// CalDAV provider (RFC 4791): queries the calendar URL the user configured
// directly with a calendar-query REPORT (comp-filter VCALENDAR/VEVENT with a
// DTSTART/DTEND time-range), skipping principal discovery. The go-webdav
// caldav client speaks the protocol; its HTTPClient seam is wrapped with a
// Basic→Digest authenticator (go-webdav only sends Basic) and a status
// recorder that turns non-2xx answers into typed errors the kernel maps.
//
// Each returned object is decoded by go-webdav and re-serialized to iCalendar
// text so the exact same icalparse semantics (TZID chain, recurrence
// expansion, window) apply as for ICS subscriptions.

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-ical"
	"github.com/emersion/go-webdav"
	"github.com/emersion/go-webdav/caldav"
)

const caldavHTTPTimeout = 30 * time.Second

type caldavProvider struct {
	client *caldav.Client
	path   string
	loc    *time.Location
}

func newCalDAVProvider(cfg Config) (Provider, error) {
	loc, err := resolveConfigLocation(cfg.Timezone)
	if err != nil {
		return nil, fmt.Errorf("caldav: %w", err)
	}
	u, err := url.Parse(strings.TrimSpace(cfg.URL))
	if err != nil {
		// The parse error echoes the raw URL, which may embed credentials.
		return nil, errors.New("caldav: некорректный URL календаря")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("caldav: неподдерживаемая схема URL %q", u.Scheme)
	}
	if u.Host == "" {
		return nil, errors.New("caldav: в URL календаря отсутствует хост")
	}
	username, password := effectiveCreds(u, cfg)

	// The library resolves absolute paths against scheme+host, so the
	// calendar path is passed to QueryCalendar unchanged.
	base := &url.URL{Scheme: u.Scheme, Host: u.Host}
	path := u.Path
	if path == "" {
		path = "/"
	}

	var hc webdav.HTTPClient = &http.Client{Timeout: caldavHTTPTimeout}
	if username != "" || password != "" {
		hc = newCaldavAuthClient(hc, username, password)
	}
	hc = &statusCheckClient{inner: hc}

	client, err := caldav.NewClient(hc, base.String())
	if err != nil {
		return nil, fmt.Errorf("caldav: %w", err)
	}
	return &caldavProvider{client: client, path: path, loc: loc}, nil
}

func (p *caldavProvider) Fetch(ctx context.Context, from, to time.Time) ([]Event, error) {
	events := []Event{}
	if !from.Before(to) {
		return events, nil
	}

	query := &caldav.CalendarQuery{
		CompRequest: caldav.CalendarCompRequest{
			Name:     "VCALENDAR",
			AllProps: true,
			AllComps: true,
		},
		CompFilter: caldav.CompFilter{
			Name: "VCALENDAR",
			Comps: []caldav.CompFilter{{
				Name:  "VEVENT",
				Start: from,
				End:   to,
			}},
		},
	}

	objs, err := p.client.QueryCalendar(ctx, p.path, query)
	if err != nil {
		return nil, mapRequestError("caldav", err)
	}

	for _, obj := range objs {
		if obj.Data == nil {
			continue
		}
		text := serializeICalComponent(obj.Data.Component)
		events = append(events, parseICalendar([]byte(text), from, to, p.loc)...)
	}
	sortEvents(events)
	return events, nil
}

// serializeICalComponent re-encodes a go-ical component tree to iCalendar
// text. Values are kept exactly as decoded (still escaped), so feeding the
// text back through icalparse is lossless for everything we read.
func serializeICalComponent(comp *ical.Component) string {
	var sb strings.Builder
	writeICalComponent(&sb, comp)
	return sb.String()
}

func writeICalComponent(sb *strings.Builder, comp *ical.Component) {
	fmt.Fprintf(sb, "BEGIN:%s\r\n", comp.Name)

	names := make([]string, 0, len(comp.Props))
	for name := range comp.Props {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		for _, p := range comp.Props[name] {
			writeICalProp(sb, p)
		}
	}
	for _, child := range comp.Children {
		writeICalComponent(sb, child)
	}
	fmt.Fprintf(sb, "END:%s\r\n", comp.Name)
}

func writeICalProp(sb *strings.Builder, p ical.Prop) {
	sb.WriteString(p.Name)
	pnames := make([]string, 0, len(p.Params))
	for name := range p.Params {
		pnames = append(pnames, name)
	}
	sort.Strings(pnames)
	for _, name := range pnames {
		for _, v := range p.Params[name] {
			v = strings.ReplaceAll(v, `"`, "")
			sb.WriteByte(';')
			sb.WriteString(name)
			sb.WriteByte('=')
			if strings.ContainsAny(v, ";:,") {
				sb.WriteByte('"')
				sb.WriteString(v)
				sb.WriteByte('"')
			} else {
				sb.WriteString(v)
			}
		}
	}
	sb.WriteByte(':')
	sb.WriteString(p.Value)
	sb.WriteString("\r\n")
}

// ---------------------------------------------------------------------------
// HTTP plumbing

// statusCheckClient converts non-2xx responses into httpStatusError so
// provider error mapping does not depend on go-webdav's internal error type.
type statusCheckClient struct {
	inner webdav.HTTPClient
}

func (c *statusCheckClient) Do(req *http.Request) (*http.Response, error) {
	resp, err := c.inner.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		resp.Body.Close()
		return nil, &httpStatusError{code: resp.StatusCode}
	}
	return resp, nil
}

// caldavAuthClient authenticates with Basic first (the overwhelmingly common
// CalDAV case) and upgrades to RFC 2617 Digest when the server demands it —
// go-webdav v0.8.0 only knows Basic. The challenge is cached and reused for
// subsequent requests.
type caldavAuthClient struct {
	inner    webdav.HTTPClient
	username string
	password string

	mu     sync.Mutex
	digest *digestChallenge
}

func newCaldavAuthClient(inner webdav.HTTPClient, username, password string) *caldavAuthClient {
	return &caldavAuthClient{inner: inner, username: username, password: password}
}

type digestChallenge struct {
	realm     string
	nonce     string
	opaque    string
	algorithm string
	qop       string
	nc        uint32
}

func (c *caldavAuthClient) Do(req *http.Request) (*http.Response, error) {
	c.mu.Lock()
	ch := c.digest
	if ch != nil {
		ch.nc++
	}
	c.mu.Unlock()

	if ch != nil {
		setDigestAuth(req, c.username, c.password, ch)
	} else {
		req.SetBasicAuth(c.username, c.password)
	}

	resp, err := c.inner.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusUnauthorized {
		return resp, nil
	}

	header := resp.Header.Get("WWW-Authenticate")
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(header)), "digest") {
		return resp, nil
	}
	parsed, perr := parseDigestChallenge(header)
	if perr != nil {
		return resp, nil
	}
	// Retry once with Digest; the REPORT body must be rewindable.
	if req.Body != nil && req.GetBody == nil {
		return resp, nil
	}
	retry := req.Clone(req.Context())
	retry.Header.Del("Authorization")
	if req.GetBody != nil {
		body, berr := req.GetBody()
		if berr != nil {
			return resp, nil
		}
		retry.Body = body
	}
	resp.Body.Close()

	parsed.nc = 1
	c.mu.Lock()
	c.digest = parsed
	c.mu.Unlock()

	setDigestAuth(retry, c.username, c.password, parsed)
	return c.inner.Do(retry)
}

func setDigestAuth(req *http.Request, username, password string, ch *digestChallenge) {
	uri := req.URL.RequestURI()
	cnonceBytes := make([]byte, 8)
	_, _ = rand.Read(cnonceBytes)
	cnonce := hex.EncodeToString(cnonceBytes)
	nc := fmt.Sprintf("%08x", ch.nc)

	ha1 := md5Hex(username + ":" + ch.realm + ":" + password)
	ha2 := md5Hex(req.Method + ":" + uri)
	var response string
	if ch.qop != "" {
		response = md5Hex(ha1 + ":" + ch.nonce + ":" + nc + ":" + cnonce + ":" + ch.qop + ":" + ha2)
	} else {
		response = md5Hex(ha1 + ":" + ch.nonce + ":" + ha2)
	}

	var b strings.Builder
	fmt.Fprintf(&b, `Digest username="%s", realm="%s", nonce="%s", uri="%s", response="%s"`,
		username, ch.realm, ch.nonce, uri, response)
	if ch.qop != "" {
		fmt.Fprintf(&b, ", qop=%s, nc=%s, cnonce=\"%s\"", ch.qop, nc, cnonce)
	}
	if ch.opaque != "" {
		fmt.Fprintf(&b, `, opaque="%s"`, ch.opaque)
	}
	if ch.algorithm != "" {
		fmt.Fprintf(&b, ", algorithm=%s", ch.algorithm)
	}
	req.Header.Set("Authorization", b.String())
}

func md5Hex(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

// parseDigestChallenge parses `Digest key="value", key=value, …`.
func parseDigestChallenge(header string) (*digestChallenge, error) {
	header = strings.TrimSpace(header)
	if len(header) < len("Digest") || !strings.EqualFold(header[:len("Digest")], "Digest") {
		return nil, fmt.Errorf("не challenge Digest")
	}
	fields := splitAuthParams(header[len("Digest"):])
	ch := &digestChallenge{algorithm: "MD5"}
	for _, f := range fields {
		k, v, ok := strings.Cut(f, "=")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimSpace(v)
		v = strings.Trim(v, `"`)
		switch k {
		case "realm":
			ch.realm = v
		case "nonce":
			ch.nonce = v
		case "opaque":
			ch.opaque = v
		case "algorithm":
			ch.algorithm = v
		case "qop":
			// Pick auth when the server offers a list.
			for _, q := range strings.Split(v, ",") {
				if strings.EqualFold(strings.TrimSpace(q), "auth") {
					ch.qop = "auth"
					break
				}
			}
		}
	}
	if ch.nonce == "" {
		return nil, fmt.Errorf("в challenge Digest отсутствует nonce")
	}
	if ch.algorithm != "" && !strings.EqualFold(ch.algorithm, "MD5") {
		return nil, fmt.Errorf("неподдерживаемый алгоритм Digest %q", ch.algorithm)
	}
	return ch, nil
}

// splitAuthParams splits comma-separated auth params, honoring quotes.
func splitAuthParams(s string) []string {
	var out []string
	var cur strings.Builder
	inQuote := false
	for _, r := range s {
		switch {
		case r == '"':
			inQuote = !inQuote
			cur.WriteRune(r)
		case r == ',' && !inQuote:
			out = append(out, cur.String())
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}
