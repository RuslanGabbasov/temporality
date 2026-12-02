// Package pgpool builds the pgx connection pools the Temporality services open
// against PostgreSQL with explicit, bounded settings instead of the pgx
// defaults. Every service (journal, workspace, kernel outbox, quota) owns its
// own pool, and on the production stand they all connect as the same role —
// so a server-side ALTER ROLE or postgresql.conf change would hit every pool
// at once and multiply across them. The limits are therefore set per pool in
// the client config, where they can differ per service.
package pgpool

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Options are the pool-level bounds. Zero means "leave the pgx default".
type Options struct {
	// MaxConns is the hard ceiling on connections this pool may open. The
	// server default is the greater of 4 and the number of CPUs; a kernel
	// side-pool (outbox publisher, quota limiter) serves one or two goroutines
	// and must not be able to crowd out the journal under load.
	MaxConns int32
	// MinConns keeps a few warm connections so the first request after an
	// idle period does not pay the connect + TLS + auth round trip.
	MinConns int32
	// MaxConnLifetime recycles connections so a server-side restart or a
	// failover rebalances instead of pinning one process' connections forever.
	MaxConnLifetime time.Duration
	// MaxConnIdleTime closes connections idle longer than this: a burst must
	// not leave a fleet of idle server backends around for the rest of the day.
	MaxConnIdleTime time.Duration
}

// Default returns the bounds used by the kernel side-pools and the workspace
// store: small, because each is one service's private pool and the stand
// showed 27 backends for one role with no per-pool accountability.
func Default() Options {
	return Options{MaxConns: 16, MinConns: 2, MaxConnLifetime: 30 * time.Minute, MaxConnIdleTime: 5 * time.Minute}
}

// Session defaults applied to every connection of the pool through pgx
// RuntimeParams (the startup packet's parameters — an `options=-c name=value`
// or a bare `name=value` in the URL lands in the same map, so the URL wins:
// these are only set when absent).
//
// StatementTimeout is a safety net against a stuck query holding a pool slot
// forever (and, on a 1.3 GB event table, against an accidental seq scan in a
// poll loop). It is deliberately generous — migrations run through the same
// pool, and a data backfill on a large table can legitimately take minutes;
// 120 s is above every measured statement on the stand and still bounded.
// IdleInTransactionTimeout closes a connection left in an open transaction by
// a crashed handler: such a backend holds its locks and its snapshot (blocking
// vacuum) until the client goes away, which for a pooled connection inside a
// long-lived process may be never.
const (
	StatementTimeout         = 120 * time.Second
	IdleInTransactionTimeout = 60 * time.Second
)

// New parses databaseURL, applies opts and the session defaults, and opens the
// pool with an initial Ping so a misconfigured DSN fails at boot rather than
// on first use.
func New(ctx context.Context, databaseURL string, opts Options) (*pgxpool.Pool, error) {
	cfg, err := ParseConfig(databaseURL, opts)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err = pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}

// ParseConfig is New without the connection: it returns the configured
// pgxpool.Config for callers that open the pool themselves.
func ParseConfig(databaseURL string, opts Options) (*pgxpool.Config, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	if opts.MaxConns > 0 {
		cfg.MaxConns = opts.MaxConns
	}
	if opts.MinConns > 0 {
		cfg.MinConns = opts.MinConns
	}
	if opts.MaxConnLifetime > 0 {
		cfg.MaxConnLifetime = opts.MaxConnLifetime
	}
	if opts.MaxConnIdleTime > 0 {
		cfg.MaxConnIdleTime = opts.MaxConnIdleTime
	}
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	SetDefault(cfg.ConnConfig.RuntimeParams, "statement_timeout", strconv.Itoa(int(StatementTimeout/time.Millisecond)))
	SetDefault(cfg.ConnConfig.RuntimeParams, "idle_in_transaction_session_timeout", strconv.Itoa(int(IdleInTransactionTimeout/time.Millisecond)))
	return cfg, nil
}

// SetDefault sets params[name] = value unless the URL already pins that GUC —
// either as a bare `name=value` query parameter (pgx puts it straight into the
// map) or inside `options=-c name=value` (pgx keeps that one as a single
// "options" string the server unpacks at startup). Both spellings win over the
// default: the operator set them for that DSN on purpose. Without the
// `options` check the default would also be sent, and the startup packet
// would carry the same GUC twice with the outcome decided by server-side
// application order rather than by the operator's intent.
func SetDefault(params map[string]string, name, value string) {
	if _, set := params[name]; set {
		return
	}
	if optionsNames(params["options"])[name] {
		return
	}
	params[name] = value
}

// optionsNames lists the GUC names configured by a PostgreSQL `options`
// string (`-c name=value`, `-cname=value` or `--name=value`, space separated).
func optionsNames(options string) map[string]bool {
	names := map[string]bool{}
	tokens := strings.Fields(options)
	for i := 0; i < len(tokens); i++ {
		var setting string
		switch tok := tokens[i]; {
		case tok == "-c" && i+1 < len(tokens):
			i++
			setting = tokens[i]
		case strings.HasPrefix(tok, "-c") && len(tok) > 2:
			setting = tok[2:]
		case strings.HasPrefix(tok, "--") && len(tok) > 2:
			setting = tok[2:]
		default:
			continue
		}
		if name, _, found := strings.Cut(setting, "="); found {
			names[name] = true
		}
	}
	return names
}
