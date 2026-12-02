package calendar

// Shared plumbing for the three providers: RFC 5545 durations, window
// overlap/sorting of occurrences, and mapping of transport/HTTP failures to
// actionable wrapped errors.
//
// Error strings deliberately carry the English keywords ("401", "timeout",
// "tls", …) that cmd/agent-kernel's calendarTestMessage matches on, together
// with a Russian phrase for humans. Credentials and event bodies must never
// appear in them.

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// parseICSDuration parses an RFC 5545 dur-value: [+-]P(nW|nD[TnHnMnS]]).
func parseICSDuration(s string) (time.Duration, error) {
	orig := s
	sign := time.Duration(1)
	if strings.HasPrefix(s, "-") {
		sign = -1
		s = s[1:]
	} else if strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	if !strings.HasPrefix(s, "P") {
		return 0, fmt.Errorf("неверная длительность %q", orig)
	}
	s = s[1:]
	var (
		dur    time.Duration
		inTime bool
		seen   bool
	)
	for len(s) > 0 {
		if !inTime && s[0] == 'T' {
			inTime = true
			s = s[1:]
			continue
		}
		i := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == 0 || i == len(s) {
			return 0, fmt.Errorf("неверная длительность %q", orig)
		}
		n, err := strconv.Atoi(s[:i])
		if err != nil {
			return 0, fmt.Errorf("неверная длительность %q", orig)
		}
		unit := s[i]
		s = s[i+1:]
		switch unit {
		case 'W':
			if inTime {
				return 0, fmt.Errorf("неверная длительность %q", orig)
			}
			dur += time.Duration(n) * 7 * 24 * time.Hour
		case 'D':
			if inTime {
				return 0, fmt.Errorf("неверная длительность %q", orig)
			}
			dur += time.Duration(n) * 24 * time.Hour
		case 'H':
			if !inTime {
				return 0, fmt.Errorf("неверная длительность %q", orig)
			}
			dur += time.Duration(n) * time.Hour
		case 'M':
			if !inTime {
				return 0, fmt.Errorf("неверная длительность %q", orig)
			}
			dur += time.Duration(n) * time.Minute
		case 'S':
			if !inTime {
				return 0, fmt.Errorf("неверная длительность %q", orig)
			}
			dur += time.Duration(n) * time.Second
		default:
			return 0, fmt.Errorf("неверная длительность %q", orig)
		}
		seen = true
	}
	if !seen {
		return 0, fmt.Errorf("неверная длительность %q", orig)
	}
	return sign * dur, nil
}

// eventOverlaps reports whether ev intersects the half-open window [from, to).
// Zero-duration events are treated as points inside [from, to).
func eventOverlaps(ev Event, from, to time.Time) bool {
	if !ev.Start.Before(to) {
		return false
	}
	if ev.End.Equal(ev.Start) {
		return !ev.Start.Before(from)
	}
	return ev.End.After(from)
}

// sortEvents orders occurrences by start instant with deterministic
// tie-breaking so the same input always yields the same output.
func sortEvents(events []Event) {
	sort.Slice(events, func(i, j int) bool {
		a, b := events[i], events[j]
		if c := a.Start.Compare(b.Start); c != 0 {
			return c < 0
		}
		if c := a.End.Compare(b.End); c != 0 {
			return c < 0
		}
		if a.UID != b.UID {
			return a.UID < b.UID
		}
		if a.Title != b.Title {
			return a.Title < b.Title
		}
		return a.Location < b.Location
	})
}

// httpStatusError carries an HTTP status code across the go-webdav client
// boundary (its own error type is internal and cannot be type-asserted).
type httpStatusError struct {
	code int
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("HTTP %d", e.code)
}

// mapRequestError converts transport, TLS and HTTP failures into wrapped,
// actionable errors. Unknown errors pass through with an operation prefix.
func mapRequestError(op string, err error) error {
	if err == nil {
		return nil
	}
	var hs *httpStatusError
	if errors.As(err, &hs) {
		switch {
		case hs.code == 401:
			return fmt.Errorf("%s: доступ запрещён (HTTP 401 unauthorized)", op)
		case hs.code == 403:
			return fmt.Errorf("%s: доступ запрещён (HTTP 403 forbidden)", op)
		case hs.code == 404:
			return fmt.Errorf("%s: календарь не найден (HTTP 404 not found)", op)
		case hs.code == 429:
			return fmt.Errorf("%s: слишком много запросов (HTTP 429 rate limited)", op)
		default:
			return fmt.Errorf("%s: сервер календаря ответил ошибкой (HTTP %d)", op, hs.code)
		}
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%s: запрос отменён (canceled): %w", op, context.Canceled)
	}
	// Unwrap url.Error so the raw URL (which may embed credentials in a
	// userinfo) never leaks into the message.
	var ue *url.Error
	if errors.As(err, &ue) {
		if ue.Timeout() {
			return fmt.Errorf("%s: таймаут соединения (timeout): %w", op, ue.Err)
		}
		err = ue.Err
	}
	text := err.Error()
	lower := strings.ToLower(text)
	if strings.Contains(lower, "x509") || strings.Contains(lower, "certificate") ||
		strings.Contains(lower, "tls") || strings.Contains(lower, "handshake") {
		return fmt.Errorf("%s: ошибка TLS (tls): %s", op, text)
	}
	if strings.Contains(lower, "dial") || strings.Contains(lower, "connection refused") ||
		strings.Contains(lower, "no such host") || strings.Contains(lower, "network is unreachable") {
		return fmt.Errorf("%s: не удалось подключиться (connect): %s", op, text)
	}
	return fmt.Errorf("%s: %w", op, err)
}

// resolveConfigLocation resolves Config.Timezone (empty → UTC).
func resolveConfigLocation(tz string) (*time.Location, error) {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return time.UTC, nil
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, fmt.Errorf("неизвестная часовая зона %q (timezone)", tz)
	}
	return loc, nil
}

// effectiveCreds resolves request credentials: userinfo embedded in the URL
// wins (subscription links carry them), otherwise the config fields. Never
// both — the Authorization header must be set exactly once.
func effectiveCreds(u *url.URL, cfg Config) (username, password string) {
	if u != nil && u.User != nil {
		name := u.User.Username()
		pass, _ := u.User.Password()
		return name, pass
	}
	return cfg.Username, cfg.Password
}
