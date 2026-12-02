package httpx

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// The only intended divergence from http.DefaultTransport is the per-host idle
// pool; everything else must stay as the Go default.
func TestSharedTransportWidensPerHostIdlePoolOnly(t *testing.T) {
	def := http.DefaultTransport.(*http.Transport)
	got := SharedTransport()
	require.Equal(t, 32, got.MaxIdleConnsPerHost)
	require.Equal(t, def.MaxIdleConns, got.MaxIdleConns)
	require.Equal(t, def.IdleConnTimeout, got.IdleConnTimeout)
	require.Equal(t, idleConnTimeout, got.IdleConnTimeout)
	require.Equal(t, def.ForceAttemptHTTP2, got.ForceAttemptHTTP2)
	require.Equal(t, def.TLSHandshakeTimeout, got.TLSHandshakeTimeout)
	require.True(t, got.ForceAttemptHTTP2)
	// A clone, not the default itself: mutating the result must not leak into
	// http.DefaultClient. (http.DefaultTransport keeps the field at 0 and
	// reads http.DefaultMaxIdleConnsPerHost at use — which is why the test
	// pins the constant, not the struct field.)
	require.NotSame(t, def, got)
	require.Equal(t, http.DefaultMaxIdleConnsPerHost, 2, "the Go default this package widens")
	require.Zero(t, def.MaxIdleConnsPerHost, "the default transport must stay untouched")
	got.MaxIdleConnsPerHost = 1
	require.Zero(t, def.MaxIdleConnsPerHost)
}
