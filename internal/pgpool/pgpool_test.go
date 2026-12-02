package pgpool

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

// ParseConfig is pure (no connection): the unit tests pin the config shape so
// a pgx upgrade that changes a default cannot silently drop the bounds.
func TestParseConfigAppliesBoundsAndSessionDefaults(t *testing.T) {
	cfg, err := ParseConfig("postgres://u:p@localhost:5432/db?sslmode=disable", Default())
	require.NoError(t, err)
	require.Equal(t, int32(16), cfg.MaxConns)
	require.Equal(t, int32(2), cfg.MinConns)
	require.Equal(t, 30*time.Minute, cfg.MaxConnLifetime)
	require.Equal(t, 5*time.Minute, cfg.MaxConnIdleTime)
	require.Equal(t, "120000", cfg.ConnConfig.RuntimeParams["statement_timeout"])
	require.Equal(t, "60000", cfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"])
}

// A value in the URL wins over the session default: an operator who needs a
// longer statement_timeout for one service sets it on that service's DSN.
func TestParseConfigURLOverridesSessionDefaults(t *testing.T) {
	cfg, err := ParseConfig("postgres://u:p@localhost:5432/db?statement_timeout=300000&idle_in_transaction_session_timeout=0", Options{})
	require.NoError(t, err)
	require.Equal(t, "300000", cfg.ConnConfig.RuntimeParams["statement_timeout"])
	require.Equal(t, "0", cfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"])
	// `options=-c` is the other spelling operators use: pgx keeps it as one
	// "options" string for the server to unpack, so the default must NOT be
	// added as a second copy of the same GUC (the server would see both).
	cfg, err = ParseConfig("postgres://u:p@localhost:5432/db?options=-c%20statement_timeout%3D900000", Options{})
	require.NoError(t, err)
	require.NotContains(t, cfg.ConnConfig.RuntimeParams, "statement_timeout")
	require.Equal(t, "-c statement_timeout=900000", cfg.ConnConfig.RuntimeParams["options"])
	require.Equal(t, "60000", cfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"], "unset values still receive the default")
}

// Zero Options leave every pgx default in place: a caller that only wants the
// session timeouts keeps the library's pool sizing.
func TestParseConfigZeroOptionsKeepDefaults(t *testing.T) {
	bare, err := pgxpool.ParseConfig("postgres://u:p@localhost:5432/db?sslmode=disable")
	require.NoError(t, err)
	cfg, err := ParseConfig("postgres://u:p@localhost:5432/db?sslmode=disable", Options{})
	require.NoError(t, err)
	require.Equal(t, bare.MaxConns, cfg.MaxConns, "pgx default (max(4, NumCPU)) stays")
	require.Equal(t, bare.MinConns, cfg.MinConns)
	require.Equal(t, bare.MaxConnLifetime, cfg.MaxConnLifetime)
	require.Equal(t, bare.MaxConnIdleTime, cfg.MaxConnIdleTime)
	require.Equal(t, "120000", cfg.ConnConfig.RuntimeParams["statement_timeout"], "session defaults still apply")
}

func TestParseConfigRejectsInvalidURL(t *testing.T) {
	_, err := ParseConfig("://not-a-url", Options{})
	require.Error(t, err)
}

// SetDefault honours every spelling an operator may use in `options`.
func TestSetDefaultHonoursOptionsSpellings(t *testing.T) {
	for _, options := range []string{
		"-c statement_timeout=900000",
		"-cstatement_timeout=900000",
		"--statement_timeout=900000",
		"-c work_mem=16MB -c statement_timeout=900000",
	} {
		params := map[string]string{"options": options}
		SetDefault(params, "statement_timeout", "120000")
		SetDefault(params, "idle_in_transaction_session_timeout", "60000")
		require.NotContains(t, params, "statement_timeout", "options = %q", options)
		require.Equal(t, "60000", params["idle_in_transaction_session_timeout"], "unrelated default still set, options = %q", options)
	}
	// A bare parameter in the map wins as well.
	params := map[string]string{"statement_timeout": "0"}
	SetDefault(params, "statement_timeout", "120000")
	require.Equal(t, "0", params["statement_timeout"])
	// A flag without a value (`-c work_mem`) configures nothing.
	require.Empty(t, optionsNames("-c work_mem"))
	require.Empty(t, optionsNames(""))
}
