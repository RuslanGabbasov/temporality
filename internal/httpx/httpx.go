// Package httpx holds the HTTP transport the Temporality services share for
// their service-to-service calls (kernel → journal / workspace, kernel outbox
// publisher → journal).
package httpx

import (
	"net/http"
	"time"
)

// maxIdleConnsPerHost widens the Go default (http.DefaultMaxIdleConnsPerHost
// = 2) for the service-to-service clients: every request beyond two
// concurrent ones to the same host finishes, finds the idle pool full, and
// closes its connection — so the next call pays a fresh TCP + TLS handshake
// again. The kernel's hot path (model calls, knowledge hints, journal paging,
// channel drivers) talks to two or three hosts for every turn of every run,
// which is exactly that pattern. 32 lets a burst reuse its connections; the
// global cap and the idle timeout stay at the Go defaults so an idle process
// still releases them.
const maxIdleConnsPerHost = 32

// idleConnTimeout is kept as a named value for the test; it equals the Go
// default (90 s) because SharedTransport clones http.DefaultTransport.
const idleConnTimeout = 90 * time.Second

// SharedTransport returns a transport configured like http.DefaultTransport
// except for the per-host idle pool. Cloning the default keeps the dialer
// (keep-alives), the TLS settings and HTTP/2 negotiation identical to what a
// plain http.Client does — h2 multiplexes many requests over one connection
// and never hits the per-host idle limit at all; the raised limit matters for
// plain http/1.1 targets, which is how the services address each other inside
// the compose network. A fresh value per call: a Transport is not meant to be
// shared between clients that may close it independently.
func SharedTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = maxIdleConnsPerHost
	return transport
}
