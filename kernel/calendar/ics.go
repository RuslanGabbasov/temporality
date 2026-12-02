package calendar

// ICS provider: a plain iCalendar subscription URL (webcal:// or http(s)://)
// fetched over HTTP GET and parsed with the shared iCalendar parser.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// icsMaxBody caps subscription payloads at 10 MiB.
const icsMaxBody = 10 << 20

const icsHTTPTimeout = 30 * time.Second

type icsProvider struct {
	url      string
	username string
	password string
	loc      *time.Location
	client   *http.Client
}

func newICSProvider(cfg Config) (Provider, error) {
	loc, err := resolveConfigLocation(cfg.Timezone)
	if err != nil {
		return nil, fmt.Errorf("ics: %w", err)
	}
	u, err := url.Parse(strings.TrimSpace(cfg.URL))
	if err != nil {
		// The parse error echoes the raw URL, which may embed credentials.
		return nil, errors.New("ics: некорректный URL подписки")
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	case "webcal":
		u.Scheme = "https"
	case "":
		return nil, errors.New("ics: в URL подписки отсутствует схема (webcal/http/https)")
	default:
		return nil, fmt.Errorf("ics: неподдерживаемая схема URL подписки %q", u.Scheme)
	}
	username, password := effectiveCreds(u, cfg)
	// Credentials travel only in the Authorization header.
	u.User = nil

	return &icsProvider{
		url:      u.String(),
		username: username,
		password: password,
		loc:      loc,
		client:   &http.Client{Timeout: icsHTTPTimeout},
	}, nil
}

func (p *icsProvider) Fetch(ctx context.Context, from, to time.Time) ([]Event, error) {
	if !from.Before(to) {
		return []Event{}, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url, nil)
	if err != nil {
		return nil, errors.New("ics: некорректный URL подписки")
	}
	req.Header.Set("Accept", "text/calendar, text/plain;q=0.5, */*;q=0.1")
	if p.username != "" || p.password != "" {
		req.SetBasicAuth(p.username, p.password)
	}

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, mapRequestError("ics", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode/100 != 2 {
		return nil, mapRequestError("ics", &httpStatusError{code: resp.StatusCode})
	}

	body, err := io.ReadAll(http.MaxBytesReader(nil, resp.Body, icsMaxBody))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return nil, fmt.Errorf("ics: файл календаря слишком большой (превышен лимит %d байт)", icsMaxBody)
		}
		return nil, mapRequestError("ics", err)
	}

	return parseICalendar(body, from, to, p.loc), nil
}
