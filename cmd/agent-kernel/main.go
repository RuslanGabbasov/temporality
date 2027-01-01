package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	// Встроенная база таймзон IANA: рантайм — alpine без пакета tzdata
	// (нет /usr/share/zoneinfo), CGO_ENABLED=0 убирает fallback в GOROOT,
	// и time.LoadLocation падала на любой зоне кроме UTC — синхронизация
	// календаря отвечала «неизвестная часовая зона "Asia/Tashkent"» на
	// любую настройку кроме UTC+0. ~450 КБ в бинаре против неработающих
	// таймзон во всех deployment-режимах (docker, bare metal, тесты).
	_ "time/tzdata"

	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/kernel/cost"
	"github.com/temporality-project/temporality/kernel/harness"
	"github.com/temporality-project/temporality/kernel/llm"
	"github.com/temporality-project/temporality/kernel/mcpclient"
	"github.com/temporality-project/temporality/kernel/outbox"
	"github.com/temporality-project/temporality/kernel/quota"
	"github.com/temporality-project/temporality/kernel/sandbox"
	"github.com/temporality-project/temporality/kernel/storage"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/observation/postgres"
	"github.com/temporality-project/temporality/skills"
	"github.com/temporality-project/temporality/workspace"
	"go.temporal.io/api/enums/v1"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// BuildVersion is injected at link time by the release pipeline
// (-ldflags "-X main.buildVersion=v2026.1.0"); "dev" when built by hand.
var buildVersion = "dev"

// ── Temporal-RPC deadline & HTTP server budgets (docs/fixes/kernel-wedge-2026-10-21, R1/R2) ──
//
// Incident 2026-10-21: HTTP-triggered Temporal-RPCs rode r.Context() with no
// deadline and http.Server carried no WriteTimeout, so an unresponsive
// Temporal wedged a handler forever — the browser got a transport
// NetworkError with no HTTP answer and the run never started. Every
// handler-initiated RPC in scope now runs under temporalRPCTimeout (default
// 15s, override KERNEL_TEMPORAL_RPC_TIMEOUT); an expired deadline answers
// HTTP 503 {"error":"temporal rpc timeout: …"} instead of hanging.

// defaultTemporalRPCTimeout is R1's deadline. It is deliberately far above
// any healthy RPC latency, so a healthy Temporal never sees it (R5).
const defaultTemporalRPCTimeout = 15 * time.Second

// envDuration reads a duration env override; empty, malformed or
// non-positive values keep the fallback — a broken env var must degrade to
// the safe default, never to no timeout at all.
func envDuration(name string, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil || parsed <= 0 {
		return fallback
	}
	return parsed
}

// envPollers reads a poller-count env override. The second return reports
// whether a valid override is present: unset, malformed or out-of-range
// values keep the SDK default (2 pollers per task type) — a broken env var
// must not silently change worker behavior. 1..32: one poller is the floor
// for a deliberate low-concurrency setup, 32 the ceiling where extra pollers
// only burn Temporal and goroutine budget.
func envPollers(name string) (int, bool) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return 0, false
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil || parsed < 1 || parsed > 32 {
		return 0, false
	}
	return parsed, true
}

// temporalRPCTimeout returns the R1 deadline for one RPC (default 15s,
// override KERNEL_TEMPORAL_RPC_TIMEOUT).
func temporalRPCTimeout() time.Duration {
	return envDuration("KERNEL_TEMPORAL_RPC_TIMEOUT", defaultTemporalRPCTimeout)
}

// isTemporalRPCDeadline reports that a call failed because its deadline
// expired — the one failure mode handlers must translate into R1's 503.
// Two shapes count: the context error (errors.Is … context.DeadlineExceeded)
// and the gRPC status the Temporal transport actually returns when an RPC
// deadline expires (codes.DeadlineExceeded) — that status does not wrap the
// context error, so attribution must read the gRPC status as well.
func isTemporalRPCDeadline(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	return status.Code(err) == codes.DeadlineExceeded
}

// temporalRPCDeadlineError formats R1's client-visible error text:
// "temporal rpc timeout: …".
func temporalRPCDeadlineError(err error) error {
	return fmt.Errorf("temporal rpc timeout: %w", err)
}

// temporalRPC runs one handler-initiated Temporal-RPC under the R1 deadline
// and owns R1's error contract: an expired deadline writes HTTP 503
// {"error":"temporal rpc timeout: …"} and reports done=true (the caller
// returns at once); every other outcome is handed back untouched so the
// caller keeps its original mapping (404/409/502).
func temporalRPC(w http.ResponseWriter, ctx context.Context, rpc func(ctx context.Context) error) (err error, done bool) {
	rpcCtx, cancel := context.WithTimeout(ctx, temporalRPCTimeout())
	defer cancel()
	err = rpc(rpcCtx)
	if err == nil {
		return nil, false
	}
	// Expiry of this RPC's own deadline is the attributable cause of the
	// failure even when the returned error itself does not read as a timeout
	// (the transport may surface a sibling error at the same instant): an
	// expired R1 deadline still answers 503.
	if !isTemporalRPCDeadline(err) && rpcCtx.Err() != context.DeadlineExceeded {
		return err, false
	}
	writeError(w, http.StatusServiceUnavailable, temporalRPCDeadlineError(err))
	return err, true
}

// nudgeWithRPCDeadline serves POST /v1/agent/runs/{runID}/nudge under the R1
// deadline. The route's handler lives in nudge.go — a parallel working-tree
// change outside this fix's radius — so the deadline and R1's 503
// translation are installed here, at the wiring point: nudge.go maps every
// signal failure to a stable 409, and nudgeDeadlineWriter rewrites exactly
// that 409 into 503 "temporal rpc timeout: …" when — and only when — the
// failure came from the deadline installed here.
func nudgeWithRPCDeadline(w http.ResponseWriter, r *http.Request, next http.Handler) {
	ctx, cancel := context.WithTimeout(r.Context(), temporalRPCTimeout())
	defer cancel()
	recorder := &nudgeDeadlineWriter{
		ResponseWriter: w,
		expired:        func() bool { return isTemporalRPCDeadline(ctx.Err()) },
	}
	next.ServeHTTP(recorder, r.WithContext(ctx))
}

// matchesNudgeRPCRoute reports whether the request is exactly the route
// nudgeWithRPCDeadline guards: POST /v1/agent/runs/{runID}/nudge — five
// non-empty path segments with a non-empty runID. The earlier loose
// HasPrefix/HasSuffix match also caught neighbours (…/nudgeX, …/runs//nudge);
// the 409→503 rewrite must fire only on the real route, where a rewritten
// 409 can only come from the deadline installed here. The path is matched in
// its escaped form — ServeMux segments the same way, so a run id carrying
// %2F stays one segment.
func matchesNudgeRPCRoute(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	segments := strings.Split(r.URL.EscapedPath(), "/") // ["", "v1", "agent", "runs", runID, "nudge"]
	return len(segments) == 6 &&
		segments[1] == "v1" && segments[2] == "agent" && segments[3] == "runs" &&
		segments[4] != "" && segments[5] == "nudge"
}

// nudgeDeadlineWriter rewrites the route's stable 409 signal failure into
// R1's 503 once the installed deadline has expired; every other status and
// all success bodies pass through untouched.
type nudgeDeadlineWriter struct {
	http.ResponseWriter
	expired func() bool
	rewrote bool
}

func (w *nudgeDeadlineWriter) WriteHeader(status int) {
	if !w.rewrote && status == http.StatusConflict && w.expired() {
		w.rewrote = true
		w.Header().Set("Content-Type", "application/json")
		w.ResponseWriter.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w.ResponseWriter).Encode(map[string]string{"error": temporalRPCDeadlineError(context.DeadlineExceeded).Error()})
		return
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *nudgeDeadlineWriter) Write(p []byte) (int, error) {
	if w.rewrote {
		// The original 409 body was already replaced; swallow it.
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

// newKernelHTTPServer builds the kernel's http.Server with R2's budgets:
// WriteTimeout and IdleTimeout (default 120s each, overrides
// KERNEL_HTTP_WRITE_TIMEOUT / KERNEL_HTTP_IDLE_TIMEOUT) so a wedged handler
// can never hold a connection open forever. The SSE routes
// (/v1/workspace/runs/{runID}/stream and …/tokens) explicitly clear the
// write deadline for their own connections — see the R2 exemption comments
// in their handlers.
func newKernelHTTPServer(address string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              address,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      envDuration("KERNEL_HTTP_WRITE_TIMEOUT", 120*time.Second),
		IdleTimeout:       envDuration("KERNEL_HTTP_IDLE_TIMEOUT", 120*time.Second),
	}
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	log.Info("temporality-agent-kernel starting", "version", buildVersion)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Early liveness listener (the «dependency failed to start» fix): boot
	// can legitimately take minutes — the Temporal wait-loop and workspace
	// migrations run BEFORE the full API mux — and until now the port stayed
	// closed the whole time, so compose's own healthcheck burned its whole
	// retry budget on a healthy-but-still-booting process and the dependent
	// services (debugger) gave up. The socket opens NOW: /livez answers 200
	// from the first moment (the container healthcheck probes it — liveness,
	// not readiness), /healthz answers 503 {"booting":true} until the real
	// handler swap below. Readiness stays honest; liveness stops lying.
	bootMux := http.NewServeMux()
	var bootDone atomic.Bool
	bootMux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true,"booting":` + map[bool]string{true: "true", false: "false"}[!bootDone.Load()] + `}`))
	})
	bootMux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		if !bootDone.Load() {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "booting": true})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "version": buildVersion})
	})
	bootMux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "booting": true})
	})
	address := env("KERNEL_HTTP_ADDR", ":8090")
	bootServer := newKernelHTTPServer(address, bootMux)
	go func() {
		if err := bootServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("boot listener", "error", err)
		}
	}()
	defer func() { _ = bootServer.Close() }()
	defer func() { bootDone.Store(true) }() // never reached on the success path; the swap below does it
	// Boot-stage timing: each milestone logs its cumulative elapsed seconds,
	// so a slow start names its stage instead of hiding behind «booting».
	bootStarted := time.Now()
	bootMark := func(stage string) {
		log.Info("boot", "stage", stage, "elapsed_s", float64(time.Since(bootStarted).Milliseconds())/1000)
	}
	if err := controlplane.LoadFileSecrets("DATABASE_URL", "TEMPORALITY_MODEL_API_KEY", "TEMPORALITY_API_TOKEN", "KERNEL_AUTH_TOKENS", "KERNEL_SECRET_MASTER_KEY"); err != nil {
		log.Error("load file secrets", "error", err)
		os.Exit(1)
	}
	databaseURL := requiredEnv("DATABASE_URL")
	observationURL := env("TEMPORALITY_URL", "http://localhost:8080")
	quotas, err := quota.Open(ctx, databaseURL, os.Getenv("KERNEL_RUN_QUOTAS"))
	if err != nil {
		log.Error("open run quotas", "error", err)
		os.Exit(1)
	}
	defer quotas.Close()
	if err = quotas.Migrate(ctx, "migrations/quota/000020_kernel_run_quota.up.sql"); err != nil {
		log.Error("migrate run quotas", "error", err)
		os.Exit(1)
	}
	if quotas.Enabled() {
		log.Info("run quotas enabled", "default_per_day", quotas.Default())
	}
	bootMark("quotas")
	costPrices, err := cost.ParsePrices(os.Getenv("KERNEL_MODEL_PRICES"))
	if err != nil {
		log.Error("parse model prices", "error", err)
		os.Exit(1)
	}
	if len(costPrices.Prices()) > 0 {
		log.Info("model cost accounting enabled", "models", len(costPrices.Prices()))
	}
	// The env list stays the seed on its own: whatever the settings UI saves
	// replaces it, and clearing the saved list hands the runs back to this.
	modelPriceSeed := costPrices.Prices()
	ws, err := workspace.Open(ctx, databaseURL)
	if err != nil {
		log.Error("open workspace store", "error", err)
		os.Exit(1)
	}
	defer ws.Close()
	bootMark("workspace store")
	// Each store applies its own migration directory — the directory is the
	// ownership boundary, so a new migration lands as one file with no boot
	// wiring to forget (the 000075 column once shipped without ever
	// executing). Every migration is idempotent: the set re-runs on every
	// boot. migrations/runtime is the historical chain the journal carries as
	// its embedded schema — nothing applies it anymore.
	if err = ws.MigrateAll(ctx, "migrations/workspace", func(msg string, args ...any) { log.Info(msg, args...) }); err != nil {
		log.Error("migrate workspace", "error", err)
		os.Exit(1)
	}
	bootMark("workspace migrations")
	// UI-saved harness budget overrides (docs/harness-settings.md §6) layer
	// over the env-resolved budgets. Runs pin the composed snapshot at start,
	// so in-flight runs are untouched and new runs pick the saved values up.
	if overrides, oErr := ws.HarnessBudgetOverrides(ctx); oErr != nil {
		log.Error("load harness budget overrides", "error", oErr)
	} else {
		harness.SetCurrent(harness.ApplyBudgetOverrides(harness.FromEnv(), overrides))
		if len(overrides) > 0 {
			log.Info("harness budget overrides applied", "count", len(overrides))
		}
	}
	// UI-saved model prices (the KERNEL_MODEL_PRICES editor) layer over the
	// env seed the same way; the settings route applies later saves live
	// through the same shared table, so no restart is needed after editing.
	if storedPrices, pErr := ws.ModelPrices(ctx); pErr != nil {
		log.Error("load model prices", "error", pErr)
	} else if list, source := activeModelPrices(storedPrices, modelPriceSeed); source == "db" {
		if sErr := costPrices.SetPrices(list); sErr != nil {
			log.Error("apply model prices", "error", sErr)
		} else {
			log.Info("model prices loaded from settings", "models", len(list))
		}
	}
	// Curated builtin agents are templates, not auto-created agents
	// (docs/evaluable-agent.md §16): the user creates them deliberately from
	// the template gallery. Cleanup removes agents left by the earlier
	// auto-seeding model, so no builtin is forced on an existing workspace.
	cleanupSeededBuiltinAgents(ctx, log, ws)
	// Builtin sandbox profile rows (docs/sandbox-profiles.md §5): seed the
	// catalog; a missing seed degrades profile assignment to the explicit
	// not-built error, so failure is logged, not fatal.
	if err := ws.SeedSandboxProfiles(ctx); err != nil {
		log.Error("seed builtin sandbox profiles", "error", err)
	}
	// Builtin office skills (docs/builtin-skills.md): seed the document pack
	// into the registry idempotently — existing rows are never overwritten.
	// An admin can turn seeding off with KERNEL_BUILTIN_SKILLS=off; failure
	// is logged, not fatal (the registry works without the pack).
	if strings.EqualFold(strings.TrimSpace(os.Getenv("KERNEL_BUILTIN_SKILLS")), "off") {
		log.Info("builtin skills seeding disabled (KERNEL_BUILTIN_SKILLS=off)")
	} else if err := ws.SeedBuiltinSkills(ctx); err != nil {
		log.Error("seed builtin skills", "error", err)
	}
	bootMark("seeds")
	// SSE event wake (PG LISTEN/NOTIFY): a dedicated connection to the shared
	// journal database turns observation_events changes into instant wake-ups
	// for /v1/workspace/runs/{id}/stream, instead of every stream polling
	// blind every 1.5s. NOTIFY comes from whichever process ingests events
	// (journal, kernel); every failure here degrades to pure polling — a Warn
	// and the streams keep their old cadence, nothing else is affected.
	wake := newEventWake()
	if wakeStore, err := postgres.Open(ctx, databaseURL); err != nil {
		log.Warn("event wake: journal store unavailable; run streams poll every 1.5s", "error", err)
	} else {
		// wakeCancel unwinds the listener before the pool closes (defers run
		// LIFO), so shutdown never races the LISTEN goroutine against Close.
		wakeCtx, wakeCancel := context.WithCancel(ctx)
		defer wakeCancel()
		defer wakeStore.Close()
		startEventWakeRelay(wakeCtx, wakeStore, wake, log)
	}
	// Kernel→journal auth must be resolved before every consumer reads
	// TEMPORALITY_API_TOKEN: the outbox publisher, the cost API and the
	// activities' direct journal calls. On a fresh install the env is empty and
	// the journal's gate switches on with the first workspace user — without
	// this, every kernel journal call 401s: runs publish nothing (invisible in
	// the UI) and /v1/agent/operations 500s on every poll. The probe keeps open
	// dev stands open (see resolveJournalToken).
	journalToken, journalTokenSource, err := resolveJournalToken(ctx, &http.Client{Timeout: 5 * time.Second}, observationURL, strings.TrimSpace(os.Getenv("TEMPORALITY_API_TOKEN")), func() (string, error) {
		return ws.EnsureKernelServiceToken(ctx)
	})
	if err != nil {
		log.Error("kernel journal auth: provisioning the service principal failed", "error", err)
		os.Exit(1)
	}
	switch journalTokenSource {
	case journalTokenService:
		os.Setenv("TEMPORALITY_API_TOKEN", journalToken)
		log.Info("kernel journal auth: TEMPORALITY_API_TOKEN is empty or rejected; using the auto-provisioned service principal", "user", workspace.KernelServiceUserName)
	case journalTokenServiceRejected:
		os.Setenv("TEMPORALITY_API_TOKEN", journalToken)
		log.Warn("kernel journal auth: the provisioned service principal is rejected by the journal; it should learn the token on its next reload, otherwise restart the journal", "user", workspace.KernelServiceUserName)
	case journalTokenEnvStale:
		if journalToken == "" {
			log.Info("kernel journal auth: journal unreachable at boot; the re-resolver self-heals within a minute once it is up")
		}
	}
	// runJournalBearer resolves the journal bearer at call time for the
	// request-time readers (run visibility guards, the prior-attempt tail):
	// the env carries the re-resolver's live value, the boot snapshot covers
	// the anonymous-open journal where the env stays empty. Request-time reads
	// replaced the wiring-time snapshots that 401'd forever after a journal
	// token rotation while the re-resolver had already healed the env readers
	// (the omni trace_read incident, 2026-11-30).
	runJournalBearer := func() string {
		if t := strings.TrimSpace(os.Getenv("TEMPORALITY_API_TOKEN")); t != "" {
			return t
		}
		return journalToken
	}
	// Journal auth re-resolver (docs/resilience-and-scale.md §4): a boot-order
	// race (the journal comes up after the kernel) used to leave the kernel
	// without a working token until a manual restart — runs published nothing
	// and every journal consumer 401'd. All journal consumers read the env or
	// the captured variable at use time now, so a periodic re-resolution
	// self-heals them: runs become visible and the supervisor/embedding passes
	// recover without a restart.
	go func() {
		lastSource := journalTokenSource
		lastToken := os.Getenv("TEMPORALITY_API_TOKEN")
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Minute):
			}
			token, source, err := resolveJournalToken(ctx, &http.Client{Timeout: 5 * time.Second}, observationURL, strings.TrimSpace(os.Getenv("TEMPORALITY_API_TOKEN")), func() (string, error) {
				return ws.EnsureKernelServiceToken(ctx)
			})
			if err != nil {
				continue
			}
			if token == lastToken && source == lastSource {
				// A rejected principal must stay visible: the remedy lives on the
				// journal side, and silence here reads exactly like a dead
				// re-resolver.
				if source == journalTokenServiceRejected {
					log.Warn("kernel journal auth: the journal still rejects the service principal; restart the journal if this persists", "user", workspace.KernelServiceUserName)
				}
				continue // nothing changed
			}
			os.Setenv("TEMPORALITY_API_TOKEN", token)
			if source == journalTokenServiceRejected {
				log.Warn("kernel journal auth: service principal provisioned but rejected by the journal; expecting its token reload to accept it", "user", workspace.KernelServiceUserName)
			} else {
				log.Info("kernel journal auth re-resolved", "source", source, "was", lastSource)
			}
			lastToken, lastSource = token, source
		}
	}()
	events, err := outbox.Open(ctx, databaseURL, observationURL)
	if err != nil {
		log.Error("open kernel outbox", "error", err)
		os.Exit(1)
	}
	defer events.Close()
	if err = events.Migrate(ctx, "migrations/outbox/000019_kernel_event_outbox.up.sql"); err != nil {
		log.Error("migrate kernel outbox", "error", err)
		os.Exit(1)
	}
	// Execution Event Stream (docs/execution-control-plane.md §4, §19.4):
	// процессный sink нормализованных событий исполнения поверх durable outbox
	// и хук жизненного цикла мандатов (события mandate.* из фактических
	// переходов — MandateLifecycleHook, workspace/desktopmandate.go).
	SetExecutionEventSink(events)
	costAPI := cost.NewCostAPI(costPrices, observationURL, os.Getenv("TEMPORALITY_API_TOKEN"))
	// Human-attention coefficients (docs/supervisor-model.md §5) feed the
	// persistent HAB/HWT rollups; read once at boot — settings changes apply
	// after a restart. The same coefficients price the per-user HAB slice in
	// the dashboard's Users tab.
	habFactors := cost.DefaultHumanFactors
	if factors, err := ws.HumanFactors(ctx); err == nil {
		habFactors = cost.HumanFactors{
			ApprovalSeconds:   factors.ApprovalSeconds,
			AnswerBaseSeconds: factors.AnswerBaseSeconds,
			ReadingWPM:        factors.ReadingWPM,
		}
		costAPI.SetHumanFactors(habFactors)
	}
	// Usage aggregates (docs/usage-report.md): the label resolvers are the
	// workspace's own identities — the same org position the boards use and
	// the user list the contacts tool reads.
	costAPI.SetUsageResolvers(cost.UsageResolvers{
		OrgNodeForRun: ws.OrgNodeForRun,
		OrgNodeName: func(ctx context.Context, orgNodeID string) (string, error) {
			if orgNodeID == "" {
				return "", nil
			}
			unit, err := ws.GetOrgUnit(ctx, orgNodeID)
			if err != nil {
				return "", err
			}
			return unit.Name, nil
		},
		UserName: func(ctx context.Context, userID string) (string, error) {
			users, err := ws.ListUsers(ctx)
			if err != nil {
				return "", err
			}
			for _, u := range users {
				if u.ID == userID {
					return u.Name, nil
				}
			}
			return "", fmt.Errorf("user %s not found", userID)
		},
	})
	activities, err := agent.NewActivities(events)
	if err != nil {
		log.Error("configure activities", "error", err)
		os.Exit(1)
	}
	activities.UsageReport = costAPI.UsageReport
	// Локальные инструменты (§5 плана UX): вызовы local_* в ранах идут
	// каноническим Tool Request на узел пользователя (desktopLocalExec).
	activities.LocalExec = desktopLocalExecutor{newDesktopLocalExec(ws)}
	// The uncertain-operations scan narrows its window when even the newest
	// slice of it overflows the pagination cap (busy-installation global
	// listing). Make the narrowing loud: a silently degraded scan reads as
	// "supervisor stopped reconciling" while everything else looks healthy.
	activities.OnOperationsWindowNarrowed = func(project string, floor time.Time) {
		log.Warn("operations scan window narrowed to the reachable newest slice — uncertain operations older than the floor are dropped from the listing",
			"project", project, "floor", floor.Format(time.RFC3339))
	}
	activities.QueueMatrixFile = func(ctx context.Context, thread agent.MatrixHumanThread, sender, operationID string, file agent.OutboundFile) error {
		return enqueueMatrixThreadFile(ctx, ws, thread, sender, operationID, file)
	}
	activities.QueueMatrixNotice = func(ctx context.Context, thread agent.MatrixHumanThread, request agent.NotifyChannelRequest, sender, body, txnID string) error {
		return enqueueMatrixThreadNotice(ctx, ws, thread, request, sender, body, txnID)
	}
	// Memory budget gate (the OOM guard): every run declares its sandbox
	// memory (the same --memory its container gets); the gate admits runs
	// while the SUM of their requirements fits the host budget, and queues
	// the rest. The budget defaults to 70% of MemTotal (read at boot — the
	// reserve covers the OS, the kernel process and the database); the
	// memory floor pauses new admissions below 10% MemAvailable even when
	// the ledger looks fine.
	gateBudgetMB := 0
	gateFloor := 10.0
	if health := storage.ReadHostHealth(); health.Memory.TotalBytes > 0 {
		gateBudgetMB = int(health.Memory.TotalBytes / (1 << 20) * 70 / 100)
	}
	gateMax := gateBudgetMB / 256 // one run never reserves less than ~256MB
	if raw := strings.TrimSpace(os.Getenv("KERNEL_MEMORY_BUDGET_MB")); raw != "" {
		if parsed, perr := strconv.Atoi(raw); perr == nil && parsed > 0 {
			gateBudgetMB = parsed
		}
	}
	if raw := strings.TrimSpace(os.Getenv("KERNEL_MAX_CONCURRENT_RUNS")); raw != "" {
		if parsed, perr := strconv.Atoi(raw); perr == nil && parsed > 0 {
			gateMax = parsed
		}
	}
	if raw := strings.TrimSpace(os.Getenv("KERNEL_MODEL_GATE_MEMORY_FLOOR_PERCENT")); raw != "" {
		if parsed, perr := strconv.ParseFloat(raw, 64); perr == nil && parsed >= 0 && parsed < 100 {
			gateFloor = parsed
		}
	}
	gateDefaultRunMB := 1024
	if parsed := agent.ParseMemoryMB(strings.TrimSpace(os.Getenv("KERNEL_SANDBOX_MEMORY"))); parsed > 0 {
		gateDefaultRunMB = parsed
	}
	gateMemory := func() (total uint64, available uint64, ok bool) {
		health := storage.ReadHostHealth()
		return health.Memory.TotalBytes, health.Memory.AvailableBytes, health.Memory.TotalBytes > 0
	}
	// Actual-usage reconciliation source: one docker stats sweep maps every
	// live sandbox container (by its scratch-key label) to its used MB. The
	// gate then re-charges runs from real usage instead of the declared
	// worst-case — the overcommit heuristic (see ModelGate.Reconcile). Best-
	// effort by contract: a failed sweep just keeps the previous charges.
	gateSandboxStats := func() map[string]int64 {
		containers := storage.ReadSandboxContainers(context.Background(), "")
		if len(containers) == 0 {
			return nil
		}
		out := make(map[string]int64, len(containers))
		for _, c := range containers {
			key := c.Labels["temporality.scratch_key"]
			if key != "" {
				out[key] = c.MemUsedBytes / (1 << 20)
			}
		}
		return out
	}
	agent.ConfigureModelGate(gateMax, gateBudgetMB, gateFloor, gateMemory, gateDefaultRunMB, gateSandboxStats)
	log.Info("memory budget gate configured", "budget_mb", gateBudgetMB, "max_concurrent", gateMax, "default_run_mb", gateDefaultRunMB, "memory_floor_percent", gateFloor)
	// A missing default model is legal on a clean install (providers get
	// configured through onboarding); say so loudly instead of failing later
	// with a cryptic per-run error.
	if strings.TrimSpace(os.Getenv("TEMPORALITY_MODEL_BASE_URL")) == "" || strings.TrimSpace(os.Getenv("TEMPORALITY_MODEL_ID")) == "" {
		log.Warn("no default model configured (TEMPORALITY_MODEL_BASE_URL/TEMPORALITY_MODEL_ID); runs must select a model served by a workspace provider")
	}
	// The sandbox root decides where every project workspace lives; say it out
	// loud at boot so «where did my workspaces go» never needs code archaeology.
	if swappable := activities.SandboxSwappable(); swappable != nil {
		root := strings.TrimSpace(os.Getenv("KERNEL_SANDBOX_ROOT"))
		if root == "" {
			root = ".sandbox"
		}
		if resolved := swappable.SandboxRoot(); resolved != "" {
			root = resolved
		}
		if image := swappable.Image(); image != "" {
			log.Info("sandbox runner ready", "root", root, "image", image)
		} else {
			// A root without an image is a fully functional runner now: file
			// tools, workspaces and scratch work, and run_command executes for
			// every agent whose assigned sandbox profile is built — the default
			// image is only needed by runs without a profile.
			log.Warn("sandbox root ready, no installation-default image: run_command serves agents with a built sandbox profile; runs without a profile need the onboarding build (KERNEL_SANDBOX_IMAGE)", "root", root)
		}
	}
	// Ephemeral live-token streaming: the activity worker and the HTTP server
	// share one process, so an in-memory bus connects them without a broker.
	activities.Tokens = agent.NewTokenBus()

	// Ephemeral run_command console (v2-consolidated.md §6): the same
	// single-process topology as Tokens — the worker's OnOutput hook writes
	// into the registry, the HTTP routes (registerConsoleRoutes) read it.
	// Output is never persisted (§11.1): the registry lives and dies with
	// this process.
	activities.Console = agent.NewConsole()

	// Unified Execution Environment (§8): операции встроенной среды проходят
	// единый контур полномочий — мандат проверяется до исполнения (§20.10).
	activities.Authorizer = executionAuthorizer{store: ws}
	// execution.* в ранах (§5): маршрутизация по Execution Target, сессии и
	// мандаты; живой вывод долгих операций — в консоль рана (§8.4).
	activities.RemoteExec = newExecutionRemote(executionRemoteDeps{
		store: ws,
		local: desktopLocalExecutor{x: newDesktopLocalExec(ws)},
		creds: &workspaceCredentialSource{store: ws, masterKey: executionSecretMasterKey(ws)},
	})
	executionAgentConsole = activities.Console

	// Admin-editable channel settings (channel_transport row) overlay the
	// KERNEL_CHANNEL__* env vars: delivery reads the database per send, so
	// saving the settings screen takes effect without a restart.
	activities.ChannelSettings = func(ctx context.Context) (agent.ChannelSettings, error) {
		row, err := ws.ChannelTransport(ctx)
		if err != nil {
			return agent.ChannelSettings{}, err
		}
		return agent.ChannelSettings{Channels: row.Payload, UIURL: row.UIURL}, nil
	}
	// Secrets (docs/secrets-management.md Phase 1): the broker resolves
	// agent-granted secrets over the loopback workspace API with a TTL cache;
	// the master key stays in this process and never reaches activities.
	secretMasterKey := loadSecretMasterKey(ctx, log, ws)
	// Every supervisor/judge BACKGROUND pass gets its model client through
	// this wrapper: the usage hook journals supervisor.model.completed (model,
	// tokens, purpose) — the dashboard's «Расход модели супервизора» card
	// (docs/supervisor-model.md §7) folds these events into tokens/$. Harness
	// role fallbacks reach judgeModelClient directly and stay OUT of the
	// aggregate: their tokens belong to runs, not to the supervisor.
	supervisorUsageClient := func(ctx context.Context) (*llm.Client, error) {
		client, err := judgeModelClient(ctx, ws, secretMasterKey)
		if err != nil {
			return nil, err
		}
		client.SetUsageHook(func(hookCtx context.Context, event llm.UsageEvent) {
			if jErr := journalSupervisorUsage(hookCtx, events.Enqueue, event, supervisorPurposeOf(hookCtx)); jErr != nil {
				log.Warn("supervisor usage: journal", "error", jErr)
			}
		})
		return client, nil
	}
	// Background quality work (skill builder) falls back to the supervisor
	// judge model when no project/run default model is configured.
	activities.JudgeModel = supervisorUsageClient
	// Installation model roles (docs/harness-settings.md): compaction, title
	// and extraction pick their supervisor-settings slot first, then the
	// judge model — the designated background-work fallback.
	activities.HarnessModel = func(ctx context.Context, role harness.ModelRole) (*llm.Client, error) {
		return harnessModelClient(ctx, ws, secretMasterKey, role)
	}
	// qualityModelClient serves every model need that is NOT a live run turn:
	// the draft wizards (agent, skill, team — via wizardModelClient below) and
	// the agent-evaluation gate (activities.EvalModel). Chain: the env gateway
	// when configured, else the installation's judge model — the model the
	// operator already picked for exactly this kind of structured quality work
	// (Agents → Quality settings) — and only when even that is unset, the first
	// workspace provider model that looks chat-capable (catalogs mix in
	// ASR/embedding entries a completion call cannot serve — see
	// workspaceDraftModel). Fresh installs configured purely through onboarding
	// have no env gateway (activities.Model is nil there); the gate used to
	// hard-fail those with gate_run_aborted before a single case ran.
	// activities.Model is read at call time, so wiring order does not matter.
	qualityModelClient := func(ctx context.Context) (*llm.Client, error) {
		if activities.Model != nil {
			return activities.Model, nil
		}
		// A configured judge wins and its failures are loud: silently falling
		// back to another model would run quality work on something the operator
		// did not pick. Only an unconfigured judge falls through to the
		// deterministic first-provider pick (a fresh install that never opened
		// Quality settings).
		if config, err := ws.JudgeConfig(ctx); err == nil && config.Configured {
			return judgeModelClient(ctx, ws, secretMasterKey)
		}
		return workspaceDraftModel(ctx, ws, func(ctx context.Context, ref string) (string, error) {
			return resolveProviderAPIKey(ctx, ws, ref, secretMasterKey)
		})
	}
	activities.EvalModel = qualityModelClient
	activities.Secrets = &agent.SecretBroker{
		HTTP: &http.Client{Timeout: 10 * time.Second},
		TTL:  secretCacheTTL(),
	}
	// Behavior guard layer 2 (docs/agent-behavior-monitoring.md §5): the
	// corpus matcher reuses the knowledge-embedding model — one extra
	// in-process embed per run_command, no network, no LLM.
	activities.Embedder = func(ctx context.Context, texts []string) ([][]float32, error) {
		return activities.EmbedTexts(ctx, "", agent.EmbedQuery, texts)
	}
	activities.MCPReload = loadMCPServers(ctx, log, ws, activities.MCP, secretMasterKey)
	// The Temporal server has no compose healthcheck and starts slower than
	// the journal: an immediate Dial + os.Exit turned a cold `compose up`
	// into a dependency-failure dice roll. Retry instead — the kernel waits
	// for its dependency the same way the journal waits for Postgres.
	var temporalClient client.Client
	for attempt := 1; ; attempt++ {
		c, dialErr := client.Dial(client.Options{HostPort: env("TEMPORAL_ADDRESS", client.DefaultHostPort)})
		if dialErr == nil {
			temporalClient = c
			break
		}
		if attempt == 1 {
			log.Warn("Temporal is not reachable yet — retrying", "address", env("TEMPORAL_ADDRESS", client.DefaultHostPort), "error", dialErr)
		}
		select {
		case <-ctx.Done():
			log.Error("shutdown while waiting for Temporal", "error", ctx.Err())
			os.Exit(1)
		case <-time.After(2 * time.Second):
		}
	}
	defer temporalClient.Close()
	go events.RunPublisher(ctx)
	// Delivered outbox rows are pure audit history: without a sweep the table
	// grows forever and drags every claim/stats query with it (perf audit
	// 2026-10). One hourly pass deletes them after a week, batched inside
	// CleanupDelivered so a large backlog cannot lock the table.
	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				deleted, err := events.CleanupDelivered(ctx, 7*24*time.Hour)
				if err != nil {
					log.Warn("outbox delivered cleanup failed", "error", err)
				} else if deleted > 0 {
					log.Info("outbox delivered cleanup", "deleted", deleted)
				}
			}
		}
	}()
	taskQueue := env("TEMPORAL_TASK_QUEUE", agent.TaskQueue)
	// Poller counts ride env only when set: an unset variable keeps the SDK
	// default (2 per task type) — Options{} stays byte-identical to the old
	// behavior. TEMPORALITY_WORKER_ACTIVITY_POLLERS /
	// TEMPORALITY_WORKER_WORKFLOW_POLLERS tune hosts whose Temporal server
	// chokes on (or starves from) the default.
	workerOptions := worker.Options{}
	if pollers, ok := envPollers("TEMPORALITY_WORKER_ACTIVITY_POLLERS"); ok {
		workerOptions.MaxConcurrentActivityTaskPollers = pollers
	}
	if pollers, ok := envPollers("TEMPORALITY_WORKER_WORKFLOW_POLLERS"); ok {
		workerOptions.MaxConcurrentWorkflowTaskPollers = pollers
	}
	temporalWorker := worker.New(temporalClient, taskQueue, workerOptions)
	temporalWorker.RegisterWorkflowWithOptions(agent.AgentRun, workflow.RegisterOptions{Name: "AgentRun"})
	temporalWorker.RegisterWorkflowWithOptions(agent.KnowledgeExtractionWorkflow, workflow.RegisterOptions{Name: agent.KnowledgeExtractionWorkflowName})
	temporalWorker.RegisterActivityWithOptions(activities.RecordEvent, activity.RegisterOptions{Name: agent.ActivityRecordEvent})
	// The record-event-local gate journals workflow events through local
	// activities; the hook must exist in every binary that replays such
	// histories, so it is wired unconditionally at boot.
	agent.SetRecordEventLocal(activities.RecordEvent)
	temporalWorker.RegisterActivityWithOptions(activities.CallModel, activity.RegisterOptions{Name: agent.ActivityCallModel})
	temporalWorker.RegisterActivityWithOptions(activities.RunTool, activity.RegisterOptions{Name: agent.ActivityRunTool})
	temporalWorker.RegisterActivityWithOptions(activities.KnowledgeHints, activity.RegisterOptions{Name: agent.ActivityKnowledgeHints})
	temporalWorker.RegisterActivityWithOptions(activities.KnowledgeLookup, activity.RegisterOptions{Name: agent.ActivityKnowledgeLookup})
	temporalWorker.RegisterActivityWithOptions(activities.ResolveAgent, activity.RegisterOptions{Name: agent.ActivityResolveAgent})
	temporalWorker.RegisterActivityWithOptions(activities.ResolveMentions, activity.RegisterOptions{Name: agent.ActivityResolveMentions})
	temporalWorker.RegisterActivityWithOptions(activities.ResolveCollaborator, activity.RegisterOptions{Name: agent.ActivityResolveCollaborator})
	temporalWorker.RegisterActivityWithOptions(activities.ModelGateVerdict, activity.RegisterOptions{Name: agent.ActivityModelGateVerdict})
	temporalWorker.RegisterActivityWithOptions(activities.ModelGateBudget, activity.RegisterOptions{Name: agent.ActivityModelGateBudget})
	temporalWorker.RegisterActivityWithOptions(activities.NotifyActorText, activity.RegisterOptions{Name: agent.ActivityNotifyActorText})
	temporalWorker.RegisterActivityWithOptions(activities.LateReplyMaxDepth, activity.RegisterOptions{Name: agent.ActivityLateReplyMaxDepth})
	temporalWorker.RegisterActivityWithOptions(activities.GenerateTitle, activity.RegisterOptions{Name: agent.ActivityGenerateTitle})
	temporalWorker.RegisterActivityWithOptions(activities.CompactContext, activity.RegisterOptions{Name: agent.ActivityCompactContext})
	temporalWorker.RegisterActivityWithOptions(activities.ExtractKnowledge, activity.RegisterOptions{Name: agent.ActivityExtractKnowledge})
	temporalWorker.RegisterActivityWithOptions(activities.SummarizeChildRun, activity.RegisterOptions{Name: agent.ActivitySummarizeChildRun})
	temporalWorker.RegisterActivityWithOptions(activities.WriteTeamContract, activity.RegisterOptions{Name: agent.ActivityWriteTeamContract})
	temporalWorker.RegisterActivityWithOptions(activities.NotifyChannel, activity.RegisterOptions{Name: agent.ActivityNotifyChannel})
	temporalWorker.RegisterActivityWithOptions(activities.CloseHumanRequest, activity.RegisterOptions{Name: agent.ActivityCloseHumanRequest})
	// Presentation Engine (docs/presentation-engine.md §10.1.1): publish the
	// ```presentation fenced blocks of a final answer, best-effort.
	temporalWorker.RegisterActivityWithOptions(activities.PublishPresentations, activity.RegisterOptions{Name: agent.ActivityPublishPresentations})
	registerExampleWorkflow(temporalWorker)
	// Graceful drain on SIGTERM: temporalWorker.Run(worker.InterruptCh())
	// stops polling and waits for in-flight activities — but unbounded, and
	// docker SIGKILLs after its grace period. Cap the drain ourselves: after
	// 25 seconds the worker is stopped hard and Temporal re-runs the
	// in-flight activities on the next worker ( Attempt 2) instead of the run
	// freezing until the 20-minute StartToClose expires.
	workerDone := make(chan error, 1)
	go func() { workerDone <- temporalWorker.Run(worker.InterruptCh()) }()
	drainWorker := func() {
		log.Info("temporal worker draining (25s cap)")
		select {
		case err := <-workerDone:
			if err != nil {
				log.Warn("temporal worker stopped with error", "error", err.Error())
			}
		case <-time.After(25 * time.Second):
			log.Warn("temporal worker drain timed out; forcing stop — in-flight activities will re-run on the next worker")
			temporalWorker.Stop()
			select {
			case <-workerDone:
			case <-time.After(5 * time.Second):
			}
		}
	}
	gate, err := controlplane.NewGate(os.Getenv("KERNEL_AUTH_TOKENS"))
	if err != nil {
		log.Error("parse KERNEL_AUTH_TOKENS", "error", err)
		os.Exit(1)
	}
	// A tokenless instance still needs a live gate object: workspace-user
	// tokens loaded below must be able to switch authentication on without a
	// restart — the first user created through onboarding locks the anonymous
	// admin out immediately (Enabled counts DB tokens too). NewGate returns
	// nil for an empty configuration.
	if gate == nil {
		gate = &controlplane.Gate{}
	}
	// Workspace-user tokens live in the database and are loaded into a
	// separate reloadable gate token set below (see refreshUserTokens), so
	// the historical "restart the kernel after creating a user" limitation
	// is gone.
	if !gate.Enabled() {
		log.Warn("KERNEL_AUTH_TOKENS is empty: authentication disabled; create the first workspace user to enable it")
	} else {
		log.Info("kernel authentication enabled", "tokens", gate.TokenCount())
	}
	// Workspace self-access: agent tools (skills, triggers) call this kernel's
	// own workspace API over loopback. A startup-random internal token lets the
	// calls pass the gate once authentication is on (including after the first
	// workspace user activates it) without exposing a reusable credential.
	internalToken := generateToken()
	gate.SetInternalToken(internalToken)
	activities.WorkspaceToken = internalToken
	// First-run onboarding bootstrap: when KERNEL_SANDBOX_IMAGE is not set but
	// the workspace holds a previously built image reference
	// (workspace_setting.sandbox_image), install it without a restart. The env
	// var always wins — an operator pinning a specific digest is never
	// overridden by the database.
	if strings.TrimSpace(os.Getenv("KERNEL_SANDBOX_IMAGE")) == "" {
		if image, gErr := ws.GetSetting(ctx, "sandbox_image"); gErr == nil && image != "" {
			root := strings.TrimSpace(os.Getenv("KERNEL_SANDBOX_ROOT"))
			if root == "" {
				root = ".sandbox"
			}
			if runner, nErr := sandbox.New(image, root); nErr != nil {
				log.Error("install sandbox runner from workspace_setting.sandbox_image", "image", image, "error", nErr)
			} else if swappable := activities.SandboxSwappable(); swappable != nil {
				swappable.Swap(runner)
				log.Info("sandbox runner installed from workspace_setting", "image", image, "root", runner.Root)
			}
		}
	}
	// Sysbox readiness probe (docs/sysbox-sandbox.md §4.1, §10): informational
	// only — the host may legitimately lack the sysbox-runc OCI runtime and
	// standard-mode sandboxes must keep working exactly as before, so the probe
	// never fails boot and never falls back silently at exec time. The verdict
	// feeds GET /v1/setup/status (sysbox_runtime).
	sysboxRuntime := "unavailable: sandbox runner not initialized"
	if swappable := activities.SandboxSwappable(); swappable != nil {
		if runner, ok := swappable.Current().(*sandbox.Docker); ok && runner != nil {
			if probeErr := runner.RuntimeReady(ctx, sandbox.RuntimeSysbox); probeErr != nil {
				sysboxRuntime = "unavailable: " + probeErr.Error()
				log.Warn("sysbox runtime probe failed: runtime_mode \"sysbox\" sandboxes will refuse to start (standard mode unaffected)", "error", probeErr)
			} else {
				sysboxRuntime = "available"
				log.Info("sysbox runtime available: runtime_mode \"sysbox\" sandboxes can start")
			}
		}
	}
	// refreshUserTokens reloads workspace-user tokens from the database into
	// the gate. Called at startup and after every user or org mutation, so
	// created, edited, deactivated, deleted and regenerated tokens apply
	// immediately — and org chains stay in sync with tree moves and role
	// grants.
	refreshUserTokens := func() {
		reloadCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		principals, err := ws.LoadTokenPrincipals(reloadCtx, log)
		if err != nil {
			log.Error("load workspace user tokens", "error", err)
			return
		}
		gate.SetDBTokens(principals)
		log.Info("loaded workspace user tokens", "count", len(principals))
	}
	refreshUserTokens()

	if os.Getenv("KERNEL_WORKSPACE_URL") == "" {
		activities.WorkspaceURL = "http://localhost" + address
	}
	// The secret broker resolves at the same execution boundary as the other
	// agent tools: same loopback workspace API, same startup-random internal
	// credential. Wiring it here (after the gate and address are settled) keeps
	// KERNEL_WORKSPACE_URL overrides working for secrets too — without it every
	// run_command of an agent with granted secrets fails closed.
	activities.Secrets.WorkspaceURL = activities.WorkspaceURL
	activities.Secrets.WorkspaceToken = activities.WorkspaceToken
	// Web research tools (docs/web-research.md): SearXNG backs web_search —
	// empty URL leaves the tool unregistered while web_fetch still works.
	activities.SearXNGURL = strings.TrimRight(strings.TrimSpace(os.Getenv("KERNEL_SEARXNG_URL")), "/")
	activities.WebFetchAllowPrivate = strings.EqualFold(strings.TrimSpace(os.Getenv("KERNEL_WEB_FETCH_ALLOW_PRIVATE")), "true")
	// Global web_search budget: engines ban the server IP, and each query
	// fans out into dozens of engine requests, so the cap is per kernel.
	webSearchPerMin := 30
	if raw := strings.TrimSpace(os.Getenv("KERNEL_WEB_SEARCH_PER_MIN")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			webSearchPerMin = n
		}
	}
	activities.WebSearchPerMin = webSearchPerMin
	// Headless browser backend (docs/web-research.md §4): empty URL leaves
	// the browser tool unregistered. The CDP endpoint is operator-configured
	// like SearXNG and lives on the isolated browser network.
	activities.BrowserCDPURL = strings.TrimRight(strings.TrimSpace(os.Getenv("KERNEL_BROWSER_CDP_URL")), "/")
	if raw := strings.TrimSpace(os.Getenv("KERNEL_BROWSER_PER_MIN")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n != 0 {
			activities.BrowserPerMin = n
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "version": buildVersion})
	})
	// Liveness on the REAL mux too: the boot listener answers /livez only
	// until the socket swap — after that the healthcheck (and any orchestrator)
	// probes this one. Both probes are registered OUTSIDE the bearer gate (see
	// kernelRootHandler): compose/k8s probes carry no tokens, a 401 here read
	// as a dead kernel and flapped the container health forever.
	mux.HandleFunc("GET /v1/agent/whoami", func(w http.ResponseWriter, r *http.Request) {
		// Identity for UI clients: the token's subject, role and project scope.
		// Any authenticated role may see its own identity.
		principal, ok := controlplane.FromContext(r.Context())
		if !ok {
			writeJSON(w, 200, map[string]any{"subject": "anonymous", "role": "admin", "projects": []string{"*"}, "auth_enabled": false, "full_dashboard": true})
			return
		}
		// full_dashboard gates the operational dashboard (health/users/usage
		// tabs): admins, org-role holders and unit heads. Everyone else lands on
		// their personal brief («Мой день») instead.
		writeJSON(w, 200, map[string]any{"subject": principal.Subject, "role": principal.Role.String(), "projects": principal.Projects, "auth_enabled": true, "user_id": principal.UserID, "org_unit_id": principal.OrgUnitID, "full_dashboard": canSeeFullDashboard(r.Context(), ws, principal)})
	})
	// Password login exchanges name-or-email + password for the user's bearer
	// token. The route is mounted outside the auth gate (see server setup
	// below): unauthenticated callers may reach exactly this one endpoint.
	// Every failure is the same generic 401 — unknown login, wrong password,
	// inactive user and "no password configured" are indistinguishable, so
	// the endpoint cannot be used to enumerate users. Registration sits below
	// (registerPasswordLogin) — it shares authDeps with the federation wiring.
	//
	// Auth federation phase 1 (docs/auth-federation.md §5-§8): OIDC login,
	// server-side browser sessions, JIT provisioning and the admin IdP-config
	// surface. The provider cache memoizes discovery; the session resolver
	// teaches the gate to accept the cookie the callback issues.
	authSessionTTL := 12 * time.Hour
	if raw := strings.TrimSpace(os.Getenv("KERNEL_SESSION_TTL")); raw != "" {
		if parsed, pErr := time.ParseDuration(raw); pErr == nil && parsed > 0 {
			authSessionTTL = parsed
		} else {
			log.Warn("KERNEL_SESSION_TTL is not a valid duration, using 12h", "value", raw)
		}
	}
	authAbsoluteTTL := 7 * 24 * time.Hour
	if raw := strings.TrimSpace(os.Getenv("KERNEL_SESSION_ABSOLUTE_TTL")); raw != "" {
		if parsed, pErr := time.ParseDuration(raw); pErr == nil && parsed > 0 {
			authAbsoluteTTL = parsed
		} else {
			log.Warn("KERNEL_SESSION_ABSOLUTE_TTL is not a valid duration, using 168h", "value", raw)
		}
	}
	if authAbsoluteTTL < authSessionTTL {
		authAbsoluteTTL = authSessionTTL
	}
	oidcProviders := newOIDCProviderCache()
	authDeps := authDependencies{
		store: ws,
		resolveKey: func(ctx context.Context, ref string) (string, error) {
			return resolveProviderAPIKey(ctx, ws, ref, secretMasterKey)
		},
		log:          log,
		sessionTTL:   authSessionTTL,
		absoluteTTL:  authAbsoluteTTL,
		cookieSecure: strings.EqualFold(strings.TrimSpace(os.Getenv("KERNEL_COOKIE_SECURE")), "true"),
	}
	registerAuthRoutes(mux, authDeps, gate, oidcProviders)
	registerPasswordLogin(mux, authDeps, ws, refreshUserTokens)
	gate.SetSessionResolver(sessionPrincipalResolver(ws, func(ctx context.Context, userID string) (controlplane.Principal, bool) {
		return ws.PrincipalForUser(ctx, log, userID)
	}, log, authSessionTTL, authAbsoluteTTL))
	mux.HandleFunc("POST /v1/agent/runs", func(w http.ResponseWriter, r *http.Request) {
		var input agent.RunInput
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&input); err != nil {
			writeError(w, 400, err)
			return
		}
		if strings.TrimSpace(input.RunID) == "" || strings.TrimSpace(input.Project) == "" || strings.TrimSpace(input.Prompt) == "" {
			writeError(w, 422, errors.New("run_id, project and prompt are required"))
			return
		}
		// Reader passes the flat gate; operation-level authorization
		// (docs/org-structure.md §22) decides below whether this caller may
		// actually start runs in the project with these resources.
		if !gate.Allow(w, r, controlplane.RoleReader, input.Project) {
			return
		}
		// P1 (docs/entity-model.md §9): a workspace row is not a run target.
		if err := ensureRunProject(r.Context(), ws, input.Project); err != nil {
			writeError(w, 422, err)
			return
		}
		resolvedAgentID, resolvedAgent, aErr := resolveRunAgent(r.Context(), ws, input.Project, input.AgentID)
		if aErr != nil {
			if errors.Is(aErr, workspace.ErrNotFound) {
				writeError(w, 404, errors.New("agent not found"))
				return
			}
			writeError(w, 500, aErr)
			return
		}
		// Agent-card defaults for direct API runs: the caller's explicit fields
		// (model, prompt, turn budget, skills, MCP) win, everything else —
		// including capability enforcement — comes from the agent card, then the
		// project default model and the org policy. Same resolution order as the
		// task/trigger paths, so every entrypoint produces equivalent runs.
		applyAgentDefaults(r.Context(), ws, resolvedAgent, &input)
		applyProjectModel(r.Context(), ws, input.Project, &input)
		actorUnit := ""
		if principal, ok := controlplane.FromContext(r.Context()); ok {
			actorUnit = principal.OrgUnitID
		} else if token, _ := controlplane.BearerToken(r); token != "" {
			if user, uErr := ws.GetUserByToken(r.Context(), token); uErr == nil {
				actorUnit = user.OrgUnitID
			}
		}
		if pErr := applyRunPolicy(r.Context(), ws, costPrices, input.Project, actorUnit, "", &input); pErr != nil {
			writeError(w, 403, pErr)
			return
		}
		if _, err := authorizeRunUse(r.Context(), ws, r, &input, resolvedAgentID, resolvedAgent); err != nil {
			writeError(w, 403, err)
			return
		}
		if err := activities.PrepareRun(&input); err != nil {
			writeError(w, 422, err)
			return
		}
		// Consume the quota slot only when everything else validated: an
		// invalid request must never burn the project's daily budget.
		if quotas.Enabled() {
			verdict, err := quotas.Allow(r.Context(), input.Project)
			if err != nil {
				writeError(w, 500, err)
				return
			}
			if !verdict.Allowed {
				retryAfter := int64(time.Until(verdict.ResetAt).Seconds())
				if retryAfter < 1 {
					retryAfter = 1
				}
				w.Header().Set("Retry-After", strconv.FormatInt(retryAfter, 10))
				writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "daily run quota exceeded for project " + input.Project, "quota": verdict})
				return
			}
		}
		if input.ActorID == "" {
			// Route escalations back to the operator who started the run when the
			// agent named no recipient: prefer the DB user behind the token.
			actor := "human-requester"
			if principal, ok := controlplane.FromContext(r.Context()); ok && principal.UserID != "" {
				actor = principal.UserID
			} else if token, _ := controlplane.BearerToken(r); token != "" {
				if user, err := ws.GetUserByToken(r.Context(), token); err == nil {
					actor = user.ID
				}
			}
			input.ActorID = actor
		}
		workflowID := workflowIDFor(activities.SourceID, input.Project, input.RunID)
		options := client.StartWorkflowOptions{ID: workflowID, TaskQueue: taskQueue, WorkflowIDReusePolicy: enums.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE}
		// R1 (kernel-wedge-2026-10-21): the workflow start rides the temporal
		// RPC deadline — expiry answers 503 "temporal rpc timeout: …"; every
		// other failure keeps the 409 mapping below.
		var run client.WorkflowRun
		startErr, done := temporalRPC(w, r.Context(), func(ctx context.Context) error {
			var rpcErr error
			run, rpcErr = temporalClient.ExecuteWorkflow(ctx, options, "AgentRun", input)
			return rpcErr
		})
		if done {
			return
		}
		if startErr != nil {
			writeError(w, 409, startErr)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]string{"run_id": input.RunID, "project": input.Project, "workflow_id": run.GetID(), "temporal_run_id": run.GetRunID(), "status": "started"})
	})
	// Team program runs (docs/agent-teams.md §9): snapshot the definition,
	// resolve every slot up front and execute the compiled protocol as real
	// child AgentRuns. Writer role + operation-level authorization below.
	mux.HandleFunc("POST /v1/agent/teams/{teamID}/runs", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Project  string            `json:"project"`
			Goal     string            `json:"goal"`
			Version  string            `json:"version,omitempty"`
			Bindings map[string]string `json:"bindings,omitempty"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		if strings.TrimSpace(req.Project) == "" || strings.TrimSpace(req.Goal) == "" {
			writeError(w, 422, errors.New("project and goal are required"))
			return
		}
		if !gate.Allow(w, r, controlplane.RoleWriter, req.Project) {
			return
		}
		// P1 (docs/entity-model.md §9): a workspace row is not a run target,
		// even when the team slots resolve against it.
		if err := ensureRunProject(r.Context(), ws, req.Project); err != nil {
			writeError(w, 422, err)
			return
		}
		team, err := ws.GetTeam(r.Context(), r.PathValue("teamID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, errors.New("team not found"))
				return
			}
			writeError(w, 500, err)
			return
		}
		// The uniform switch (the trigger pattern): a disabled team cannot be
		// launched — the preview endpoint below stays open so the UI keeps
		// working and shows what to re-enable.
		if !team.Enabled {
			writeError(w, 409, fmt.Errorf("team %q is disabled; enable it to launch runs", team.Name))
			return
		}
		manifestRaw := team.Manifest
		if strings.TrimSpace(req.Version) != "" && req.Version != team.Version {
			version, vErr := ws.GetTeamVersion(r.Context(), team.ID, req.Version)
			if vErr != nil {
				if errors.Is(vErr, workspace.ErrNotFound) {
					writeError(w, 404, fmt.Errorf("team version %s not found", req.Version))
					return
				}
				writeError(w, 500, vErr)
				return
			}
			manifestRaw = version.Manifest
		}
		manifest, mErr := workspace.ParseTeamManifest(manifestRaw)
		if mErr != nil {
			writeError(w, 422, mErr)
			return
		}
		// Team visibility follows the org tree like every other resource; admins
		// and service tokens (nil VisibleUnits) skip the check.
		if principal, ok := controlplane.FromContext(r.Context()); ok && principal.VisibleUnits != nil && principal.Role < controlplane.RoleAdmin {
			if !workspace.OrgVisible(team.OrgUnitID, principal.VisibleUnits) {
				writeError(w, 403, fmt.Errorf("team %q is not available in your org scope", team.ID))
				return
			}
		}
		// Project visibility + effective writer (docs/org-structure.md §22).
		if principal, ok := controlplane.FromContext(r.Context()); ok && principal.VisibleUnits != nil && principal.Role < controlplane.RoleAdmin {
			if effective, pErr := projectAccessRole(r.Context(), ws, &principal, req.Project); pErr != nil {
				writeError(w, 403, pErr)
				return
			} else if effective < controlplane.RoleWriter {
				writeError(w, 403, fmt.Errorf("effective role %s is not enough to start runs in project %q (writer required)", effective, req.Project))
				return
			}
		}
		// Launch-time slot resolution (docs/agent-teams.md §7, wave C): the roster
		// is this caller's visible agents filtered to the run's project scope —
		// the same population the delegation roster serves. Role slots match on
		// capabilities/skills with preferred as a tie-breaker; ambiguity is a 409
		// listing candidates, an empty match is a 422 listing requirements.
		rosterAgents, rErr := ws.ListAgentsVisible(r.Context(), candidateVisibleUnits(r))
		if rErr != nil {
			writeError(w, 500, rErr)
			return
		}
		roster := make([]workspace.Agent, 0, len(rosterAgents))
		for _, candidate := range rosterAgents {
			if candidate.ProjectID == "" || candidate.ProjectID == req.Project {
				roster = append(roster, candidate)
			}
		}
		bindings, _, rejection := agent.ResolveTeamBindings(manifest, roster, req.Bindings)
		if rejection != nil {
			writeJSON(w, rejection.Status, map[string]any{
				"error": rejection.Reason, "slot_id": rejection.SlotID,
				"candidates": rejection.Candidates, "requirements": rejection.Requirements,
			})
			return
		}
		// Every bound agent must exist and be org-visible with an effective
		// writer role at its binding — the same rule authorizeRunUse applies to
		// manual runs, checked per slot before anything starts (effect=none).
		boundAgents := make(map[string]bool, len(bindings))
		for _, slot := range manifest.Slots {
			binding := bindings[slot.ID]
			if boundAgents[binding.AgentID] {
				continue
			}
			boundAgents[binding.AgentID] = true
			a, aErr := ws.GetAgent(r.Context(), binding.AgentID)
			if aErr != nil {
				if errors.Is(aErr, workspace.ErrNotFound) {
					writeError(w, 422, fmt.Errorf("slot %q: agent %q not found", slot.ID, binding.AgentID))
					return
				}
				writeError(w, 500, aErr)
				return
			}
			if principal, ok := controlplane.FromContext(r.Context()); ok && principal.VisibleUnits != nil && principal.Role < controlplane.RoleAdmin {
				if a.OrgUnitID != "" && !workspace.OrgVisible(a.OrgUnitID, principal.VisibleUnits) {
					writeError(w, 403, fmt.Errorf("slot %q: agent %q is not available in your org scope", slot.ID, a.ID))
					return
				}
				if a.OrgUnitID != "" {
					if unit, uErr := ws.GetOrgUnit(r.Context(), a.OrgUnitID); uErr == nil {
						if at := principal.MaxRoleAt(unit.ID, unit.Path); at < controlplane.RoleWriter {
							writeError(w, 403, fmt.Errorf("slot %q: effective role %s is not enough to run agent %q (writer required)", slot.ID, at, a.ID))
							return
						}
					}
				}
			}
		}
		// Compilability is validated before start: an invalid program is
		// rejected with 422 and nothing launches (docs/agent-teams.md §6).
		if !agent.TeamIsLeadWorkers(manifest.Protocol.Kind) {
			if _, cReason := agent.CompileTeamProgram(manifest, bindings, req.Goal); cReason != "" {
				writeError(w, 422, errors.New("team program is invalid: "+cReason))
				return
			}
		}
		runID := team.ID + "-" + time.Now().UTC().Format("20060102-150405")
		input := agent.RunInput{
			RunID:   runID,
			Project: req.Project,
			TaskID:  runID,
			Prompt:  req.Goal,
			// The goal is the team run's display title — no title-model call
			// needed for program runs.
			Title: req.Goal,
			Team: &agent.TeamRunInput{
				TeamID:   team.ID,
				TeamName: team.Name,
				Version:  team.Version,
				Goal:     req.Goal,
				Bindings: bindings,
				Manifest: manifest,
			},
		}
		if req.Version != "" {
			input.Team.Version = req.Version
		}
		if manifest.Defaults.ParallelLimit > 0 {
			input.DelegationWidth = manifest.Defaults.ParallelLimit
		}
		if manifest.Defaults.BudgetUSD > 0 {
			// Team-level budget ceiling: recorded on the root run. The root itself
			// makes no model calls; per-child enforcement stays with each child's
			// own policy, and the rollup in team.completed reports the honest
			// total (full enforcement lands with the telemetry wave).
			input.MaxBudgetUSD = manifest.Defaults.BudgetUSD
		}
		if principal, ok := controlplane.FromContext(r.Context()); ok && principal.UserID != "" {
			input.ActorID = principal.UserID
		} else {
			input.ActorID = requestUserID(r)
		}
		workflowID := workflowIDFor(activities.SourceID, req.Project, runID)
		options := client.StartWorkflowOptions{ID: workflowID, TaskQueue: taskQueue, WorkflowIDReusePolicy: enums.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE}
		// R1 (kernel-wedge-2026-10-21): the team workflow start rides the
		// temporal RPC deadline — expiry answers 503 "temporal rpc timeout: …";
		// every other failure keeps the 409 mapping below.
		var run client.WorkflowRun
		startErr, done := temporalRPC(w, r.Context(), func(ctx context.Context) error {
			var rpcErr error
			run, rpcErr = temporalClient.ExecuteWorkflow(ctx, options, "AgentRun", input)
			return rpcErr
		})
		if done {
			return
		}
		if startErr != nil {
			writeError(w, 409, startErr)
			return
		}
		_ = ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditTeamRunStarted, "team", team.ID, map[string]any{"run_id": runID, "version": input.Team.Version, "project": req.Project})
		writeJSON(w, http.StatusAccepted, map[string]string{"run_id": runID, "project": req.Project, "team_id": team.ID, "workflow_id": run.GetID(), "temporal_run_id": run.GetRunID(), "status": "started"})
	})
	// Binding preview for the launch dialog (docs/agent-teams.md §7, wave C):
	// resolves every slot against the caller's roster without starting anything.
	// Ambiguous and unresolvable slots are reported per slot — a preview never
	// fails as a whole.
	mux.HandleFunc("GET /v1/agent/teams/{teamID}/resolve", func(w http.ResponseWriter, r *http.Request) {
		project := r.URL.Query().Get("project")
		if project == "" {
			writeError(w, 400, errors.New("project query parameter is required"))
			return
		}
		if !gate.Allow(w, r, controlplane.RoleReader, project) {
			return
		}
		team, err := ws.GetTeam(r.Context(), r.PathValue("teamID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, errors.New("team not found"))
				return
			}
			writeError(w, 500, err)
			return
		}
		manifestRaw := team.Manifest
		version := team.Version
		if requested := strings.TrimSpace(r.URL.Query().Get("version")); requested != "" && requested != team.Version {
			v, vErr := ws.GetTeamVersion(r.Context(), team.ID, requested)
			if vErr != nil {
				if errors.Is(vErr, workspace.ErrNotFound) {
					writeError(w, 404, fmt.Errorf("team version %s not found", requested))
					return
				}
				writeError(w, 500, vErr)
				return
			}
			manifestRaw, version = v.Manifest, requested
		}
		manifest, mErr := workspace.ParseTeamManifest(manifestRaw)
		if mErr != nil {
			writeError(w, 422, mErr)
			return
		}
		if principal, ok := controlplane.FromContext(r.Context()); ok && principal.VisibleUnits != nil && principal.Role < controlplane.RoleAdmin {
			if !workspace.OrgVisible(team.OrgUnitID, principal.VisibleUnits) {
				writeError(w, 403, fmt.Errorf("team %q is not available in your org scope", team.ID))
				return
			}
		}
		rosterAgents, rErr := ws.ListAgentsVisible(r.Context(), candidateVisibleUnits(r))
		if rErr != nil {
			writeError(w, 500, rErr)
			return
		}
		roster := make([]workspace.Agent, 0, len(rosterAgents))
		for _, candidate := range rosterAgents {
			if candidate.ProjectID == "" || candidate.ProjectID == project {
				roster = append(roster, candidate)
			}
		}
		_, choices, rejection := agent.ResolveTeamBindings(manifest, roster, nil)
		preview := map[string]any{"team_id": team.ID, "version": version, "project": project, "slots": choices, "resolvable": rejection == nil}
		if rejection != nil {
			preview["reason"] = rejection.Reason
			if rejection.SlotID != "" {
				preview["slot_id"] = rejection.SlotID
			}
			if len(rejection.Candidates) > 0 {
				preview["candidates"] = rejection.Candidates
			}
			if len(rejection.Requirements) > 0 {
				preview["requirements"] = rejection.Requirements
			}
		}
		writeJSON(w, 200, preview)
	})
	mux.HandleFunc("GET /v1/agent/runs/{runID}", func(w http.ResponseWriter, r *http.Request) {
		project := r.URL.Query().Get("project")
		if project == "" {
			writeError(w, 400, errors.New("project query parameter is required"))
			return
		}
		if !gate.Allow(w, r, controlplane.RoleReader, project) {
			return
		}
		sourceID := querySourceID(r, activities.SourceID)
		// R1 (kernel-wedge-2026-10-21): the describe/result RPCs ride the
		// temporal RPC deadline — an unresponsive Temporal answers 503
		// "temporal rpc timeout: …" instead of wedging the request forever.
		var response *workflowservice.DescribeWorkflowExecutionResponse
		describeErr, done := temporalRPC(w, r.Context(), func(ctx context.Context) error {
			var rpcErr error
			response, rpcErr = temporalClient.DescribeWorkflowExecution(ctx, workflowIDFor(sourceID, project, r.PathValue("runID")), "")
			return rpcErr
		})
		if done {
			return
		}
		if describeErr != nil {
			writeError(w, 404, describeErr)
			return
		}
		var status string
		if response.WorkflowExecutionInfo != nil {
			status = workflowStatusName(response.WorkflowExecutionInfo.Status)
		}
		reply := map[string]any{"run_id": r.PathValue("runID"), "project": project, "status": status}
		if response.WorkflowExecutionInfo != nil && response.WorkflowExecutionInfo.Status == enums.WORKFLOW_EXECUTION_STATUS_COMPLETED {
			var result agent.RunResult
			getErr, done := temporalRPC(w, r.Context(), func(ctx context.Context) error {
				return temporalClient.GetWorkflow(ctx, workflowIDFor(sourceID, project, r.PathValue("runID")), "").Get(ctx, &result)
			})
			if done {
				return
			}
			if getErr != nil {
				writeError(w, 502, getErr)
				return
			}
			reply["result"] = result
		}
		writeJSON(w, 200, reply)
	})
	mux.HandleFunc("POST /v1/agent/runs/{runID}/approval", func(w http.ResponseWriter, r *http.Request) {
		var approval agent.Approval
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&approval); err != nil {
			writeError(w, 400, err)
			return
		}
		if err := validateApproval(approval); err != nil {
			writeError(w, 422, err)
			return
		}
		// Решения одного запроса сериализуются (§4.4 H-08, parity-контракт):
		// конкурентный двойной submit не прокачивает сигнал workflow дважды.
		defer desktopHitlLock(approval.OperationID)()
		project := r.URL.Query().Get("project")
		if project == "" {
			writeError(w, 400, errors.New("project query parameter is required"))
			return
		}
		if !gate.Allow(w, r, controlplane.RoleOperator, project) {
			return
		}
		sourceID := querySourceID(r, activities.SourceID)
		childRunID, _, _ := strings.Cut(approval.OperationID, "/turn/")
		workflowID := workflowIDFor(sourceID, project, r.PathValue("runID"))
		if childRunID != r.PathValue("runID") && strings.HasPrefix(childRunID, r.PathValue("runID")+"/") {
			// The ask was issued from a delegated child run: every AgentRun
			// workflow (top-level or child) is identified by the full run path.
			workflowID = workflowIDFor(sourceID, project, childRunID)
		}
		// Structured form answer (docs/interactive-HITL.md §7): validate the
		// values against the request's schema and fold the canonical JSON into
		// approval.Response BEFORE the signal — an invalid submission must not
		// resume the run, and the workflow must receive the payload, not an
		// empty string. Tool approvals carry operation ids matching no row —
		// values are then ignored.
		// Строка human_request читается всегда: идемпотентность submit'а (§ ниже)
		// и свёртка значений формы. Tool approvals несут operation id без строки
		// — тогда значения игнорируются, устаревания нет.
		var row workspace.HumanRequest
		{
			var rowErr error
			row, rowErr = ws.GetHumanRequest(r.Context(), approval.OperationID)
			if rowErr != nil && !errors.Is(rowErr, workspace.ErrNotFound) {
				writeError(w, 500, rowErr)
				return
			}
		}
		if row.MatrixConversationID != "" {
			// Для вопроса из треда адресный ответ разрешён только его владельцу.
			principal, ok := controlplane.FromContext(r.Context())
			if !ok || principal.UserID == "" || principal.UserID != row.ResolvedUser {
				writeError(w, 403, errors.New("only the Matrix thread owner may answer this request"))
				return
			}
			if row.Status != workspace.HumanStatusDelivered || row.ProjectID != project || row.RunID != r.PathValue("runID") ||
				(row.MatrixApprovalHash != "" && row.MatrixApprovalHash != approval.ArgumentsHash) {
				writeError(w, 409, errors.New("the Matrix request or approval version is no longer current"))
				return
			}
			approval.ActorID = principal.UserID
			approval.ArgumentsHash = row.MatrixApprovalHash
		}
		if approval.Approved && len(approval.Values) > 0 {
			switch {
			case len(row.Schema) > 0:
				if err := workspace.ValidateFormValues(row.Schema, approval.Values); err != nil {
					writeError(w, 422, err)
					return
				}
				canonical, cerr := workspace.CanonicalFormValues(approval.Values)
				if cerr != nil {
					writeError(w, 422, cerr)
					return
				}
				approval.Response = canonical
			}
		}
		// Идемпотентность и устаревание (docs/web-desktop-parity.md §4.4/§8.4,
		// контракт HL-6..HL-8): повторный submit по закрытому запросу (двойной
		// клик, ответ после reconnect, решение из второго клиента) не отправляет
		// сигнал workflow повторно — типизированный отказ stale_request с текущим
		// состоянием. Сервер — источник истины (§5.4).
		if row.ID != "" {
			if reason, stale := humanRequestStaleReason(row, time.Now()); stale {
				desktopHitlWriteStale(w, row, reason,
					"request is "+row.Status+" — the answer is not applied again")
				return
			}
		}
		// Карточка запроса полномочий (execution.mandate.request): веб-решение
		// применяет мандат-эффект (выдача запрошенного мандата / отказ) до
		// сигнала — тот же контур, что у десктоп-решений (desktop_mandate.go).
		// Без этого ран возобновился бы с мандатом в статусе requested и
		// fail-closed (§2.1) отклонил бы все операции. Сбой эффекта — 4xx/5xx,
		// строка остаётся открытой, сигнал не уходит.
		skipWorkflowSignal := false
		if mandateID, isMandateCard := execPrefNarrowMandateID(row.RunID); isMandateCard && row.ID != "" {
			actor := approval.ActorID
			if principal, ok := controlplane.FromContext(r.Context()); ok && principal.UserID != "" {
				actor = principal.UserID
			}
			outcome, mandateErr := applyExecPrefMandateDecision(r.Context(), ws, mandateID, actor, time.Now().UTC(), approval.Approved, nil)
			if mandateErr != nil {
				if errors.Is(mandateErr, workspace.ErrNotFound) {
					writeError(w, http.StatusNotFound, mandateErr)
				} else {
					writeError(w, http.StatusConflict, mandateErr)
				}
				return
			}
			payload := map[string]any{"decision": map[bool]string{true: "grant_scoped_permission", false: "revoke_permission"}[approval.Approved], "mandate_status": outcome.Status}
			if outcome.GrantedID != "" {
				payload["granted_mandate_id"] = outcome.GrantedID
			}
			if outcome.RevokedID != "" {
				payload["revoked_mandate_id"] = outcome.RevokedID
			}
			if comment := strings.TrimSpace(approval.Reason); comment != "" {
				payload["reason"] = comment
			}
			if approval.Response == "" {
				encoded, _ := json.Marshal(payload)
				approval.Response = string(encoded)
			}
			approval.Values = payload
			// Запрос полномочий из диалога (conversation-ход): ждущего workflow
			// нет — решение доходит закрытием строки (ход ждёт её закрытия),
			// сигнал в несуществующий workflow только вернул бы 409 и оставил
			// карточку открытой.
			if mandate, mErr := ws.GetMandate(r.Context(), mandateID); mErr == nil && strings.HasPrefix(mandate.RunID, conversationRunPrefix) {
				skipWorkflowSignal = true
			}
		}
		// R1 (kernel-wedge-2026-10-21): the approval signal rides the temporal
		// RPC deadline — expiry answers 503 "temporal rpc timeout: …"; every
		// other failure keeps the 409 mapping below. Для запросов полномочий из
		// диалога сигнал пропускается: их ждёт не workflow, а сам ход.
		signalErr := error(nil)
		done := false
		if !skipWorkflowSignal {
			signalErr, done = temporalRPC(w, r.Context(), func(ctx context.Context) error {
				return temporalClient.SignalWorkflow(ctx, workflowID, "", agent.ApprovalSignal, approval)
			})
		}
		if done {
			return
		}
		if signalErr != nil {
			writeError(w, 409, signalErr)
			return
		}
		// Close the human_request row when this approval answers one
		// (docs/org-structure.md §28): answered for ask_human responses,
		// cancelled when the human declined. Tool approvals carry operation
		// ids that match no row — the update is a no-op then.
		if approval.Response != "" || !approval.Approved {
			closeStatus := "answered"
			if !approval.Approved && approval.Response == "" {
				closeStatus = "cancelled"
			}
			actor := approval.ActorID
			if principal, ok := controlplane.FromContext(r.Context()); ok && principal.UserID != "" {
				actor = principal.UserID
			}
			var closeErr error
			response := approval.Response
			if response == "" {
				response = approval.Reason
			}
			if closeStatus == "answered" {
				row, transitioned, cerr := ws.AnswerHumanRequest(r.Context(), approval.OperationID, response, actor)
				closeErr = cerr
				if cerr == nil && transitioned {
					// Terminal transition with a verdict → hitl.verdict.recorded
					// (specs/quality-loop.md §9) through the durable outbox.
					// Only the REAL transition emits: the workflow's close
					// activity races us to the same row and must not journal
					// the verdict a second time.
					emitHitlVerdict(r.Context(), events, row)
				}
			} else {
				closeErr = ws.CancelHumanRequest(r.Context(), approval.OperationID, actor)
			}
			switch {
			case closeErr == nil:
				auditAction := workspace.AuditHumanAnswered
				if closeStatus == "cancelled" {
					auditAction = workspace.AuditHumanCancelled
				}
				_ = ws.RecordAccessAudit(r.Context(), actor, auditAction, "human_request", approval.OperationID, map[string]any{"run_id": r.PathValue("runID")})
			case errors.Is(closeErr, workspace.ErrNotFound):
			// not a human request — plain tool approval
			default:
				log.Warn("close human request on approval", "operation", approval.OperationID, "error", closeErr)
			}
		}
		writeJSON(w, http.StatusAccepted, map[string]bool{"accepted": true})
	})
	mux.HandleFunc("POST /v1/agent/runs/{runID}/cancel", func(w http.ResponseWriter, r *http.Request) {
		project := r.URL.Query().Get("project")
		if project == "" {
			writeError(w, 400, errors.New("project query parameter is required"))
			return
		}
		if !gate.Allow(w, r, controlplane.RoleWriter, project) {
			return
		}
		sourceID := querySourceID(r, activities.SourceID)
		workflowID := workflowIDFor(sourceID, project, r.PathValue("runID"))
		// R1 (kernel-wedge-2026-10-21): the cancel rides the temporal RPC
		// deadline — expiry answers 503 "temporal rpc timeout: …"; every
		// other failure keeps the 409 mapping below.
		cancelErr, done := temporalRPC(w, r.Context(), func(ctx context.Context) error {
			return temporalClient.CancelWorkflow(ctx, workflowID, "")
		})
		if done {
			return
		}
		if cancelErr != nil {
			writeError(w, 409, cancelErr)
			return
		}
		writeJSON(w, 200, map[string]string{"run_id": r.PathValue("runID"), "status": "cancel_requested"})
	})
	// Extraction kickoff for external agents (docs/external-agents.md): any
	// framework that reported its run through the journal's event ingest can
	// request the experience loop — knowledge extraction, projection and hint
	// availability — without running inside the kernel harness. The kickoff
	// verifies the run is terminal and journal-backed, then starts the same
	// detached KnowledgeExtraction workflow native runs use; REJECT_DUPLICATE
	// makes repeat calls idempotent (409 already extracted).
	mux.HandleFunc("POST /v1/agent/runs/{runID}/extract", func(w http.ResponseWriter, r *http.Request) {
		project := r.URL.Query().Get("project")
		if project == "" {
			writeError(w, 400, errors.New("project query parameter is required"))
			return
		}
		if !gate.Allow(w, r, controlplane.RoleWriter, project) {
			return
		}
		runID := r.PathValue("runID")
		var body struct {
			SourceID string `json:"source_id"`
			Model    string `json:"model"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body)
		sourceID := strings.TrimSpace(body.SourceID)
		if sourceID == "" {
			sourceID = querySourceID(r, activities.SourceID)
		}
		// The run must exist in the journal and be terminal: extraction replays
		// finished work, so a live or unknown run is a caller error. The listing
		// is scoped to the project, so a foreign project's run id answers 404.
		terminal := map[string]bool{"run.completed": true, "run.failed": true, "run.cancelled": true}
		lastEventID, terminalSeen := "", false
		runEvents, err := activities.RunEvents(r.Context(), project, runID)
		if err != nil {
			writeError(w, 500, fmt.Errorf("journal listing failed: %w", err))
			return
		}
		for _, event := range runEvents {
			lastEventID = event.EventID
			if terminal[event.Type] {
				terminalSeen = true
			}
		}
		if lastEventID == "" {
			writeError(w, 404, errors.New("run not found in the journal — report its events through POST /v1/observations/events first"))
			return
		}
		if !terminalSeen {
			writeError(w, 409, errors.New("run is not terminal yet — extraction waits for run.completed, run.failed or run.cancelled"))
			return
		}
		actor := "external"
		if principal, ok := controlplane.FromContext(r.Context()); ok && principal.UserID != "" {
			actor = principal.UserID
		}
		input := agent.KnowledgeExtractionInput{
			Run: agent.RunInput{
				RunID: runID, Project: project, SourceID: sourceID, ActorID: actor,
				Model: strings.TrimSpace(body.Model),
				// External runs did not run inside the harness: extraction reads
				// the journal events, everything run-specific stays empty.
			},
			// A fresh deterministic chain: extraction events form their own
			// sequence (the foreign events carry the reporter's own event ids),
			// context.run ties them to the run's timeline.
			Scope: agent.EventScope(sourceID, project, runID) + "-extract",
		}
		options := client.StartWorkflowOptions{ID: agent.ExtractionWorkflowIDPublic(sourceID, project, runID), TaskQueue: taskQueue, WorkflowIDReusePolicy: enums.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE}
		// R1 (kernel-wedge-2026-10-21): the extraction start rides the temporal
		// RPC deadline — expiry answers 503 "temporal rpc timeout: …"; every
		// other failure keeps the existing mapping below (409 already started,
		// 500 otherwise).
		startErr, done := temporalRPC(w, r.Context(), func(ctx context.Context) error {
			var rpcErr error
			_, rpcErr = temporalClient.ExecuteWorkflow(ctx, options, "KnowledgeExtraction", input)
			return rpcErr
		})
		if done {
			return
		}
		if startErr != nil {
			if strings.Contains(startErr.Error(), "already started") || strings.Contains(startErr.Error(), "already exists") {
				writeJSON(w, http.StatusConflict, map[string]any{"error": "extraction already started for this run", "run_id": runID})
				return
			}
			writeError(w, 500, startErr)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"accepted": true, "run_id": runID, "project": project, "detail": "extraction started; knowledge will appear in the journal projection and in hints"})
	})
	// Force stop (POST /terminate): TerminateWorkflow kills the workflow even
	// when a cancel cannot land — the prime case being a workflow task stuck
	// failing its determinism check, which processes no further signals. The
	// workflow's own deferred run.cancelled never fires on terminate, so the
	// endpoint journals the terminal event itself; the UI flips the run to
	// «остановлен» immediately instead of waiting on a zombie.
	mux.HandleFunc("POST /v1/agent/runs/{runID}/terminate", func(w http.ResponseWriter, r *http.Request) {
		project := r.URL.Query().Get("project")
		if project == "" {
			writeError(w, 400, errors.New("project query parameter is required"))
			return
		}
		if !gate.Allow(w, r, controlplane.RoleWriter, project) {
			return
		}
		runID := r.PathValue("runID")
		sourceID := querySourceID(r, activities.SourceID)
		// The task rides into both journal events below: the workflow's own
		// terminal events carry the task context, and a taskless run.cancelled
		// left the run «в работе» on the Sagas tab forever (the saga fold
		// routes by Context.Task).
		taskID := ""
		// Run visibility: terminating someone else's run must read as missing.
		// Row-less children resolve through the journal fallback.
		if run, gErr := ws.GetRun(r.Context(), runID); gErr == nil {
			taskID = run.TaskID
			if !guardRunVisibility(w, r, ws, log, &run, observationURL, runJournalBearer(), runID) {
				return
			}
		} else if !guardRunVisibility(w, r, ws, log, nil, observationURL, runJournalBearer(), runID) {
			return
		}
		workflowID := workflowIDFor(sourceID, project, runID)
		// R1 (kernel-wedge-2026-10-21): the terminate rides the temporal RPC
		// deadline — expiry answers 503 "temporal rpc timeout: …" and never
		// enters the already-gone heal path below; every other failure keeps
		// its existing mapping (409 / heal on "not found").
		terminateErr, done := temporalRPC(w, r.Context(), func(ctx context.Context) error {
			return temporalClient.TerminateWorkflow(ctx, workflowID, "", "terminated by operator")
		})
		if done {
			return
		}
		if terminateErr != nil {
			// A workflow Temporality does not need to terminate is already gone
			// OR already terminal: the common cases being a stand whose Temporal
			// volume was rebuilt while the journal kept older runs, and a run
			// whose workflow actually finished (or was cancelled) while its
			// status row stayed 'running' — terminate answers «already
			// completed» for those. Both heal instead of 409-ing forever:
			// journal the terminal event, settle the workspace status, answer
			// success.
			detail := strings.ToLower(terminateErr.Error())
			healed := strings.Contains(detail, "not found") ||
				strings.Contains(detail, "already completed") ||
				strings.Contains(detail, "already closed") ||
				strings.Contains(detail, "already canceled") ||
				strings.Contains(detail, "already cancelled")
			log.Warn("terminate heal check", "run", runID, "error", terminateErr.Error(), "healed", healed)
			if !healed {
				writeError(w, 409, terminateErr)
				return
			}
			actorGone := requestUserID(r)
			goneEvent := observation.Event{
				Schema:     observation.Schema,
				EventID:    fmt.Sprintf("run-terminate/%s/%d", runID, time.Now().UnixNano()),
				OccurredAt: time.Now().UTC(),
				Source:     observation.Source{ID: sourceID, Integration: "temporality-agent-kernel", Version: "1"},
				Context:    observation.Context{Project: project, Run: runID, Task: taskID, Actor: observation.Actor{ID: actorGone, Type: "human"}},
				Type:       "run.cancelled",
				Data:       map[string]any{"reason": "terminated", "detail": "workflow not found in the orchestrator (already gone)", "actor_id": actorGone},
			}
			if err := events.Enqueue(r.Context(), goneEvent); err != nil {
				writeError(w, 500, err)
				return
			}
			_ = ws.UpdateRunStatus(r.Context(), runID, "cancelled", "", 0, "")
			writeJSON(w, 200, map[string]string{"run_id": runID, "status": "already_gone"})
			return
		}
		actor := requestUserID(r)
		event := observation.Event{
			Schema:     observation.Schema,
			EventID:    fmt.Sprintf("run-terminate/%s/%d", runID, time.Now().UnixNano()),
			OccurredAt: time.Now().UTC(),
			Source:     observation.Source{ID: sourceID, Integration: "temporality-agent-kernel", Version: "1"},
			Context:    observation.Context{Project: project, Run: runID, Task: taskID, Actor: observation.Actor{ID: actor, Type: "human"}},
			Type:       "run.cancelled",
			Data:       map[string]any{"reason": "terminated", "actor_id": actor},
		}
		if err := events.Enqueue(r.Context(), event); err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]string{"run_id": runID, "status": "terminated"})
	})
	// Nudge (cancel a stuck model call and retry the turn): workflow identity
	// resolves from the journal, a gone workflow heals like /terminate and
	// other signal failures answer structurally — see nudge.go.
	registerNudgeRoute(mux, nudgeDeps{gate: gate, store: ws, journal: events, signaler: temporalClient, log: log})

	// Live console routes wiring (v2-consolidated.md §6): the registry is
	// created next to the activity worker (above), the HTTP handlers read
	// the same process memory. ?project= drives auth like /v1/agent/runs.
	registerConsoleRoutes(mux, consoleDeps{console: activities.Console, gate: gate, audit: ws.RecordAccessAudit})

	// Browser handoff live surface (docs/interactive-HITL.md §9): the human's
	// window into the agent's tab while a browser_help question is open —
	// live screenshot polling plus CDP input forwarding, gated on an active
	// help window + operator role + project scope.
	registerBrowserLiveRoutes(mux, browserLiveDeps{activities: activities, gate: gate})

	mux.HandleFunc("POST /v1/agent/runs/{runID}/note", func(w http.ResponseWriter, r *http.Request) {
		var note agent.UserNote
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&note); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, 400, err)
			return
		}
		if strings.TrimSpace(note.Text) == "" {
			writeError(w, 400, errors.New("text is required"))
			return
		}
		if note.ActorID == "" {
			if principal, ok := controlplane.FromContext(r.Context()); ok && principal.UserID != "" {
				note.ActorID = principal.UserID
			}
		}
		project := r.URL.Query().Get("project")
		if project == "" {
			writeError(w, 400, errors.New("project query parameter is required"))
			return
		}
		if !gate.Allow(w, r, controlplane.RoleWriter, project) {
			return
		}
		sourceID := querySourceID(r, activities.SourceID)
		workflowID := workflowIDFor(sourceID, project, r.PathValue("runID"))
		// The workflow drains the note at the nearest turn boundary and appends
		// it to the conversation; signaling a terminal run fails here with 409,
		// which the client turns into a fresh-run fallback. R1
		// (kernel-wedge-2026-10-21): the signal rides the temporal RPC
		// deadline — expiry answers 503 "temporal rpc timeout: …".
		signalErr, done := temporalRPC(w, r.Context(), func(ctx context.Context) error {
			return temporalClient.SignalWorkflow(ctx, workflowID, "", agent.UserNoteSignal, note)
		})
		if done {
			return
		}
		if signalErr != nil {
			writeError(w, 409, signalErr)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]bool{"accepted": true})
	})
	mux.HandleFunc("GET /v1/agent/outbox", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleOperator) {
			return
		}
		stats, err := events.Stats(r.Context())
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"pending": stats.Pending, "oldest_pending_age_seconds": int64(stats.OldestPendingAge.Seconds()), "delivered": stats.Delivered, "last_error": stats.FailedAttemptsLast})
	})
	// Memory budget gate state (docs/org-structure.md §24): the HOST-wide
	// ledger behind the memory_budget queue reason. The quota panel shows it
	// next to the unit quotas — a run queued on the host budget while the unit
	// quota reads ∞MB otherwise looks like phantom queueing.
	mux.HandleFunc("GET /v1/agent/gate", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		usedMB, budgetMB, admitted, maxRuns, holders, queued := agent.GateStats()
		factor, floorMB, every := agent.GateReconcileStats()
		writeJSON(w, 200, map[string]any{
			"used_mb": usedMB, "budget_mb": budgetMB,
			"admitted": admitted, "max_runs": maxRuns,
			"holders": holders, "queued": queued,
			"charge_factor": factor, "charge_floor_mb": floorMB, "reconcile_seconds": int64(every.Seconds()),
		})
	})
	mux.HandleFunc("GET /v1/agent/quotas", func(w http.ResponseWriter, r *http.Request) {
		project := r.URL.Query().Get("project")
		if project == "" {
			writeError(w, 400, errors.New("project query parameter is required"))
			return
		}
		if !gate.Allow(w, r, controlplane.RoleReader, project) {
			return
		}
		verdict, err := quotas.Usage(r.Context(), project)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"project": project, "used": verdict.Used, "limit": verdict.Limit, "reset_at": verdict.ResetAt})
	})
	RegisterModelPriceRoutes(mux, gate, ws, modelPriceSeed, costPrices)
	mux.HandleFunc("GET /v1/agent/cost/run", func(w http.ResponseWriter, r *http.Request) {
		project := r.URL.Query().Get("project")
		if !gate.Allow(w, r, controlplane.RoleReader, project) {
			return
		}
		costAPI.RunCostHandler(w, r)
	})
	mux.HandleFunc("GET /v1/agent/cost/project", func(w http.ResponseWriter, r *http.Request) {
		project := r.URL.Query().Get("project")
		if !gate.Allow(w, r, controlplane.RoleReader, project) {
			return
		}
		costAPI.ProjectCostHandler(w, r)
	})
	mux.HandleFunc("GET /v1/agent/cost/versions", func(w http.ResponseWriter, r *http.Request) {
		project := r.URL.Query().Get("project")
		if !gate.Allow(w, r, controlplane.RoleReader, project) {
			return
		}
		costAPI.VersionEffortHandler(w, r)
	})
	mux.HandleFunc("GET /v1/agent/cost/task", func(w http.ResponseWriter, r *http.Request) {
		project := r.URL.Query().Get("project")
		if !gate.Allow(w, r, controlplane.RoleReader, project) {
			return
		}
		costAPI.TaskCostHandler(w, r)
	})
	mux.HandleFunc("GET /v1/agent/cost/project-budget", func(w http.ResponseWriter, r *http.Request) {
		project := r.URL.Query().Get("project")
		if !gate.Allow(w, r, controlplane.RoleReader, project) {
			return
		}
		costAPI.ProjectBudgetHandler(w, r)
	})
	// Projects overview (docs/system-dashboard.md §3.2): server-side window
	// aggregation per project. The gate only checks the reader role — project
	// visibility is resolved the same way as GET /v1/workspace/projects and
	// applied to the aggregated rows, so a scoped reader sees their own slice.
	mux.HandleFunc("GET /v1/agent/cost/projects-overview", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		visible, err := overviewVisibleProjects(r, ws)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		costAPI.ProjectsOverviewHandlerWithVisible(w, r, visible)
	})
	// Team run rollup (docs/agent-teams.md §10): the whole child-run tree of
	// one team program run — tokens, cost, durations, approvals, rework.
	mux.HandleFunc("GET /v1/agent/cost/team-run", func(w http.ResponseWriter, r *http.Request) {
		project := r.URL.Query().Get("project")
		if !gate.Allow(w, r, controlplane.RoleReader, project) {
			return
		}
		costAPI.TeamRunCostHandler(w, r)
	})
	// Usage aggregates (docs/usage-report.md): tokens, cost and human
	// attention in one fold, cut by org unit, employee, project, saga, model
	// or provider — the same numbers the agents' usage_report tool reads.
	mux.HandleFunc("GET /v1/agent/usage", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader, r.URL.Query().Get("project")) {
			return
		}
		costAPI.UsageReportHandler(w, r)
	})
	// The published monthly reports (usage.monthly_report journal events).
	registerMonthlyUsageReports(mux, gate, observationURL)
	liveness := &temporalLiveness{client: temporalClient}
	// Orphaned-run sweep (docs/builtin-skills.md §3, run-lifecycle resilience):
	// a stack rebuild while runs are in flight can leave workspace_run rows
	// "started" forever when the Temporal state did not survive. Async — the
	// sweep never blocks request wiring; failures are logged, not fatal.
	// Periodic, not startup-only: a workflow terminated out-of-band (raw
	// Temporal terminate, a wedged kernel, an operator tool that never
	// journals) leaves the journal without a terminal event, and every
	// consumer — the runs list, the chat stream, the dashboards — keeps the
	// run "live" with a phantom ticking model call until the next kernel
	// restart. A short cycle bounds that window to minutes (the incident:
	// delegate/01 at omni, turn 99 «waiting for first token» for hours after
	// the workflow was terminated).
	go runOrphanSweepLoop(ctx, ws, liveness, observationURL, activities.SourceID, log)
	mux.HandleFunc("GET /v1/agent/operations", func(w http.ResponseWriter, r *http.Request) {
		project := r.URL.Query().Get("project")
		// Empty project = global listing constrained to the principal's visible
		// projects (docs/activity-scoping.md §5) — no more 403 "set a project
		// filter" for scoped tokens.
		principal, allowed := gate.AllowQuery(w, r, controlplane.RoleReader, project)
		if !allowed {
			return
		}
		operations, err := activities.UncertainOperations(r.Context(), project, liveness)
		if err != nil {
			// The listing pages through the journal; its failures used to vanish
			// into a bare 500 with no server-side trace. Log the cause so the next
			// occurrence is diagnosable from docker logs without guessing.
			log.Warn("list uncertain operations", "project", project, "error", err)
			writeError(w, 500, err)
			return
		}
		if project == "" {
			if visible, all := principal.AllowedProjects(); !all {
				filtered := make([]agent.UncertainOperation, 0, len(operations))
				for _, operation := range operations {
					if slices.Contains(visible, operation.Project) {
						filtered = append(filtered, operation)
					}
				}
				operations = filtered
			}
		}
		writeJSON(w, 200, map[string]any{"operations": operations, "count": len(operations)})
	})
	mux.HandleFunc("POST /v1/agent/operations/reconcile", func(w http.ResponseWriter, r *http.Request) {
		var request agent.ReconcileRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&request); err != nil {
			writeError(w, 400, err)
			return
		}
		if !gate.Allow(w, r, controlplane.RoleOperator, request.Project) {
			return
		}
		event, err := activities.RecordReconciliation(r.Context(), request)
		if err != nil {
			writeError(w, 422, err)
			return
		}
		writeJSON(w, 201, map[string]any{"event_id": event.EventID, "operation_id": request.OperationID, "effect": request.Effect, "recorded": true})
	})
	// visibleUnits returns the org chain a principal sees resources in; nil
	// means unfiltered — admins, service tokens and users not yet assigned to
	// an org unit (docs/org-structure.md §4 gradual migration).
	visibleUnits := func(r *http.Request) []string {
		principal, ok := controlplane.FromContext(r.Context())
		if !ok || principal.Role >= controlplane.RoleAdmin {
			return nil
		}
		return principal.VisibleUnits
	}
	registerEntityEnabledRoutes(mux, gate, ws, visibleUnits)
	registerRunSearchRoutes(mux, gate, ws, observationURL, visibleUnits)

	// wizardModelClient serves the description→draft wizards (agent, skill,
	// team) with qualityModelClient — the shared background-quality chain (env
	// gateway → judge → first chat-capable provider model). On failure it
	// writes the 502 response itself and returns nil.
	wizardModelClient := func(w http.ResponseWriter, r *http.Request) *llm.Client {
		client, err := qualityModelClient(r.Context())
		if err != nil {
			writeError(w, 502, err)
			return nil
		}
		return client
	}

	// Org structure CRUD (docs/org-structure.md §5). The tree itself is
	// admin-only to mutate: moving nodes reshapes visibility for everyone.
	mux.HandleFunc("GET /v1/org/units", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		units, err := ws.ListOrgUnits(r.Context())
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"units": units})
	})
	mux.HandleFunc("POST /v1/org/units", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		var req workspace.CreateOrgUnitRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		if strings.TrimSpace(req.Name) == "" {
			writeError(w, 422, errors.New("name is required"))
			return
		}
		if req.Kind == "" {
			req.Kind = workspace.OrgKindDepartment
		}
		if req.ID == "" {
			req.ID = slugify(req.Name)
		}
		headID := derefString(req.HeadUserID)
		if headID != "" {
			if head, err := ws.GetUser(r.Context(), headID); err != nil || !head.Active {
				writeError(w, 422, fmt.Errorf("head_user_id %q is not an active user", headID))
				return
			}
		}
		unit := &workspace.OrgUnit{ID: req.ID, ParentID: req.ParentID, Kind: req.Kind, Name: req.Name, HeadUserID: headID}
		if err := ws.CreateOrgUnit(r.Context(), unit); err != nil {
			writeError(w, 409, err)
			return
		}
		if err := ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditOrgUnitCreated, "org_unit", unit.ID, map[string]any{"name": unit.Name, "parent_id": unit.ParentID, "head_user_id": unit.HeadUserID}); err != nil {
			log.Warn("audit org unit create", "error", err)
		}
		refreshUserTokens()
		writeJSON(w, 201, unit)
	})
	mux.HandleFunc("PUT /v1/org/units/{unitID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		var req workspace.CreateOrgUnitRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		if strings.TrimSpace(req.Name) == "" {
			writeError(w, 422, errors.New("name is required"))
			return
		}
		if req.Kind == "" {
			req.Kind = workspace.OrgKindDepartment
		}
		current, err := ws.GetOrgUnit(r.Context(), r.PathValue("unitID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		// Absent head_user_id keeps the current head (move-only or rename-only
		// requests); an explicit value — including "" — sets or clears it.
		headID := current.HeadUserID
		if req.HeadUserID != nil {
			headID = derefString(req.HeadUserID)
		}
		if headID != "" {
			if head, gErr := ws.GetUser(r.Context(), headID); gErr != nil || !head.Active {
				writeError(w, 422, fmt.Errorf("head_user_id %q is not an active user", headID))
				return
			}
		}
		unit := workspace.OrgUnit{ID: current.ID, Kind: req.Kind, Name: req.Name, HeadUserID: headID}
		if err := ws.UpdateOrgUnit(r.Context(), unit); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if err := ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditOrgUnitUpdated, "org_unit", unit.ID, map[string]any{"name": unit.Name, "kind": unit.Kind, "head_user_id": unit.HeadUserID}); err != nil {
			log.Warn("audit org unit update", "error", err)
		}
		// Optional re-parenting: parent_id present and different triggers a move.
		if req.ParentID != "" {
			if current.ParentID != req.ParentID {
				if err := ws.MoveOrgUnit(r.Context(), unit.ID, req.ParentID); err != nil {
					if errors.Is(err, workspace.ErrCycle) {
						writeError(w, 409, err)
						return
					}
					writeError(w, 500, err)
					return
				}
				if err := ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditOrgUnitMoved, "org_unit", unit.ID, map[string]any{"parent_id": req.ParentID}); err != nil {
					log.Warn("audit org unit move", "error", err)
				}
			}
		}
		updated, err := ws.GetOrgUnit(r.Context(), unit.ID)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		refreshUserTokens()
		writeJSON(w, 200, updated)
	})
	mux.HandleFunc("DELETE /v1/org/units/{unitID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		if err := ws.DeleteOrgUnit(r.Context(), r.PathValue("unitID")); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			if errors.Is(err, workspace.ErrUnitNotEmpty) {
				writeError(w, 409, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if err := ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditOrgUnitDeleted, "org_unit", r.PathValue("unitID"), nil); err != nil {
			log.Warn("audit org unit delete", "error", err)
		}
		refreshUserTokens()
		writeJSON(w, 200, map[string]bool{"deleted": true})
	})
	mux.HandleFunc("GET /v1/org/units/{unitID}/resources", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		resources, err := ws.ListUnitResources(r.Context(), r.PathValue("unitID"))
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, resources)
	})
	// Effective policy at a unit (docs/org-structure.md §24): installation-wide
	// rows plus everything inherited from the unit's ancestors, merged
	// restrictively. The response carries the contributing rows so the UI can
	// show where each restriction comes from.
	mux.HandleFunc("GET /v1/org/units/{unitID}/effective-policy", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		effective, sources, err := ws.EffectivePolicy(r.Context(), r.PathValue("unitID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		// The filesystem dimension resolves LAYERED (docs/filesystem-policy.md
		// §3.4) — the flat merged row cannot express the intersection, so the
		// response carries it separately alongside the contributing rows.
		writeJSON(w, 200, map[string]any{"policy": effective, "sources": sources, "filesystem": workspace.MergeFilesystem(sources)})
	})
	// Org unit role grants (docs/org-structure.md §13): a grant upgrades the
	// grantee's effective role on the unit and its whole subtree. Mutations are
	// admin-only and land in the access audit log.
	mux.HandleFunc("GET /v1/org/units/{unitID}/roles", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		roles, err := ws.ListOrgUnitRoles(r.Context(), r.PathValue("unitID"))
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"roles": roles})
	})
	mux.HandleFunc("PUT /v1/org/units/{unitID}/roles/{userID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		var req struct {
			Role string `json:"role"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		role, err := controlplane.ParseRole(req.Role)
		if err != nil || role == controlplane.RoleNone {
			writeError(w, 422, errors.New("role must be one of reader, writer, operator, admin"))
			return
		}
		actor := requestUserID(r)
		unitID, userID := r.PathValue("unitID"), r.PathValue("userID")
		if err := ws.SetOrgUnitRole(r.Context(), unitID, userID, role.String(), actor); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if err := ws.RecordAccessAudit(r.Context(), actor, workspace.AuditRoleGranted, "org_unit", unitID, map[string]any{"user_id": userID, "role": role.String()}); err != nil {
			log.Warn("audit role grant", "error", err)
		}
		refreshUserTokens()
		writeJSON(w, 200, map[string]string{"user_id": userID, "org_unit_id": unitID, "role": role.String()})
	})
	mux.HandleFunc("DELETE /v1/org/units/{unitID}/roles/{userID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		unitID, userID := r.PathValue("unitID"), r.PathValue("userID")
		if err := ws.RemoveOrgUnitRole(r.Context(), unitID, userID); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		actor := requestUserID(r)
		if err := ws.RecordAccessAudit(r.Context(), actor, workspace.AuditRoleRevoked, "org_unit", unitID, map[string]any{"user_id": userID}); err != nil {
			log.Warn("audit role revoke", "error", err)
		}
		refreshUserTokens()
		writeJSON(w, 200, map[string]bool{"removed": true})
	})
	mux.HandleFunc("PUT /v1/org/resources/{kind}/{resourceID}/binding", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		var req struct {
			OrgUnitID string `json:"org_unit_id"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		if err := ws.SetResourceOrgUnit(r.Context(), r.PathValue("kind"), r.PathValue("resourceID"), req.OrgUnitID); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 400, err)
			return
		}
		action := workspace.AuditResourceBound
		if req.OrgUnitID == "" {
			action = workspace.AuditResourceUnbound
		}
		if err := ws.RecordAccessAudit(r.Context(), requestUserID(r), action, "resource", r.PathValue("resourceID"), map[string]any{"kind": r.PathValue("kind"), "org_unit_id": req.OrgUnitID}); err != nil {
			log.Warn("audit resource binding", "error", err)
		}
		writeJSON(w, 200, map[string]string{"kind": r.PathValue("kind"), "resource_id": r.PathValue("resourceID"), "org_unit_id": req.OrgUnitID})
	})
	mux.HandleFunc("DELETE /v1/org/resources/{kind}/{resourceID}/binding", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		if err := ws.SetResourceOrgUnit(r.Context(), r.PathValue("kind"), r.PathValue("resourceID"), ""); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 400, err)
			return
		}
		if err := ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditResourceUnbound, "resource", r.PathValue("resourceID"), map[string]any{"kind": r.PathValue("kind")}); err != nil {
			log.Warn("audit resource unbinding", "error", err)
		}
		writeJSON(w, 200, map[string]bool{"unbound": true})
	})
	// Access audit (docs/org-structure.md §36): the recent access-change
	// journal, admins only.
	mux.HandleFunc("GET /v1/org/audit", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		events, err := ws.ListAccessAudit(r.Context(), limit)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"events": events})
	})

	// First-run onboarding (docs/ROADMAP.md — bootstrap): status tells the UI
	// what is still missing before the installation is usable, the build
	// endpoint lets the wizard produce the sandbox image without a shell.
	mux.HandleFunc("GET /v1/setup/status", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		projects, err := ws.ListProjects(r.Context())
		if err != nil {
			writeError(w, 500, err)
			return
		}
		providers, err := ws.ListProviders(r.Context())
		if err != nil {
			writeError(w, 500, err)
			return
		}
		sandboxStatus := map[string]any{"configured": false, "image": "", "available": false}
		if swappable := activities.SandboxSwappable(); swappable != nil {
			if image := swappable.Image(); image != "" {
				sandboxStatus["configured"] = true
				sandboxStatus["image"] = image
				sandboxStatus["available"] = sandbox.ImageAvailable(r.Context(), env("KERNEL_DOCKER_BINARY", "docker"), image)
			}
		}
		// A digest pinned via KERNEL_SANDBOX_IMAGE is an operator decision the
		// build endpoint refuses to override — the wizard needs to know that
		// up front, so the sandbox step renders "skip" instead of a button
		// that can only ever answer 409.
		sandboxStatus["pinned_by_env"] = strings.TrimSpace(os.Getenv("KERNEL_SANDBOX_IMAGE")) != ""
		// Sysbox infrastructure verdict from the boot probe (docs/sysbox-
		// sandbox.md §10): "available" or "unavailable: <причина>" — the wizard
		// and the dashboard can warn before an operator picks runtime_mode
		// "sysbox" on a host that cannot serve it.
		sandboxStatus["sysbox_runtime"] = sysboxRuntime
		writeJSON(w, 200, map[string]any{
			"needs_setup":           !hasUserProjects(projects),
			"auth_enabled":          gate.Enabled(),
			"master_key_configured": secretMasterKey != nil,
			"sandbox":               sandboxStatus,
			"model_configured":      len(providers) > 0 || strings.TrimSpace(os.Getenv("TEMPORALITY_MODEL_API_KEY")) != "",
		})
	})

	// Tool readiness (docs/onboarding-readiness): every background feature
	// that silently degrades when a piece of configuration is missing — which
	// tools stop working, and what to toggle. The dashboard renders this as a
	// checklist; tool errors name the same keys.
	mux.HandleFunc("GET /v1/setup/readiness", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		judgeCfg, jErr := ws.JudgeConfig(r.Context())
		judgeOK := jErr == nil && judgeCfg.Configured
		defaultModelEnv := strings.TrimSpace(os.Getenv("TEMPORALITY_MODEL_BASE_URL")) != "" && strings.TrimSpace(os.Getenv("TEMPORALITY_MODEL_ID")) != ""
		// Channels are a user choice, not a requirement: an install may have
		// none, or add one later. The check stays informational — it only
		// flags anything when NO channel is configured, and marks itself
		// optional so the dashboard does not paint it as a misconfiguration.
		// default_model: only runs started WITHOUT an explicit model depend on
		// it. Background features (skill builder, extraction) ride the judge
		// when the default is absent, so a configured judge downgrades this
		// entry to informational.
		defaultModelEntry := map[string]any{
			"key":        "default_model",
			"configured": defaultModelEnv || judgeOK,
			"used_by":    []string{"runs started without an explicit model"},
		}
		if defaultModelEnv {
			defaultModelEntry["detail"] = "the env default serves runs that do not name a model"
		} else if judgeOK {
			defaultModelEntry["detail"] = "unset — the judge model covers background features; runs pick their model from workspace providers"
		} else {
			defaultModelEntry["fix"] = "Set TEMPORALITY_MODEL_BASE_URL and TEMPORALITY_MODEL_ID in .env, or pick a judge model in Agents → Quality settings"
		}
		// Every check carries a machine-readable action so the readiness banner
		// can offer a repair button instead of sending the operator to hunt
		// through settings (docs/onboarding-readiness). The field is optional —
		// a client without the button keeps showing the fix text.
		defaultModelEntry["action"] = map[string]any{"type": "navigate", "path": "/supervisor-model"}
		matrixOK := false
		anyChannelConfigured := false
		for _, channelType := range []string{"matrix", "telegram", "slack"} {
			if driver := agent.ChannelDriverByTypePublic(channelType); driver != nil {
				if channelSettings, cErr := activities.ChannelSettings(r.Context()); cErr == nil {
					if driver.IsConfigured(channelSettings.Channels[channelType]) {
						if channelType == "matrix" {
							matrixOK = true
						}
						anyChannelConfigured = true
					}
				}
			}
		}
		embedStatus := activities.EmbeddingsStatus()
		// Sandbox readiness answers the question the operator actually asks:
		// "can my agents run commands?" — and the answer is not the ephemeral
		// onboarding default. An agent starts in ITS OWN assigned sandbox, so
		// run_command is available when EITHER the installation-default image
		// exists OR at least one enabled sandbox profile is built (its agents
		// can execute; a skipped onboarding build must not paint the whole
		// installation red — the trap this check used to fall into). The
		// verdict itself is a pure function — unit-tested in readiness_test.go.
		defaultImageOK := false
		if swappable := activities.SandboxSwappable(); swappable != nil && swappable.Image() != "" {
			defaultImageOK = sandbox.ImageAvailable(r.Context(), env("KERNEL_DOCKER_BINARY", "docker"), swappable.Image())
		}
		builtProfiles := 0
		if profiles, pErr := ws.ListSandboxProfiles(r.Context()); pErr == nil {
			for _, profile := range profiles {
				if profile.Enabled && profile.Image != "" {
					builtProfiles++
				}
			}
		}
		sandboxOK, sandboxFix, sandboxDetail := sandboxReadinessVerdict(defaultImageOK, builtProfiles)
		// Channels: optional by nature. Always 'configured'; the detail line
		// appears only when nothing is set, phrased as availability, not error.
		channelsConfigured := matrixOK || anyChannelConfigured
		channelsEntry := map[string]any{
			"key":        "channels",
			"configured": true,
			"optional":   true,
			"used_by":    []string{"intake from messengers", "ask_human and send_file delivery to messengers"},
		}
		if !channelsConfigured {
			channelsEntry["detail"] = "no chat transport configured — agents reach you only in the web inbox; add one under Channels when needed"
		}
		checks := []map[string]any{
			defaultModelEntry,
			{"key": "judge_model", "configured": judgeOK, "used_by": []string{"skill_propose (fallback)", "knowledge contradiction triage (B1)", "knowledge hygiene (B4)", "area normalization"},
				"fix":    "Agents → Quality settings → pick a judge model",
				"action": map[string]any{"type": "navigate", "path": "/supervisor-model"}},
			{"key": "embeddings", "configured": embedStatus.Ready, "used_by": []string{"semantic hints", "knowledge conflict prediction (C5)", "semantic knowledge search"},
				"fix": "Press «Retry load» in this banner — a failed load also retries automatically with a growing backoff; check detail for the real cause; verify KERNEL_EMBEDDINGS_MODEL, network access to huggingface.co and writability of the cache dir (REMBED_CACHE, default /var/cache/rembed in the container, the OS user cache elsewhere)", "detail": embedStatus.Error,
				"action": map[string]any{"type": "retry_embeddings"}},
			{"key": "sandbox_image", "configured": sandboxOK, "used_by": []string{"run_command", "write_file", "read_file", "web_fetch (page rendering)"},
				"fix":    sandboxFix,
				"detail": sandboxDetail,
				"action": map[string]any{"type": "build_sandbox"}},
			{"key": "journal_auth", "configured": strings.TrimSpace(os.Getenv("TEMPORALITY_API_TOKEN")) != "" || !gate.Enabled(), "used_by": []string{"operations panel", "knowledge extraction", "saga tools"},
				"fix": "Fresh installs auto-provision the service principal; set TEMPORALITY_API_TOKEN only for a custom journal", "detail": "the kernel re-resolves the token every minute",
				"action": map[string]any{"type": "recheck"}},
			channelsEntry,
		}
		writeJSON(w, 200, map[string]any{"checks": checks})
	})
	mux.HandleFunc("POST /v1/setup/sandbox/build", func(w http.ResponseWriter, r *http.Request) {
		// Building a sandbox image changes what model-authored commands may
		// execute — an operator-level decision even on a fresh install.
		if !gate.Allow(w, r, controlplane.RoleOperator) {
			return
		}
		if strings.TrimSpace(os.Getenv("KERNEL_SANDBOX_IMAGE")) != "" {
			writeError(w, 409, errors.New("KERNEL_SANDBOX_IMAGE is pinned in the environment; rebuild through sandbox/build.sh to change it"))
			return
		}
		swappable := activities.SandboxSwappable()
		if swappable == nil {
			writeError(w, 500, errors.New("sandbox runner is not swappable"))
			return
		}
		// One build at a time; the build OUTLIVES the request (clients time out
		// in seconds, a cold base-image pull runs minutes — WithoutCancel keeps
		// it alive and the status endpoint carries the progress). The runner
		// swap and the settings pin happen inside the goroutine: the next
		// status poll / re-check flips to ready.
		if !sandbox.TryBeginBuild() {
			writeError(w, 409, errors.New("a sandbox image build is already running"))
			return
		}
		buildCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 15*time.Minute)
		go func() {
			defer cancel()
			var buildErr error
			var ref string
			defer func() { sandbox.FinishBuild(ref, buildErr) }()
			ref, buildErr = sandbox.BuildEmbedded(buildCtx, env("KERNEL_DOCKER_BINARY", "docker"))
			if buildErr != nil {
				log.Error("sandbox image build failed", "error", buildErr)
				return
			}
			root := strings.TrimSpace(os.Getenv("KERNEL_SANDBOX_ROOT"))
			if root == "" {
				root = ".sandbox"
			}
			runner, runnerErr := sandbox.New(ref, root)
			if runnerErr != nil {
				ref, buildErr = "", runnerErr
				log.Error("sandbox runner construction failed", "error", runnerErr)
				return
			}
			bgCtx := context.WithoutCancel(r.Context())
			if err := ws.SetSetting(bgCtx, "sandbox_image", ref); err != nil {
				ref, buildErr = "", err
				log.Error("sandbox image pin failed", "error", err)
				return
			}
			swappable.Swap(runner)
			log.Info("sandbox image built and pinned through onboarding", "image", ref, "root", runner.Root)
		}()
		writeJSON(w, 202, map[string]any{"started": true})
	})

	// Live progress of the running (or last) sandbox build — the onboarding
	// and the sandbox page poll this to render a progress bar with the build
	// log tail instead of a silent spinner.
	mux.HandleFunc("GET /v1/setup/sandbox/build/status", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		writeJSON(w, 200, sandbox.BuildProgressSnapshot())
	})

	// Manual embeddings retry (docs/onboarding-readiness): the readiness
	// banner's «Retry load» button. The automatic backoff keeps running
	// regardless — this only skips the wait, so an operator who just fixed
	// the network or the cache dir sees the result immediately. Harmless and
	// idempotent: a ready model or an in-flight attempt answers 202 with the
	// current status and starts nothing new.
	mux.HandleFunc("POST /v1/setup/embeddings/retry", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleOperator) {
			return
		}
		activities.StartEmbeddingPreload()
		writeJSON(w, 202, map[string]any{"started": true, "status": activities.EmbeddingsStatus()})
	})

	// Workspace CRUD endpoints
	mux.HandleFunc("GET /v1/workspace/projects", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		// Get user from token for project filtering
		var userID string
		var isAdmin bool
		units := visibleUnits(r)
		if principal, ok := controlplane.FromContext(r.Context()); ok {
			isAdmin = principal.Role >= controlplane.RoleAdmin
			// Try to find user by token to get their ID
			token, _ := controlplane.BearerToken(r)
			if token != "" {
				if user, err := ws.GetUserByToken(r.Context(), token); err == nil {
					userID = user.ID
				}
			}
		}
		projects, err := ws.ListProjectsForUser(r.Context(), userID, isAdmin, units)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"projects": projects})
	})
	mux.HandleFunc("POST /v1/workspace/projects", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req workspace.CreateProjectRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		if strings.TrimSpace(req.Name) == "" {
			writeError(w, 422, errors.New("name is required"))
			return
		}
		if req.ID == "" {
			req.ID = slugify(req.Name)
		}
		project := &workspace.Project{ID: req.ID, Name: req.Name, Description: req.Description, DefaultAgentID: req.DefaultAgentID, DefaultModel: req.DefaultModel, OrgUnitIDs: req.OrgUnits, IntakeEnabled: req.IntakeEnabled != nil && *req.IntakeEnabled}
		if err := ws.CreateProject(r.Context(), project); err != nil {
			writeError(w, 409, err)
			return
		}
		if len(req.OrgUnits) > 0 {
			if err := ws.SetProjectOrgUnits(r.Context(), project.ID, req.OrgUnits); err != nil {
				writeError(w, 400, err)
				return
			}
			// New org links change who sees the project — refresh token scopes.
			refreshUserTokens()
		}
		writeJSON(w, 201, project)
	})
	// P1 name-check (docs/entity-model.md §9): lets clients warn before a
	// create reuses an existing name across kinds. Literal route — the Go 1.22
	// mux prefers it over the {projectID} wildcard registered below.
	mux.HandleFunc("GET /v1/workspace/projects/name-check", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		name := strings.TrimSpace(r.URL.Query().Get("name"))
		if name == "" {
			writeError(w, 422, errors.New("name query parameter is required"))
			return
		}
		var conflict any
		if p, err := ws.FindProjectByName(r.Context(), name); err == nil {
			conflict = map[string]string{"id": p.ID, "kind": p.Kind, "name": p.Name}
		} else if !errors.Is(err, workspace.ErrNotFound) {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"name": name, "conflict": conflict})
	})
	mux.HandleFunc("GET /v1/workspace/projects/{projectID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		project, err := ws.GetProject(r.Context(), r.PathValue("projectID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, project)
	})
	mux.HandleFunc("PUT /v1/workspace/projects/{projectID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req workspace.CreateProjectRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		project := workspace.Project{ID: r.PathValue("projectID"), Name: req.Name, Description: req.Description, DefaultAgentID: req.DefaultAgentID, DefaultModel: req.DefaultModel}
		// Intake opt-in changes only when the payload carries it; otherwise the
		// stored flag survives (the store's UPDATE always writes the struct
		// field, so pre-read the current value first).
		if req.IntakeEnabled != nil {
			project.IntakeEnabled = *req.IntakeEnabled
		} else if current, gErr := ws.GetProject(r.Context(), project.ID); gErr == nil {
			project.IntakeEnabled = current.IntakeEnabled
		}
		if err := ws.UpdateProject(r.Context(), project); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		// Org links follow the payload when present; an absent field keeps the
		// current bindings so plain name/description edits never reset scope.
		if req.OrgUnits != nil {
			if err := ws.SetProjectOrgUnits(r.Context(), project.ID, req.OrgUnits); err != nil {
				writeError(w, 400, err)
				return
			}
			project.OrgUnitIDs = req.OrgUnits
			// Re-linked units change who sees the project — refresh token scopes.
			refreshUserTokens()
		}
		writeJSON(w, 200, project)
	})
	mux.HandleFunc("DELETE /v1/workspace/projects/{projectID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleOperator) {
			return
		}
		if err := ws.DeleteProject(r.Context(), r.PathValue("projectID")); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		// The deleted project leaves token scopes — refresh.
		refreshUserTokens()
		writeJSON(w, 200, map[string]bool{"deleted": true})
	})
	// Explicit project membership (docs/org-structure.md §16): a member sees
	// the project even outside its org units. Mutations land in the access
	// audit log.
	mux.HandleFunc("GET /v1/workspace/projects/{projectID}/members", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		members, err := ws.ListProjectMembers(r.Context(), r.PathValue("projectID"))
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"members": members})
	})
	mux.HandleFunc("POST /v1/workspace/projects/{projectID}/members", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req struct {
			UserID string `json:"user_id"`
			Role   string `json:"role"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		if strings.TrimSpace(req.UserID) == "" {
			writeError(w, 422, errors.New("user_id is required"))
			return
		}
		if req.Role == "" {
			req.Role = "writer"
		}
		if _, err := controlplane.ParseRole(req.Role); err != nil {
			writeError(w, 422, err)
			return
		}
		actor := requestUserID(r)
		if err := ws.AddProjectMember(r.Context(), r.PathValue("projectID"), req.UserID, req.Role, actor); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if err := ws.RecordAccessAudit(r.Context(), actor, workspace.AuditProjectMemberAdded, "project", r.PathValue("projectID"), map[string]any{"user_id": req.UserID, "role": req.Role}); err != nil {
			log.Warn("audit project member add", "error", err)
		}
		// Membership feeds token project scopes — refresh.
		refreshUserTokens()
		writeJSON(w, 201, map[string]bool{"added": true})
	})
	mux.HandleFunc("DELETE /v1/workspace/projects/{projectID}/members/{userID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		if err := ws.RemoveProjectMember(r.Context(), r.PathValue("projectID"), r.PathValue("userID")); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		actor := requestUserID(r)
		if err := ws.RecordAccessAudit(r.Context(), actor, workspace.AuditProjectMemberRemoved, "project", r.PathValue("projectID"), map[string]any{"user_id": r.PathValue("userID")}); err != nil {
			log.Warn("audit project member remove", "error", err)
		}
		// Membership feeds token project scopes — refresh.
		refreshUserTokens()
		writeJSON(w, 200, map[string]bool{"removed": true})
	})
	mux.HandleFunc("POST /v1/workspace/projects/{projectID}/files", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		// Uploaded files land in the project's persistent sandbox workspace, so
		// agents read them at /workspace/uploads/... like any other project file.
		root := strings.TrimSpace(os.Getenv("KERNEL_SANDBOX_ROOT"))
		if root == "" {
			writeError(w, 503, errors.New("file uploads require KERNEL_SANDBOX_ROOT to be configured"))
			return
		}
		projectID := r.PathValue("projectID")
		if _, err := ws.GetProject(r.Context(), projectID); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 200<<20)
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			writeError(w, 413, err)
			return
		}
		file, header, err := r.FormFile("file")
		if err != nil {
			writeError(w, 422, errors.New("multipart field 'file' is required"))
			return
		}
		defer file.Close()
		name := filepath.Base(filepath.Clean(header.Filename))
		if name == "" || name == "." || name == ".." || strings.HasPrefix(name, ".") {
			writeError(w, 422, errors.New("invalid file name"))
			return
		}
		ext := filepath.Ext(name)
		base := strings.TrimSuffix(name, ext)
		final := slugify(translit(base)) + ext
		if final == "" || final == ext {
			final = "upload" + ext
		}
		dir := filepath.Join(root, "projects", projectID, "uploads")
		if err := os.MkdirAll(dir, 0o777); err != nil {
			writeError(w, 500, err)
			return
		}
		target := filepath.Join(dir, final)
		// Same-second collisions: a batch upload can deliver several files with
		// one name (two "IMG_1234.jpg"s) inside a single second — the timestamp
		// prefix alone still collides, and O_EXCL then 500s the whole batch.
		// Loop suffixes until the slot is free.
		if _, err := os.Stat(target); err == nil {
			stamp := time.Now().UTC().Format("20060102-150405")
			for i := 1; ; i++ {
				candidate := stamp + "-" + final
				if i > 1 {
					candidate = fmt.Sprintf("%s-%d-%s", stamp, i, final)
				}
				if _, err := os.Stat(filepath.Join(dir, candidate)); err != nil {
					final = candidate
					break
				}
			}
			target = filepath.Join(dir, final)
		}
		dst, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		defer dst.Close()
		written, err := io.Copy(dst, file)
		if err != nil {
			os.Remove(target)
			writeError(w, 500, err)
			return
		}
		if err := dst.Chmod(0o666); err != nil {
			log.Warn("chmod upload", "error", err) // container user must be able to read it
		}
		writeJSON(w, 201, map[string]any{
			"name": final,
			"path": "/workspace/uploads/" + final,
			"size": written,
		})
	})
	// GET mirrors POST /files: agents produce files in the sandbox (reports,
	// exports, archives) and send_file shares them by workspace path; the chat
	// turns those paths into download links through this endpoint. Reads are
	// sandboxed to the project's own workspace directory.
	mux.HandleFunc("GET /v1/workspace/projects/{projectID}/files", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		root := strings.TrimSpace(os.Getenv("KERNEL_SANDBOX_ROOT"))
		if root == "" {
			writeError(w, 503, errors.New("file downloads require KERNEL_SANDBOX_ROOT to be configured"))
			return
		}
		projectID := r.PathValue("projectID")
		workspacePath := filepath.Join(root, "projects", projectID)
		pathArg := strings.TrimSpace(r.URL.Query().Get("path"))
		pathArg = strings.TrimPrefix(pathArg, "/workspace")
		pathArg = strings.TrimPrefix(pathArg, "/")
		if pathArg == "" {
			writeError(w, 400, errors.New("query parameter 'path' is required"))
			return
		}
		clean := filepath.Clean(pathArg)
		if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			writeError(w, 422, errors.New("path escapes the workspace"))
			return
		}
		abs := filepath.Join(workspacePath, clean)
		if abs != workspacePath && !strings.HasPrefix(abs, workspacePath+string(filepath.Separator)) {
			writeError(w, 422, errors.New("path escapes the workspace"))
			return
		}
		info, err := os.Stat(abs)
		if err != nil {
			writeError(w, 404, err)
			return
		}
		if info.IsDir() {
			writeError(w, 422, errors.New("path is a directory"))
			return
		}
		name := filepath.Base(clean)
		contentType := mime.TypeByExtension(filepath.Ext(name))
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		disposition := "attachment"
		if r.URL.Query().Get("inline") == "1" {
			disposition = "inline"
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Disposition", disposition+`; filename="`+strings.ReplaceAll(name, `"`, "_")+`"`)
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
		file, err := os.Open(abs)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		defer file.Close()
		if _, err := io.Copy(w, file); err != nil {
			log.Warn("serve workspace file", "project", projectID, "path", clean, "error", err)
			return
		}
	})
	mux.HandleFunc("GET /v1/workspace/projects/{projectID}/agents", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		agents, err := ws.ListAgentsByProject(r.Context(), r.PathValue("projectID"))
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"agents": agents})
	})
	mux.HandleFunc("GET /v1/workspace/agents", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		agents, err := ws.ListAgentsVisible(r.Context(), visibleUnits(r))
		if err != nil {
			writeError(w, 500, err)
			return
		}
		// Pending evolution proposals per agent (list badge). Scoped to the
		// agents this viewer can actually see so the counts leak nothing.
		counts, err := ws.PendingProposalCounts(r.Context())
		if err != nil {
			writeError(w, 500, err)
			return
		}
		visible := make(map[string]int, len(counts))
		for _, a := range agents {
			if counts[a.ID] > 0 {
				visible[a.ID] = counts[a.ID]
			}
		}
		writeJSON(w, 200, map[string]any{"agents": agents, "pending_proposals": visible})
	})
	mux.HandleFunc("POST /v1/workspace/agents", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req workspace.CreateAgentRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		if strings.TrimSpace(req.Name) == "" {
			writeError(w, 422, errors.New("name is required"))
			return
		}
		if err := validateAgentSandboxProfile(r.Context(), ws, req.SandboxProfile); err != nil {
			writeError(w, 422, err)
			return
		}
		if req.ID == "" {
			req.ID = slugify(req.Name)
		}
		a := &workspace.Agent{
			ID: req.ID, ProjectID: req.ProjectID, Name: req.Name, Description: req.Description,
			Model: req.Model, Provider: req.Provider, SystemPrompt: req.SystemPrompt,
			Temperature: req.Temperature, MaxTokens: req.MaxTokens,
			Skills: req.Skills, MCPServers: req.MCPServers, Secrets: req.Secrets, Tools: req.Tools,
			SandboxProfile: req.SandboxProfile, NetworkAccess: req.NetworkAccess, ReadOnly: req.ReadOnly,
			MaxTurns: req.MaxTurns, TurnLimitRestarts: req.TurnLimitRestarts, VisionKeepImages: req.VisionKeepImages, ApprovalMode: req.ApprovalMode, Labels: req.Labels, EgressAllowlist: req.EgressAllowlist,
			Definition: req.Definition, OrgUnitID: req.OrgUnitID,
		}
		if a.Definition != nil {
			a.DefinitionVersion = 1
		}
		if err := ws.CreateAgent(r.Context(), a); err != nil {
			writeError(w, 409, err)
			return
		}
		if a.Definition != nil {
			writeAgentVersion(r.Context(), ws, *a, requestSubject(r), req.PromptSource, req.GeneratorModel)
		}
		nudgeEgress()
		writeJSON(w, 201, a)
	})
	mux.HandleFunc("GET /v1/workspace/agents/{agentID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		a, err := ws.GetAgent(r.Context(), r.PathValue("agentID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if !workspace.OrgVisible(a.OrgUnitID, visibleUnits(r)) {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		writeJSON(w, 200, a)
	})
	mux.HandleFunc("PUT /v1/workspace/agents/{agentID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req workspace.CreateAgentRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		if err := validateAgentSandboxProfile(r.Context(), ws, req.SandboxProfile); err != nil {
			writeError(w, 422, err)
			return
		}
		a := workspace.Agent{
			ID: r.PathValue("agentID"), ProjectID: req.ProjectID, Name: req.Name, Description: req.Description,
			Model: req.Model, Provider: req.Provider, SystemPrompt: req.SystemPrompt,
			Temperature: req.Temperature, MaxTokens: req.MaxTokens,
			Skills: req.Skills, MCPServers: req.MCPServers, Secrets: req.Secrets, Tools: req.Tools,
			SandboxProfile: req.SandboxProfile, NetworkAccess: req.NetworkAccess, ReadOnly: req.ReadOnly,
			MaxTurns: req.MaxTurns, TurnLimitRestarts: req.TurnLimitRestarts, VisionKeepImages: req.VisionKeepImages, ApprovalMode: req.ApprovalMode, Labels: req.Labels, EgressAllowlist: req.EgressAllowlist,
			Definition: req.Definition, OrgUnitID: req.OrgUnitID,
		}
		prev, prevErr := ws.GetAgent(r.Context(), a.ID)
		if prevErr != nil {
			if errors.Is(prevErr, workspace.ErrNotFound) {
				writeError(w, 404, prevErr)
				return
			}
			writeError(w, 500, prevErr)
			return
		}
		a.DefinitionVersion = prev.DefinitionVersion
		// Editing configuration must not re-scope an agent: bindings change
		// only through the admin binding endpoint, so the payload value is
		// ignored entirely and the previous binding is preserved.
		a.OrgUnitID = prev.OrgUnitID
		// Referenced resources must be org-visible to the caller: an editor
		// must not smuggle another department's skills or MCP servers into an
		// agent they can write (docs/org-structure.md §8). Dangling references
		// pass silently — run-time resolution degrades the same way.
		if units := visibleUnits(r); units != nil {
			for _, skillID := range a.Skills {
				skill, sErr := ws.GetSkill(r.Context(), skillID)
				if errors.Is(sErr, workspace.ErrNotFound) {
					continue
				}
				if sErr != nil {
					writeError(w, 500, sErr)
					return
				}
				if !workspace.OrgVisible(skill.OrgUnitID, units) {
					writeError(w, 403, fmt.Errorf("skill %q is not available in your org scope", skillID))
					return
				}
			}
			for _, serverID := range a.MCPServers {
				server, sErr := ws.GetMCPServer(r.Context(), serverID)
				if errors.Is(sErr, workspace.ErrNotFound) {
					continue
				}
				if sErr != nil {
					writeError(w, 500, sErr)
					return
				}
				if !workspace.OrgVisible(server.OrgUnitID, units) {
					writeError(w, 403, fmt.Errorf("MCP server %q is not available in your org scope", serverID))
					return
				}
			}
			for _, secretName := range a.Secrets {
				secret, sErr := ws.GetSecretByName(r.Context(), secretName)
				if errors.Is(sErr, workspace.ErrNotFound) {
					continue
				}
				if sErr != nil {
					writeError(w, 500, sErr)
					return
				}
				if !workspace.OrgVisible(secret.OrgUnitID, units) {
					writeError(w, 403, fmt.Errorf("secret %q is not available in your org scope", secretName))
					return
				}
			}
		}
		if agentSemanticsChanged(prev, a) {
			a.DefinitionVersion++
		}
		if err := ws.UpdateAgent(r.Context(), a); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if a.Definition != nil && a.DefinitionVersion != prev.DefinitionVersion {
			writeAgentVersion(r.Context(), ws, a, requestSubject(r), req.PromptSource, req.GeneratorModel)
		}
		nudgeEgress()
		writeJSON(w, 200, a)
	})
	mux.HandleFunc("DELETE /v1/workspace/agents/{agentID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleOperator) {
			return
		}
		if err := ws.DeleteAgent(r.Context(), r.PathValue("agentID")); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"deleted": true})
		nudgeEgress()
	})
	mux.HandleFunc("GET /v1/workspace/agents/{agentID}/versions", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		a, err := ws.GetAgent(r.Context(), r.PathValue("agentID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, errors.New("agent not found"))
				return
			}
			writeError(w, 500, err)
			return
		}
		if !workspace.OrgVisible(a.OrgUnitID, visibleUnits(r)) {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		versions, err := ws.ListAgentVersions(r.Context(), r.PathValue("agentID"))
		if err != nil {
			writeError(w, 500, err)
			return
		}
		// Timeline rows carry the observation verdict (docs/agent-evolution.md
		// §6.4): every version that was measured against a baseline reports
		// how its window closed; the rest show no verdict instead of a fake one.
		rows := make([]agentVersionRow, 0, len(versions))
		now := time.Now().UTC()
		for _, v := range versions {
			row := agentVersionRow{AgentVersion: v}
			if v.BaselineVersion > 0 {
				if result, _, _, err := observationFor(r.Context(), ws, a, v.Version, a.ObservationDays, now); err == nil && result.Verdict != "" {
					row.Verdict = result.Verdict
				}
			}
			rows = append(rows, row)
		}
		writeJSON(w, 200, map[string]any{"versions": rows})
	})
	// Rollback to a previous definition snapshot (docs/evaluable-agent.md §14):
	// the snapshot's definition and purpose come back as a NEW version —
	// history is append-only, so a rollback is itself auditable and revertible.
	mux.HandleFunc("POST /v1/workspace/agents/{agentID}/versions/{version}/rollback", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		agentID := r.PathValue("agentID")
		version, err := strconv.Atoi(r.PathValue("version"))
		if err != nil || version <= 0 {
			writeError(w, 400, errors.New("invalid version"))
			return
		}
		a, err := ws.GetAgent(r.Context(), agentID)
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if !workspace.OrgVisible(a.OrgUnitID, visibleUnits(r)) {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		if version == a.DefinitionVersion {
			writeError(w, 409, errors.New("agent is already on this version"))
			return
		}
		created, err := ws.RollbackAgentVersion(r.Context(), agentID, version, requestSubject(r))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, errors.New("version snapshot not found"))
				return
			}
			writeError(w, 500, err)
			return
		}
		// The rolled-back definition becomes the live one under the new
		// version number — history stays append-only, the observation window
		// measures the rollback like any other version.
		definition := created.Definition
		next := a
		next.Description = created.Description
		next.Definition = &definition
		next.DefinitionVersion = created.Version
		if err := ws.UpdateAgent(r.Context(), next); err != nil {
			writeError(w, 500, err)
			return
		}
		_ = ws.RecordAccessAudit(r.Context(), requestSubject(r), workspace.AuditAgentRollback, "agent", agentID, map[string]any{
			"from_version": a.DefinitionVersion, "to_version": created.Version, "rolled_back_to": version,
		})
		emitAgentDefinitionEvent(r.Context(), observationURL, os.Getenv("TEMPORALITY_API_TOKEN"), "agent.definition.rollback", a, workspace.AgentProposal{
			AgentID: agentID, BaseVersion: a.DefinitionVersion,
			Description: next.Description, Definition: definition,
		}, actorFromRequest(r), map[string]any{"from_version": a.DefinitionVersion, "to_version": created.Version, "rolled_back_to": version})
		writeJSON(w, 201, next)
	})
	mux.HandleFunc("GET /v1/workspace/agents/{agentID}/runs", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		runs, err := ws.ListRunsByAgent(r.Context(), r.PathValue("agentID"), 200)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"runs": runs})
	})
	mux.HandleFunc("GET /v1/workspace/agents/{agentID}/prompt", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		a, err := ws.GetAgent(r.Context(), r.PathValue("agentID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		source, prompt := agentPromptPreview(a)
		writeJSON(w, 200, map[string]any{"agent_id": a.ID, "version": a.DefinitionVersion, "source": source, "prompt": prompt})
	})
	// HITL verdicts of one run (specs/quality-loop.md §3, §8.1): every human
	// decision on the run — ask_human answers plus human approvals and manual
	// reconciliations — projected with a type, an author and the agent version
	// pinned at ask time. Reader role, like the evaluation endpoints.
	mux.HandleFunc("GET /v1/workspace/agents/{agentID}/runs/{runID}/verdicts", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		agentID, runID := r.PathValue("agentID"), r.PathValue("runID")
		a, err := ws.GetAgent(r.Context(), agentID)
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, errors.New("agent not found"))
				return
			}
			writeError(w, 500, err)
			return
		}
		if !workspace.OrgVisible(a.OrgUnitID, visibleUnits(r)) {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		run, err := ws.GetRun(r.Context(), runID)
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, errors.New("run not found"))
				return
			}
			writeError(w, 500, err)
			return
		}
		if run.AgentID != "" && run.AgentID != agentID {
			writeError(w, 404, errors.New("run not found"))
			return
		}
		verdicts, err := ws.RunVerdicts(r.Context(), run.ProjectID, run.RunID)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{
			"run_id":        runID,
			"agent_version": run.AgentVersion,
			"outcome":       workspace.ClassifyRunOutcome(run.Status, verdicts),
			"verdicts":      verdicts,
		})
	})
	// Evolution proposals (docs/plan-evaluable-agent.md §2.2 stage 10): agents
	// and humans propose definition changes with full provenance; only a human
	// applies, through the regular update path so the version grows normally.
	mux.HandleFunc("GET /v1/workspace/agents/{agentID}/proposals", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		agentID := r.PathValue("agentID")
		a, err := ws.GetAgent(r.Context(), agentID)
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if !workspace.OrgVisible(a.OrgUnitID, visibleUnits(r)) {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		proposals, err := ws.ListAgentProposals(r.Context(), agentID, r.URL.Query().Get("status"), 0)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"proposals": proposals})
	})
	mux.HandleFunc("POST /v1/workspace/agents/{agentID}/proposals", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		agentID := r.PathValue("agentID")
		var req struct {
			Problem        string                     `json:"problem"`
			Change         string                     `json:"change"`
			Effect         string                     `json:"effect"`
			ChangeSummary  string                     `json:"change_summary"`
			Description    string                     `json:"description"`
			Definition     *workspace.AgentDefinition `json:"definition"`
			Evidence       []string                   `json:"evidence"`
			Source         string                     `json:"source"`
			Context        json.RawMessage            `json:"context"`
			Author         string                     `json:"author"`
			GeneratorModel string                     `json:"generator_model"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		if strings.TrimSpace(req.Problem) == "" || strings.TrimSpace(req.Change) == "" {
			writeError(w, 422, errors.New("problem and change are required"))
			return
		}
		a, err := ws.GetAgent(r.Context(), agentID)
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if !workspace.OrgVisible(a.OrgUnitID, visibleUnits(r)) {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		// The proposal carries the full target definition; omitted parts default
		// to the agent's current state so a proposal can change only what it
		// mentions. Capabilities are copied from the current definition — an
		// agent-authored proposal must never grant itself capabilities.
		definition := workspace.AgentDefinition{}
		if a.Definition != nil {
			definition = *a.Definition
		}
		if req.Definition != nil {
			// Absent field = keep the current value; an explicit empty array
			// clears it. Partial proposals never wipe what they do not mention.
			if req.Definition.Constraints != nil {
				definition.Constraints = req.Definition.Constraints
			}
			if req.Definition.Completion != nil {
				definition.Completion = req.Definition.Completion
			}
		}
		proposal := workspace.AgentProposal{
			AgentID: a.ID, BaseVersion: a.DefinitionVersion,
			Definition:  definition,
			Description: req.Description, Problem: req.Problem, Change: req.Change, Effect: req.Effect,
			Evidence: req.Evidence, Author: req.Author, GeneratorModel: req.GeneratorModel,
			Source: req.Source, ChangeSummary: req.ChangeSummary, Context: req.Context,
		}
		if proposal.Source == "" {
			proposal.Source = "user"
			if strings.HasPrefix(proposal.Author, "agent-run:") {
				proposal.Source = "agent"
			}
		}
		if proposal.ChangeSummary == "" {
			proposal.ChangeSummary = summarizeChange(proposal.Problem, proposal.Change)
		}
		if proposal.Description == "" {
			proposal.Description = a.Description
		}
		// Manual proposals carry the deciding user as author; agent proposals
		// name their run explicitly.
		if proposal.Author == "" {
			proposal.Author = requestSubject(r)
		}
		if err := ws.CreateAgentProposal(r.Context(), &proposal); err != nil {
			writeError(w, 500, err)
			return
		}
		emitAgentDefinitionEvent(r.Context(), observationURL, os.Getenv("TEMPORALITY_API_TOKEN"), "agent.definition.proposed", a, proposal, actorFromRequest(r), map[string]any{"source": proposal.Source})
		writeJSON(w, 201, proposal)
	})
	// apply back and answers 503 audit_write_failed — a gate-less apply can
	// never land unjournaled (fail-closed, CWE-778).
	// Hosted form links (docs/interactive-HITL.md §6.2): chat-delivered
	// schema asks carry a scoped-secret link to a standalone form page —
	// answerable from any browser, no harness account. The answer re-enters
	// through the same validation + workflow signal as every other channel.
	RegisterFormLinkRoutes(mux, ws, gate, kernelFormSignal{client: temporalClient, sourceID: activities.SourceID}, log)
	// Agent evolution v2 (docs/agent-evolution.md): proposals from users and
	// agents, gateless apply, per-version agentSRE metrics, rollback and
	// control examples. Drafting and smoke runs use the wizard model chain.
	RegisterAgentEvolutionRoutes(mux, gate, ws, wizardModelClient, visibleUnits, observationURL, func() string { return os.Getenv("TEMPORALITY_API_TOKEN") }, log)
	// «Изучить и предложить улучшения» on a run: the supervisor reads the
	// run's trace and reports what to fix in the agent, in a bound skill, or
	// in the tooling — report only, saves go through the regular endpoints.
	registerRunReviewRoute(mux, gate, ws, wizardModelClient, visibleUnits, observationURL, activities.ToolsSummary(), func() string { return os.Getenv("TEMPORALITY_API_TOKEN") })
	// Artifact lifecycle routes (docs/artifact-lifecycle.md §6): submit a
	// draft to review, list review rounds, resolve them by human decision —
	// in the UI or by channel reply (Phase 2). Reviewer notices ride the
	// channel registry (§6), best-effort; the same notifier serves the
	// reminder/escalation sweep below.
	reviewNotifier := &channelReviewNotifier{
		ws: ws, settings: activities.ChannelSettings, client: activities.HTTP, log: log,
	}
	RegisterArtifactLifecycleRoutes(mux, gate, ws, events, reviewNotifier, visibleUnits)
	// Manual saga management (docs/sagas.md §8): rename, merge and task
	// re-binding from the UI. Event-sourced like the agent tools — the routes
	// only validate against the journal and emit through the same outbox.
	RegisterSagaRoutes(mux, gate, events, observationURL, activities.LiveSagas)
	// Общие репозитории проекта (docs/temporality-desktop.md §20): у проекта
	// несколько репозиториев, и они общие для команды — каноническая запись
	// живёт в базе, локальные копии остаются на машинах разработчиков.
	RegisterProjectRepositoryRoutes(mux, gate, ws)
	// Рабочие сессии (docs/worksession-improvments.md §12 этап 1): долговременный
	// рабочий контекст и общее пространство команды.
	RegisterWorkSessionRoutes(mux, gate, ws)
	// Supervisor saga curation (docs/sagas.md §8.1): the judge walks the
	// recent tasks and re-points them at the right sagas — dry-run plan by
	// default, apply emits the same saga.* events the UI does.
	RegisterSagaCurateRoutes(sagaCurateRoutesDeps{
		mux: mux, gate: gate, events: events, costAPI: costAPI, ws: ws,
		modelClient: supervisorUsageClient,
		log:         log,
	})
	// The same curation runs on a schedule: the supervisor keeps the saga
	// bindings tidy without a human pressing anything.
	StartSagaCurationLoop(ctx, log, ws, events, costAPI, supervisorUsageClient)
	// And the budget rollup behind the Sagas tab keeps itself warm for
	// recently viewed projects: its full-history scan is hundreds of journal
	// round-trips, and the tab must not pay that on every load
	// (TEMPORALITY_BUDGET_WARM_INTERVAL="0" disables).
	costAPI.StartBudgetWarmerFromEnv(ctx, log)
	// Server-side chat persistence (docs/resilience-and-scale.md §4).
	RegisterChatRoutes(mux, gate, ws)
	// Conversation task management (docs/conversational-runtime-refactoring.md
	// §11.3/§11.4): task detail, amendment and cancellation inside one
	// conversation — Task References over multi-task talks. The detail read
	// picks up the launcher's run resolver from the registry at request time.
	RegisterConversationTaskRoutes(mux, gate, ws, log)
	// Router shadow dashboard (docs/conversational-runtime.md §23): the
	// admin-readable agreement surface of the intake→runtime migration.
	RegisterRouterShadowRoutes(mux, gate, ws)
	// Normalized durable conversation/message API (conversational-runtime Phase 2).
	// Директивы режима (прямой ответ vs ассистентский ход) runConversationTurn
	// выбирает сам — замыкание остаётся без пометок; запуск работы живёт в
	// start_background_task ассистентского хода (маркер DISPATCH_TASK
	// упразднён, docs/conversational-runtime-refactoring.md §12.5).
	webTurns := RegisterConversationRoutes(mux, gate, ws, log, activities.Tokens, func(turnCtx context.Context, conversation workspace.Conversation, history []workspace.ConversationMessage, tokenKey string) (string, error) {
		return runConversationTurn(turnCtx, activities, ws, conversation, history, tokenKey)
	})
	// turn.* lifecycle events (§10.2) through the durable outbox — the
	// observability projection of conversational execution (§15).
	webTurns.events = events
	// Presentation Engine (docs/presentation-engine.md §9–§15): structured
	// agent documents — create/update/lifecycle, static rendering (SVG/PNG/
	// text/pdf), channel adaptation preview, the IR JSON Schema, the channel
	// capability matrix and the interaction handler (§11: buttons and forms
	// land in the existing HITL machinery).
	registerPresentationRoutes(mux, gate, ws, events, temporalClient, ws, activities.SourceID)
	// Artifact export (docs/presentation-engine.md): the compiled,
	// self-contained markdown copy — presentation fences become embedded PNG
	// images, the file opens in any standalone viewer.
	registerArtifactExportRoute(mux, gate, ws, events, visibleUnits)
	// Research sessions (docs/human-knowledge-explorer.md §11): saved
	// knowledge-explorer investigations — list/read for everyone with read
	// access, create/update/delete for writers.
	RegisterResearchSessionRoutes(mux, gate, ws)
	// Sandbox profile registry (docs/sandbox-profiles.md §6): the catalog of
	// execution environments agents may be assigned to, plus builtin builds.
	RegisterSandboxProfileRoutes(mux, gate, ws, events, dockerProfileBuilder{binary: sandboxDockerBinary()})
	// Storage inventory (docs/sandbox-storage.md §5, phase 1 read-only): the
	// sandbox filesystem footprint, per-project trees and host health.
	storageRoot := strings.TrimSpace(os.Getenv("KERNEL_SANDBOX_ROOT"))
	storageSnapshots := &storageSnapshotCache{}
	RegisterStorageRoutes(mux, gate, func(r *http.Request) (map[string][]string, error) {
		return overviewVisibleProjects(r, ws)
	}, storageRoot, sandboxDockerBinary(), storageSnapshots, ws, events)
	// Trace image originals (docs/harness-settings.md): the persisted pixels
	// behind the human run trace — reader-scoped like the trace itself.
	registerTraceImageRoutes(mux, gate, func(r *http.Request) (map[string][]string, error) {
		return overviewVisibleProjects(r, ws)
	}, storageRoot)
	// Manual sweep + retention policies (docs/sandbox-storage.md §5.3, phase 2):
	// dry-run/real cleanup of a project's areas, retention settings in
	// workspace_setting, hourly sweeper behind the policy flag.
	registerStorageSweep(mux, gate, func(r *http.Request) (map[string][]string, error) {
		return overviewVisibleProjects(r, ws)
	}, storageRoot, ws, events)
	// Docker store audit + prune (docs/sandbox-storage.md §3.5): the kernel
	// sees only its sandbox root, while the writable layers of finished
	// sandbox containers and the docker build cache live outside it and were
	// invisible to both the dashboard and the sweeper.
	registerDockerStoreRoutes(mux, gate, sandboxDockerBinary(), ws, events)
	// File attribution (docs/sandbox-storage.md §7.2, stage 2): which run
	// touched a path and which paths a run touched — file.changed history
	// read back through the journal.
	registerStorageHistory(mux, gate, func(r *http.Request) (map[string][]string, error) {
		return overviewVisibleProjects(r, ws)
	}, activities)
	// Sandbox profile wizard (docs/sandbox-profiles.md): plain-language task
	// description → profile draft via the supervisor-scope wizard client.
	RegisterSandboxBuilderRoutes(mux, gate, wizardModelClient)
	// agentskills.io import: folder or archive → parsed SKILL.md draft for the
	// skill editor. Pure parse, no persistence — saving follows the normal flow.
	RegisterSkillImportRoutes(mux, gate)
	// Rejecting keeps the proposal in history; a rejected proposal can never
	// be applied — deciding twice is a conflict.
	mux.HandleFunc("POST /v1/workspace/agents/{agentID}/proposals/{id}/reject", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		agentID := r.PathValue("agentID")
		proposalID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			writeError(w, 400, errors.New("invalid proposal id"))
			return
		}
		a, _, ok := loadAgentProposal(w, r, ws, agentID, proposalID)
		if !ok {
			return
		}
		if !workspace.OrgVisible(a.OrgUnitID, visibleUnits(r)) {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		decided, err := ws.DecideAgentProposal(r.Context(), proposalID, "rejected", requestSubject(r))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			if errors.Is(err, workspace.ErrConflict) {
				writeError(w, 409, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		emitAgentDefinitionEvent(r.Context(), observationURL, os.Getenv("TEMPORALITY_API_TOKEN"), "agent.definition.rejected", a, decided, actorFromRequest(r), nil)
		writeJSON(w, 200, decided)
	})
	// Delegation target resolution (docs/agent-delegation.md §4): returns the
	// enforced run configuration for launching this agent inside another run.
	// Writer role: the response is everything needed to start a run.
	mux.HandleFunc("GET /v1/workspace/agents/{agentID}/run-config", func(w http.ResponseWriter, r *http.Request) {
		project := r.URL.Query().Get("project")
		if project == "" {
			writeError(w, 400, errors.New("project query parameter is required"))
			return
		}
		if !gate.Allow(w, r, controlplane.RoleWriter, project) {
			return
		}
		a, err := resolveAgentRef(r.Context(), ws, r.PathValue("agentID"), project)
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		// Agents are global or project-scoped; delegation must respect scope.
		if a.ProjectID != "" && a.ProjectID != project {
			writeError(w, 404, errors.New("agent not found"))
			return
		}
		input := agent.RunInput{}
		if cfgErr := applyAgentConfig(r.Context(), ws, &a, &input); cfgErr != nil {
			writeError(w, 409, cfgErr)
			return
		}
		applyProjectModel(r.Context(), ws, project, &input)
		// The delegated run inherits the org position of the delegating chain:
		// the parent's actor unit (actor_id is passed by ResolveAgent) plus the
		// project's units. The trigger unit of ancestor runs does not propagate
		// through delegation — recorded limitation of this wave (§24).
		actorUnit := ""
		if actorID := r.URL.Query().Get("actor_id"); actorID != "" {
			if user, uErr := ws.GetUser(r.Context(), actorID); uErr == nil {
				actorUnit = user.OrgUnitID
			}
		}
		if pErr := applyRunPolicy(r.Context(), ws, costPrices, project, actorUnit, "", &input); pErr != nil {
			writeError(w, 403, pErr)
			return
		}
		writeJSON(w, 200, input)
	})
	// Curated builtin templates (docs/evaluable-agent.md §16): source for the
	// create-agent gallery and the “restore builtin” action. Templates are
	// never auto-created as agents.
	mux.HandleFunc("GET /v1/workspace/agents/builtins", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		writeJSON(w, 200, map[string]any{"builtins": workspace.BuiltinAgents()})
	})
	// Agent creation wizard: natural language in, structured definition out.
	// The user never writes a system prompt (docs/evaluable-agent.md §4).
	mux.HandleFunc("POST /v1/workspace/agents/draft", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req struct {
			Description string `json:"description"`
			Final       bool   `json:"final"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		if strings.TrimSpace(req.Description) == "" {
			writeError(w, 422, errors.New("description is required"))
			return
		}
		// The wizard runs on fresh installs configured purely through
		// onboarding: a workspace provider exists, but the env gateway
		// (activities.Model) is nil. wizardModelClient falls back to a workspace
		// provider client — the same registry run routing uses.
		modelClient := wizardModelClient(w, r)
		if modelClient == nil {
			return
		}
		draft, err := agent.BuildAgentDraft(r.Context(), modelClient, req.Description, activities.ToolsSummary(), req.Final)
		if err != nil {
			writeError(w, 502, err)
			return
		}
		writeJSON(w, 200, draft)
	})
	mux.HandleFunc("GET /v1/workspace/projects/{projectID}/tasks", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		// brief=1 ships task identity only: prompts carry whole chat transcripts
		// (up to 1MB each) and pickers like the @-mention menu need id/title.
		var tasks []workspace.Task
		var err error
		if r.URL.Query().Get("brief") == "1" {
			tasks, err = ws.ListTasksBrief(r.Context(), r.PathValue("projectID"))
		} else {
			tasks, err = ws.ListTasks(r.Context(), r.PathValue("projectID"))
		}
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"tasks": tasks})
	})
	mux.HandleFunc("POST /v1/workspace/tasks", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req workspace.CreateTaskRequest
		// The chat stores the whole conversation transcript in the task prompt,
		// so the body grows with every turn — same 1MB ceiling as POST /v1/agent/runs.
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		if strings.TrimSpace(req.Title) == "" || strings.TrimSpace(req.Prompt) == "" || strings.TrimSpace(req.ProjectID) == "" {
			writeError(w, 422, errors.New("title, prompt and project_id are required"))
			return
		}
		if req.ID == "" {
			// Transliterate first: slugify drops non-Latin runes, so a Cyrillic
			// title would collapse to "untitled". Cap the slug so the id stays
			// readable next to its timestamp suffix.
			slug := slugify(translit(req.Title))
			if runes := []rune(slug); len(runes) > 48 {
				slug = string(runes[:48])
			}
			req.ID = slug + "-" + time.Now().UTC().Format("20060102-150405")
		}
		// Ensure project exists in workspace (auto-create from journal scope).
		if _, err := ws.GetProject(r.Context(), req.ProjectID); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				if err := ws.CreateProject(r.Context(), &workspace.Project{ID: req.ProjectID, Name: req.ProjectID}); err != nil {
					writeError(w, 500, err)
					return
				}
			} else {
				writeError(w, 500, err)
				return
			}
		}
		task := &workspace.Task{ID: req.ID, ProjectID: req.ProjectID, AgentID: req.AgentID, Title: req.Title, Prompt: req.Prompt}
		if err := ws.CreateTask(r.Context(), task); err != nil {
			writeError(w, 409, err)
			return
		}
		writeJSON(w, 201, task)
	})
	mux.HandleFunc("GET /v1/workspace/tasks/{taskID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		task, err := ws.GetTask(r.Context(), r.PathValue("taskID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, task)
	})
	mux.HandleFunc("PATCH /v1/workspace/tasks/{taskID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req struct {
			Prompt string `json:"prompt"`
			Title  string `json:"title"`
		}
		// Follow-up chat turns PATCH the full accumulated transcript into the
		// prompt; 64KB broke long conversations (docs: chat transcript in prompt).
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		if err := ws.UpdateTaskPrompt(r.Context(), r.PathValue("taskID"), req.Prompt, req.Title); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"updated": true})
	})
	mux.HandleFunc("DELETE /v1/workspace/tasks/{taskID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleOperator) {
			return
		}
		if err := ws.DeleteTask(r.Context(), r.PathValue("taskID")); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"deleted": true})
	})
	mux.HandleFunc("POST /v1/workspace/tasks/{taskID}/runs", func(w http.ResponseWriter, r *http.Request) {
		// Start a run for a workspace task, using the assigned agent's config.
		task, err := ws.GetTask(r.Context(), r.PathValue("taskID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		// Reader passes the flat gate (scoped to the task's project);
		// operation-level authorization (docs/org-structure.md §22) decides
		// below whether this caller may actually start runs with these resources.
		if !gate.Allow(w, r, controlplane.RoleReader, task.ProjectID) {
			return
		}
		// P1 (docs/entity-model.md §9): a task created against a workspace id
		// (or a workspace row reclassified later) must not start runs.
		if err := ensureRunProject(r.Context(), ws, task.ProjectID); err != nil {
			writeError(w, 422, err)
			return
		}
		var req workspace.StartRunRequest
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req)
		// Resolve agent: explicit override > task default > project default.
		agentID := req.AgentID
		if agentID == "" {
			agentID = task.AgentID
		}
		agentID, agentCfg, aErr := resolveRunAgent(r.Context(), ws, task.ProjectID, agentID)
		if aErr != nil {
			if errors.Is(aErr, workspace.ErrNotFound) {
				writeError(w, 404, errors.New("agent not found"))
				return
			}
			writeError(w, 500, aErr)
			return
		}
		runID := task.ID + "-" + time.Now().UTC().Format("20060102-150405")
		input := agent.RunInput{
			RunID:   runID,
			Project: task.ProjectID,
			TaskID:  task.ID,
			Prompt:  task.Prompt,
			Title:   task.Title,
			// Явная задача на внешнее исполнение (тулы стенда/моста).
			ExternalExecution: req.ExternalExecution,
		}
		// Hints for a chat run match against the whole transcript when the
		// caller names the message that actually starts this run: the matcher
		// then ranks by the new request instead of the boilerplate header and
		// the oldest messages the transcript happens to lead with.
		if query := strings.TrimSpace(req.HintQuery); query != "" {
			input.HintQuery = query
		}
		// «Давай продолжим» after a broken run: the new attempt gets the tail
		// of the interrupted run's journal as a system block, so it continues
		// from where the previous one stopped instead of starting blind.
		if tail := fetchPriorAttemptTail(r.Context(), observationURL, runJournalBearer(), task.ID, ws); tail != "" {
			input.PriorTail = tail
		}
		if cfgErr := applyAgentConfig(r.Context(), ws, agentCfg, &input); cfgErr != nil {
			writeError(w, 409, cfgErr)
			return
		}
		applyProjectModel(r.Context(), ws, task.ProjectID, &input)
		if req.Model != "" {
			input.Model = req.Model
		}
		// Policy (docs/org-structure.md §24): resolved after the model override so
		// the allowlist judges the model the run will actually use. Position = the
		// acting user's unit plus the project's units.
		actorUnit := ""
		if principal, ok := controlplane.FromContext(r.Context()); ok {
			actorUnit = principal.OrgUnitID
		} else if token, _ := controlplane.BearerToken(r); token != "" {
			if user, uErr := ws.GetUserByToken(r.Context(), token); uErr == nil {
				actorUnit = user.OrgUnitID
			}
		}
		if pErr := applyRunPolicy(r.Context(), ws, costPrices, task.ProjectID, actorUnit, "", &input); pErr != nil {
			writeError(w, 403, pErr)
			return
		}
		// Operation-level authorization (docs/org-structure.md §22): project
		// visibility and effective writer role, org visibility of the agent and
		// its resources. Runs after applyAgentConfig so the check sees the fully
		// resolved skill and MCP lists; the returned effective role lands in the
		// execution context snapshot.
		effectiveRole, err := authorizeRunUse(r.Context(), ws, r, &input, agentID, agentCfg)
		if err != nil {
			writeError(w, 403, err)
			return
		}
		if err := activities.PrepareRun(&input); err != nil {
			writeError(w, 422, err)
			return
		}
		if quotas.Enabled() {
			verdict, qErr := quotas.Allow(r.Context(), task.ProjectID)
			if qErr != nil {
				writeError(w, 500, qErr)
				return
			}
			if !verdict.Allowed {
				writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "daily quota exceeded"})
				return
			}
		}
		// Route escalations back to the operator who started the run: prefer
		// the DB user behind the token.
		input.ActorID = "human-requester"
		if principal, ok := controlplane.FromContext(r.Context()); ok && principal.UserID != "" {
			input.ActorID = principal.UserID
		} else if token, _ := controlplane.BearerToken(r); token != "" {
			if user, uErr := ws.GetUserByToken(r.Context(), token); uErr == nil {
				input.ActorID = user.ID
			}
		}
		workflowID := workflowIDFor(activities.SourceID, task.ProjectID, runID)
		options := client.StartWorkflowOptions{ID: workflowID, TaskQueue: taskQueue, WorkflowIDReusePolicy: enums.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE}
		// R1 (kernel-wedge-2026-10-21): the workflow start rides the temporal
		// RPC deadline — the incident's wedge (a hung ExecuteWorkflow left the
		// chat send with no HTTP answer forever). Expiry answers 503
		// "temporal rpc timeout: …"; any other failure keeps the 409 mapping.
		var run client.WorkflowRun
		startErr, done := temporalRPC(w, r.Context(), func(ctx context.Context) error {
			var rpcErr error
			run, rpcErr = temporalClient.ExecuteWorkflow(ctx, options, "AgentRun", input)
			return rpcErr
		})
		if done {
			return
		}
		if startErr != nil {
			writeError(w, 409, startErr)
			return
		}
		wsRun := &workspace.Run{
			ID: runID, TaskID: task.ID, ProjectID: task.ProjectID,
			AgentID: agentID, AgentVersion: input.AgentVersion, RunID: runID, Status: "started", Model: input.Model,
			ExecContext: runExecContext(r.Context(), &input, agentID, effectiveRole),
		}
		_ = ws.CreateRun(r.Context(), wsRun)
		writeJSON(w, http.StatusAccepted, map[string]string{
			"run_id": runID, "task_id": task.ID, "project": task.ProjectID,
			"workflow_id": run.GetID(), "temporal_run_id": run.GetRunID(), "status": "started",
		})
	})
	// runJournal fetches one page of a run's journal events, oldest first —
	// the channel answer watcher tails them for chat progress updates. It is
	// declared before resolveRunState: that view-heal's journal fallback reads
	// it at call time.
	var runJournal func(ctx context.Context, runID string) ([]observation.Event, error)
	// resolveRunState merges the stored run row with its live Temporal state:
	// the AgentRun workflow does not write its result back, so the row alone
	// stays "started" forever — the terminal status and the answer exist only
	// in the workflow result until this enrichment lazily persists them. The
	// API route and the channel answer watcher share it; project "" takes the
	// row's own project.
	resolveRunState := func(ctx context.Context, project, runID string) (workspace.Run, error) {
		run, err := ws.GetRun(ctx, runID)
		if err != nil {
			return workspace.Run{}, err
		}
		if project == "" {
			project = run.ProjectID
		}
		workflowID := workflowIDFor(activities.SourceID, project, run.RunID)
		// R1 (kernel-wedge-2026-10-21): both RPCs ride the temporal RPC
		// deadline. A deadline expiry is the one Temporal failure
		// resolveRunState does not swallow: the API route translates it into
		// 503 "temporal rpc timeout: …" and the channel watchers log it —
		// where before an unresponsive Temporal hung the whole resolve
		// forever. Non-deadline failures degrade to the stored row, as before.
		describeCtx, cancelDescribe := context.WithTimeout(ctx, temporalRPCTimeout())
		response, tErr := temporalClient.DescribeWorkflowExecution(describeCtx, workflowID, "")
		cancelDescribe()
		if isTemporalRPCDeadline(tErr) {
			return run, temporalRPCDeadlineError(tErr)
		}
		if tErr != nil || response.WorkflowExecutionInfo == nil {
			return run, nil
		}
		previousStatus := run.Status
		run.Status = workflowStatusName(response.WorkflowExecutionInfo.Status)
		if response.WorkflowExecutionInfo.Status != enums.WORKFLOW_EXECUTION_STATUS_COMPLETED {
			// Продолжение читает сохранённый итог предыдущего запуска.
			if (run.Status == "cancelled" || run.Status == "failed") && previousStatus != run.Status {
				_ = ws.UpdateRunStatus(ctx, run.ID, run.Status, run.Answer, run.Turns, run.Error)
			}
			return run, nil
		}
		var result agent.RunResult
		getCtx, cancelGet := context.WithTimeout(ctx, temporalRPCTimeout())
		gErr := temporalClient.GetWorkflow(getCtx, workflowID, "").Get(getCtx, &result)
		cancelGet()
		if isTemporalRPCDeadline(gErr) {
			return run, temporalRPCDeadlineError(gErr)
		}
		if gErr != nil {
			// Matrix отличает пустой итог от временной ошибки чтения результата.
			if run.ExecContext["conversation_id"] != nil {
				return run, gErr
			}
			return run, nil
		}
		storedAnswer := run.Answer
		run.Answer = result.Answer
		run.Turns = result.Turns
		run.Status = result.Status
		if result == (agent.RunResult{}) {
			// Пустой результат закрытого workflow — не «ран ничего не сделал», а
			// рассинхрон чтения (22 фоновых рана из разговоров, 2026-12..2027-01:
			// строка навсегда читалась completed/0 ходов/без ответа, хотя журнал
			// нёс run.completed status=turn_limit turns=9 с полным отчётом).
			// Честный терминал берём из журнала; в строку не пишем пустоту —
			// в том числе не затираем ответ, уже записанный в строку ранее.
			if runJournal != nil && journalRunOutcome(ctx, runJournal, ws, run.ID, storedAnswer, &run) {
				return run, nil
			}
		}
		if run.Status == "" {
			run.Status = "completed"
		}
		_ = ws.UpdateRunStatus(ctx, run.ID, run.Status, run.Answer, run.Turns, "")
		return run, nil
	}
	// runJournal fetches one page of a run's journal events, oldest first —
	// the channel answer watcher tails them for chat progress updates.
	// runJournal fetches one page of a run's journal events, oldest first —
	// the channel answer watcher tails them for chat progress updates.
	runJournal = func(ctx context.Context, runID string) ([]observation.Event, error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet,
			observationURL+"/v1/observations/events?run="+url.QueryEscape(runID)+"&limit=500", nil)
		if err != nil {
			return nil, err
		}
		request.Header.Set("Authorization", "Bearer "+os.Getenv("TEMPORALITY_API_TOKEN"))
		response, err := activities.HTTP.Do(request)
		if err != nil {
			return nil, err
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("journal events returned HTTP %d", response.StatusCode)
		}
		var page struct {
			Events []observation.Event `json:"events"`
		}
		if err := json.NewDecoder(response.Body).Decode(&page); err != nil {
			return nil, err
		}
		return page.Events, nil
	}
	mux.HandleFunc("GET /v1/workspace/runs/{runID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		run, err := resolveRunState(r.Context(), "", r.PathValue("runID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			if isTemporalRPCDeadline(err) {
				// R1: resolveRunState's temporal RPC deadline expired mid-resolve;
				// the error already carries the "temporal rpc timeout: …" text.
				writeError(w, http.StatusServiceUnavailable, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		// Run visibility (docs/activity-scoping.md): someone else's run reads
		// as missing — no existence oracle.
		if !guardRunVisibility(w, r, ws, log, &run, observationURL, runJournalBearer(), r.PathValue("runID")) {
			return
		}
		writeJSON(w, 200, run)
	})
	mux.HandleFunc("POST /v1/workspace/runs/{runID}/cancel", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		run, err := ws.GetRun(r.Context(), r.PathValue("runID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		// Run visibility: stopping someone else's run must read as missing too.
		if !guardRunVisibility(w, r, ws, log, &run, observationURL, runJournalBearer(), run.ID) {
			return
		}
		workflowID := workflowIDFor(activities.SourceID, run.ProjectID, run.RunID)
		// R1 (kernel-wedge-2026-10-21): the cancel rides the temporal RPC
		// deadline — expiry answers 503 "temporal rpc timeout: …"; every
		// other failure keeps the 409 mapping below.
		cancelErr, done := temporalRPC(w, r.Context(), func(ctx context.Context) error {
			return temporalClient.CancelWorkflow(ctx, workflowID, "")
		})
		if done {
			return
		}
		if cancelErr != nil {
			writeError(w, 409, cancelErr)
			return
		}
		_ = ws.UpdateRunStatus(r.Context(), run.ID, "cancelled", "", 0, "")
		writeJSON(w, 200, map[string]string{"run_id": run.RunID, "status": "cancel_requested"})
	})
	// SSE stream for a workspace run — pushes model.completed, turn.completed,
	// tool.* and run.completed events as they land in the journal.
	mux.HandleFunc("GET /v1/workspace/runs/{runID}/stream", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		runID := r.PathValue("runID")
		// Child runs carry no workspace_run row; the journal resolves their
		// project (see /trajectory).
		run, err := ws.GetRun(r.Context(), runID)
		if err != nil && !errors.Is(err, workspace.ErrNotFound) {
			writeError(w, 500, err)
			return
		}
		// Row-less runs are delegation/plan children: their visibility resolves
		// through the journal's initiating actor.
		var rowPtr *workspace.Run
		if err == nil {
			rowPtr = &run
		}
		if !guardRunVisibility(w, r, ws, log, rowPtr, observationURL, runJournalBearer(), runID) {
			return
		}
		project := ""
		if err == nil {
			project = run.ProjectID
		} else if resolved, perr := ws.RunProjectID(r.Context(), runID); perr == nil {
			project = resolved
		} else {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		flusher, ok := w.(http.Flusher)
		if !ok {
			writeError(w, 500, errors.New("streaming not supported"))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		// R2 exemption (kernel-wedge-2026-10-21): the server-wide WriteTimeout
		// is set when the request headers are read and covers every later
		// chunk — it would sever this stream once its budget (120s) runs out.
		// SSE lives as long as the run does, so the write deadline is cleared
		// for this connection; the hang safety here comes from the per-RPC
		// deadlines (R1), not from the write budget.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
		ctx := r.Context()
		// The live loop carries the full (occurred_at, event_id) cursor in
		// memory: row-wise comparison seeks the journal index instead of
		// re-resolving the timestamp by event_id (a seq-scan of
		// observation_events on every 1.5s poll). A client may also resume
		// explicitly via ?after=: the tuple form
		// (<occurred_at>|<event_id>) takes the fast path, a bare event id —
		// the historical wire format — keeps the legacy subquery path.
		cursor := workspace.ParseStreamCursor(r.URL.Query().Get("after"))
		done := false
		if r.URL.Query().Get("tail") == "1" {
			// Reconnect mode: replay only the recent past — the latest answer
			// fragment, the last activity lines and, when the run finished while
			// the client was away, its terminal event — then continue live from
			// the journal tail. A full replay of a long run floods the chat with
			// hundreds of stale updates before reaching the present.
			events, next, tErr := ws.StreamRunEventsTail(r.Context(), project, runID, 50)
			if tErr == nil {
				for _, ev := range events {
					data, _ := json.Marshal(ev)
					fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, data)
					flusher.Flush()
					if ev.Type == "run.completed" || ev.Type == "run.failed" || ev.Type == "run.cancelled" {
						done = true
					}
				}
				// Boundary between the replayed recent past and live events: the
				// chat freezes the answer block during catch-up and applies the
				// settled text once this frame lands. Named SSE events unknown to
				// a listener are ignored by EventSource — older clients keep the
				// pre-marker behavior.
				fmt.Fprintf(w, "event: stream.replayed\ndata: {\"count\":%d}\n\n", len(events))
				flusher.Flush()
				cursor = next
			} else {
				slog.Warn("stream tail fallback to full replay", "error", tErr.Error())
			}
		}
		for !done {
			select {
			case <-ctx.Done():
				done = true
			default:
			}
			if done {
				break
			}
			events, nextCursor, eErr := ws.StreamRunEvents(r.Context(), project, runID, cursor, 50)
			if eErr == nil {
				for _, ev := range events {
					data, _ := json.Marshal(ev)
					fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, data)
					flusher.Flush()
					// run.cancelled is terminal too: without it a cancelled run's
					// stream never sends `done` and the chat spinner never stops.
					if ev.Type == "run.completed" || ev.Type == "run.failed" || ev.Type == "run.cancelled" {
						done = true
					}
				}
				if nextCursor.EventID != "" {
					cursor = nextCursor
				}
			}
			if !done {
				// Sleep until the next journal change wakes this project (PG
				// NOTIFY via the event wake mux) or the 1.5s fallback tick
				// elapses. Polling stays the source of truth: a missed or
				// lost wake-up only costs one tick of latency, never data.
				wake.Wait(ctx, project, 1500*time.Millisecond)
			}
		}
		fmt.Fprintf(w, "event: done\ndata: {}\n\n")
		flusher.Flush()
	})

	// Ephemeral token stream: live model output (answer text + reasoning) as
	// it is generated, fed by the CallModel activity through the in-memory
	// TokenBus. Tokens never enter the journal; the run's terminal state is
	// observed through Temporal so the stream ends with a done event even when
	// nobody else asks for the run.
	mux.HandleFunc("GET /v1/workspace/runs/{runID}/tokens", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		runID := r.PathValue("runID")
		// Child runs carry no workspace_run row (same resolution /stream uses):
		// fall back to the journal's project mapping, or every delegated child
		// would 404 here and never stream live tokens.
		run, err := ws.GetRun(r.Context(), runID)
		if err != nil && !errors.Is(err, workspace.ErrNotFound) {
			writeError(w, 500, err)
			return
		}
		// Run visibility BEFORE the row-less fallback rewrites `run`: the
		// synthetic row below carries no exec_context and would read as someone
		// else's run for every delegated child.
		var rowPtr *workspace.Run
		if err == nil {
			rowPtr = &run
		}
		if !guardRunVisibility(w, r, ws, log, rowPtr, observationURL, runJournalBearer(), runID) {
			return
		}
		project := ""
		if err == nil {
			project = run.ProjectID
		} else if resolved, perr := ws.RunProjectID(r.Context(), runID); perr == nil {
			project = resolved
			// Re-read the row with the project resolved: the terminal probe
			// below only needs ProjectID; a missing row is fine.
			run = workspace.Run{RunID: runID, ProjectID: project}
			err = nil
		} else {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		flusher, ok := w.(http.Flusher)
		if !ok {
			writeError(w, 500, errors.New("streaming not supported"))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		// R2 exemption (kernel-wedge-2026-10-21), same as /stream: the
		// server-wide WriteTimeout would sever this run-long token stream
		// after its budget; the write deadline is cleared for this connection
		// and hang safety comes from the per-RPC deadlines (R1).
		_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
		// Flush the headers and a comment line immediately: Go does not write
		// headers until the first body write, so without this the browser (and
		// every proxy on the way) waits for the response to BEGIN until the
		// first delta — the EventSource stays CONNECTING and the live metrics
		// look dead even when the provider streams fine. A comment line is SSE
		// liveness: no event fires on the client for it.
		fmt.Fprint(w, ": open\n\n")
		flusher.Flush()
		events, snapshot, cancel := activities.Tokens.Subscribe(runID)
		defer cancel()
		writeEvent := func(event agent.TokenEvent) bool {
			data, _ := json.Marshal(event)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event.Type, data)
			flusher.Flush()
			return event.Type == "done"
		}
		if snapshot.Type == "done" {
			slog.Info("token stream: subscribe to a closed run", "run_id", runID)
			writeEvent(TokenDoneEvent)
			return
		}
		if snapshot.Text != "" || snapshot.Reasoning != "" || snapshot.Label != "" || snapshot.Args != "" {
			writeEvent(snapshot)
		}
		ctx := r.Context()
		// Probe cadence: a DescribeWorkflowExecution is a heavy Temporal RPC.
		// Under host memory pressure it can miss its deadline for a while —
		// killing the token channel on the FIRST miss turned one slow tick
		// into a reconnect storm (the client counts attempts) while the model
		// itself was streaming fine. Tolerate a streak of misses before the
		// hangup; the bus closure still ends finished runs immediately.
		statusTicker := time.NewTicker(15 * time.Second)
		defer statusTicker.Stop()
		// Keepalive comments: proxies and load balancers see traffic on an
		// otherwise silent connection (a thinking model can stream nothing for
		// a minute+) and neither close it nor buffer past it.
		keepaliveTicker := time.NewTicker(15 * time.Second)
		defer keepaliveTicker.Stop()
		// hangup is armed by the dErr path below when the describe's own R1
		// deadline expired THREE ticks in a row. Headers were sent long ago, so
		// there is no HTTP status to rewrite mid-stream — the stream ends on
		// this tick through the same terminal-event path a finished run takes,
		// instead of probing a wedged Temporal forever (the R2-exemption
		// promise: hang safety comes from the per-RPC deadlines (R1)).
		hangup := false
		deadlineMisses := 0
		terminal := func() bool {
			// R1 (kernel-wedge-2026-10-21): the status probe is a Temporal-RPC
			// like any other — it rides its own deadline even though the SSE
			// connection itself is exempt from the server write budget (R2).
			rpcCtx, cancelRPC := context.WithTimeout(ctx, temporalRPCTimeout())
			defer cancelRPC()
			description, dErr := temporalClient.DescribeWorkflowExecution(rpcCtx, workflowIDFor(activities.SourceID, run.ProjectID, run.RunID), "")
			if dErr != nil {
				deadlineMisses += 1
				hangup = (isTemporalRPCDeadline(dErr) || rpcCtx.Err() == context.DeadlineExceeded) && deadlineMisses >= 3
				return false
			}
			deadlineMisses = 0
			hangup = false
			if description.WorkflowExecutionInfo == nil {
				return false
			}
			switch description.WorkflowExecutionInfo.Status {
			case enums.WORKFLOW_EXECUTION_STATUS_COMPLETED,
				enums.WORKFLOW_EXECUTION_STATUS_FAILED,
				enums.WORKFLOW_EXECUTION_STATUS_CANCELED,
				enums.WORKFLOW_EXECUTION_STATUS_TERMINATED,
				enums.WORKFLOW_EXECUTION_STATUS_TIMED_OUT,
				enums.WORKFLOW_EXECUTION_STATUS_CONTINUED_AS_NEW:
				return true
			default:
				return false
			}
		}
		// Hold on a closed bus: a still-RUNNING workflow between model calls
		// (tools, thinking without deltas) must not bounce the client into a
		// done/reconnect storm with a climbing attempt counter — the same
		// socket holds until the next model call re-opens the bus.
		for snapshot.Type == "done" {
			if terminal() {
				slog.Info("token stream: run terminal (closed bus)", "run_id", runID)
				writeEvent(TokenDoneEvent)
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
			cancel()
			events, snapshot, cancel = activities.Tokens.Subscribe(runID)
		}
		for {
			select {
			case <-ctx.Done():
				return
			case event, ok := <-events:
				if !ok || writeEvent(event) {
					// Bus closed (run finished): also drop the bus entry so late
					// subscribers get done immediately.
					activities.Tokens.Close(runID)
					return
				}
			case <-statusTicker.C:
				if terminal() {
					slog.Info("token stream: run terminal", "run_id", runID)
					activities.Tokens.Close(runID)
					writeEvent(TokenDoneEvent)
					return
				}
				if hangup {
					// R1: the describe deadline expired — end this stream
					// through the dErr path. The bus stays open (the run is
					// not finished); only this connection stops probing.
					writeEvent(TokenDoneEvent)
					return
				}
			case <-keepaliveTicker.C:
				fmt.Fprint(w, ": ping\n\n")
				flusher.Flush()
			}
		}
	})
	mux.HandleFunc("GET /v1/workspace/runs/{runID}/trajectory", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		runID := r.PathValue("runID")
		// The journal is the source of truth: delegated child runs never get a
		// workspace_run row (only API/trigger/intake starts do), so a missing
		// row must not block the extraction. Project resolution: the run row
		// when present, then the ?project= param, then the run's own events.
		project := r.URL.Query().Get("project")
		if run, err := ws.GetRun(r.Context(), runID); err == nil {
			// Run visibility for the row-backed case; row-less children resolve
			// through the journal below (they share this guard).
			if !guardRunVisibility(w, r, ws, log, &run, observationURL, runJournalBearer(), runID) {
				return
			}
			project = run.ProjectID
		} else if errors.Is(err, workspace.ErrNotFound) {
			// Row-less (delegated) run: the same guard, with the journal fallback.
			if !guardRunVisibility(w, r, ws, log, nil, observationURL, runJournalBearer(), runID) {
				return
			}
			if project == "" {
				if resolved, perr := ws.RunProjectID(r.Context(), runID); perr == nil {
					project = resolved
				}
			}
		} else if project == "" {
			writeError(w, 500, err)
			return
		}
		if project == "" {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		events, _, eErr := ws.StreamRunEvents(r.Context(), project, runID, workspace.StreamCursor{}, 500)
		if eErr != nil {
			writeError(w, 500, eErr)
			return
		}
		// Convert to EventLike for the extraction module.
		var evLikes []agent.EventLike
		for _, ev := range events {
			var occurredAt time.Time
			if ev.OccurredAt != "" {
				occurredAt, _ = time.Parse(time.RFC3339Nano, ev.OccurredAt)
			}
			el := agent.EventLike{
				EventID:    ev.EventID,
				OccurredAt: occurredAt,
				Type:       ev.Type,
				Context:    struct{ Run, Project string }{Run: runID, Project: project},
			}
			// Parse the data JSON.
			if ev.Data != nil {
				_ = json.Unmarshal(ev.Data, &el.Data)
			}
			if el.Data == nil {
				el.Data = make(map[string]any)
			}
			evLikes = append(evLikes, el)
		}
		trajectory := agent.ExtractTrajectory(evLikes)
		writeJSON(w, 200, trajectory)
	})

	// Experience projection: aggregate trajectories across all runs in a project.
	mux.HandleFunc("GET /v1/workspace/projects/{projectID}/projection", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		projectID := r.PathValue("projectID")
		runs, err := ws.ListRunsByProject(r.Context(), projectID)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		var trajectories []agent.Trajectory
		for _, run := range runs {
			events, _, eErr := ws.StreamRunEvents(r.Context(), run.ProjectID, run.RunID, workspace.StreamCursor{}, 500)
			if eErr != nil {
				continue
			}
			var evLikes []agent.EventLike
			for _, ev := range events {
				var occurredAt time.Time
				if ev.OccurredAt != "" {
					occurredAt, _ = time.Parse(time.RFC3339Nano, ev.OccurredAt)
				}
				el := agent.EventLike{
					EventID: ev.EventID, OccurredAt: occurredAt, Type: ev.Type,
					Context: struct{ Run, Project string }{Run: run.RunID, Project: run.ProjectID},
				}
				if ev.Data != nil {
					_ = json.Unmarshal(ev.Data, &el.Data)
				}
				if el.Data == nil {
					el.Data = make(map[string]any)
				}
				evLikes = append(evLikes, el)
			}
			trajectories = append(trajectories, agent.ExtractTrajectory(evLikes))
		}
		projection := agent.ProjectExperience(trajectories)
		slog.Info("experience projection", "project", projectID, "runs", len(trajectories), "tool_patterns", len(projection.ToolPatterns), "knowledge", len(projection.KnowledgeLife))
		writeJSON(w, 200, projection)
	})

	// Trajectory comparison: extract and diff two runs side-by-side.
	mux.HandleFunc("GET /v1/workspace/runs/compare", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		runA := r.URL.Query().Get("a")
		runB := r.URL.Query().Get("b")
		if runA == "" || runB == "" {
			writeError(w, 422, errors.New("query params a and b (run IDs) are required"))
			return
		}
		extractRun := func(runID string) (*agent.Trajectory, error) {
			// Same journal-first project resolution as the single-run endpoint:
			// compared runs are often delegated children without a run row.
			project := ""
			if run, err := ws.GetRun(r.Context(), runID); err == nil {
				project = run.ProjectID
			} else if resolved, perr := ws.RunProjectID(r.Context(), runID); perr == nil {
				project = resolved
			} else {
				return nil, workspace.ErrNotFound
			}
			events, _, eErr := ws.StreamRunEvents(r.Context(), project, runID, workspace.StreamCursor{}, 500)
			if eErr != nil {
				return nil, eErr
			}
			var evLikes []agent.EventLike
			for _, ev := range events {
				var occurredAt time.Time
				if ev.OccurredAt != "" {
					occurredAt, _ = time.Parse(time.RFC3339Nano, ev.OccurredAt)
				}
				el := agent.EventLike{
					EventID: ev.EventID, OccurredAt: occurredAt, Type: ev.Type,
					Context: struct{ Run, Project string }{Run: runID, Project: project},
				}
				if ev.Data != nil {
					_ = json.Unmarshal(ev.Data, &el.Data)
				}
				if el.Data == nil {
					el.Data = make(map[string]any)
				}
				evLikes = append(evLikes, el)
			}
			t := agent.ExtractTrajectory(evLikes)
			return &t, nil
		}
		trajA, errA := extractRun(runA)
		trajB, errB := extractRun(runB)
		if errA != nil {
			writeError(w, 404, fmt.Errorf("run A: %w", errA))
			return
		}
		if errB != nil {
			writeError(w, 404, fmt.Errorf("run B: %w", errB))
			return
		}
		// Build comparison
		comparison := map[string]any{
			"run_a": trajA,
			"run_b": trajB,
			"diff": map[string]any{
				"turns":     trajA.Summary.TotalTurns - trajB.Summary.TotalTurns,
				"tools":     trajA.Summary.TotalTools - trajB.Summary.TotalTools,
				"tokens":    trajA.Summary.TotalTokens - trajB.Summary.TotalTokens,
				"knowledge": trajA.Summary.KnowledgeFormed - trajB.Summary.KnowledgeFormed,
				"failed":    trajA.Summary.FailedTools - trajB.Summary.FailedTools,
				"tools_a":   trajA.Summary.ToolsUsed,
				"tools_b":   trajB.Summary.ToolsUsed,
			},
		}
		writeJSON(w, 200, comparison)
	})

	// Artifact extraction: extract reusable structures from a trajectory.
	mux.HandleFunc("GET /v1/workspace/runs/{runID}/artifacts", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		run, err := ws.GetRun(r.Context(), r.PathValue("runID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		events, _, eErr := ws.StreamRunEvents(r.Context(), run.ProjectID, run.RunID, workspace.StreamCursor{}, 500)
		if eErr != nil {
			writeError(w, 500, eErr)
			return
		}
		var evLikes []agent.EventLike
		for _, ev := range events {
			var occurredAt time.Time
			if ev.OccurredAt != "" {
				occurredAt, _ = time.Parse(time.RFC3339Nano, ev.OccurredAt)
			}
			el := agent.EventLike{
				EventID: ev.EventID, OccurredAt: occurredAt, Type: ev.Type,
				Context: struct{ Run, Project string }{Run: run.RunID, Project: run.ProjectID},
			}
			if ev.Data != nil {
				_ = json.Unmarshal(ev.Data, &el.Data)
			}
			if el.Data == nil {
				el.Data = make(map[string]any)
			}
			evLikes = append(evLikes, el)
		}
		traj := agent.ExtractTrajectory(evLikes)
		artifacts := agent.ExtractArtifacts(traj)
		writeJSON(w, 200, map[string]any{"artifacts": artifacts, "count": len(artifacts)})
	})

	// Activation chain: trace how a specific knowledge item influenced agent decisions.
	mux.HandleFunc("GET /v1/workspace/knowledge/{knowledgeID}/chain", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		knowledgeID := r.PathValue("knowledgeID")
		project := r.URL.Query().Get("project")
		if project == "" {
			writeError(w, 422, errors.New("project query param is required"))
			return
		}
		trajectories, err := loadProjectTrajectories(r.Context(), ws, project)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		chain := agent.ExtractActivationChain(knowledgeID, trajectories)
		writeJSON(w, 200, chain)
	})

	// All activation chains for a project.
	mux.HandleFunc("GET /v1/workspace/projects/{projectID}/chains", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		projectID := r.PathValue("projectID")
		trajectories, err := loadProjectTrajectories(r.Context(), ws, projectID)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		chains := agent.ExtractAllActivationChains(trajectories)
		slog.Info("activation chains", "project", projectID, "runs", len(trajectories), "chains", len(chains))
		writeJSON(w, 200, map[string]any{"chains": chains, "count": len(chains)})
	})

	mux.HandleFunc("GET /v1/workspace/tasks/{taskID}/runs", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		runs, err := ws.ListRuns(r.Context(), r.PathValue("taskID"))
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"runs": runs})
	})

	// Providers
	// Catalog sync (providermodels.go): mirrors workspace_provider.models
	// with the provider's own GET /models listing — a background loop on a
	// schedule, a hook right after save, and manual refresh/probe endpoints.
	modelSync := NewProviderModelSync(ws, func(ctx context.Context, ref string) (string, error) {
		return resolveProviderAPIKey(ctx, ws, ref, secretMasterKey)
	}, log)
	modelSync.RegisterRoutes(mux, gate)
	go modelSync.Loop(ctx, providerModelsRefreshInterval(log))
	mux.HandleFunc("GET /v1/workspace/providers", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		providers, err := ws.ListProvidersVisible(r.Context(), visibleUnits(r))
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"providers": providers})
	})
	mux.HandleFunc("POST /v1/workspace/providers", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleOperator) {
			return
		}
		var req workspace.CreateProviderRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		if strings.TrimSpace(req.Name) == "" || strings.TrimSpace(req.BaseURL) == "" {
			writeError(w, 422, errors.New("name and base_url are required"))
			return
		}
		if req.MaxConcurrentRequests < 0 || req.MaxConcurrentRequests > 128 {
			writeError(w, 422, errors.New("max_concurrent_requests must be between 1 and 128"))
			return
		}
		if req.Auth != "" && req.Auth != workspace.ProviderAuthAnthropicOAuth {
			writeError(w, 422, fmt.Errorf("unknown auth kind %q (supported: %s)", req.Auth, workspace.ProviderAuthAnthropicOAuth))
			return
		}
		if req.ID == "" {
			req.ID = "prov-" + shortID()
		}
		provider := &workspace.Provider{ID: req.ID, Name: req.Name, BaseURL: req.BaseURL, APIKeyRef: req.APIKeyRef, Auth: req.Auth, Models: req.Models, Labels: req.Labels, ModelLimits: req.ModelLimits, MaxConcurrentRequests: req.MaxConcurrentRequests, OrgUnitID: req.OrgUnitID}
		// An operator who typed a model list curated it: tag the row so the
		// background loop never overwrites it. An empty list means "discover
		// from the provider" — sync starts right after the row lands.
		if len(provider.Models) > 0 {
			provider.Labels = markProviderModelsSource(provider.Labels, providerModelsManual)
		}
		if err := ws.CreateProvider(r.Context(), provider); err != nil {
			writeError(w, 500, err)
			return
		}
		if len(provider.Models) == 0 {
			modelSync.RefreshAsync(ctx, provider.ID)
		}
		writeJSON(w, 201, provider)
	})
	mux.HandleFunc("GET /v1/workspace/providers/{providerID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		provider, err := ws.GetProvider(r.Context(), r.PathValue("providerID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if !workspace.OrgVisible(provider.OrgUnitID, visibleUnits(r)) {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		writeJSON(w, 200, provider)
	})
	mux.HandleFunc("PUT /v1/workspace/providers/{providerID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleOperator) {
			return
		}
		var req workspace.CreateProviderRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		if req.MaxConcurrentRequests < 0 || req.MaxConcurrentRequests > 128 {
			writeError(w, 422, errors.New("max_concurrent_requests must be between 1 and 128"))
			return
		}
		if req.Auth != "" && req.Auth != workspace.ProviderAuthAnthropicOAuth {
			writeError(w, 422, fmt.Errorf("unknown auth kind %q (supported: %s)", req.Auth, workspace.ProviderAuthAnthropicOAuth))
			return
		}
		provider := workspace.Provider{ID: r.PathValue("providerID"), Name: req.Name, BaseURL: req.BaseURL, APIKeyRef: req.APIKeyRef, Auth: req.Auth, Models: req.Models, Labels: req.Labels, ModelLimits: req.ModelLimits, MaxConcurrentRequests: req.MaxConcurrentRequests}
		// Editing config must not silently re-scope a provider: bindings change
		// only through the admin binding endpoint.
		if prev, err := ws.GetProvider(r.Context(), provider.ID); err == nil {
			provider.OrgUnitID = prev.OrgUnitID
		}
		// Same catalog-ownership contract as create: a non-empty model list is
		// a curated one (loop must not touch it), an empty list returns the
		// provider to auto-discovery.
		if len(provider.Models) > 0 {
			provider.Labels = markProviderModelsSource(provider.Labels, providerModelsManual)
		} else {
			delete(provider.Labels, providerModelsSourceLabel)
		}
		if err := ws.UpdateProvider(r.Context(), provider); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if len(provider.Models) == 0 {
			modelSync.RefreshAsync(ctx, provider.ID)
		}
		writeJSON(w, 200, provider)
	})
	mux.HandleFunc("DELETE /v1/workspace/providers/{providerID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleOperator) {
			return
		}
		if err := ws.DeleteProvider(r.Context(), r.PathValue("providerID")); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"deleted": true})
	})

	// Model routing: which provider serves a model for a project. The kernel's
	// call_model activity hits this on the hot path (60s TTL cache on the
	// caller side) to route non-default models to the right provider instead
	// of falling back to the env provider with a swapped model name.
	// providerLabel renders a provider for human-facing errors: the display
	// name as it appears in the UI — the raw id is meaningless in the chat.
	providerLabel := func(name, id string) string {
		if strings.TrimSpace(name) == "" {
			return id // an unnamed provider is misconfigured; the id is the only handle left
		}
		return name
	}
	mux.HandleFunc("GET /v1/workspace/model-config", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		model := strings.TrimSpace(r.URL.Query().Get("model"))
		if model == "" {
			writeError(w, 422, errors.New("model is required"))
			return
		}
		project := strings.TrimSpace(r.URL.Query().Get("project"))
		// provider pins the agent's explicit choice (docs/agents.md §routing):
		// only that provider is a candidate — a duplicate-model match on any
		// other provider must not hijack a pinned call.
		pinnedProvider := strings.TrimSpace(r.URL.Query().Get("provider"))
		// Scope routing to the project's org units; an empty (non-nil) slice
		// keeps ListProvidersVisible filtering to global providers only — a
		// project without org links must not borrow providers from random
		// departments.
		units := []string{}
		if project != "" {
			linked, err := ws.ProjectOrgUnits(r.Context(), project)
			if err != nil {
				writeError(w, 500, err)
				return
			}
			units = linked
		}
		providers, err := ws.ListProvidersVisible(r.Context(), units)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		disabledHit := false
		pinnedSeen := false
		pinnedName := ""
		pinnedDisabled := false
		for _, p := range providers {
			if pinnedProvider != "" && p.ID == pinnedProvider {
				pinnedSeen, pinnedName, pinnedDisabled = true, p.Name, !p.Enabled
			}
			// The uniform switch (the trigger/MCP pattern): a disabled provider
			// does not serve calls — and if it was the only one serving this
			// model, the caller gets a loud 409 instead of a silent fallback.
			if !p.Enabled {
				for _, m := range p.Models {
					if m == model {
						disabledHit = true
					}
				}
				continue
			}
			// A pinned call only considers its own provider: the first-match
			// search across unrelated providers is exactly the hijack the pin
			// exists to prevent.
			if pinnedProvider != "" && p.ID != pinnedProvider {
				continue
			}
			for _, m := range p.Models {
				if m == model {
					apiKey, kErr := resolveProviderAPIKey(r.Context(), ws, p.APIKeyRef, secretMasterKey)
					if kErr != nil {
						// Routing found a provider but its credential did not resolve —
						// a misconfigured secret must surface as an error, not as a
						// silent fallback to the env provider.
						writeError(w, 502, fmt.Errorf("provider %s credential: %w", providerLabel(p.Name, p.ID), kErr))
						return
					}
					payload := map[string]any{"provider_id": p.ID, "provider_name": p.Name, "base_url": p.BaseURL, "model": m, "max_concurrent_requests": p.EffectiveMaxConcurrentRequests()}
					// The credential kind rides along: anthropic_oauth tells the
					// kernel to build a Messages-wire client (client_anthropic.go).
					if p.Auth != "" {
						payload["auth"] = p.Auth
					}
					// Per-model caps ride the routing answer (docs/agents.md §routing):
					// the kernel default output ceiling is a conservative floor, a
					// capable model carries its own.
					if limit, ok := p.ModelLimits[m]; ok && limit.MaxOutputTokens > 0 {
						payload["max_output_tokens"] = limit.MaxOutputTokens
					}
					// Plaintext credentials leave the process only for the kernel's
					// service principal (the call_model hot path). Human callers get
					// the routing answer with the reference, not the key — the same
					// boundary the secret resolve endpoint enforces.
					if principal, ok := controlplane.FromContext(r.Context()); ok && principal.Subject == "kernel-internal" {
						payload["api_key"] = apiKey
					} else {
						payload["api_key_ref"] = p.APIKeyRef
					}
					writeJSON(w, 200, payload)
					return
				}
			}
		}
		if pinnedProvider != "" {
			// Human-readable provider identity in every routing refusal: a raw
			// provider id means nothing in the chat (the 2026-11-09 report). When
			// the pinned row is outside the project's visible set its name is
			// resolved by id anyway — the operator owns the pin, the message
			// just has to be readable.
			if pinnedDisabled {
				writeError(w, 409, fmt.Errorf("the agent's provider %s is disabled — enable it in Providers", providerLabel(pinnedName, pinnedProvider)))
				return
			}
			if !pinnedSeen {
				// Three different diseases shared one message: the provider
				// deleted, the model missing from its list, and — the case that
				// actually bites — the provider alive and serving the model but
				// NOT visible to this project (its org-unit binding does not
				// cover the run's project). GetProvider resolves the truth
				// regardless of visibility, so the fix can name the real cause:
				// delete vs model-list edit vs the org binding to fix or clear.
				pinnedName = pinnedProvider
				if p, pErr := ws.GetProvider(r.Context(), pinnedProvider); pErr == nil {
					pinnedName = p.Name
					serves := false
					for _, m := range p.Models {
						if m == model {
							serves = true
							break
						}
					}
					if !serves {
						writeError(w, 404, fmt.Errorf("the agent's provider %s does not list model %q — add the model to the provider (Providers) or switch the agent to a served model", providerLabel(pinnedName, pinnedProvider), model))
						return
					}
					if p.OrgUnitID != "" {
						writeError(w, 404, fmt.Errorf("the agent's provider %s serves model %q but is bound to org unit %q — this project cannot see it; bind the provider to this project's org unit, set the binding to «вся инсталляция», or switch the agent to a visible provider", providerLabel(pinnedName, pinnedProvider), model, p.OrgUnitID))
						return
					}
				}
				writeError(w, 404, fmt.Errorf("the agent's provider %s does not serve model %q (or the provider was deleted) — fix the provider's model list or pick another model", providerLabel(pinnedName, pinnedProvider), model))
				return
			}
			writeError(w, 404, fmt.Errorf("the agent's provider %s does not serve model %q — fix the provider's model list or pick another model", providerLabel(pinnedName, pinnedProvider), model))
			return
		}
		if disabledHit {
			writeError(w, 409, fmt.Errorf("the provider serving model %q is disabled; enable it in Providers", model))
			return
		}
		writeError(w, 404, fmt.Errorf("no visible provider serves model %q", model))
	})

	// Triggers (docs/org-structure.md §18, §21): org-scoped, optionally bound
	// to an execution identity whose allowed-lists are re-checked at every
	// automated run start.
	mux.HandleFunc("GET /v1/workspace/triggers", func(w http.ResponseWriter, r *http.Request) {
		// Cross-project listing (docs/activity-scoping.md §5): the project
		// filter is optional — an absent filter shows every project the
		// principal may see (visible projects ∩ org-unit bindings), a concrete
		// one behaves like the per-project route.
		principal, allowed := gate.AllowQuery(w, r, controlplane.RoleReader, r.URL.Query().Get("project"))
		if !allowed {
			return
		}
		var projects []string // nil = no project constraint
		if project := r.URL.Query().Get("project"); project != "" {
			projects = []string{project}
		} else if visible, all := principal.AllowedProjects(); !all {
			projects = visible // possibly empty: the store's ANY-list then matches nothing
		}
		triggers, err := ws.ListTriggersScoped(r.Context(), projects)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		if units := visibleUnits(r); units != nil {
			visible := make([]workspace.Trigger, 0, len(triggers))
			for _, t := range triggers {
				if workspace.OrgVisible(t.OrgUnitID, units) {
					visible = append(visible, t)
				}
			}
			triggers = visible
		}
		writeJSON(w, 200, map[string]any{"triggers": triggers})
	})
	mux.HandleFunc("GET /v1/workspace/projects/{projectID}/triggers", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		triggers, err := ws.ListTriggers(r.Context(), r.PathValue("projectID"))
		if err != nil {
			writeError(w, 500, err)
			return
		}
		if units := visibleUnits(r); units != nil {
			visible := make([]workspace.Trigger, 0, len(triggers))
			for _, t := range triggers {
				if workspace.OrgVisible(t.OrgUnitID, units) {
					visible = append(visible, t)
				}
			}
			triggers = visible
		}
		writeJSON(w, 200, map[string]any{"triggers": triggers})
	})
	mux.HandleFunc("POST /v1/workspace/triggers", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req workspace.Trigger
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		// Some clients (historically the UI) send the config double-encoded —
		// a JSON string holding the document. Unwrap before storing: every
		// consumer unmarshals the config into a struct.
		req.Config = unwrapJSONString(req.Config)
		// Event triggers carry a constructor the listener evaluates (eventtriggers.go):
		// a malformed one must fail at save, not silently never-match.
		if req.Type == "event" {
			if err := validateEventTriggerConfig(req.Config); err != nil {
				writeError(w, 422, err)
				return
			}
		}
		if req.ID == "" {
			req.ID = slugify(req.Name) + "-" + time.Now().UTC().Format("20060102-150405")
		}
		if req.Type == "" || req.ProjectID == "" {
			writeError(w, 422, errors.New("type and project_id are required"))
			return
		}
		if req.OrgUnitID != "" {
			if _, err := ws.GetOrgUnit(r.Context(), req.OrgUnitID); err != nil {
				status := 500
				if errors.Is(err, workspace.ErrNotFound) {
					status = 404
				}
				writeError(w, status, err)
				return
			}
		}
		if req.ExecutionIdentityID != "" {
			if _, err := ws.GetExecutionIdentity(r.Context(), req.ExecutionIdentityID); err != nil {
				status := 500
				if errors.Is(err, workspace.ErrNotFound) {
					status = 404
				}
				writeError(w, status, err)
				return
			}
		}
		// Save-time authorization (§21): unit, project, agent, identity.
		if err := authorizeTriggerUse(r.Context(), ws, r, &req); err != nil {
			writeError(w, 403, err)
			return
		}
		// Ownership (docs/activity-scoping.md, run visibility): the creator sees
		// the runs this trigger produces. Server-stamped, never client-supplied
		// — a spoofed created_by would widen someone's visibility.
		req.CreatedBy = requestUserID(r)
		if err := ws.CreateTrigger(r.Context(), &req); err != nil {
			writeError(w, 409, err)
			return
		}
		if err := ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditTriggerCreated, "trigger", req.ID, map[string]any{"name": req.Name, "project_id": req.ProjectID, "org_unit_id": req.OrgUnitID, "execution_identity_id": req.ExecutionIdentityID}); err != nil {
			log.Warn("audit trigger create", "error", err)
		}
		writeJSON(w, 201, req)
	})
	mux.HandleFunc("GET /v1/workspace/triggers/{triggerID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		trigger, err := ws.GetTrigger(r.Context(), r.PathValue("triggerID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if !workspace.OrgVisible(trigger.OrgUnitID, visibleUnits(r)) {
			// Hidden triggers read as absent — existence is not leaked.
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		writeJSON(w, 200, trigger)
	})
	mux.HandleFunc("PUT /v1/workspace/triggers/{triggerID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		existing, err := ws.GetTrigger(r.Context(), r.PathValue("triggerID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if !workspace.OrgVisible(existing.OrgUnitID, visibleUnits(r)) {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		// Partial update: only the keys present in the payload change the
		// trigger — a toggle that sends {enabled} must not wipe name, agent or
		// identity. org_unit_id is ignored here: re-scoping goes through the
		// admin binding endpoint like every other resource.
		var body map[string]json.RawMessage
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body); err != nil {
			writeError(w, 400, err)
			return
		}
		hasString := func(key string) (string, bool) {
			raw, ok := body[key]
			if !ok {
				return "", false
			}
			var s string
			if json.Unmarshal(raw, &s) != nil {
				return "", false
			}
			return s, true
		}
		if v, ok := hasString("name"); ok && v != "" {
			existing.Name = v
		}
		if v, ok := hasString("agent_id"); ok {
			existing.AgentID = v
		}
		// Moving between projects is explicit: a trigger is born in whatever
		// project the creator had selected, and the name/config text may claim
		// another — the row's project_id is the truth. authorizeTriggerUse below
		// re-checks the new target. The webhook route embeds the project
		// (POST /v1/workspace/webhook/{projectID}/{path}), so the caller must
		// repoint the external system to the new URL; the per-trigger token
		// hash lives in the config and survives the move.
		if v, ok := hasString("project_id"); ok && v != "" && v != existing.ProjectID {
			existing.ProjectID = v
		}
		if v, ok := hasString("type"); ok && v != "" {
			existing.Type = v
		}
		if v, ok := hasString("execution_identity_id"); ok {
			if v != "" {
				if _, err := ws.GetExecutionIdentity(r.Context(), v); err != nil {
					status := 500
					if errors.Is(err, workspace.ErrNotFound) {
						status = 404
					}
					writeError(w, status, err)
					return
				}
			}
			existing.ExecutionIdentityID = v
		}
		if raw, ok := body["enabled"]; ok {
			_ = json.Unmarshal(raw, &existing.Enabled)
		}
		// The per-trigger delivery token hash is managed exclusively through
		// the /webhook-token endpoints. A config round-trip from a form that
		// never saw the real hash must neither clobber nor forge it: capture
		// the stored hash before the config replacement and restore it after.
		storedWebhookTokenHash := webhookStoredTokenHash(existing.Config)
		if raw, ok := body["config"]; ok && string(raw) != "null" {
			var cfg json.RawMessage
			if json.Unmarshal(raw, &cfg) == nil && len(cfg) > 0 {
				// Tolerate double-encoded configs (JSON string holding the
				// document) the same way create does.
				existing.Config = unwrapJSONString(cfg)
			}
		}
		existing.Config = preserveWebhookTokenHash(existing.Config, storedWebhookTokenHash, existing.Type)
		// Same constructor validation as create: a type flip to event (or a bad
		// config edit) fails here, not silently in the listener.
		if existing.Type == "event" {
			if err := validateEventTriggerConfig(existing.Config); err != nil {
				writeError(w, 422, err)
				return
			}
		}
		// Re-authorize the merged trigger (§21): agent/identity may have changed.
		if err := authorizeTriggerUse(r.Context(), ws, r, &existing); err != nil {
			writeError(w, 403, err)
			return
		}
		if err := ws.UpdateTrigger(r.Context(), existing); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if err := ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditTriggerUpdated, "trigger", existing.ID, map[string]any{"name": existing.Name, "agent_id": existing.AgentID, "execution_identity_id": existing.ExecutionIdentityID, "enabled": existing.Enabled}); err != nil {
			log.Warn("audit trigger update", "error", err)
		}
		writeJSON(w, 200, existing)
	})
	// Per-trigger webhook delivery token (operator only): generate a fresh
	// "whk_…" credential whose sha256 hash lands in the trigger config. The
	// raw token is returned exactly once — losing it means regenerating. The
	// token authorizes deliveries to THIS trigger's endpoint only and is safe
	// to hand to external systems (TFS/Azure DevOps, CI, chat bots) without
	// exposing a workspace principal. DELETE revokes it.
	mux.HandleFunc("POST /v1/workspace/triggers/{triggerID}/webhook-token", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleOperator) {
			return
		}
		trigger, err := ws.GetTrigger(r.Context(), r.PathValue("triggerID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if !workspace.OrgVisible(trigger.OrgUnitID, visibleUnits(r)) {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		if trigger.Type != "webhook" {
			writeError(w, 422, errors.New("delivery tokens exist only for webhook triggers"))
			return
		}
		var cfg workspace.WebhookConfig
		if err := json.Unmarshal(trigger.Config, &cfg); err != nil {
			writeError(w, 422, errors.New("trigger config is not valid webhook config"))
			return
		}
		random := make([]byte, 32)
		if _, err := rand.Read(random); err != nil {
			writeError(w, 500, err)
			return
		}
		token := "whk_" + base64.RawURLEncoding.EncodeToString(random)
		digest := sha256.Sum256([]byte(token))
		cfg.AuthTokenHash = hex.EncodeToString(digest[:])
		merged, mErr := json.Marshal(cfg)
		if mErr != nil {
			writeError(w, 500, mErr)
			return
		}
		trigger.Config = merged
		if err := ws.UpdateTrigger(r.Context(), trigger); err != nil {
			writeError(w, 500, err)
			return
		}
		if err := ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditTriggerUpdated, "trigger", trigger.ID, map[string]any{"webhook_token": "generated"}); err != nil {
			log.Warn("audit webhook token generate", "error", err)
		}
		writeJSON(w, 200, map[string]any{"trigger_id": trigger.ID, "token": token})
	})
	mux.HandleFunc("DELETE /v1/workspace/triggers/{triggerID}/webhook-token", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleOperator) {
			return
		}
		trigger, err := ws.GetTrigger(r.Context(), r.PathValue("triggerID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if !workspace.OrgVisible(trigger.OrgUnitID, visibleUnits(r)) {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		var cfg workspace.WebhookConfig
		if json.Unmarshal(trigger.Config, &cfg) != nil || cfg.AuthTokenHash == "" {
			writeJSON(w, 200, map[string]any{"trigger_id": trigger.ID, "revoked": false})
			return
		}
		cfg.AuthTokenHash = ""
		merged, mErr := json.Marshal(cfg)
		if mErr != nil {
			writeError(w, 500, mErr)
			return
		}
		trigger.Config = merged
		if err := ws.UpdateTrigger(r.Context(), trigger); err != nil {
			writeError(w, 500, err)
			return
		}
		if err := ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditTriggerUpdated, "trigger", trigger.ID, map[string]any{"webhook_token": "revoked"}); err != nil {
			log.Warn("audit webhook token revoke", "error", err)
		}
		writeJSON(w, 200, map[string]any{"trigger_id": trigger.ID, "revoked": true})
	})
	mux.HandleFunc("DELETE /v1/workspace/triggers/{triggerID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleOperator) {
			return
		}
		trigger, err := ws.GetTrigger(r.Context(), r.PathValue("triggerID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if !workspace.OrgVisible(trigger.OrgUnitID, visibleUnits(r)) {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		if err := ws.DeleteTrigger(r.Context(), r.PathValue("triggerID")); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if err := ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditTriggerDeleted, "trigger", trigger.ID, map[string]any{"name": trigger.Name, "project_id": trigger.ProjectID}); err != nil {
			log.Warn("audit trigger delete", "error", err)
		}
		writeJSON(w, 200, map[string]bool{"deleted": true})
	})

	// POST /v1/workspace/triggers/{triggerID}/test — тестовый прогон триггера
	// с демо-данными (отладка из карточки в UI). Тот же боевой путь, что у
	// реальных срабатываний (агент → конфиг → политика → авторизация →
	// задача → workflow → строка рана), но: демо-payload вместо реальной
	// доставки, выключенный триггер тестируется (в этом и смысл), уникальный
	// по времени task id — повторные тесты не дедуплицируются, source="test"
	// во всех журнальных событиях — лента доставок отличает тест от боя.
	mux.HandleFunc("POST /v1/workspace/triggers/{triggerID}/test", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		trigger, err := ws.GetTrigger(r.Context(), r.PathValue("triggerID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if !workspace.OrgVisible(trigger.OrgUnitID, visibleUnits(r)) {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		// Демо-payload: присланный из UI или честный дефолт по типу — пустой
		// payload для webhook рендерит пустые плейсхолдеры, это скрывает ошибки
		// шаблона, поэтому дефолт показывает, что шаблон жив.
		var body struct {
			Payload map[string]any `json:"payload"`
		}
		if r.Body != nil {
			_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body)
		}
		demo := body.Payload
		if demo == nil {
			demo = map[string]any{"demo": true, "message": "Test delivery from the triggers UI"}
		}
		prompt, pErr := triggerTestPrompt(trigger, demo, requestUserID(r))
		if pErr != nil {
			writeError(w, 422, pErr)
			return
		}
		now := time.Now().UTC()
		taskID := "trigger-" + trigger.ID + "-test-" + now.Format("20060102-150405")
		input := agent.RunInput{RunID: taskID + "-" + now.Format("150405"), Project: trigger.ProjectID, TaskID: taskID, Prompt: prompt}
		input.ActorID = "test-" + trigger.ID
		emitOutcome := func(kind, reason string, identityID string) {
			data := map[string]any{"trigger_id": trigger.ID, "trigger_name": trigger.Name, "source": "test", "test": true}
			if reason != "" {
				data["reason"] = reason
			} else {
				data["run_id"] = input.RunID
				data["execution_identity_id"] = identityID
			}
			item := observation.Event{
				Schema: observation.Schema, EventID: "trigger/" + agent.EventScope(activities.SourceID, trigger.ProjectID, input.RunID) + "/" + kind,
				OccurredAt: time.Now().UTC(),
				Source:     observation.Source{ID: activities.SourceID, Integration: "temporality-agent-kernel", Version: "0.1"},
				Context:    observation.Context{Project: trigger.ProjectID, Run: input.RunID, Task: taskID, Actor: observation.Actor{ID: input.ActorID, Type: "trigger"}},
				Type:       "trigger." + kind, Data: data,
			}
			if err := events.Enqueue(r.Context(), item); err != nil {
				slog.Error("emit trigger test outcome", "trigger", trigger.ID, "kind", kind, "error", err)
			}
		}
		effectiveAgentID, triggerAgent, aErr := resolveRunAgent(r.Context(), ws, trigger.ProjectID, trigger.AgentID)
		if aErr != nil {
			emitOutcome("rejected", aErr.Error(), "")
			writeError(w, 422, aErr)
			return
		}
		if cfgErr := applyAgentConfig(r.Context(), ws, triggerAgent, &input); cfgErr != nil {
			emitOutcome("rejected", cfgErr.Error(), "")
			writeError(w, 409, cfgErr)
			return
		}
		applyProjectModel(r.Context(), ws, trigger.ProjectID, &input)
		policyErr := applyRunPolicy(r.Context(), ws, costPrices, trigger.ProjectID, "", trigger.OrgUnitID, &input)
		if err := activities.PrepareRun(&input); err != nil {
			emitOutcome("rejected", err.Error(), "")
			writeError(w, 422, err)
			return
		}
		// Fire-time re-authorization (§21): тест проходит те же ворота, что и
		// бой — отказ виден сразу в UI, а не после тишины.
		identityID, authErr := authorizeTriggerRun(r.Context(), ws, &trigger, effectiveAgentID, triggerAgent, &input)
		if authErr == nil {
			authErr = policyErr
		}
		if authErr != nil {
			emitOutcome("rejected", authErr.Error(), "")
			writeError(w, 403, authErr)
			return
		}
		task := &workspace.Task{ID: taskID, ProjectID: trigger.ProjectID, AgentID: trigger.AgentID, Title: "Test: " + trigger.Name, Prompt: prompt}
		if err := ws.CreateTask(r.Context(), task); err != nil {
			writeError(w, 500, err)
			return
		}
		input.Title = task.Title
		input.ExecutionIdentityID = identityID
		workflowID := workflowIDFor(activities.SourceID, trigger.ProjectID, input.RunID)
		options := client.StartWorkflowOptions{ID: workflowID, TaskQueue: taskQueue, WorkflowIDReusePolicy: enums.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE}
		attemptCtx, cancelAttempt := context.WithTimeout(r.Context(), temporalRPCTimeout())
		_, wfErr := temporalClient.ExecuteWorkflow(attemptCtx, options, "AgentRun", input)
		cancelAttempt()
		if wfErr != nil {
			emitOutcome("rejected", wfErr.Error(), "")
			writeError(w, 409, wfErr)
			return
		}
		wsRun := &workspace.Run{ID: input.RunID, TaskID: taskID, ProjectID: trigger.ProjectID, AgentID: effectiveAgentID, AgentVersion: input.AgentVersion, RunID: input.RunID, Status: "started", Model: input.Model, ExecContext: runExecContext(r.Context(), &input, effectiveAgentID, controlplane.RoleNone)}
		wsRun.ExecContext["execution_identity_id"] = identityID
		_ = ws.CreateRun(r.Context(), wsRun)
		emitOutcome("accepted", "", identityID)
		if err := ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditTriggerUpdated, "trigger", trigger.ID, map[string]any{"name": trigger.Name, "test_run": input.RunID}); err != nil {
			log.Warn("audit trigger test", "error", err)
		}
		writeJSON(w, 202, map[string]string{"trigger_id": trigger.ID, "run_id": input.RunID, "workflow_id": workflowID})
	})

	// Skills (Living Skills registry — docs/living-skills.md). Skills are
	// workspace-global: one registry shared by every project.
	mux.HandleFunc("GET /v1/workspace/skills", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		list, err := ws.ListSkillsVisible(r.Context(), visibleUnits(r))
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"skills": list, "count": len(list)})
	})
	mux.HandleFunc("POST /v1/workspace/skills", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req skillRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		skill, err := req.toSkill("")
		if err != nil {
			writeError(w, 422, err)
			return
		}
		// Skill-manifest invariant (docs/artifact-lifecycle.md §8): artifacts[]
		// may reference approved versions only — a draft or rejected work product
		// never enters an active skill.
		if err := ws.ArtifactRefsApproved(r.Context(), skill.Manifest); err != nil {
			writeError(w, 422, err)
			return
		}
		if skill.ID == "" {
			writeError(w, 422, errors.New("id is required"))
			return
		}
		if req.Draft {
			// Agent proposal for a brand-new capability: the skill appears in the
			// UI as a draft and is never served to agents until a human applies it.
			if err := ws.CreateSkillDraft(r.Context(), &skill, req.provenance(workspace.SkillOriginAgentProposal)); err != nil {
				writeError(w, 409, err)
				return
			}
			writeJSON(w, 201, skill)
			return
		}
		if err := ws.CreateSkill(r.Context(), &skill); err != nil {
			writeError(w, 409, err)
			return
		}
		writeJSON(w, 201, skill)
	})
	mux.HandleFunc("GET /v1/workspace/skills/{skillID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		skill, err := ws.GetSkill(r.Context(), r.PathValue("skillID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if !workspace.OrgVisible(skill.OrgUnitID, visibleUnits(r)) {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		// skill_inspect enrichment (docs/artifact-registry.md §3.4): manifest
		// references resolve to registry rows — title, applicability description,
		// provider — never bodies, so the agent decides whether artifact_read is
		// worth its tokens before spending them.
		response := map[string]any{}
		if raw, err := json.Marshal(skill); err == nil {
			_ = json.Unmarshal(raw, &response)
		}
		var refs struct {
			Artifacts []skills.ArtifactRef `json:"artifacts"`
		}
		if len(skill.Manifest) > 0 {
			_ = json.Unmarshal(skill.Manifest, &refs)
		}
		if len(refs.Artifacts) > 0 {
			ids := make([]string, 0, len(refs.Artifacts))
			notes := make(map[string]string, len(refs.Artifacts))
			for _, ref := range refs.Artifacts {
				ids = append(ids, ref.ID)
				if ref.Note != "" {
					notes[ref.ID] = ref.Note
				}
			}
			if rows, err := ws.ArtifactsByIDs(r.Context(), ids); err == nil {
				views := make([]map[string]any, 0, len(rows))
				for _, row := range rows {
					if !workspace.OrgVisible(row.OrgUnitID, visibleUnits(r)) {
						continue
					}
					view := map[string]any{
						"id": row.ID, "title": row.Title, "description": row.Description,
						"provider": row.Provider, "size_bytes": row.SizeBytes,
						"status": row.Status, "version": row.Version,
					}
					// Invariant warning (docs/artifact-lifecycle.md §8): a referenced
					// artifact that lost its approved version (rollback edge) must not
					// silently pass for verified — the skill keeps working, the agent
					// learns to double-check before leaning on the document.
					if row.Status != workspace.ArtifactApproved {
						view["warning"] = fmt.Sprintf("artifact is %s (v%d): not approved — treat as unverified and do not rely on it as an established rule", row.Status, row.Version)
					}
					if row.ExternalRef != "" {
						view["external_ref"] = row.ExternalRef
					}
					if notes[row.ID] != "" {
						view["note"] = notes[row.ID]
					}
					views = append(views, view)
				}
				response["artifacts"] = views
			}
		}
		writeJSON(w, 200, response)
	})
	mux.HandleFunc("PUT /v1/workspace/skills/{skillID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req skillRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		skill, err := req.toSkill(r.PathValue("skillID"))
		if err != nil {
			writeError(w, 422, err)
			return
		}
		if err := ws.ArtifactRefsApproved(r.Context(), skill.Manifest); err != nil {
			writeError(w, 422, err)
			return
		}
		// Editing content must not re-scope a skill: bindings change only
		// through the admin binding endpoint, so the payload value is ignored
		// entirely and the previous binding is preserved.
		if prev, err := ws.GetSkill(r.Context(), skill.ID); err == nil {
			skill.OrgUnitID = prev.OrgUnitID
		}
		if err := ws.UpdateSkill(r.Context(), &skill); err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, skill)
	})
	mux.HandleFunc("DELETE /v1/workspace/skills/{skillID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleOperator) {
			return
		}
		if err := ws.DeleteSkill(r.Context(), r.PathValue("skillID")); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"deleted": true})
	})
	// Skill creation wizard: natural language in, structured draft out.
	// skill.yaml stays an internal artifact — the user never edits it directly.
	mux.HandleFunc("POST /v1/workspace/skills/draft", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req struct {
			Description string `json:"description"`
			Final       bool   `json:"final"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		if strings.TrimSpace(req.Description) == "" {
			writeError(w, 422, errors.New("description is required"))
			return
		}
		modelClient := wizardModelClient(w, r)
		if modelClient == nil {
			return
		}
		draft, err := agent.BuildSkillDraft(r.Context(), modelClient, req.Description, activities.ToolsSummary(), req.Final)
		if err != nil {
			writeError(w, 502, err)
			return
		}
		writeJSON(w, 200, draft)
	})
	mux.HandleFunc("GET /v1/workspace/skills/{skillID}/versions", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		versions, err := ws.ListSkillVersions(r.Context(), r.PathValue("skillID"))
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"versions": versions})
	})
	// Propose a new draft version for an existing skill without touching the
	// current revision (docs/knowledge-evolution.md Wave A). Used by the
	// skill_propose agent tool; the draft goes live only via the apply endpoint.
	mux.HandleFunc("POST /v1/workspace/skills/{skillID}/versions", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req skillRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		skill, err := req.toSkill(r.PathValue("skillID"))
		if err != nil {
			writeError(w, 422, err)
			return
		}
		if err := ws.ArtifactRefsApproved(r.Context(), skill.Manifest); err != nil {
			writeError(w, 422, err)
			return
		}
		// The manifest's own version stays advisory: an empty request version
		// picks the next free patch, an occupied one is a conflict.
		version, err := ws.ProposeSkillVersion(r.Context(), skill.ID, req.Version, skill.Markdown, skill.Manifest, req.provenance(workspace.SkillOriginAgentProposal))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			if errors.Is(err, workspace.ErrConflict) {
				writeError(w, 409, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 201, version)
	})
	// Apply a version: drafts become the current revision, applying an older
	// active version is the rollback path (docs/living-skills.md §24).
	mux.HandleFunc("POST /v1/workspace/skills/{skillID}/versions/{version}/apply", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		skillID, version := r.PathValue("skillID"), r.PathValue("version")
		skill, applied, err := ws.ApplySkillVersion(r.Context(), skillID, version)
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		emitSkillLifecycleEvent(r.Context(), observationURL, os.Getenv("TEMPORALITY_API_TOKEN"), "skill.applied", skillID, skill.Name, applied, actorFromRequest(r))
		writeJSON(w, 200, skill)
	})
	// Reject a draft proposal (docs/living-skills.md §23): the version stays in
	// history as rejected and can no longer be applied. Human-driven path —
	// agents propose, people decide.
	mux.HandleFunc("POST /v1/workspace/skills/{skillID}/versions/{version}/reject", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		skillID, version := r.PathValue("skillID"), r.PathValue("version")
		rejected, err := ws.RejectSkillVersion(r.Context(), skillID, version)
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			if errors.Is(err, workspace.ErrConflict) {
				writeError(w, 409, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		skill, _ := ws.GetSkill(r.Context(), skillID)
		emitSkillLifecycleEvent(r.Context(), observationURL, os.Getenv("TEMPORALITY_API_TOKEN"), "skill.rejected", skillID, skill.Name, rejected, actorFromRequest(r))
		writeJSON(w, 200, rejected)
	})
	mux.HandleFunc("POST /v1/workspace/skills/{skillID}/validate", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		var req skillRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		_, issues := req.parse()
		writeJSON(w, 200, map[string]any{"valid": len(issues) == 0, "issues": issues})
	})
	mux.HandleFunc("GET /v1/workspace/skills/{skillID}/executions", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		limit := 0
		if parsed, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil {
			limit = parsed
		}
		executions, err := ws.ListSkillExecutions(r.Context(), r.PathValue("skillID"), limit)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"executions": executions})
	})
	mux.HandleFunc("GET /v1/workspace/skills/{skillID}/memory", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		skill, err := ws.GetSkill(r.Context(), r.PathValue("skillID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		memory, err := skillMemory(r.Context(), observationURL, os.Getenv("TEMPORALITY_API_TOKEN"), skill.ID)
		if err != nil {
			writeError(w, 502, err)
			return
		}
		writeJSON(w, 200, map[string]any{"memory": memory})
	})

	// Skill evaluation suites and runs (docs/living-skills.md §29).
	mux.HandleFunc("GET /v1/workspace/skills/{skillID}/evaluation-suite", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		suite, err := ws.GetEvaluationSuite(r.Context(), r.PathValue("skillID"))
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, suite)
	})
	mux.HandleFunc("PUT /v1/workspace/skills/{skillID}/evaluation-suite", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var suite workspace.EvaluationSuite
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&suite); err != nil {
			writeError(w, 400, err)
			return
		}
		if len(suite.Cases) > 16 {
			writeError(w, 422, errors.New("at most 16 evaluation cases are supported"))
			return
		}
		for i, c := range suite.Cases {
			if strings.TrimSpace(c.Input) == "" {
				writeError(w, 422, fmt.Errorf("case %d: input is required", i+1))
				return
			}
		}
		skillID := r.PathValue("skillID")
		if _, err := ws.GetSkill(r.Context(), skillID); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if err := ws.SaveEvaluationSuite(r.Context(), skillID, suite.Cases); err != nil {
			writeError(w, 500, err)
			return
		}
		saved, _ := ws.GetEvaluationSuite(r.Context(), skillID)
		writeJSON(w, 200, saved)
	})
	// POST runs the suite synchronously (one grounded model call per case) and
	// records the run; GET lists run history. The internal record sink lives at
	// .../evaluation-runs so the evaluator's loopback write cannot recurse into
	// a fresh evaluation.
	mux.HandleFunc("POST /v1/workspace/skills/{skillID}/evaluation-runs", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var run workspace.EvaluationRun
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&run); err != nil {
			writeError(w, 400, err)
			return
		}
		run.SkillID = r.PathValue("skillID")
		if run.SkillVersion == "" {
			writeError(w, 422, errors.New("skill_version is required"))
			return
		}
		if err := ws.RecordEvaluationRun(r.Context(), &run); err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 201, run)
	})
	mux.HandleFunc("POST /v1/workspace/skills/{skillID}/evaluations", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		skillID := r.PathValue("skillID")
		var req struct {
			Version string `json:"version"`
		}
		if r.ContentLength > 0 {
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
				writeError(w, 400, err)
				return
			}
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
		defer cancel()
		project := r.URL.Query().Get("project")
		if _, err := activities.RunSkillEvaluation(ctx, project, skillID, req.Version); err != nil {
			writeError(w, 422, err)
			return
		}
		runs, err := ws.ListEvaluationRuns(r.Context(), skillID, 1)
		if err != nil || len(runs) == 0 {
			writeError(w, 500, errors.New("evaluation ran but the result could not be read back"))
			return
		}
		writeJSON(w, 200, runs[0])
	})
	mux.HandleFunc("GET /v1/workspace/skills/{skillID}/evaluations", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		runs, err := ws.ListEvaluationRuns(r.Context(), r.PathValue("skillID"), 0)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"runs": runs})
	})

	// Agent teams (docs/agent-teams.md Wave A): versioned definitions of
	// multi-agent compositions. The manifest (protocol + role slots) is data;
	// the runtime compiles it into plan/delegate (Wave B). Users edit the
	// structured form — team.yaml never surfaces as a user-facing format.
	// Team creation wizard (docs/agent-teams.md §6, wave E): natural language
	// in, a structured manifest draft out. Like the skill builder it creates
	// nothing — the draft only prefills the form, saving goes through the
	// regular team endpoints below.
	mux.HandleFunc("POST /v1/workspace/teams/builder", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req struct {
			Description string `json:"description"`
			Final       bool   `json:"final"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		if strings.TrimSpace(req.Description) == "" {
			writeError(w, 422, errors.New("description is required"))
			return
		}
		// The roster grounds fixed bindings and skill requirements in agents
		// this viewer can actually see (same visibility as launch resolution).
		rosterAgents, rErr := ws.ListAgentsVisible(r.Context(), candidateVisibleUnits(r))
		if rErr != nil {
			writeError(w, 500, fmt.Errorf("list roster agents: %w", rErr))
			return
		}
		// Same onboarding fallback as the other wizards: without an env gateway
		// the draft model comes from the workspace provider registry.
		modelClient := wizardModelClient(w, r)
		if modelClient == nil {
			return
		}
		draft, err := agent.BuildTeamDraft(r.Context(), modelClient, req.Description, agent.FormatTeamRoster(rosterAgents), req.Final)
		if err != nil {
			writeError(w, 502, err)
			return
		}
		writeJSON(w, 200, draft)
	})
	mux.HandleFunc("GET /v1/workspace/teams", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		list, err := ws.ListTeamsVisible(r.Context(), visibleUnits(r))
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"teams": list, "count": len(list)})
	})
	mux.HandleFunc("POST /v1/workspace/teams", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req teamRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		team, prov, err := req.toTeam("")
		if err != nil {
			writeError(w, 422, err)
			return
		}
		if team.ID == "" {
			writeError(w, 422, errors.New("id is required"))
			return
		}
		if req.Draft {
			if err := ws.CreateTeamDraft(r.Context(), &team, prov); err != nil {
				writeError(w, 409, err)
				return
			}
			_ = ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditTeamCreated, "team", team.ID, map[string]any{"name": team.Name, "draft": true})
			writeJSON(w, 201, team)
			return
		}
		if err := ws.CreateTeam(r.Context(), &team); err != nil {
			writeError(w, 409, err)
			return
		}
		_ = ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditTeamCreated, "team", team.ID, map[string]any{"name": team.Name, "version": team.Version})
		writeJSON(w, 201, team)
	})
	mux.HandleFunc("GET /v1/workspace/teams/{teamID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		team, err := ws.GetTeam(r.Context(), r.PathValue("teamID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if !workspace.OrgVisible(team.OrgUnitID, visibleUnits(r)) {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		writeJSON(w, 200, team)
	})
	mux.HandleFunc("PUT /v1/workspace/teams/{teamID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req teamRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		team, _, err := req.toTeam(r.PathValue("teamID"))
		if err != nil {
			writeError(w, 422, err)
			return
		}
		// Editing content must not re-scope a team: bindings change only
		// through the admin binding endpoint (same rule as skills).
		if prev, err := ws.GetTeam(r.Context(), team.ID); err == nil {
			team.OrgUnitID = prev.OrgUnitID
		}
		if err := ws.UpdateTeam(r.Context(), &team); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		_ = ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditTeamUpdated, "team", team.ID, map[string]any{"version": team.Version})
		writeJSON(w, 200, team)
	})
	mux.HandleFunc("DELETE /v1/workspace/teams/{teamID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleOperator) {
			return
		}
		if err := ws.DeleteTeam(r.Context(), r.PathValue("teamID")); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		_ = ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditTeamDeleted, "team", r.PathValue("teamID"), nil)
		writeJSON(w, 200, map[string]bool{"deleted": true})
	})
	mux.HandleFunc("GET /v1/workspace/teams/{teamID}/versions", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		versions, err := ws.ListTeamVersions(r.Context(), r.PathValue("teamID"))
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"versions": versions})
	})
	mux.HandleFunc("GET /v1/workspace/teams/{teamID}/versions/{version}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		version, err := ws.GetTeamVersion(r.Context(), r.PathValue("teamID"), r.PathValue("version"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, version)
	})
	mux.HandleFunc("POST /v1/workspace/teams/{teamID}/versions", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req teamVersionRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		if err := workspace.ValidateTeamManifest(req.Manifest); err != nil {
			writeError(w, 422, err)
			return
		}
		version, err := ws.ProposeTeamVersion(r.Context(), r.PathValue("teamID"), req.Version, req.Manifest, req.provenance())
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			if errors.Is(err, workspace.ErrConflict) {
				writeError(w, 409, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		_ = ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditTeamVersionProposed, "team", r.PathValue("teamID"), map[string]any{"version": version.Version, "origin": version.Origin})
		writeJSON(w, 201, version)
	})
	mux.HandleFunc("POST /v1/workspace/teams/{teamID}/versions/{version}/apply", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		team, _, err := ws.ApplyTeamVersion(r.Context(), r.PathValue("teamID"), r.PathValue("version"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			if errors.Is(err, workspace.ErrConflict) {
				writeError(w, 409, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		_ = ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditTeamVersionApplied, "team", team.ID, map[string]any{"version": team.Version})
		writeJSON(w, 200, team)
	})
	mux.HandleFunc("POST /v1/workspace/teams/{teamID}/versions/{version}/reject", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		version, err := ws.RejectTeamVersion(r.Context(), r.PathValue("teamID"), r.PathValue("version"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			if errors.Is(err, workspace.ErrConflict) {
				writeError(w, 409, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		_ = ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditTeamVersionRejected, "team", r.PathValue("teamID"), map[string]any{"version": version.Version})
		writeJSON(w, 200, version)
	})

	// Version telemetry (docs/agent-teams.md §10–§11): per-version volume,
	// accept-first-try, rework, spend and slot disputes from the team's runs
	// in the requested project.
	mux.HandleFunc("GET /v1/workspace/teams/{teamID}/metrics", func(w http.ResponseWriter, r *http.Request) {
		project := r.URL.Query().Get("project")
		if !gate.Allow(w, r, controlplane.RoleReader, project) {
			return
		}
		costAPI.TeamMetricsHandler(w, r, r.PathValue("teamID"))
	})

	// Evolution detector (docs/agent-teams.md §11): deterministic scan for
	// slot pairs rejected again and again across runs of the current version.
	// A signal becomes a draft version (origin=agent_proposal) with the
	// evidence attached; applying stays a human decision on the Evolution tab.
	mux.HandleFunc("POST /v1/workspace/teams/{teamID}/evolution/detect", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		project := r.URL.Query().Get("project")
		teamID := r.PathValue("teamID")
		team, err := ws.GetTeam(r.Context(), teamID)
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		metrics, err := costAPI.TeamMetrics(r.Context(), project, teamID)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		signals := cost.DetectTeamEvolution(metrics, team.Version)
		if len(signals) == 0 {
			writeJSON(w, 200, map[string]any{"detected": false, "team_id": teamID, "version": team.Version})
			return
		}
		// One proposal per detection: the strongest signal, all disputes listed
		// in the change summary so the human sees the full picture.
		signal := signals[0]
		var manifest workspace.TeamManifest
		if err := json.Unmarshal(team.Manifest, &manifest); err != nil {
			writeError(w, 422, errors.New("stored team manifest is not valid JSON: "+err.Error()))
			return
		}
		enriched := false
		var problemLines []string
		for _, dispute := range cost.DisputesOf(metrics, team.Version) {
			problemLines = append(problemLines, fmt.Sprintf("%s → %s ×%d", dispute.SlotID, dispute.RejectedBy, dispute.Rejections))
		}
		for i := range manifest.Slots {
			slot := &manifest.Slots[i]
			if slot.ID != signal.Dispute.SlotID {
				continue
			}
			requirement := "Recurring reviewer expectation (evolution proposal): " + strings.TrimSpace(signal.Dispute.LastFeedback)
			if requirement == "Recurring reviewer expectation (evolution proposal): " {
				requirement += "align the output with the " + signal.Dispute.RejectedBy + " review checklist"
			}
			if !strings.Contains(slot.Contract, requirement) {
				if slot.Contract != "" {
					slot.Contract += ". " + requirement
				} else {
					slot.Contract = requirement
				}
				enriched = true
			}
		}
		if !enriched {
			// Either the contract already carries the expectation or the disputed
			// slot no longer exists — nothing to change, and an honest "no
			// proposal" beats a no-op draft.
			reason := "contract already reflects the recurring expectation"
			if signal.Dispute.SlotID != "" {
				found := false
				for i := range manifest.Slots {
					if manifest.Slots[i].ID == signal.Dispute.SlotID {
						found = true
						break
					}
				}
				if !found {
					reason = "disputed slot " + signal.Dispute.SlotID + " is no longer part of the team"
				}
			}
			writeJSON(w, 200, map[string]any{"detected": false, "team_id": teamID, "version": team.Version, "reason": reason})
			return
		}
		updated, err := json.Marshal(manifest)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		version, err := ws.ProposeTeamVersion(r.Context(), teamID, "", updated, workspace.TeamProvenance{
			Origin:          workspace.TeamOriginAgentProposal,
			SourceRuns:      signal.Dispute.SourceRuns,
			ObservedProblem: signal.ObservedProblem,
			ProposedChange:  signal.ProposedChange,
			ExpectedEffect:  signal.ExpectedEffect,
		})
		if err != nil {
			if errors.Is(err, workspace.ErrConflict) {
				writeError(w, 409, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		_ = ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditTeamVersionProposed, "team", teamID, map[string]any{"version": version.Version, "origin": version.Origin, "detector": "slot-disputes", "disputes": strings.Join(problemLines, "; ")})
		writeJSON(w, 201, map[string]any{"detected": true, "version": version})
	})

	// MCP servers (workspace-global registry; stdio / sse / http)
	mux.HandleFunc("GET /v1/workspace/mcp-servers", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		list, err := ws.ListMCPServersVisible(r.Context(), visibleUnits(r))
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"servers": list, "count": len(list)})
	})
	mux.HandleFunc("POST /v1/workspace/mcp-servers", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req mcpServerRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		if strings.TrimSpace(req.Name) == "" {
			writeError(w, 422, errors.New("name is required"))
			return
		}
		if req.ID == "" {
			req.ID = slugify(req.Name)
		}
		server := req.toServer("")
		cfg, rErr := resolveMCPConfigSecrets(r.Context(), ws, mcpConfig(server), secretMasterKey)
		if rErr != nil {
			writeError(w, 422, rErr)
			return
		}
		if err := cfg.Validate(); err != nil {
			writeError(w, 422, err)
			return
		}
		if cfg.Enabled {
			if err := activities.MCP.Apply(r.Context(), cfg); err != nil {
				writeError(w, 422, fmt.Errorf("connect MCP server: %w", err))
				return
			}
		}
		if err := ws.CreateMCPServer(r.Context(), &server); err != nil {
			writeError(w, 409, err)
			return
		}
		writeJSON(w, 201, server)
	})
	mux.HandleFunc("GET /v1/workspace/mcp-servers/{serverID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		server, err := ws.GetMCPServer(r.Context(), r.PathValue("serverID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if !workspace.OrgVisible(server.OrgUnitID, visibleUnits(r)) {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		writeJSON(w, 200, server)
	})
	mux.HandleFunc("PUT /v1/workspace/mcp-servers/{serverID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req mcpServerRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		current, err := ws.GetMCPServer(r.Context(), r.PathValue("serverID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		server := req.toServer(current.ID)
		// Editing config must not re-scope a server: bindings change only
		// through the admin binding endpoint, so the payload value is ignored
		// entirely and the previous binding is preserved.
		server.OrgUnitID = current.OrgUnitID
		cfg, rErr := resolveMCPConfigSecrets(r.Context(), ws, mcpConfig(server), secretMasterKey)
		if rErr != nil {
			writeError(w, 422, rErr)
			return
		}
		if err := cfg.Validate(); err != nil {
			writeError(w, 422, err)
			return
		}
		if cfg.Enabled {
			if err := activities.MCP.Apply(r.Context(), cfg); err != nil {
				writeError(w, 422, fmt.Errorf("connect MCP server: %w", err))
				return
			}
		} else {
			activities.MCP.Remove(cfg.ID)
		}
		if err := ws.UpdateMCPServer(r.Context(), &server); err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, server)
	})
	mux.HandleFunc("DELETE /v1/workspace/mcp-servers/{serverID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleOperator) {
			return
		}
		id := r.PathValue("serverID")
		if err := ws.DeleteMCPServer(r.Context(), id); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		activities.MCP.Remove(id)
		writeJSON(w, 200, map[string]bool{"deleted": true})
	})
	// Discover: connect with the posted config, list tools, do not persist.
	mux.HandleFunc("POST /v1/workspace/mcp-servers/discover", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req mcpServerRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		cfg, rErr := resolveMCPConfigSecrets(r.Context(), ws, mcpConfig(req.toServer("")), secretMasterKey)
		if rErr != nil {
			writeError(w, 422, rErr)
			return
		}
		if err := cfg.Validate(); err != nil {
			writeError(w, 422, err)
			return
		}
		tools, err := activities.MCP.Discover(r.Context(), cfg)
		if err != nil {
			writeError(w, 422, fmt.Errorf("connect MCP server: %w", err))
			return
		}
		writeJSON(w, 200, map[string]any{"tools": tools})
	})
	// mcp-tools aggregates tools across all registered servers for the agent tools panel.
	mux.HandleFunc("GET /v1/workspace/mcp-tools", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		writeJSON(w, 200, map[string]any{
			"servers":  activities.MCP.ServerTools(),
			"builtins": builtinToolInfo(activities),
		})
	})

	// Secrets registry (docs/secrets-management.md Phase 1): metadata CRUD for
	// humans, values write-only, resolution service-only. The plaintext value
	// never appears in any response — HasValue is the only observable signal.
	mux.HandleFunc("GET /v1/workspace/secrets", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		list, err := ws.ListSecretsVisible(r.Context(), visibleUnits(r))
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"secrets": list, "count": len(list)})
	})
	mux.HandleFunc("POST /v1/workspace/secrets", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req secretRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		if strings.TrimSpace(req.Name) == "" {
			writeError(w, 422, errors.New("name is required"))
			return
		}
		req.Name = strings.TrimSpace(req.Name)
		if req.ID == "" {
			req.ID = slugify(req.Name)
		}
		if req.Provider == "" {
			req.Provider = "builtin"
		}
		if req.Provider != "builtin" && req.Provider != "env" {
			writeError(w, 422, fmt.Errorf("provider must be builtin or env (got %q)", req.Provider))
			return
		}
		// A secret name becomes SECRET_<NAME> in the sandbox environment: reject
		// names that cannot survive that mapping (empty after trim, control
		// characters) or that would collide with an existing secret on the same
		// env key — the kernel sanitizes and skips collisions at runtime, but
		// a confusing pair should never be created in the first place.
		if req.Name == "" {
			writeError(w, 422, errors.New("name is required"))
			return
		}
		if len(req.Name) > 128 {
			writeError(w, 422, errors.New("name exceeds 128 characters"))
			return
		}
		for _, r := range req.Name {
			if r < 0x20 || r == 0x7f {
				writeError(w, 422, fmt.Errorf("name must not contain control characters"))
				return
			}
		}
		if existing, err := ws.ListSecretsVisible(r.Context(), visibleUnits(r)); err == nil {
			for _, other := range existing {
				if other.ID == req.ID {
					continue
				}
				if agent.SecretEnvVarName(other.Name) == agent.SecretEnvVarName(req.Name) {
					writeError(w, 409, fmt.Errorf("name %q collides with existing secret %q on the same SECRET_ env var; pick a name that differs after sanitization", req.Name, other.Name))
					return
				}
			}
		}
		if existing, err := ws.GetSecretByName(r.Context(), req.Name); err == nil && existing.ID != req.ID {
			writeError(w, 409, fmt.Errorf("secret name %q is already taken by %q", req.Name, existing.ID))
			return
		}
		if req.Provider == "builtin" && req.Value == "" {
			writeError(w, 422, errors.New("value is required for builtin secrets"))
			return
		}
		if req.Provider == "builtin" && len(req.Value) > 64<<10 {
			writeError(w, 422, errors.New("value exceeds 64 KiB"))
			return
		}
		secret := workspace.Secret{ID: req.ID, Name: req.Name, Provider: req.Provider, ExternalRef: strings.TrimSpace(req.ExternalRef), Description: req.Description, OrgUnitID: req.OrgUnitID}
		if err := ws.CreateSecret(r.Context(), &secret); err != nil {
			writeError(w, 409, err)
			return
		}
		if req.Provider == "builtin" {
			if err := storeSecretValue(r.Context(), ws, secretMasterKey, secret.ID, req.Value); err != nil {
				_ = ws.DeleteSecret(r.Context(), secret.ID)
				writeError(w, 422, err)
				return
			}
		}
		_ = ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditSecretCreated, "secret", secret.ID, map[string]any{"name": secret.Name, "provider": secret.Provider})
		secret.HasValue = req.Provider == "builtin"
		writeJSON(w, 201, secret)
	})
	mux.HandleFunc("GET /v1/workspace/secrets/{secretID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		secret, err := ws.GetSecret(r.Context(), r.PathValue("secretID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if !workspace.OrgVisible(secret.OrgUnitID, visibleUnits(r)) {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		writeJSON(w, 200, secret)
	})
	mux.HandleFunc("PUT /v1/workspace/secrets/{secretID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req secretRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		current, err := ws.GetSecret(r.Context(), r.PathValue("secretID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		// Editing must not re-scope a secret: bindings change only through the
		// admin binding endpoint (same contract as agents and MCP servers).
		secret := workspace.Secret{ID: current.ID, Name: strings.TrimSpace(req.Name), Provider: req.Provider, ExternalRef: strings.TrimSpace(req.ExternalRef), Description: req.Description, OrgUnitID: current.OrgUnitID}
		if secret.Name == "" {
			secret.Name = current.Name
		}
		if secret.Provider == "" {
			secret.Provider = current.Provider
		}
		if secret.Provider != "builtin" && secret.Provider != "env" {
			writeError(w, 422, fmt.Errorf("provider must be builtin or env (got %q)", secret.Provider))
			return
		}
		if other, gErr := ws.GetSecretByName(r.Context(), secret.Name); gErr == nil && other.ID != secret.ID {
			writeError(w, 409, fmt.Errorf("secret name %q is already taken by %q", secret.Name, other.ID))
			return
		}
		if req.Value != "" {
			if secret.Provider != "builtin" {
				writeError(w, 422, errors.New("values can only be stored for builtin secrets"))
				return
			}
			if len(req.Value) > 64<<10 {
				writeError(w, 422, errors.New("value exceeds 64 KiB"))
				return
			}
			if err := storeSecretValue(r.Context(), ws, secretMasterKey, secret.ID, req.Value); err != nil {
				writeError(w, 422, err)
				return
			}
			_ = ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditSecretValueSet, "secret", secret.ID, nil)
		}
		if err := ws.UpdateSecret(r.Context(), secret); err != nil {
			writeError(w, 500, err)
			return
		}
		_ = ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditSecretUpdated, "secret", secret.ID, map[string]any{"name": secret.Name})
		updated, _ := ws.GetSecret(r.Context(), secret.ID)
		writeJSON(w, 200, updated)
	})
	mux.HandleFunc("DELETE /v1/workspace/secrets/{secretID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleOperator) {
			return
		}
		id := r.PathValue("secretID")
		if err := ws.DeleteSecret(r.Context(), id); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		_ = ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditSecretDeleted, "secret", id, nil)
		writeJSON(w, 200, map[string]bool{"deleted": true})
	})
	// Value rotation without touching metadata: write-only by design.
	mux.HandleFunc("POST /v1/workspace/secrets/{secretID}/value", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req struct {
			Value string `json:"value"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		if req.Value == "" {
			writeError(w, 422, errors.New("value is required"))
			return
		}
		if len(req.Value) > 64<<10 {
			writeError(w, 422, errors.New("value exceeds 64 KiB"))
			return
		}
		secret, err := ws.GetSecret(r.Context(), r.PathValue("secretID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if secret.Provider != "builtin" {
			writeError(w, 422, errors.New("values can only be stored for builtin secrets"))
			return
		}
		if err := storeSecretValue(r.Context(), ws, secretMasterKey, secret.ID, req.Value); err != nil {
			writeError(w, 422, err)
			return
		}
		_ = ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditSecretValueSet, "secret", secret.ID, nil)
		writeJSON(w, 200, map[string]bool{"stored": true})
	})
	// resolve turns a secret name into plaintext for the execution boundary.
	// Service-principal-only: the kernel-internal loopback identity may call it,
	// human tokens — any role — may not (docs/secrets-management.md §4.1).
	mux.HandleFunc("GET /v1/workspace/secrets/{secretID}/resolve", func(w http.ResponseWriter, r *http.Request) {
		if principal, ok := controlplane.FromContext(r.Context()); !ok || principal.Subject != "kernel-internal" {
			writeError(w, http.StatusForbidden, errors.New("secret resolution is reserved for the agent kernel"))
			return
		}
		if secretMasterKey == nil {
			writeError(w, http.StatusServiceUnavailable, errors.New("KERNEL_SECRET_MASTER_KEY is not configured"))
			return
		}
		name := r.PathValue("secretID")
		secret, err := ws.GetSecretByName(r.Context(), name)
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		// The uniform switch (the trigger pattern): a disabled secret stops
		// resolving — but a DISABLED secret is an operator's deliberate act
		// («run without it»), not a grant denial: the kernel gets a distinct
		// 409 and keeps the run alive without this entry instead of failing
		// the whole tool call (one switched-off secret used to kill every run
		// that referenced it). Not-found stays 404 = the name does not exist,
		// which the kernel treats as a grant problem.
		if !secret.Enabled {
			writeError(w, http.StatusConflict, fmt.Errorf("secret %q is disabled; enable it in Settings → Secrets", secret.Name))
			return
		}
		var value string
		switch secret.Provider {
		case "env":
			value = strings.TrimSpace(os.Getenv("SECRET_" + strings.ToUpper(strings.ReplaceAll(secret.Name, "-", "_"))))
			if value == "" {
				writeError(w, 404, fmt.Errorf("env secret %q is not set", secret.Name))
				return
			}
		default:
			ciphertext, nonce, vErr := ws.GetSecretValue(r.Context(), secret.ID)
			if vErr != nil {
				writeError(w, 404, fmt.Errorf("secret %q has no stored value", secret.Name))
				return
			}
			plaintext, dErr := workspace.OpenSecret(secretMasterKey, ciphertext, nonce)
			if dErr != nil {
				writeError(w, 500, fmt.Errorf("decrypt secret %q: %w", secret.Name, dErr))
				return
			}
			value = string(plaintext)
		}
		writeJSON(w, 200, map[string]any{"name": secret.Name, "value": value, "canary": secret.Canary})
	})

	// Reference artifact registry (docs/artifact-registry.md). Artifacts are
	// documents skills point at from their manifests; bodies never enter the
	// prompt implicitly — the kernel reads them chunked for artifact_read.
	mux.HandleFunc("GET /v1/workspace/artifacts", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		// Lifecycle filters (docs/artifact-lifecycle.md §9): status/kind exact
		// match, saga_id traces one saga's work products. q narrows by name,
		// tag pages the catalog like a knowledge base (comma list = AND),
		// limit/offset keep tens of thousands off one response.
		filter := workspace.ArtifactFilter{
			Status: r.URL.Query().Get("status"), Kind: r.URL.Query().Get("kind"), SagaID: r.URL.Query().Get("saga_id"),
			Query:    strings.TrimSpace(r.URL.Query().Get("q")),
			Provider: r.URL.Query().Get("provider"),
			// The header project scope narrows to that project's work products;
			// registry-global artifacts (project_id = '') pass the filter too.
			ProjectID: strings.TrimSpace(r.URL.Query().Get("project")),
		}
		// Creator filter: «my artifacts» and per-author views. The pick names a
		// user (id, name or email) — resolve it into every identifier form that
		// may sit in origin_user/contributors and match exactly; a free-text
		// miss keeps the substring fallback for ad-hoc searches.
		if raw := strings.TrimSpace(r.URL.Query().Get("author")); raw != "" {
			if users, uErr := ws.ListUsers(r.Context()); uErr == nil {
				ids := map[string]bool{}
				exact := false
				for _, u := range users {
					if strings.EqualFold(u.ID, raw) || strings.EqualFold(u.Name, raw) || strings.EqualFold(u.Email, raw) {
						exact = true
						ids[u.ID] = true
						if u.Name != "" {
							ids[u.Name] = true
						}
						if u.Email != "" {
							ids[u.Email] = true
						}
					}
				}
				if exact {
					for id := range ids {
						filter.AuthorIDs = append(filter.AuthorIDs, id)
					}
				} else {
					filter.Author = raw
				}
			} else {
				filter.Author = raw
			}
		}
		// author_unit: every active member of the org unit counts as the author
		// (the combined «person or unit» filter pick resolves to this). Same
		// exact-match identifier set as the author branch.
		if raw := strings.TrimSpace(r.URL.Query().Get("author_unit")); raw != "" {
			if users, uErr := ws.ListUsers(r.Context()); uErr == nil {
				ids := map[string]bool{}
				for _, u := range users {
					if !u.Active || u.OrgUnitID != raw {
						continue
					}
					ids[u.ID] = true
					if u.Name != "" {
						ids[u.Name] = true
					}
					if u.Email != "" {
						ids[u.Email] = true
					}
				}
				for id := range ids {
					filter.AuthorIDs = append(filter.AuthorIDs, id)
				}
			}
		}
		// CreatedAt window: the new / this-week / this-month presets.
		if raw := strings.TrimSpace(r.URL.Query().Get("created_after")); raw != "" {
			if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
				filter.CreatedAfter = &parsed
			}
		}
		if raw := strings.TrimSpace(r.URL.Query().Get("created_before")); raw != "" {
			if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
				filter.CreatedBefore = &parsed
			}
		}
		if raw := strings.TrimSpace(r.URL.Query().Get("org_unit")); raw != "" {
			// Explicit org narrowing is admin territory: non-admins keep their
			// visibility chain (visibleUnits below).
			if principal, ok := controlplane.FromContext(r.Context()); ok && principal.Role >= controlplane.RoleAdmin {
				filter.OrgUnitID = raw
			}
		}
		if raw := strings.TrimSpace(r.URL.Query().Get("tag")); raw != "" {
			for _, tag := range strings.Split(raw, ",") {
				if tag = strings.TrimSpace(strings.ToLower(tag)); tag != "" {
					filter.Tags = append(filter.Tags, tag)
				}
			}
		}
		if raw := r.URL.Query().Get("limit"); raw != "" {
			if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 && parsed <= 1000 {
				filter.Limit = parsed
			}
		}
		if raw := r.URL.Query().Get("offset"); raw != "" {
			if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
				filter.Offset = parsed
			}
		}
		list, err := ws.ListArtifactsFiltered(r.Context(), visibleUnits(r), filter)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"artifacts": list, "count": len(list)})
	})

	// My approvals inbox: open review rounds addressed to the caller (their
	// profile satisfies a reviewer entry) or requested by them. One endpoint
	// for the «требуют моего согласования» tab — no more hunting through the
	// whole catalog for rounds addressed to you.
	mux.HandleFunc("GET /v1/workspace/artifacts/inbox", func(w http.ResponseWriter, r *http.Request) {
		principal, ok := controlplane.FromContext(r.Context())
		if !ok || principal.Subject == "" {
			writeError(w, 401, errors.New("authentication required"))
			return
		}
		users, err := ws.ListUsers(r.Context())
		if err != nil {
			writeError(w, 500, err)
			return
		}
		entries, err := ws.ListArtifactReviewInbox(r.Context(), principal.Subject, users, visibleUnits(r))
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"entries": entries, "count": len(entries)})
	})

	// Distinct catalog tags for the filter dropdown (most-used first).
	mux.HandleFunc("GET /v1/workspace/artifacts/tags", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		tags, err := ws.ListArtifactTags(r.Context(), visibleUnits(r))
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"tags": tags})
	})
	// The tag editor: replace the artifact's tag set. Operators only — tags
	// drive the catalog filters, so a viewer re-tagging everything would
	// scramble other people's navigation.
	mux.HandleFunc("POST /v1/workspace/artifacts/{artifactID}/tags", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleOperator) {
			return
		}
		var req struct {
			Tags []string `json:"tags"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		artifact, err := ws.SetArtifactTags(r.Context(), r.PathValue("artifactID"), requestUserID(r), req.Tags)
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		_ = ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditArtifactTagged, "artifact", artifact.ID, map[string]any{"tags": artifact.Tags})
		writeJSON(w, 200, map[string]any{"artifact": artifact})
	})
	// Project pin / release: the bulk «global/local» action and the attribute
	// editor. project_id = "" releases the artifact to registry-global.
	mux.HandleFunc("POST /v1/workspace/artifacts/{artifactID}/project", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleOperator) {
			return
		}
		var req struct {
			ProjectID string `json:"project_id"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		artifact, err := ws.SetArtifactProject(r.Context(), r.PathValue("artifactID"), strings.TrimSpace(req.ProjectID), requestUserID(r))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		_ = ws.RecordAccessAudit(r.Context(), requestUserID(r), "artifact.project_set", "artifact", artifact.ID, map[string]any{"project_id": artifact.ProjectID})
		writeJSON(w, 200, map[string]any{"artifact": artifact})
	})
	mux.HandleFunc("POST /v1/workspace/artifacts", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req artifactRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		artifact, err := req.toArtifact("")
		if err != nil {
			writeError(w, 422, err)
			return
		}
		if artifact.ID == "" {
			writeError(w, 422, errors.New("id is required (derive it from the title)"))
			return
		}
		// Origin split (docs/artifact-lifecycle.md §4): a human create is itself
		// an approval act; the kernel service identity (agent tools) creates
		// drafts that must clear a human review before skills may reference them.
		if principal, ok := controlplane.FromContext(r.Context()); ok && principal.Subject == "kernel-internal" {
			artifact.Status = workspace.ArtifactDraft
			artifact.OriginType = "agent"
			if artifact.OriginRun == "" {
				writeError(w, 422, errors.New("origin_run is required for agent-created artifacts"))
				return
			}
			// Attribution: the run's human starter goes into contributors — the
			// author/author-unit filters match contributors, and agent artifacts
			// carry no origin_user of their own.
			if req.Actor != "" && !slices.Contains(artifact.Contributors, req.Actor) {
				artifact.Contributors = append(artifact.Contributors, req.Actor)
			}
		} else {
			artifact.Status = workspace.ArtifactApproved
			artifact.OriginType = "human"
			artifact.OriginUser = requestUserID(r)
		}
		if err := ws.CreateArtifact(r.Context(), &artifact); err != nil {
			writeError(w, 409, err)
			return
		}
		auditAction := workspace.AuditArtifactCreated
		if artifact.OriginType == "agent" {
			auditAction = workspace.AuditArtifactProposed
		}
		_ = ws.RecordAccessAudit(r.Context(), requestUserID(r), auditAction, "artifact", artifact.ID, map[string]any{"title": artifact.Title, "provider": artifact.Provider, "kind": artifact.Kind, "status": artifact.Status})
		if artifact.OriginType == "agent" {
			emitArtifactLifecycleEvent(r.Context(), events, "artifact.proposed", artifact.ID, map[string]any{
				"artifact_id": artifact.ID, "title": artifact.Title, "kind": artifact.Kind, "saga_id": artifact.SagaID,
				"origin_run": artifact.OriginRun, "version": artifact.Version,
			})
		}
		writeJSON(w, 201, artifact)
	})
	// Exact path beats the {artifactID} wildcard: the UI fetches the whole
	// map once to render "used by N skills" badges on the registry list.
	mux.HandleFunc("GET /v1/workspace/artifacts/references", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		references, err := ws.ArtifactReferences(r.Context(), visibleUnits(r))
		if err != nil {
			writeError(w, 500, err)
			return
		}
		if references == nil {
			references = map[string][]string{}
		}
		writeJSON(w, 200, map[string]any{"references": references})
	})
	mux.HandleFunc("GET /v1/workspace/artifacts/{artifactID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		offset, limit := artifactRange(r)
		artifact, err := ws.GetArtifactRange(r.Context(), r.PathValue("artifactID"), offset, limit)
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if !workspace.OrgVisible(artifact.OrgUnitID, visibleUnits(r)) {
			writeError(w, 404, workspace.ErrNotFound)
			return
		}
		// Chunk framing lets the kernel page large documents without shipping
		// megabytes per call; SizeBytes stays the whole-body size.
		writeJSON(w, 200, map[string]any{
			"artifact": artifact, "offset": offset, "next_offset": offset + len(artifact.Content),
			"truncated": artifact.Provider == "builtin" && int64(offset+len(artifact.Content)) < artifact.SizeBytes,
		})
	})
	mux.HandleFunc("PUT /v1/workspace/artifacts/{artifactID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req artifactRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		current, err := ws.GetArtifactRange(r.Context(), r.PathValue("artifactID"), 0, 0)
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		keepArtifactEditsOnEmpty(&req, current)
		artifact, err := req.toArtifact(current.ID)
		if err != nil {
			writeError(w, 422, err)
			return
		}
		// An edit without an explicit kind keeps the stored classification;
		// origin (who/what created it) survives edits by design — it is history,
		// not a mutable field. Editing must not re-scope an artifact either:
		// bindings change only through the admin binding endpoint.
		if req.Kind == "" {
			artifact.Kind = current.Kind
		}
		// saga_id distinguishes "not mentioned" from "explicitly cleared": a
		// payload without the field keeps the stored link (agent tool omits it),
		// an explicit empty string detaches — a company/department regulation
		// carries no saga at all.
		if req.SagaID == nil {
			artifact.SagaID = current.SagaID
		}
		artifact.OrgUnitID = current.OrgUnitID
		// A metadata-only edit is version-free (docs/artifact-lifecycle.md §5):
		// the review round locks the BODY — title, description, kind, saga link
		// and catalog tags are not what reviewers sign off, so a rename lands in
		// place even mid-review and never opens a revision on its own. Draft and
		// rejected keep the classic in-place edit below (any edit of a rejected
		// version reopens it as draft); agents (kernel-internal) keep the strict
		// tool contract entirely: approved stays refused, in_review stays locked.
		if !isKernelInternal(r) && workspace.ArtifactMetaOnly(artifact, current) &&
			(current.Status == workspace.ArtifactInReview || current.Status == workspace.ArtifactApproved || current.Status == workspace.ArtifactDeprecated) {
			if err := ws.UpdateArtifactMeta(r.Context(), artifact); err != nil {
				if errors.Is(err, workspace.ErrNotFound) {
					writeError(w, 404, err)
					return
				}
				writeError(w, 500, err)
				return
			}
			_ = ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditArtifactUpdated, "artifact", artifact.ID, map[string]any{
				"title": artifact.Title, "meta_only": true,
			})
			emitArtifactLifecycleEvent(r.Context(), events, "artifact.updated", artifact.ID, map[string]any{
				"artifact_id": artifact.ID, "meta_only": true, "actor": requestUserID(r),
			})
			updated, _ := ws.GetArtifactRange(r.Context(), artifact.ID, 0, 0)
			updated.Content = ""
			writeJSON(w, 200, updated)
			return
		}
		// Editing an approved artifact is the documented «новая редакция» move
		// (docs/artifact-lifecycle.md §5): the edit lands as a draft revision
		// in the version table while the approved version stays live — agents,
		// skills and reads keep serving it until the revision is approved.
		// Humans get that path; the kernel service identity (artifact_update
		// tool) keeps the hard refusal — agents must not revise approved
		// documents on their own.
		if current.Status == workspace.ArtifactApproved {
			if isKernelInternal(r) {
				writeError(w, 409, fmt.Errorf("%w: artifact is approved — agents cannot revise approved documents; ask a human", workspace.ErrArtifactLocked))
				return
			}
			if err := ws.SaveArtifactNewVersion(r.Context(), artifact); err != nil {
				if errors.Is(err, workspace.ErrArtifactLocked) {
					writeError(w, 409, err)
					return
				}
				if errors.Is(err, workspace.ErrNotFound) {
					writeError(w, 404, err)
					return
				}
				writeError(w, 500, err)
				return
			}
			_ = ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditArtifactUpdated, "artifact", artifact.ID, map[string]any{
				"title": artifact.Title, "new_version": true, "from_version": current.Version,
			})
			emitArtifactLifecycleEvent(r.Context(), events, "artifact.updated", artifact.ID, map[string]any{
				"artifact_id": artifact.ID, "version": current.Version + 1, "new_version": true, "from_version": current.Version, "actor": requestUserID(r),
			})
			updated, _ := ws.GetArtifactRange(r.Context(), artifact.ID, 0, 0)
			updated.Content = ""
			writeJSON(w, 200, updated)
			return
		}
		if err := ws.SaveArtifactEdit(r.Context(), artifact); err != nil {
			if errors.Is(err, workspace.ErrArtifactLocked) {
				writeError(w, 409, err)
				return
			}
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		// Agent tool edits stamp the run's human starter into contributors —
		// the author filters match contributors, not just origin_user.
		if isKernelInternal(r) {
			ws.AddArtifactContributor(r.Context(), artifact.ID, req.Actor)
		}
		_ = ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditArtifactUpdated, "artifact", artifact.ID, map[string]any{"title": artifact.Title})
		updated, _ := ws.GetArtifactRange(r.Context(), artifact.ID, 0, 0)
		updated.Content = ""
		writeJSON(w, 200, updated)
	})

	// POST /revision opens a new revision of an APPROVED artifact (docs/artifact-lifecycle.md
	// §5 «новая редакция»): the approved version stays live, the edit lands as a
	// draft next version that goes through artifact_submit → review like any
	// draft. This is the CONTROLLED agent path to re-approval — the hard
	// refusal on agent edits of approved artifacts (the PUT branch above) stays;
	// what changed is that an agent may now explicitly open a revision draft and
	// hand it to human review, the decision itself remains human. Idempotent:
	// an already-open draft revision is updated in place (rejected reopens).
	mux.HandleFunc("POST /v1/workspace/artifacts/{artifactID}/revision", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		id := r.PathValue("artifactID")
		var req artifactRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		current, err := ws.GetArtifactRange(r.Context(), id, 0, 0)
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if current.Status != workspace.ArtifactApproved {
			writeError(w, 409, fmt.Errorf("revision applies to approved artifacts only: %s is %s — edit a draft with PUT", id, current.Status))
			return
		}
		keepArtifactEditsOnEmpty(&req, current)
		artifact, err := req.toArtifact(current.ID)
		if err != nil {
			writeError(w, 422, err)
			return
		}
		// Unnamed fields inherit the approved version: a revision is about the
		// BODY (and optionally title/description) — not a metadata rewrite.
		if req.Title == "" {
			artifact.Title = current.Title
		}
		if req.Description == "" {
			artifact.Description = current.Description
		}
		if req.Kind == "" {
			artifact.Kind = current.Kind
		}
		if req.SagaID == nil {
			artifact.SagaID = current.SagaID
		}
		artifact.OrgUnitID = current.OrgUnitID
		if req.Content == "" {
			writeError(w, 422, fmt.Errorf("content is required: a revision without a body would silently re-approve the old text"))
			return
		}
		if err := ws.SaveArtifactNewVersion(r.Context(), artifact); err != nil {
			if errors.Is(err, workspace.ErrArtifactLocked) {
				writeError(w, 409, err)
				return
			}
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		// Revision opened by an agent tool: attribute the run's human starter
		// (same contributors stamp as the create path).
		if isKernelInternal(r) {
			ws.AddArtifactContributor(r.Context(), artifact.ID, req.Actor)
		}
		actor := requestUserID(r)
		_ = ws.RecordAccessAudit(r.Context(), actor, workspace.AuditArtifactUpdated, "artifact", artifact.ID, map[string]any{
			"title": artifact.Title, "new_version": true, "from_version": current.Version, "actor": actor,
		})
		emitArtifactLifecycleEvent(r.Context(), events, "artifact.updated", artifact.ID, map[string]any{
			"artifact_id": artifact.ID, "version": current.Version + 1, "new_version": true, "from_version": current.Version, "actor": actor,
		})
		updated, _ := ws.GetArtifactRange(r.Context(), artifact.ID, 0, 0)
		updated.Content = ""
		writeJSON(w, 200, updated)
	})
	// Deprecate an approved artifact («устарел»): a soft retirement — the
	// document stays readable but drops out of the default listing, and
	// skill manifests referencing it block the transition with the skill
	// ids named. Writer gate: both humans and the kernel's agent tools
	// reach it (artifact_deprecate).
	mux.HandleFunc("POST /v1/workspace/artifacts/{artifactID}/deprecate", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		id := r.PathValue("artifactID")
		refs, err := ws.DeprecateArtifact(r.Context(), id, requestUserID(r))
		if err != nil {
			if len(refs) > 0 {
				// The skill-manifest guard: 409 with the blocking skills.
				writeError(w, 409, fmt.Errorf("artifact is referenced by skills %s; update the manifests first", strings.Join(refs, ", ")))
				return
			}
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			if errors.Is(err, workspace.ErrConflict) {
				writeError(w, 409, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		artifact, gErr := ws.GetArtifactRange(r.Context(), id, 0, 0)
		if gErr != nil {
			writeError(w, 500, gErr)
			return
		}
		writeJSON(w, 200, artifact)
	})

	// Lift the retirement: deprecated → draft, the ordinary lifecycle.
	mux.HandleFunc("POST /v1/workspace/artifacts/{artifactID}/revive", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		if isKernelInternal(r) {
			writeError(w, 403, errors.New("artifacts are revived by humans only"))
			return
		}
		id := r.PathValue("artifactID")
		if err := ws.ReopenArtifact(r.Context(), id, requestUserID(r)); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		artifact, gErr := ws.GetArtifactRange(r.Context(), id, 0, 0)
		if gErr != nil {
			writeError(w, 500, gErr)
			return
		}
		writeJSON(w, 200, artifact)
	})

	mux.HandleFunc("DELETE /v1/workspace/artifacts/{artifactID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleOperator) {
			return
		}
		id := r.PathValue("artifactID")
		// A referenced artifact is load-bearing for skill manifests: dropping
		// it would silently break the skill's document trail. Remove the
		// reference (new skill version) first — the error says exactly that.
		refs, err := ws.ArtifactReferencedBy(r.Context(), id)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		if len(refs) > 0 {
			writeError(w, 409, fmt.Errorf("artifact is referenced by skills %s; remove the manifest references first", strings.Join(refs, ", ")))
			return
		}
		if err := ws.DeleteArtifact(r.Context(), id); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		_ = ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditArtifactDeleted, "artifact", id, nil)
		writeJSON(w, 200, map[string]bool{"deleted": true})
	})

	// Webhook triggers: POST /v1/workspace/webhook/{projectID}/{path}
	// Matches webhook triggers by projectID and config.path. The incoming
	// request is normalized into a trigger event (docs/triggers-and-escalations.md §1):
	// id/type/source/actor/payload. Delivery is idempotent by event id — the
	// same source event never creates a second run (§4).
	mux.HandleFunc("POST /v1/workspace/webhook/{projectID}/{path...}", func(w http.ResponseWriter, r *http.Request) {
		projectID := r.PathValue("projectID")
		path := r.PathValue("path")
		triggers, err := ws.ListTriggers(r.Context(), projectID)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		var matched *workspace.Trigger
		for i, t := range triggers {
			if t.Type == "webhook" && t.Enabled {
				var cfg workspace.WebhookConfig
				if json.Unmarshal(t.Config, &cfg) == nil && cfg.Path == path {
					matched = &triggers[i]
					break
				}
			}
		}
		if matched == nil {
			writeError(w, 404, errors.New("no webhook trigger found for this path"))
			return
		}
		var cfg workspace.WebhookConfig
		_ = json.Unmarshal(matched.Config, &cfg)
		// Authorization: a per-trigger delivery token (hash in the config)
		// admits the caller for THIS endpoint only — the route is mounted past
		// the gate (see the root handler), so external systems never need a
		// workspace credential. Otherwise fall through to the regular writer
		// gate: Allow writes the 401/403 itself for anonymous callers.
		authorized := false
		if cfg.AuthTokenHash != "" {
			if token, ok := controlplane.BearerToken(r); ok && webhookTokenMatches(token, cfg.AuthTokenHash) {
				authorized = true
			}
		}
		if !authorized && !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		// Normalize the incoming request into the trigger event envelope.
		raw, _ := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		eventID := firstNonEmpty(r.Header.Get("X-Event-ID"), r.Header.Get("X-Delivery-ID"), bodyString(body, "event_id"), bodyString(body, "id"))
		if eventID == "" {
			// No provider event id: derive one from the payload so retries of the
			// same delivery still deduplicate; timestamped ids stay unique per call.
			digest := sha256.Sum256(raw)
			eventID = "sha256:" + hex.EncodeToString(digest[:])[:16]
		}
		// Idempotent run identity: deterministic for a (trigger, event) pair.
		key := sha256.Sum256([]byte(matched.ID + "\x00" + eventID))
		taskID := "trigger-" + matched.ID + "-" + hex.EncodeToString(key[:])[:12]
		// Delivery observability: every attempt that got past authorization is
		// journalled, so the UI can show what a webhook call actually did —
		// accepted, duplicate or rejected — instead of firing into the void.
		deliveryScope := agent.EventScope(activities.SourceID, projectID, taskID)
		emitDeliveryEvent := func(kind string, data map[string]any) {
			item := observation.Event{
				Schema: observation.Schema, EventID: "trigger/" + deliveryScope + "/" + kind, OccurredAt: time.Now().UTC(),
				Source:  observation.Source{ID: activities.SourceID, Integration: "temporality-agent-kernel", Version: "0.1"},
				Context: observation.Context{Project: projectID, Run: taskID, Task: taskID, Actor: observation.Actor{ID: "webhook-" + matched.ID, Type: "trigger"}},
				Type:    "trigger." + kind, Data: data,
			}
			if err := events.Enqueue(r.Context(), item); err != nil {
				slog.Error("emit trigger delivery event", "trigger", matched.ID, "kind", kind, "error", err)
			}
		}
		// Optional origin/integrity hardening: when the trigger carries a
		// secret, the delivery must be signed with it (HMAC-SHA256 over the raw
		// body). Native format X-Temporality-Signature: sha256-<hex>; the
		// GitHub-style X-Hub-Signature-256: sha256=<hex> is accepted too.
		// Unsigned senders simply leave the secret empty.
		if cfg.Secret != "" && !webhookSignatureValid(r, raw, cfg.Secret) {
			emitDeliveryEvent("rejected", map[string]any{"trigger_id": matched.ID, "trigger_name": matched.Name, "event_id": eventID, "source": "webhook", "reason": "invalid or missing webhook signature (X-Temporality-Signature)"})
			writeError(w, 401, errors.New("invalid or missing webhook signature (X-Temporality-Signature)"))
			return
		}
		event := map[string]any{
			"id":        eventID,
			"type":      "webhook",
			"source":    "webhook:" + matched.Name,
			"timestamp": time.Now().UTC().Format(time.RFC3339),
			"actor":     firstNonEmpty(r.Header.Get("X-Actor-ID"), bodyString(body, "actor")),
			"payload":   body,
		}
		// Build prompt from template + normalized event context (§3): the
		// agent never depends on the raw webhook format. Template variables
		// resolve by dotted path into the body ({{body.resource.pullRequestId}},
		// {{body.detailedMessage.markdown}}, {{body.msg.0.text}}); nested values
		// render as indented JSON, never as Go's map[...] dump.
		prompt := renderTriggerTemplate(cfg.PromptTemplate, body)
		if encoded, err := json.MarshalIndent(event, "", "  "); err == nil {
			prompt = prompt + "\n\n--- Trigger event ---\n" + string(encoded)
		}
		// Duplicate delivery (§4): the deterministic task id already exists —
		// report the existing run instead of touching the workflow again.
		if _, err := ws.GetTask(r.Context(), taskID); err == nil {
			emitDeliveryEvent("duplicate", map[string]any{"trigger_id": matched.ID, "trigger_name": matched.Name, "event_id": eventID, "source": "webhook", "run_id": taskID})
			writeJSON(w, 200, map[string]any{"trigger_id": matched.ID, "run_id": taskID, "duplicate": true})
			return
		}
		input := agent.RunInput{RunID: taskID, Project: projectID, TaskID: taskID, Prompt: prompt}
		effectiveAgentID, triggerAgent, aErr := resolveRunAgent(r.Context(), ws, projectID, matched.AgentID)
		if aErr != nil {
			writeError(w, 500, aErr)
			return
		}
		if cfgErr := applyAgentConfig(r.Context(), ws, triggerAgent, &input); cfgErr != nil {
			writeError(w, 409, cfgErr)
			return
		}
		applyProjectModel(r.Context(), ws, projectID, &input)
		// Policy (§24) applies before fire-time authorization: a run the policy
		// already forbids (model allowlist) is a rejection, not a silent drop.
		policyErr := applyRunPolicy(r.Context(), ws, costPrices, projectID, "", matched.OrgUnitID, &input)
		if err := activities.PrepareRun(&input); err != nil {
			writeError(w, 422, err)
			return
		}
		input.ActorID = "webhook-" + matched.ID
		// Trigger observability (§16): received → accepted/rejected in the run's
		// event scope so the trajectory shows the origin of the run. Event ids
		// live in a dedicated trigger/ namespace: the workflow owns /event/NNNNNN.
		scope := agent.EventScope(activities.SourceID, projectID, input.RunID)
		triggerEventData := map[string]any{"trigger_id": matched.ID, "trigger_name": matched.Name, "event_id": eventID, "source": "webhook"}
		emitTriggerEvent := func(kind, eventIDSuffix string, data map[string]any) {
			item := observation.Event{
				Schema: observation.Schema, EventID: "trigger/" + scope + "/" + eventIDSuffix, OccurredAt: time.Now().UTC(),
				Source:  observation.Source{ID: activities.SourceID, Integration: "temporality-agent-kernel", Version: "0.1"},
				Context: observation.Context{Project: projectID, Run: input.RunID, Task: taskID, Actor: observation.Actor{ID: input.ActorID, Type: "trigger"}},
				Type:    kind, Data: data,
			}
			if err := events.Enqueue(r.Context(), item); err != nil {
				slog.Error("emit trigger event", "trigger", matched.ID, "error", err)
			}
		}
		emitTriggerEvent("trigger.received", "000000", triggerEventData)
		// Fire-time re-authorization (§21): the execution identity still permits
		// this exact run. A failed check is a rejection, not a silent drop.
		identityID, authErr := authorizeTriggerRun(r.Context(), ws, matched, effectiveAgentID, triggerAgent, &input)
		if authErr == nil {
			authErr = policyErr
		}
		if authErr != nil {
			rejection := map[string]any{"trigger_id": matched.ID, "trigger_name": matched.Name, "event_id": eventID, "source": "webhook", "reason": authErr.Error()}
			emitTriggerEvent("trigger.rejected", "000001", rejection)
			writeError(w, 403, authErr)
			return
		}
		// Task creation comes after authorization: a rejected delivery leaves no
		// orphan task, so a corrected retry is not misreported as a duplicate.
		task := &workspace.Task{ID: taskID, ProjectID: projectID, AgentID: matched.AgentID, Title: "Webhook: " + matched.Name, Prompt: prompt}
		if err := ws.CreateTask(r.Context(), task); err != nil {
			writeError(w, 500, err)
			return
		}
		input.Title = task.Title
		input.ExecutionIdentityID = identityID
		triggerEventData["execution_identity_id"] = identityID
		emitTriggerEvent("trigger.accepted", "000001", triggerEventData)
		workflowID := workflowIDFor(activities.SourceID, projectID, input.RunID)
		options := client.StartWorkflowOptions{ID: workflowID, TaskQueue: taskQueue, WorkflowIDReusePolicy: enums.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE}
		// R1 (kernel-wedge-2026-10-21): this delivery attempt rides the
		// temporal RPC deadline (KERNEL_TEMPORAL_RPC_TIMEOUT per attempt).
		// The webhook is not the JSON API — no 503 rewrite here: the error
		// keeps the existing duplicate/409 handling below.
		attemptCtx, cancelAttempt := context.WithTimeout(r.Context(), temporalRPCTimeout())
		run, wfErr := temporalClient.ExecuteWorkflow(attemptCtx, options, "AgentRun", input)
		cancelAttempt()
		if wfErr != nil {
			// Duplicate delivery of the same source event: the workflow already
			// exists — report the existing run instead of erroring (§4).
			if strings.Contains(wfErr.Error(), "already running") || strings.Contains(wfErr.Error(), "WorkflowExecutionAlreadyStarted") || isWorkflowExistsError(wfErr) {
				emitDeliveryEvent("duplicate", map[string]any{"trigger_id": matched.ID, "trigger_name": matched.Name, "event_id": eventID, "source": "webhook", "run_id": input.RunID})
				writeJSON(w, 200, map[string]any{"trigger_id": matched.ID, "run_id": input.RunID, "workflow_id": workflowID, "duplicate": true})
				return
			}
			writeError(w, 409, wfErr)
			return
		}
		wsRun := &workspace.Run{ID: input.RunID, TaskID: taskID, ProjectID: projectID, AgentID: effectiveAgentID, AgentVersion: input.AgentVersion, RunID: input.RunID, Status: "started", Model: input.Model, ExecContext: runExecContext(r.Context(), &input, effectiveAgentID, controlplane.RoleNone)}
		wsRun.ExecContext["execution_identity_id"] = identityID
		_ = ws.CreateRun(r.Context(), wsRun)
		writeJSON(w, 202, map[string]string{"trigger_id": matched.ID, "run_id": input.RunID, "workflow_id": run.GetID()})
	})

	// Team scratch sweeper (docs/agent-teams.md §8): slot contracts and shared
	// intermediate files outlive a team run for inspection for a TTL, then go.
	// The paths are deterministic (team/<run>/ under the project workspace), so
	// a periodic sweep is enough — no per-run cleanup bookkeeping.
	go func() {
		ttl := 7 * 24 * time.Hour
		if raw := strings.TrimSpace(os.Getenv("TEMPORALITY_TEAM_SCRATCH_TTL")); raw != "" {
			if parsed, err := time.ParseDuration(raw); err == nil && parsed > 0 {
				ttl = parsed
			} else {
				slog.Warn("TEMPORALITY_TEAM_SCRATCH_TTL is not a valid duration, using 168h", "value", raw)
			}
		}
		sweepScratch := func() {
			removed, err := activities.SweepTeamScratch(time.Now(), ttl)
			if err != nil {
				slog.Warn("sweep team scratch", "error", err)
			} else if removed > 0 {
				slog.Info("swept team scratch directories", "removed", removed)
			}
			// Run-scoped /scratch (sandbox-storage): a run's scratch outlives the
			// run for inspection, then goes. Retention is the storage.policy
			// scratch_ttl_hours (UI-configurable; env/default fallback inside
			// loadStoragePolicy) — reloaded each pass so the setting applies
			// without a restart.
			runTTL := ttl
			if policy, perr := loadStoragePolicy(context.Background(), ws); perr == nil {
				h := policy.ScratchTTLHours
				if h <= 0 {
					h = defaultScratchTTLHours()
				}
				runTTL = time.Duration(h) * time.Hour
			}
			result, err := activities.SweepRunScratch(time.Now(), runTTL)
			if err != nil {
				slog.Warn("sweep run scratch", "error", err)
				return
			}
			if result.Removed > 0 || result.Failed > 0 {
				// Failed is named explicitly: undeletable scratch (a read-only Go
				// module cache under /scratch was the live case) used to look exactly
				// like «nothing to remove» in the log.
				slog.Info("swept run scratch directories", "removed", result.Removed, "failed", result.Failed, "kept", result.Kept, "freed_bytes", result.FreedBytes)
			}
			// Trace image originals age out by the same policy as run scratch:
			// the trace keeps its metadata forever, the pixels are a bounded cache.
			if removed, terr := activities.SweepTraceImages(time.Now(), runTTL); terr != nil {
				slog.Warn("sweep trace images", "error", terr)
			} else if removed > 0 {
				slog.Info("swept trace image directories", "removed", removed)
			}
		}
		// The first pass runs shortly after boot instead of after the first full
		// hour: a kernel that is rebuilt and redeployed more often than hourly —
		// which is the normal development rhythm here — otherwise never sweeps
		// scratch at all, and «scratch плохо очищается» is exactly what that
		// looks like from the outside.
		time.Sleep(scratchBootSweepDelay)
		sweepScratch()
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for range ticker.C {
			sweepScratch()
		}
	}()

	// Run-aware sandbox janitor (the third strike on sandbox leaks): the
	// idle reaper and the 7-day scratch sweep keep a container whenever
	// they are UNCERTAIN — an unfinished background-op marker or any extra
	// process in docker top. But when the workspace says the RUN is
	// terminal, no workflow will ever re-attach: abandoned markers and
	// leftover processes are the leak itself. Terminal runs' containers
	// go after a grace period; rows that do not exist (delegated
	// children) are left to the existing reapers.
	if swappable := activities.SandboxSwappable(); swappable != nil && swappable.Configured() {
		janitor := newSandboxJanitor(swappable, func(ctx context.Context, runID string) (workspace.Run, error) {
			return ws.GetRun(ctx, runID)
		}, log)
		go janitor.runLoop(ctx)
	}

	// Auth garbage sweep (docs/auth-federation.md §5.2): expired sessions and
	// stale one-time login states leave rows behind — the hourly pass keeps
	// both tables from growing with abandoned logins.
	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for range ticker.C {
			if err := ws.PurgeAuthGarbage(context.Background(), time.Now().UTC()); err != nil {
				slog.Warn("purge auth garbage", "error", err)
			}
		}
	}()

	// Storage snapshot loop (docs/sandbox-storage.md §6, phase 1: read-only):
	// hourly walk of the sandbox root refreshing the API cache and journaling
	// the footprint. KERNEL_STORAGE_SWEEPER=off disables it; no deletions yet.
	startStorageSnapshotLoop(storageRoot, storageSnapshots, events)
	// Retention sweeper (docs/sandbox-storage.md §6, phase 2): hourly,
	// enabled only by the storage.policy setting — deletions always journal
	// storage.evicted/storage.swept, never happen silently.
	startStorageSweeper(storageRoot, storageSnapshots, ws, events, sandboxDockerBinary())

	// Event-store retention: hourly sweep of delivered outbox rows, derived
	// events and expired facts (kernel/outbox retention + observation
	// retention). Shares the KERNEL_STORAGE_SWEEPER switch with the disk
	// sweeper above; without the journal store the sweep is disabled —
	// degradation matches event wake above.
	if retentionStore, err := postgres.Open(ctx, databaseURL); err != nil {
		slog.Warn("retention sweep: event store unavailable; observation and outbox retention disabled", "error", err)
	} else {
		defer retentionStore.Close()
		StartStorageRetentionSweep(ctx, log, retentionStore, events, events)
	}

	// Schedule trigger loop: polls all enabled schedule triggers every minute.
	go func() {
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		lastRun := map[string]time.Time{} // triggerID → last fire time
		for range ticker.C {
			triggers, err := ws.ListAllTriggers(context.Background())
			if err != nil {
				slog.Error("list triggers", "error", err)
				continue
			}
			now := time.Now().UTC()
			for _, t := range triggers {
				if t.Type != "schedule" || !t.Enabled {
					continue
				}
				var cfg workspace.ScheduleConfig
				if err := json.Unmarshal(t.Config, &cfg); err != nil || cfg.Cron == "" || cfg.Prompt == "" {
					continue
				}
				// Simple cron matching: check if current minute matches
				if !cronMatches(cfg.Cron, now) {
					continue
				}
				// Don't fire twice in the same minute
				if last, ok := lastRun[t.ID]; ok && now.Sub(last) < 55*time.Second {
					continue
				}
				lastRun[t.ID] = now
				// Task id is timestamped, so every fire is unique; the task itself is
				// created only after fire-time authorization succeeds.
				taskID := "trigger-" + t.ID + "-" + now.Format("20060102-150405")
				input := agent.RunInput{RunID: taskID + "-" + now.Format("150405"), Project: t.ProjectID, TaskID: taskID, Prompt: cfg.Prompt}
				input.ActorID = "schedule-" + t.ID
				emitOutcome := func(kind string, cause error) {
					data := map[string]any{"trigger_id": t.ID, "trigger_name": t.Name, "source": "schedule"}
					if cause != nil {
						data["reason"] = cause.Error()
					} else {
						data["run_id"] = input.RunID
						data["execution_identity_id"] = input.ExecutionIdentityID
					}
					item := observation.Event{
						Schema: observation.Schema, EventID: "trigger/" + agent.EventScope(activities.SourceID, t.ProjectID, input.RunID) + "/" + kind,
						OccurredAt: time.Now().UTC(),
						Source:     observation.Source{ID: activities.SourceID, Integration: "temporality-agent-kernel", Version: "0.1"},
						Context:    observation.Context{Project: t.ProjectID, Run: input.RunID, Task: taskID, Actor: observation.Actor{ID: input.ActorID, Type: "trigger"}},
						Type:       "trigger." + kind, Data: data,
					}
					if err := events.Enqueue(context.Background(), item); err != nil {
						slog.Error("emit schedule trigger outcome", "trigger", t.ID, "kind", kind, "error", err)
					}
				}
				effectiveAgentID, triggerAgent, aErr := resolveRunAgent(context.Background(), ws, t.ProjectID, t.AgentID)
				if aErr != nil {
					slog.Error("resolve trigger agent", "trigger", t.ID, "error", aErr)
					emitOutcome("rejected", aErr)
					continue
				}
				if cfgErr := applyAgentConfig(context.Background(), ws, triggerAgent, &input); cfgErr != nil {
					slog.Error("trigger agent has no provider", "trigger", t.ID, "agent", triggerAgent.Name, "error", cfgErr)
					emitOutcome("rejected", cfgErr)
					continue
				}
				applyProjectModel(context.Background(), ws, t.ProjectID, &input)
				// Policy (§24): a forbidden run never starts; the fire is logged.
				policyErr := applyRunPolicy(context.Background(), ws, costPrices, t.ProjectID, "", t.OrgUnitID, &input)
				if err := activities.PrepareRun(&input); err != nil {
					slog.Error("prepare trigger run", "trigger", t.ID, "error", err)
					emitOutcome("rejected", err)
					continue
				}
				// Fire-time re-authorization (§21): the identity's allowed-lists are
				// re-checked on every scheduled fire; a revoked permission stops
				// future runs instead of silently failing mid-workflow.
				identityID, authErr := authorizeTriggerRun(context.Background(), ws, &t, effectiveAgentID, triggerAgent, &input)
				if authErr == nil {
					authErr = policyErr
				}
				if authErr != nil {
					slog.Warn("scheduled trigger rejected", "trigger", t.ID, "name", t.Name, "error", authErr)
					emitOutcome("rejected", authErr)
					continue
				}
				task := &workspace.Task{ID: taskID, ProjectID: t.ProjectID, AgentID: t.AgentID, Title: "Scheduled: " + t.Name, Prompt: cfg.Prompt}
				if err := ws.CreateTask(context.Background(), task); err != nil {
					slog.Error("create trigger task", "trigger", t.ID, "error", err)
					emitOutcome("rejected", err)
					continue
				}
				input.Title = task.Title
				input.ExecutionIdentityID = identityID
				workflowID := workflowIDFor(activities.SourceID, t.ProjectID, input.RunID)
				options := client.StartWorkflowOptions{ID: workflowID, TaskQueue: taskQueue, WorkflowIDReusePolicy: enums.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE}
				// R1 (kernel-wedge-2026-10-21): every scheduled fire bounds its
				// own start RPC with the temporal RPC deadline — a wedged
				// Temporal costs this one attempt (logged, skipped below), not
				// the whole schedule loop.
				attemptCtx, cancelAttempt := context.WithTimeout(context.Background(), temporalRPCTimeout())
				_, wfErr := temporalClient.ExecuteWorkflow(attemptCtx, options, "AgentRun", input)
				cancelAttempt()
				if wfErr != nil {
					slog.Error("start trigger run", "trigger", t.ID, "error", wfErr)
					emitOutcome("rejected", wfErr)
					continue
				}
				wsRun := &workspace.Run{ID: input.RunID, TaskID: taskID, ProjectID: t.ProjectID, AgentID: effectiveAgentID, AgentVersion: input.AgentVersion, RunID: input.RunID, Status: "started", Model: input.Model, ExecContext: runExecContext(context.Background(), &input, effectiveAgentID, controlplane.RoleNone)}
				wsRun.ExecContext["execution_identity_id"] = identityID
				_ = ws.CreateRun(context.Background(), wsRun)
				emitOutcome("accepted", nil)
				slog.Info("scheduled trigger fired", "trigger", t.ID, "name", t.Name, "run", input.RunID)
			}
		}
	}()

	// Event triggers (docs/triggers-and-escalations.md §1 type=event): tail the
	// kernel's own journal and fire runs on matching events — hooks around the
	// agent cycle (unapproved artifacts, sandbox incidents, mass export,
	// security events). No event triggers configured → the journal is not
	// tailed at all.
	eventListener := newEventTriggerListener(ws, activities, costPrices, temporalClient, taskQueue, events, activities.SourceID, observationURL, log)
	go eventListener.run(ctx)

	// Execution identities (docs/org-structure.md §20): the security context
	// for automated runs. Storage and admin CRUD only for now — trigger wiring
	// arrives with the triggers wave.
	mux.HandleFunc("GET /v1/workspace/execution-identities", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		identities, err := ws.ListExecutionIdentities(r.Context())
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"identities": identities})
	})
	mux.HandleFunc("POST /v1/workspace/execution-identities", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		var e workspace.ExecutionIdentity
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&e); err != nil {
			writeError(w, 400, err)
			return
		}
		if strings.TrimSpace(e.Name) == "" {
			writeError(w, 422, errors.New("name is required"))
			return
		}
		if e.ID == "" {
			e.ID = "exec-" + shortID()
		}
		if err := ws.CreateExecutionIdentity(r.Context(), &e); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 409, err)
			return
		}
		if err := ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditExecIdentityCreated, "execution_identity", e.ID, map[string]any{"name": e.Name, "org_unit_id": e.OrgUnitID}); err != nil {
			log.Warn("audit execution identity create", "error", err)
		}
		writeJSON(w, 201, e)
	})
	mux.HandleFunc("PUT /v1/workspace/execution-identities/{identityID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		var e workspace.ExecutionIdentity
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&e); err != nil {
			writeError(w, 400, err)
			return
		}
		e.ID = r.PathValue("identityID")
		if err := ws.UpdateExecutionIdentity(r.Context(), e); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if err := ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditExecIdentityUpdated, "execution_identity", e.ID, map[string]any{"name": e.Name, "org_unit_id": e.OrgUnitID}); err != nil {
			log.Warn("audit execution identity update", "error", err)
		}
		// Answer with the stored row: the store defaults absent allowed-lists.
		stored, gErr := ws.GetExecutionIdentity(r.Context(), e.ID)
		if gErr != nil {
			writeJSON(w, 200, e)
			return
		}
		writeJSON(w, 200, stored)
	})
	mux.HandleFunc("DELETE /v1/workspace/execution-identities/{identityID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		if err := ws.DeleteExecutionIdentity(r.Context(), r.PathValue("identityID")); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if err := ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditExecIdentityDeleted, "execution_identity", r.PathValue("identityID"), nil); err != nil {
			log.Warn("audit execution identity delete", "error", err)
		}
		writeJSON(w, 200, map[string]bool{"deleted": true})
	})

	// Policies (docs/org-structure.md §24): org-bound constraints that inherit
	// top-down and merge restrictively. Admin-managed; readers need the list for
	// the Org UI and effective-policy inspection.
	mux.HandleFunc("GET /v1/workspace/policies", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		policies, err := ws.ListPolicies(r.Context())
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"policies": policies})
	})
	mux.HandleFunc("POST /v1/workspace/policies", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		var p workspace.Policy
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&p); err != nil {
			writeError(w, 400, err)
			return
		}
		p.ID = ""
		if err := workspace.ValidatePolicy(p); err != nil {
			writeError(w, 422, err)
			return
		}
		p.ID = "policy-" + shortID()
		if err := ws.CreatePolicy(r.Context(), &p); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 409, err)
			return
		}
		if err := ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditPolicyCreated, "policy", p.ID, map[string]any{"name": p.Name, "org_unit_id": p.OrgUnitID}); err != nil {
			log.Warn("audit policy create", "error", err)
		}
		writeJSON(w, 201, p)
	})
	mux.HandleFunc("PUT /v1/workspace/policies/{policyID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		var p workspace.Policy
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&p); err != nil {
			writeError(w, 400, err)
			return
		}
		p.ID = r.PathValue("policyID")
		if err := ws.UpdatePolicy(r.Context(), p); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if err := ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditPolicyUpdated, "policy", p.ID, map[string]any{"name": p.Name, "org_unit_id": p.OrgUnitID}); err != nil {
			log.Warn("audit policy update", "error", err)
		}
		stored, gErr := ws.GetPolicy(r.Context(), p.ID)
		if gErr != nil {
			writeJSON(w, 200, p)
			return
		}
		writeJSON(w, 200, stored)
	})
	mux.HandleFunc("DELETE /v1/workspace/policies/{policyID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		if err := ws.DeletePolicy(r.Context(), r.PathValue("policyID")); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		if err := ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditPolicyDeleted, "policy", r.PathValue("policyID"), nil); err != nil {
			log.Warn("audit policy delete", "error", err)
		}
		writeJSON(w, 200, map[string]bool{"deleted": true})
	})

	// Human requests (docs/org-structure.md §28, §37). Created and closed by
	// kernel activities through the internal token; the list is the UI inbox
	// backed by a real entity, not by event-stream reconstruction.
	mux.HandleFunc("GET /v1/workspace/human-requests", func(w http.ResponseWriter, r *http.Request) {
		// Empty project lists across projects, scoped server-side to the
		// principal's visible set (docs/activity-scoping.md §5).
		principal, allowed := gate.AllowQuery(w, r, controlplane.RoleReader, r.URL.Query().Get("project"))
		if !allowed {
			return
		}
		// Lazy expiry sweep (§33): rows whose wait ended without the close
		// activity still landing (kernel restart, activity failure).
		if expired, err := ws.ExpireHumanRequests(r.Context()); err != nil {
			log.Warn("sweep human requests", "error", err)
		} else if len(expired) > 0 {
			for _, id := range expired {
				_ = ws.RecordAccessAudit(r.Context(), "system", workspace.AuditHumanExpired, "human_request", id, nil)
			}
		}
		var requests []workspace.HumanRequest
		// workflow=1 — the ask-counter grain (runs tab badges, the header
		// badge): channel-notification rows (artifact review notices) never
		// count as «the run is waiting for a human». Absent — the full listing
		// the channel reply matcher and the notices inbox read.
		workflowOnly := r.URL.Query().Get("workflow") == "1"
		if project := r.URL.Query().Get("project"); project != "" {
			var err error
			if workflowOnly {
				requests, err = ws.ListHumanRequestsWorkflowOnly(r.Context(), project, nil, r.URL.Query().Get("status"), r.URL.Query().Get("user"), r.URL.Query().Get("open") == "1")
			} else {
				requests, err = ws.ListHumanRequests(r.Context(), project, r.URL.Query().Get("status"), r.URL.Query().Get("user"), r.URL.Query().Get("open") == "1")
			}
			if err != nil {
				writeError(w, 500, err)
				return
			}
		} else if visible, all := principal.AllowedProjects(); all {
			var err error
			if workflowOnly {
				requests, err = ws.ListHumanRequestsWorkflowOnly(r.Context(), "", nil, r.URL.Query().Get("status"), r.URL.Query().Get("user"), r.URL.Query().Get("open") == "1")
			} else {
				requests, err = ws.ListHumanRequests(r.Context(), "", r.URL.Query().Get("status"), r.URL.Query().Get("user"), r.URL.Query().Get("open") == "1")
			}
			if err != nil {
				writeError(w, 500, err)
				return
			}
		} else {
			var err error
			if workflowOnly {
				requests, err = ws.ListHumanRequestsWorkflowOnly(r.Context(), "", visible, r.URL.Query().Get("status"), r.URL.Query().Get("user"), r.URL.Query().Get("open") == "1")
			} else {
				requests, err = ws.ListHumanRequestsInProjects(r.Context(), visible, r.URL.Query().Get("status"), r.URL.Query().Get("user"), r.URL.Query().Get("open") == "1")
			}
			if err != nil {
				writeError(w, 500, err)
				return
			}
		}
		writeJSON(w, 200, map[string]any{"requests": requests})
	})
	// Inbound messages (docs/inbound-messages.md §11): the intake pipeline's
	// durable state machine — the UI inbox of channel-initiated messages. The
	// lazy expiry sweep ends clarification dialogs that outlived any reasonable
	// wait (kernel down, user gone) so the list never shows eternal "received".
	mux.HandleFunc("GET /v1/workspace/inbound-messages", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		sweepInboundRetention(r.Context(), ws, log)
		limit := 0
		if raw := r.URL.Query().Get("limit"); raw != "" {
			if parsed, pErr := strconv.Atoi(raw); pErr == nil {
				limit = parsed
			}
		}
		messages, err := ws.ListInboundMessages(r.Context(), r.URL.Query().Get("status"), r.URL.Query().Get("channel"), limit)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		// Run-visibility scope applies to the inbox too (docs/activity-scoping.md):
		// an operator sees their own messages (and, through org grants, their
		// units' people's); admins and service principals see everything. Trigger
		// ids in the actor list simply never match a sender_user_id.
		if actors, scoped := runVisibilityActors(r.Context(), ws, log, r); scoped {
			allowed := map[string]bool{}
			for _, actor := range actors {
				allowed[actor] = true
			}
			filtered := make([]workspace.InboundMessage, 0, len(messages))
			for _, message := range messages {
				if message.SenderUserID != "" && allowed[message.SenderUserID] {
					filtered = append(filtered, message)
				}
			}
			messages = filtered
		}
		// Status counters are independent of the list limit: the inbox shows
		// them on the filter chips, so a bounded list does not hide the scale.
		response := map[string]any{"messages": messages}
		if counts, cErr := ws.InboundMessageStatusCounts(r.Context()); cErr != nil {
			log.Warn("inbound message status counts", "error", cErr)
		} else {
			response["counts"] = counts
		}
		writeJSON(w, 200, response)
	})
	// Unified inbox (Входящие): one feed over both inbound paths — the intake
	// state machine and the conversation path (matrix threads, web chat) that
	// never lands in workspace_inbound_message. Row = channel → sender → what
	// was requested → what it produced; the same lazy sweeps and run-visibility
	// scope as the legacy handler above.
	mux.HandleFunc("GET /v1/workspace/inbox", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		sweepInboundRetention(r.Context(), ws, log)
		limit := 0
		if raw := r.URL.Query().Get("limit"); raw != "" {
			if parsed, pErr := strconv.Atoi(raw); pErr == nil {
				limit = parsed
			}
		}
		rows, err := ws.ListUnifiedInbox(r.Context(), r.URL.Query().Get("channel"), r.URL.Query().Get("status"), limit)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		if actors, scoped := runVisibilityActors(r.Context(), ws, log, r); scoped {
			allowed := map[string]bool{}
			for _, actor := range actors {
				allowed[actor] = true
			}
			filtered := make([]workspace.UnifiedInboxRow, 0, len(rows))
			for _, row := range rows {
				if row.SenderUserID != "" && allowed[row.SenderUserID] {
					filtered = append(filtered, row)
				}
			}
			rows = filtered
		}
		response := map[string]any{"rows": rows}
		if counts, cErr := ws.InboxChannelCounts(r.Context()); cErr != nil {
			log.Warn("inbox channel counts", "error", cErr)
		} else {
			response["counts"] = counts
		}
		writeJSON(w, 200, response)
	})
	mux.HandleFunc("POST /v1/workspace/human-requests", func(w http.ResponseWriter, r *http.Request) {
		// Upsert from the notification activity (internal token): creates the
		// pending row and records resolution + delivery outcome in one call.
		if !gate.Allow(w, r, controlplane.RoleOperator) {
			return
		}
		var body struct {
			workspace.HumanRequest
			QuestionBody  string `json:"matrix_question_body"`
			Sender        string `json:"matrix_sender"`
			TransactionID string `json:"matrix_transaction_id"`
			BotID         string `json:"matrix_bot_id"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<18)).Decode(&body); err != nil {
			writeError(w, 400, err)
			return
		}
		req := body.HumanRequest
		if req.ID == "" || req.RunID == "" || req.ProjectID == "" || req.Question == "" {
			writeError(w, 400, errors.New("id, run_id, project_id and question are required"))
			return
		}
		if req.Status == "" {
			req.Status = workspace.HumanStatusPending
		}
		// Pin the agent definition version at ask time (specs/quality-loop.md
		// §3.1): the verdict attributes to the snapshot that produced the
		// question. A client-supplied value is never trusted; an unresolvable
		// agent keeps 0 = unknown and stays out of per-version metrics.
		req.AgentVersion = 0
		if req.AgentID != "" {
			if a, aErr := ws.GetAgent(r.Context(), req.AgentID); aErr == nil {
				req.AgentVersion = a.DefinitionVersion
			}
		}
		if req.MatrixConversationID != "" && req.Status == workspace.HumanStatusPending {
			// Повтор отправки вопроса проходит через тот же контроль владельца и проекта.
			conversation, err := ws.GetConversation(r.Context(), req.MatrixConversationID)
			if err != nil || conversation.OwnerID != req.ResolvedUser {
				writeError(w, http.StatusNotFound, workspace.ErrNotFound)
				return
			}
			origin, valid := matrixOriginForTurn(conversation, "matrix")
			if !valid || origin.RootEventID != req.ThreadRef {
				writeError(w, http.StatusNotFound, workspace.ErrNotFound)
				return
			}
			allowed, err := matrixProjectAuthorized(r.Context(), ws, conversation.OwnerID, req.ProjectID)
			if err != nil || !allowed {
				writeError(w, http.StatusForbidden, errors.New(matrixProjectAccessDenied))
				return
			}
			if body.TransactionID != "" {
				if body.BotID != origin.BotID || body.Sender == "" || strings.TrimSpace(body.QuestionBody) == "" ||
					req.SourceMessageRef != "" || req.Channel != "matrix" {
					writeError(w, http.StatusBadRequest, workspace.ErrConflict)
					return
				}
				// Фиксируем адрес и текст вместе с вопросом до возврата в workflow.
				payload, err := json.Marshal(conversationMessagePayload{
					Channel: "matrix", Address: origin.RoomID, Thread: origin.RootEventID,
					Text: body.QuestionBody, MatrixBotID: origin.BotID, MatrixOwnerID: conversation.OwnerID,
					MatrixSender: body.Sender, MatrixTransactionID: body.TransactionID,
					HumanRequestID: req.ID, ApprovalHash: req.MatrixApprovalHash,
				})
				if err == nil {
					err = ws.QueueMatrixHumanRequest(r.Context(), &req, workspace.ConversationOutboxEvent{
						ID:             "matrix-question-" + stableConversationKey(conversation.ID, req.ID),
						OrganizationID: conversation.OrganizationID, ConversationID: conversation.ID,
						EventType: "question", Payload: payload,
					})
				}
				if err != nil {
					writeConversationError(w, err)
					return
				}
				writeJSON(w, http.StatusCreated, req)
				return
			}
		}
		if err := ws.CreateHumanRequest(r.Context(), &req); err != nil {
			writeError(w, 500, err)
			return
		}
		if req.MatrixConversationID != "" && req.Status == workspace.HumanStatusPending {
			// Повтор активности может принести тело из Temporal после его удаления.
			saved, err := ws.GetHumanRequest(r.Context(), req.ID)
			if err != nil {
				writeError(w, 500, err)
				return
			}
			if matrixBodyExpired(saved.CreatedAt) || saved.Question == "" {
				writeError(w, http.StatusGone, errors.New(workspace.MatrixPayloadExpired))
				return
			}
		}
		// The thread a retry re-posts into (activity replay after a partial
		// failure) must still pin the conversation: create is a no-op on an
		// existing row, so fill-when-empty here.
		if req.ThreadRef != "" {
			if err := ws.SetHumanRequestThreadRef(r.Context(), req.ID, req.ThreadRef); err != nil && !errors.Is(err, workspace.ErrNotFound) {
				log.Warn("pin human request thread", "id", req.ID, "error", err)
			}
		}
		if req.SourceMessageRef != "" {
			if err := ws.SetHumanRequestSourceMessageRef(r.Context(), req.ID, req.SourceMessageRef); err != nil && !errors.Is(err, workspace.ErrNotFound) {
				log.Warn("pin human request source message", "id", req.ID, "error", err)
			}
		}
		emitHitlVerdict(r.Context(), events, req)
		if req.Status == workspace.HumanStatusDelivered {
			if err := ws.DeliverHumanRequest(r.Context(), req.ID, req.ResolvedUser, req.Status, req.Channel, ""); err != nil && !errors.Is(err, workspace.ErrNotFound) {
				log.Warn("mark human request delivered", "id", req.ID, "error", err)
			}
		}
		// Team fan-out rows (docs/inbound-messages.md §8): upsert after the main
		// row so the delivery list always references an existing request.
		if len(req.Deliveries) > 0 {
			if err := ws.AddHumanRequestDeliveries(r.Context(), req.ID, req.Deliveries); err != nil {
				log.Warn("record human request deliveries", "id", req.ID, "error", err)
			}
		}
		action := workspace.AuditHumanCreated
		if req.Status == workspace.HumanStatusDelivered {
			action = workspace.AuditHumanDelivered
		}
		if req.Status == workspace.HumanStatusRejected {
			action = workspace.AuditHumanRejected
		}
		if err := ws.RecordAccessAudit(r.Context(), requestUserID(r), action, "human_request", req.ID, map[string]any{"run_id": req.RunID, "project_id": req.ProjectID, "recipient": req.Recipient, "resolved_user": req.ResolvedUser, "channel": req.Channel}); err != nil {
			log.Warn("audit human request create", "error", err)
		}
		writeJSON(w, 201, &req)
	})
	mux.HandleFunc("POST /v1/workspace/channel-widgets", func(w http.ResponseWriter, r *http.Request) {
		// Widget session pin (Bot API 10.4, docs/interactive-HITL.md): the
		// notification activity registers the posted widget's channel
		// placement so the inbound loop can resolve its queries to the ask.
		// Internal-token caller only (RoleOperator covers the loopback gate).
		if !gate.Allow(w, r, controlplane.RoleOperator) {
			return
		}
		var req workspace.ChannelWidget
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<15)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		if req.Channel == "" || req.ChatID == "" || req.MessageID == "" || req.RequestID == "" {
			writeError(w, 400, errors.New("channel, chat_id, message_id and request_id are required"))
			return
		}
		if len(req.State) > 4096 {
			writeError(w, 400, errors.New("widget state exceeds 4096 bytes"))
			return
		}
		if err := ws.UpsertChannelWidget(r.Context(), req); err != nil {
			writeError(w, 500, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /v1/workspace/human-requests/{requestID}/close", func(w http.ResponseWriter, r *http.Request) {
		// Close from the workflow activity after the wait resolved. The HTTP
		// approval path (below) closes answered/cancelled rows directly.
		if !gate.Allow(w, r, controlplane.RoleOperator) {
			return
		}
		var body struct {
			Status   string `json:"status"`
			Response string `json:"response"`
			ActorID  string `json:"actor_id"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body); err != nil {
			writeError(w, 400, err)
			return
		}
		id := r.PathValue("requestID")
		var err error
		switch body.Status {
		case "answered":
			row, transitioned, aErr := ws.AnswerHumanRequest(r.Context(), id, body.Response, body.ActorID)
			if aErr == nil {
				if transitioned {
					// Terminal transition with a verdict → hitl.verdict.recorded
					// (specs/quality-loop.md §9) through the durable outbox.
					// A re-close (the approval path got here first) stays silent:
					// the verdict is already journaled by the winner.
					emitHitlVerdict(r.Context(), events, row)
				}
				err = ws.RecordAccessAudit(r.Context(), body.ActorID, workspace.AuditHumanAnswered, "human_request", id, map[string]any{"response": body.Response})
			} else {
				err = aErr
			}
		case "cancelled":
			err = ws.CancelHumanRequest(r.Context(), id, body.ActorID)
			if err == nil {
				err = ws.RecordAccessAudit(r.Context(), body.ActorID, workspace.AuditHumanCancelled, "human_request", id, nil)
			}
		case "expired":
			_, err = ws.ExpireHumanRequestByID(r.Context(), id)
			if err == nil {
				err = ws.RecordAccessAudit(r.Context(), "system", workspace.AuditHumanExpired, "human_request", id, nil)
			}
		default:
			writeError(w, 422, errors.New("status must be answered, cancelled or expired"))
			return
		}
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				// Unknown id: a tool approval reusing the endpoint, not a human
				// request — nothing to close.
				writeJSON(w, 200, map[string]bool{"closed": false})
				return
			}
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"closed": true})
	})

	// Users
	mux.HandleFunc("GET /v1/workspace/users", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		users, err := ws.ListUsers(r.Context())
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"users": users})
	})
	registerUserMetricsRoutes(mux, gate, ws, habFactors)
	// The Users tab's expanded-row dossier (per-period runs, spend, sagas,
	// knowledge, asks and problems) rides the same gate and the same folds.
	registerUserStatsRoutes(mux, gate, ws, habFactors, observationURL, costPrices)
	// User facts (docs/inbound-messages.md §4.3): the explicit half of the
	// per-user picture — preferences and durable facts the dialogs work with.
	mux.HandleFunc("GET /v1/workspace/users/{userID}/facts", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		facts, err := ws.ListUserFacts(r.Context(), r.PathValue("userID"))
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"facts": facts})
	})
	mux.HandleFunc("POST /v1/workspace/users/{userID}/facts", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req struct {
			Fact   string `json:"fact"`
			Origin string `json:"origin,omitempty"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		if strings.TrimSpace(req.Fact) == "" {
			writeError(w, 422, fmt.Errorf("fact is required"))
			return
		}
		fact, err := ws.AddUserFact(r.Context(), r.PathValue("userID"), req.Fact, req.Origin)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, fact)
	})
	// The settings screen's edit: rewrite the fact text in place (the human is
	// the authority for their own profile — no agent validation here).
	mux.HandleFunc("PUT /v1/workspace/users/{userID}/facts/{factID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		id, err := strconv.ParseInt(r.PathValue("factID"), 10, 64)
		if err != nil {
			writeError(w, 400, err)
			return
		}
		var req struct {
			Fact string `json:"fact"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		if strings.TrimSpace(req.Fact) == "" {
			writeError(w, 422, fmt.Errorf("fact is required"))
			return
		}
		fact, err := ws.UpdateUserFact(r.Context(), r.PathValue("userID"), id, req.Fact)
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			if errors.Is(err, workspace.ErrConflict) {
				writeError(w, 409, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, fact)
	})
	mux.HandleFunc("DELETE /v1/workspace/users/{userID}/facts/{factID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		id, err := strconv.ParseInt(r.PathValue("factID"), 10, 64)
		if err != nil {
			writeError(w, 400, err)
			return
		}
		if err := ws.DeleteUserFact(r.Context(), r.PathValue("userID"), id); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"deleted": true})
	})
	mux.HandleFunc("GET /v1/workspace/users/{userID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		user, err := ws.GetUser(r.Context(), r.PathValue("userID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		user.HasToken = user.Token != ""
		user.Token = "" // never expose bearer tokens on reads
		writeJSON(w, 200, user)
	})
	mux.HandleFunc("POST /v1/workspace/users", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		var req workspace.CreateUserRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		if strings.TrimSpace(req.Name) == "" || strings.TrimSpace(req.Role) == "" {
			writeError(w, 422, errors.New("name and role are required"))
			return
		}
		if req.ID == "" {
			req.ID = "user-" + shortID()
		}
		token := strings.TrimSpace(req.Token)
		if token == "" {
			token = generateToken()
		}
		active := req.Active != nil && *req.Active
		if err := workspace.ValidateChannels(req.Channels); err != nil {
			writeError(w, 422, err)
			return
		}
		if err := validateChannelTypes(req.Channels); err != nil {
			writeError(w, 422, err)
			return
		}
		orgUnitID := ""
		if req.OrgUnitID != nil {
			orgUnitID = *req.OrgUnitID
		}
		jobTitle := ""
		if req.JobTitle != nil {
			jobTitle = strings.TrimSpace(*req.JobTitle)
		}
		// Optional password login: hashed before the insert, never stored raw.
		passwordHash := ""
		if req.Password != nil && *req.Password != "" {
			if len(*req.Password) < 8 {
				writeError(w, 422, errors.New("password must be at least 8 characters"))
				return
			}
			hash, err := workspace.HashPassword(*req.Password)
			if err != nil {
				writeError(w, 500, err)
				return
			}
			passwordHash = hash
		}
		var attributes map[string]string
		if req.Attributes != nil {
			attributes = *req.Attributes
		}
		user := &workspace.User{ID: req.ID, Name: req.Name, Email: req.Email, Role: req.Role, Token: token, PasswordHash: passwordHash, OrgUnitID: orgUnitID, JobTitle: jobTitle, Attributes: attributes, Active: active, Channels: req.Channels, PreferredChannel: req.PreferredChannel}
		if err := ws.CreateUser(r.Context(), user); err != nil {
			writeError(w, 500, err)
			return
		}
		refreshUserTokens()
		writeJSON(w, 201, user)
	})
	mux.HandleFunc("PUT /v1/workspace/users/{userID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		var req workspace.CreateUserRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		active := req.Active != nil && *req.Active
		// Channels are profile-level self-service state (see the dedicated
		// /channels endpoint): an admin editing roles must not wipe them.
		existing, err := ws.GetUser(r.Context(), r.PathValue("userID"))
		if err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		// nil org_unit_id keeps the assignment: plain role/name edits must not
		// silently relax a user's scope back to "sees everything".
		orgUnitID := existing.OrgUnitID
		if req.OrgUnitID != nil {
			orgUnitID = *req.OrgUnitID
		}
		// nil job_title keeps the current one: a role/name edit must not wipe
		// the group address.
		jobTitle := existing.JobTitle
		if req.JobTitle != nil {
			jobTitle = strings.TrimSpace(*req.JobTitle)
		}
		// nil attributes keep the profile's key-value map: admin edits of role
		// or name must not wipe the user's git identity and other attributes.
		attributes := existing.Attributes
		if req.Attributes != nil {
			attributes = *req.Attributes
		}
		user := workspace.User{ID: r.PathValue("userID"), Name: req.Name, Email: req.Email, Role: req.Role, OrgUnitID: orgUnitID, JobTitle: jobTitle, Attributes: attributes, Active: active, Channels: existing.Channels, PreferredChannel: existing.PreferredChannel}
		if err := ws.UpdateUser(r.Context(), user); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		// A non-empty password replaces the stored hash; empty/absent keeps the
		// current one — an admin editing a role must not lock the user out.
		if req.Password != nil && *req.Password != "" {
			if len(*req.Password) < 8 {
				writeError(w, 422, errors.New("password must be at least 8 characters"))
				return
			}
			hash, err := workspace.HashPassword(*req.Password)
			if err != nil {
				writeError(w, 500, err)
				return
			}
			if err := ws.SetUserPassword(r.Context(), user.ID, hash); err != nil {
				writeError(w, 500, err)
				return
			}
		}
		// A scope change reshapes what the user sees — audit it (§36).
		if orgUnitID != existing.OrgUnitID {
			if err := ws.RecordAccessAudit(r.Context(), requestUserID(r), workspace.AuditUserOrgUnitChanged, "user", user.ID, map[string]any{"from": existing.OrgUnitID, "to": orgUnitID}); err != nil {
				log.Warn("audit user org unit change", "error", err)
			}
		}
		refreshUserTokens()
		writeJSON(w, 200, user)
	})
	// Self-service communication channels: a user manages their own delivery
	// transports (docs/triggers-and-escalations.md §6). Admins may edit any
	// user's channels; everyone else only their own record.
	mux.HandleFunc("PUT /v1/workspace/users/{userID}/channels", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		principal, authenticated := controlplane.FromContext(r.Context())
		userID := r.PathValue("userID")
		if authenticated && principal.Role < controlplane.RoleAdmin && principal.UserID != userID && principal.Subject != userID {
			writeError(w, 403, errors.New("channels can only be edited by their owner or an admin"))
			return
		}
		var req struct {
			Channels         []workspace.UserChannel `json:"channels"`
			PreferredChannel string                  `json:"preferred_channel"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		if err := workspace.ValidateChannels(req.Channels); err != nil {
			writeError(w, 422, err)
			return
		}
		if err := validateChannelTypes(req.Channels); err != nil {
			writeError(w, 422, err)
			return
		}
		preferred := strings.TrimSpace(req.PreferredChannel)
		if preferred != "" && preferred != "web" {
			found := false
			for _, channel := range req.Channels {
				if channel.Type == preferred && channel.Enabled {
					found = true
					break
				}
			}
			if !found {
				writeError(w, 422, errors.New("preferred channel must be web or an enabled configured channel"))
				return
			}
		}
		if err := ws.UpdateUserChannels(r.Context(), userID, req.Channels, preferred); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		user, err := ws.GetUser(r.Context(), userID)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		user.HasToken = user.Token != ""
		user.Token = "" // never expose bearer tokens on reads
		writeJSON(w, 200, user)
	})
	// Deliverable channel types (docs/triggers-and-escalations.md §7): the
	// kernel's transport registry, served to the UI so users pick from what
	// the kernel can actually deliver. Configured flags reflect the effective
	// credentials (database overlay over env), so an admin wiring bot
	// credentials in the settings screen is visible at once.
	mux.HandleFunc("GET /v1/workspace/channel-types", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		stored, err := ws.ChannelTransport(r.Context())
		if err != nil {
			writeError(w, 500, err)
			return
		}
		effective := agent.ChannelSettings{Channels: stored.Payload, UIURL: stored.UIURL}.OverlayEnv()
		writeJSON(w, 200, map[string]any{"types": agent.ChannelTypesWith(effective)})
	})
	// channelSettingsView is the masked admin view of the channel settings
	// overlay, rendered generically from the driver registry: plain values for
	// non-secrets, set+hint for secrets, and the winning source per field so
	// precedence is never a mystery. The schema section tells the UI which
	// channels and fields exist — adding a channel needs no UI work.
	channelSettingsView := func(stored workspace.ChannelTransport, envSettings agent.ChannelSettings, err error) (map[string]any, error) {
		if err != nil {
			return nil, err
		}
		plain := func(storedValue, envValue string) map[string]any {
			field := map[string]any{"value": storedValue, "source": "none"}
			switch {
			case storedValue != "":
				field["source"] = "database"
			case envValue != "":
				field["value"] = envValue
				field["source"] = "env"
			}
			return field
		}
		secret := func(storedValue, envValue string) map[string]any {
			field := map[string]any{"set": false, "source": "none"}
			switch {
			case storedValue != "":
				field["set"] = true
				field["hint"] = agent.SecretHint(storedValue)
				field["source"] = "database"
			case envValue != "":
				field["set"] = true
				field["hint"] = agent.SecretHint(envValue)
				field["source"] = "env"
			}
			return field
		}
		schema := []map[string]any{}
		channels := map[string]any{}
		for _, driver := range agent.ChannelDrivers() {
			spec := driver.Spec()
			if len(spec.Settings) == 0 {
				continue // self-contained channels have nothing to configure
			}
			fields := []map[string]any{}
			values := map[string]any{}
			for _, field := range spec.Settings {
				storedValue := stored.Payload[driver.Type()][field.Name]
				envValue := envSettings.Channels[driver.Type()][field.Name]
				if field.Secret {
					values[field.Name] = secret(storedValue, envValue)
				} else {
					values[field.Name] = plain(storedValue, envValue)
				}
				fields = append(fields, map[string]any{"name": field.Name, "label": field.Label, "secret": field.Secret})
			}
			channels[driver.Type()] = values
			schema = append(schema, map[string]any{"type": driver.Type(), "label": spec.Label, "fields": fields})
		}
		return map[string]any{
			"schema":     schema,
			"channels":   channels,
			"ui_url":     plain(stored.UIURL, envSettings.UIURL),
			"updated_at": stored.UpdatedAt,
		}, nil
	}
	// Transport settings (admin): read masked, write upsert. Secrets never
	// travel back — GET reports set+hint only; PUT sets a secret when a
	// non-empty value is posted and clears the named fields via "clear".
	mux.HandleFunc("GET /v1/workspace/channel-settings", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		stored, err := ws.ChannelTransport(r.Context())
		view, viewErr := channelSettingsView(stored, agent.ChannelSettingsFromEnv(), err)
		if viewErr != nil {
			writeError(w, 500, viewErr)
			return
		}
		writeJSON(w, 200, view)
	})
	// Transport settings (admin): read masked, write upsert. Secrets never
	// travel back — GET reports set+hint only; PUT sets a secret when a
	// non-empty value is posted and clears fields via "clear" ("type.field"
	// names, or "ui_url"). The writable surface is the driver registry:
	// unknown channels/fields are rejected, not silently stored.
	mux.HandleFunc("PUT /v1/workspace/channel-settings", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		var req struct {
			UIURL    *string                       `json:"ui_url"`
			Channels map[string]map[string]*string `json:"channels"`
			Clear    []string                      `json:"clear"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		known := map[string]map[string]bool{} // channel type → field name → secret
		for _, driver := range agent.ChannelDrivers() {
			fields := map[string]bool{}
			for _, field := range driver.Spec().Settings {
				fields[field.Name] = field.Secret
			}
			known[driver.Type()] = fields
		}
		for channelType, fields := range req.Channels {
			if _, ok := known[channelType]; !ok {
				writeError(w, 422, fmt.Errorf("unknown channel type %q", channelType))
				return
			}
			for name := range fields {
				if _, ok := known[channelType][name]; !ok {
					writeError(w, 422, fmt.Errorf("unknown setting %q for channel %q", name, channelType))
					return
				}
			}
		}
		current, err := ws.ChannelTransport(r.Context())
		if err != nil {
			writeError(w, 500, err)
			return
		}
		if current.Payload == nil {
			current.Payload = map[string]map[string]string{}
		}
		if req.UIURL != nil {
			current.UIURL = strings.TrimSpace(*req.UIURL)
		}
		for channelType, fields := range req.Channels {
			stored := current.Payload[channelType]
			if stored == nil {
				stored = map[string]string{}
				current.Payload[channelType] = stored
			}
			for name, value := range fields {
				if value == nil {
					continue
				}
				trimmed := strings.TrimSpace(*value)
				// Secrets: an empty post means "not changing" — the form never
				// echoes values back, so only a non-empty input replaces one.
				// Plain fields: presence sets, even to empty (clears the overlay).
				if known[channelType][name] && trimmed == "" {
					continue
				}
				stored[name] = trimmed
			}
		}
		for _, name := range req.Clear {
			if name == "ui_url" {
				current.UIURL = ""
				continue
			}
			channelType, field, ok := strings.Cut(name, ".")
			if !ok {
				writeError(w, 422, fmt.Errorf("clear entry %q must be a channel.field name", name))
				return
			}
			if _, isKnown := known[channelType][field]; !isKnown {
				writeError(w, 422, fmt.Errorf("unknown setting %q", name))
				return
			}
			delete(current.Payload[channelType], field)
		}
		if err := ws.SaveChannelTransport(r.Context(), current); err != nil {
			writeError(w, 500, err)
			return
		}
		stored, err := ws.ChannelTransport(r.Context())
		view, viewErr := channelSettingsView(stored, agent.ChannelSettingsFromEnv(), err)
		if viewErr != nil {
			writeError(w, 500, viewErr)
			return
		}
		writeJSON(w, 200, view)
	})
	// Regenerate a user's bearer token server-side. The new token takes
	// effect immediately and the old one is revoked at once.
	mux.HandleFunc("POST /v1/workspace/users/{userID}/token", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		token := generateToken()
		if err := ws.UpdateUserToken(r.Context(), r.PathValue("userID"), token); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		refreshUserTokens()
		writeJSON(w, 200, map[string]any{"id": r.PathValue("userID"), "token": token})
	})
	mux.HandleFunc("DELETE /v1/workspace/users/{userID}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleAdmin) {
			return
		}
		if err := ws.DeleteUser(r.Context(), r.PathValue("userID")); err != nil {
			if errors.Is(err, workspace.ErrNotFound) {
				writeError(w, 404, err)
				return
			}
			writeError(w, 500, err)
			return
		}
		refreshUserTokens()
		writeJSON(w, 200, map[string]any{"deleted": true})
	})

	// Stand-to-stand transfer (docs/user/operations.md §2): export/import of
	// skills and agents in the internal format. Admin-only.
	registerTransferRoutes(mux, gate, ws)
	// UI-triggered PostgreSQL backup (run history included) with a size estimate
	// and live progress. Admin-only; the sandbox root is out of scope
	// (scripts/backup.sh covers project files). Artifacts land under
	// TEMPORALITY_BACKUP_DIR (default ./backups).
	backupMgr := newBackupManager(databaseURL, env("TEMPORALITY_BACKUP_DIR", "/backups"), ws, log)
	registerBackupRoutes(mux, gate, backupMgr)
	// Automatic daily backup at the configured UTC time + retention rotation.
	backupMgr.startBackupScheduler(ctx, log)
	// Egress control (docs/agent-behavior-monitoring.md §7): generate the
	// proxy config from agent settings; agent CRUD nudges regeneration.
	startEgressLoop(ctx, log, ws, env("KERNEL_DOCKER_BINARY", "docker"))
	// Installation judge model (docs/agent-evolution.md §8): the knowledge contours resolve their judge model here.
	RegisterJudgeRoutes(mux, gate, ws, events, log)
	// Judge-driven knowledge-area normalization (docs/human-knowledge-explorer.md §4.2).
	RegisterKnowledgeAreaRoutes(mux, gate, ws, secretMasterKey, observationURL, log)
	// Semantic knowledge search (docs/supervisor-model.md §6.6): lexical +
	// semantic tiers through the journal's hint matcher, exposed as search.
	RegisterKnowledgeSearchRoutes(mux, gate, activities)
	// Supervisor settings (docs/supervisor-model.md): judge/vision/embedding
	// models and the human-attention coefficients.
	RegisterSupervisorRoutes(mux, gate, ws, activities)
	RegisterSupervisorQueueRoutes(ctx, mux, ws, gate, observationURL, log)
	// Supervisor model spend (docs/supervisor-model.md §7): the token/cost
	// aggregate behind the dashboard's supervisor tab card.
	registerSupervisorUsageRoutes(mux, gate, observationURL, costPrices)
	// Organizational Operations (docs/temporality-organizational-operations-
	// spec.md): the org activity projection, the per-node supervisor batches,
	// the awareness steer delivery and the board APIs. ORG_OPERATIONS=off
	// disables the supervisor + delivery loops (the projection keeps folding
	// — the boards read it).
	// Contextual learning (docs/ai-guided-onboarding-and-learning.md, P0):
	// the semantic UI-target catalog and the supervisor explain endpoint.
	RegisterLearningRoutes(mux, gate, ws, visibleUnits, supervisorUsageClient, log)
	RegisterOrgOperationsRoutes(ctx, orgRoutesDeps{
		mux: mux, gate: gate, ws: ws, visibleUnits: visibleUnits,
		observationURL: observationURL, journalToken: runJournalBearer, log: log,
	}, activities, temporalClient, supervisorUsageClient)
	// Monthly org usage accounting (policy monthly caps): folds model.completed
	// into org_month_usage — the policy admission gate and the usage stats
	// read the same rows.
	StartOrgUsageLoop(ctx, log, ws, observationURL, costPrices)
	// Automatic monthly usage reports (docs/usage-report.md): fold every
	// uncovered closed calendar month through the usage aggregates and
	// journal usage.monthly_report — no more manual copies out of the UI.
	StartUsageReportLoop(ctx, log, costAPI, observationURL, events.Enqueue)
	// Personal daily brief («Мой день») + the personal GTD todos: the landing
	// surface for users without the full dashboard, pre-built hourly for
	// users with recent activity (lazily on first GET for everybody else).
	registerPersonalBriefRoutes(mux, gate, ws, observationURL, costPrices, supervisorUsageClient, log)
	// Personal Work OS (docs/personal-work-os-audit.md §4): self-scoped tasks,
	// projects, the supervisor inbox and «Мой день» next to the brief. The saga
	// lister feeds live sagas into the supervisor's analysis context.
	registerWorkOSRoutes(mux, gate, ws, supervisorUsageClient, newWorkOSSagaLister(activities, 0), log)
	// Desktop Gateway (docs/temporality-desktop.md §16): серверная сторона
	// протокола temporality.desktop/1 — снимок состояния, команды и WS-каналы
	// событий/исполнения для Tauri-клиента. Те же модели и self-scope, что и у
	// Personal Work OS; события мутаций уходят в durable outbox журнала.
	// HITL-решения десктопа сигналят в workflow тем же ApprovalSignal, что и
	// POST /v1/agent/runs/{runID}/approval; живой вывод инструментов — мостом
	// из agent.Console (operation_id ↔ tool_request_id).
	desktopApprovalHook := func(ctx context.Context, runID, operationID string, approved bool, values map[string]any, reason, actorID string) error {
		project := ""
		if row, err := ws.GetHumanRequest(ctx, operationID); err == nil {
			project = row.ProjectID
			if row.RunID != "" {
				runID = row.RunID
			}
			// Карточка запроса полномочий (execution.mandate.request): run_id —
			// «mandate-request/<id>», а ждёт решения workflow реального рана —
			// он записан в самом мандате.
			if mandateID, ok := execPrefNarrowMandateID(row.RunID); ok {
				if mandate, err := ws.GetMandate(ctx, mandateID); err == nil && mandate.RunID != "" {
					runID = mandate.RunID
				}
			}
			// Запрос полномочий из диалога (conversation-ход): ждущего workflow
			// нет — решение доходит закрытием строки (сам ход ждёт её закрытия),
			// сигнал в несуществующий workflow только сломал бы решение 409 и
			// оставил бы карточку открытой.
			if strings.HasPrefix(runID, conversationRunPrefix) {
				return nil
			}
		}
		childRunID, _, _ := strings.Cut(operationID, "/turn/")
		workflowID := workflowIDFor(activities.SourceID, project, runID)
		if childRunID != runID && strings.HasPrefix(childRunID, runID+"/") {
			workflowID = workflowIDFor(activities.SourceID, project, childRunID)
		}
		approval := agent.Approval{
			OperationID: operationID,
			Approved:    approved,
			ActorID:     actorID,
			Reason:      reason,
			Values:      values,
		}
		if reason != "" {
			approval.Response = reason
		}
		return temporalClient.SignalWorkflow(ctx, workflowID, "", agent.ApprovalSignal, approval)
	}
	// Отмена исполнения десктопом (§9.2 плана UX): тот же Temporal-cancel,
	// что и POST /v1/agent/runs/{runID}/cancel.
	desktopCancelRun := func(ctx context.Context, runID, project string) error {
		return temporalClient.CancelWorkflow(ctx, workflowIDFor(activities.SourceID, project, runID), "")
	}
	registerDesktopRoutes(mux, gate, ws, events, wake, observationURL, activities.Console, desktopApprovalHook, desktopCancelRun, temporalClient, webTurns, costAPI, activities.Tokens, log)
	// Смысловое обобщение сессии (§8.1) получает исполнение ядра здесь: модель
	// доступна уже после сборки desktop-маршрутов.
	SetDesktopActivities(activities)
	// Alert Engine и Watch Service (docs/execution-control-plane.md §12–13):
	// детерминированные правила и корреляция событий поверх потока Execution
	// Events; уведомления — существующими каналами (§13.4).
	go StartExecutionAlertEngine(ctx, AlertEngineDeps{
		Gate:    gate,
		Store:   ws,
		Journal: events,
		Signal:  temporalClient,
		// Доставка Watch-уведомлений каналами (§13.4): Matrix/прочие — через
		// channel-registry, in_app/desktop — событиями alert.* в журнале.
		Notify: (&execAlertChannelNotifier{
			store:    ws,
			settings: activities.ChannelSettings,
			client:   activities.HTTP,
			log:      log,
		}).Notify,
		Log: log,
	})
	// Semantic Activity (docs/uee-execution-control-fixes.md §7, механизм B):
	// асинхронные LLM-аннотации поверх событий Activity — производные
	// комментарии модели, не влияющие на исполнение; модель недоступна —
	// аннотации честно не генерируются.
	StartActivityAnnotationWorker(ctx, ActivityAnnotationDeps{
		JournalURL:   observationURL,
		JournalToken: runJournalBearer,
		Model:        qualityModelClient,
		Log:          log,
		Locale:       "ru",
	})
	// Thinking digest (§5.1 механизм C): эфемерная суть размышлений хода одной
	// фразой на языке пользователя — уходит в token_stream, в журнал не пишется.
	StartThinkingDigestWorker(ctx, ThinkingDigestDeps{
		Tokens: activities.Tokens,
		Model:  qualityModelClient,
		Log:    log,
	})
	// Agent tool surface for the same personal todos: the run's human starter
	// is the only scope (kernel-internal identity + explicit actor on every
	// call), so an agent plans and executes the starter's tasks on their
	// «Мой день» board without ever touching another user's list.
	registerInternalTodoRoutes(mux, ws)
	StartPersonalBriefLoop(ctx, log, ws, observationURL, costPrices, supervisorUsageClient)
	// Delegation result sweep (docs/personal-work-os-audit.md §7.4): reconcile
	// agent delegations with their runs every ~3 minutes.
	StartWorkDelegationSweep(ctx, log, ws)
	StartWorkRecurrenceSweep(ctx, log, ws)
	// Calendar integration (docs/personal-work-os-audit.md §8): self-scoped
	// calendar connections (CalDAV / Exchange EWS / ICS) with sealed
	// credentials — same master key as the secrets routes.
	registerCalendarRoutes(mux, gate, ws, secretMasterKey, log)
	// Calendar sync sweep (audit §8.3): refresh the busy-occurrence cache of
	// every enabled calendar whose interval elapsed, every ~5 minutes.
	StartCalendarSyncLoop(ctx, log, ws, secretMasterKey, nil)
	// Semantic knowledge layer (docs/supervisor-model.md §6): preload the
	// in-process embedding model, then backfill knowledge missing a vector.
	activities.StartEmbeddingPreload()
	startEmbeddingBackfillLoop(ctx, log, activities, observationURL, supervisorUsageClient)
	// Supervisor triage (docs/supervisor-model.md §3 wave A1): diagnose
	// failed runs with the supervisor model, journal supervisor.verdict.
	startSupervisorTriageLoop(ctx, log, activities, ws, observationURL, liveness, supervisorUsageClient)
	// Learning needs (docs/ai-guided-onboarding-and-learning.md, P3):
	// factual config vs capability mastery — capped suggestions into the
	// learning center, never a notification flood. Own slow cadence.
	startLearningNeedsLoop(ctx, log, ws)
	// AgentSRE metrics rollup (docs/agent-evolution.md §3): per-version daily
	// counters and observation verdicts — how a version proves itself on real
	// work instead of a pre-apply gate.
	go startAgentMetricsRollup(ctx, log, ws, observationURL)
	// Review deadline sweep (docs/artifact-lifecycle.md §6 Phase 2): one
	// reminder past ARTIFACT_REVIEW_TIMEOUT, one escalation to the org head
	// (else admins) after another silent timeout. Disabled by "0".
	go runArtifactReviewSweep(ctx, ws, reviewNotifier, events, log)
	// Relation curator (docs/knowledge-evolution.md): candidate relations
	// resolve themselves — usefulness thresholds confirm, the supervisor
	// judge resolves strong pairs, dismissals are sticky. Human triage of
	// thousands of topic pairs was never a plan.
	go runRelationCurator(ctx, relationCuratorDeps{
		activities: activities, log: log,
		fetchMeta:      relationMetaFetcher(ctx, observationURL, ws),
		fetchTelemetry: relationTelemetryFetcher(observationURL),
		fetchVerdicts:  relationVerdictFetcher(observationURL),
		judge:          relationJudgeAdapter(ctx, supervisorUsageClient),
		fetchConflicts: relationConflictFetcher(observationURL),
		judgeConflict:  relationConflictJudgeAdapter(ctx, supervisorUsageClient),
	})
	registerExampleRoutes(mux, temporalClient, taskQueue, activities, gate)
	// Inbound pipeline (docs/inbound-messages.md): initiative messages are
	// registered, deduplicated and served by the conversation runtime. The
	// legacy intake engine — the "intake" system project, its classification
	// agent and its loopback endpoints — is retired (docs/conversational-
	// runtime-refactoring.md §17): routing is assistant-first and background
	// work goes through start_background_task.
	intakeEnabled := intakeEnabledFromEnv()
	intakeRatePerHour := intakeRatePerHourFromEnv()
	// ConversationTaskLauncher (docs/conversational-runtime-refactoring.md
	// §6): the shared entry point from conversational execution into the Task
	// Runtime — the Lead escalates explicit work with start_background_task,
	// this service owns the launch sequence, its identity and its recovery.
	convLauncher := &conversationTaskLauncher{
		log: log, ws: ws, activities: activities, temporal: temporalClient,
		taskQueue: taskQueue, sourceID: activities.SourceID, costPrices: costPrices, quotas: quotas,
		events: events, resolveRun: resolveRunState,
	}
	conversationLaunchRegistry.Store(convLauncher)
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				convLauncher.RedriveStarting(ctx)
				convLauncher.RedeliverStalledResults(ctx)
			}
		}
	}()
	intakeEmitter := intakeEventEnqueuer(events.Enqueue, activities.SourceID)
	// Inbound channel loops (docs/channels.md §5): every two-way driver gets
	// its inbound feed — pull drivers a poll loop, push drivers a webhook
	// route on the kernel's own mux. Replies in a chat route back into paused
	// runs through the same approval signal the web inbox uses, and everything
	// else enters the intake pipeline. Poll loops idle (30s re-check) while
	// the channel is not configured; cursors and account identity survive
	// restarts in workspace_channel_cursor.
	// The durable outbox (docs/conversational-runtime.md §13.3) needs one
	// transport loop per channel: both construction paths below register
	// themselves so the delivery loop can find a live driver for any event.
	outboxLoops := map[string]*channelInboundLoop{}
	channelTurn := func(turnCtx context.Context, conversation workspace.Conversation, history []workspace.ConversationMessage, tokenKey string, directives []string) (string, error) {
		if diagnostics, ok := turnCtx.Value(conversationTurnDiagnosticsKey{}).(*conversationTurnDiagnostics); ok {
			diagnostics.prices = costPrices
		}
		return runConversationTurn(turnCtx, activities, ws, conversation, history, tokenKey, directives...)
	}
	for _, driver := range agent.ChannelDrivers() {
		if hook := driver.Webhook(); hook != nil {
			receiver := &channelWebhookReceiver{
				loop: &channelInboundLoop{
					driver:     driver,
					httpClient: activities.HTTP,
					settings:   activities.ChannelSettings,
					store:      ws,
					resolveRun: resolveRunState,
					journal:    runJournal,
					sourceID:   activities.SourceID,
					log:        log,
					turn:       channelTurn,
					// R1 (kernel-wedge-2026-10-21): this pipeline runs both
					// from the channel webhook's HTTP request and from the
					// poll loop — either way every signal/note rides the
					// temporal RPC deadline; failures keep the loop's
					// existing log-and-skip handling (a channel webhook is
					// not the JSON API, so no 503 rewrite applies).
					signal: func(ctx context.Context, workflowID string, approval agent.Approval) error {
						rpcCtx, cancel := context.WithTimeout(ctx, temporalRPCTimeout())
						defer cancel()
						return temporalClient.SignalWorkflow(rpcCtx, workflowID, "", agent.ApprovalSignal, approval)
					},
					emit:          intakeEmitter,
					intakeEnabled: intakeEnabled,
					ratePerHour:   intakeRatePerHour,
					events:        events,
				},
				hook: hook,
				log:  log,
			}
			outboxLoops[driver.Type()] = receiver.loop
			mux.HandleFunc(hook.Route(), receiver.handle)
			log.Info("channel webhook registered", "channel", driver.Type(), "route", hook.Route())
			continue
		}
		poller := driver.Poller()
		if poller == nil {
			continue // outbound-only channel
		}
		loop := &channelInboundLoop{
			driver:     driver,
			poller:     poller,
			httpClient: activities.HTTP,
			settings:   activities.ChannelSettings,
			store:      ws,
			resolveRun: resolveRunState,
			journal:    runJournal,
			sourceID:   activities.SourceID,
			log:        log,
			turn:       channelTurn,
			// R1 (kernel-wedge-2026-10-21): the poll-loop signals ride the
			// temporal RPC deadline like every other handler-initiated RPC —
			// failures keep the loop's existing log-and-skip handling.
			signal: func(ctx context.Context, workflowID string, approval agent.Approval) error {
				rpcCtx, cancel := context.WithTimeout(ctx, temporalRPCTimeout())
				defer cancel()
				return temporalClient.SignalWorkflow(rpcCtx, workflowID, "", agent.ApprovalSignal, approval)
			},
			emit:          intakeEmitter,
			intakeEnabled: intakeEnabled,
			ratePerHour:   intakeRatePerHour,
			events:        events,
		}
		outboxLoops[driver.Type()] = loop
		go loop.run(ctx)
	}
	// Durable delivery (docs/conversational-runtime.md §13.3): one global
	// outbox loop drains run answers and direct-turn messages; transports
	// stay with the channel loops. onTurn redrives turns orphaned by a crash
	// mid-model-call after the grace window.
	go (&conversationOutboxLoop{
		store:      ws,
		lookup:     func(channel string) *channelInboundLoop { return outboxLoops[channel] },
		resolveRun: resolveRunState,
		onTurn: func(message workspace.ConversationMessage) {
			if message.Source == "workspace_chat" {
				// Веб-чат: зомби-ходы (рестарт между ответом и статусом) или
				// оборванные горутины — тот же исполнитель, что и у POST.
				if webTurns != nil {
					webTurns.recoverStaleTurn(message)
				}
				return
			}
			if loop := outboxLoops[message.Source]; loop != nil {
				loop.redispatchStaleTurn(message)
			}
		},
		log: log,
	}).run(ctx)
	// The gate wraps everything except the password-login route: an
	// unauthenticated caller may reach exactly POST /v1/auth/login, every other
	// path still requires a bearer token (or the anonymous pass-through when
	// the gate is disabled).
	//
	// nginx (see debugger/nginx.conf) proxies /kernel-api/ WITHOUT a URI part
	// so that run ids with encoded slashes (%2F) reach us byte-for-byte
	// untouched — the only forwarding style that neither decodes nor
	// double-escapes them. The price is that the /kernel-api prefix arrives
	// intact, so it is stripped here, from both Path and RawPath, before any
	// routing decision. The strip is a no-op when the prefix is absent (vite
	// dev proxy and direct :8090 calls), and idempotent when present.
	authed := gate.Authenticate(mux)
	root := kernelRootHandler(mux, authed)
	// Boot complete: hand the socket from the liveness bootstrap to the real
	// API. Close first — the listener goroutine releases :8090, then the full
	// server binds it; a brief connection-refused window between the two is
	// fine (callers retry) and beats minutes of a closed port.
	if err := bootServer.Close(); err != nil {
		log.Warn("close the boot listener", "error", err)
	}
	server := newKernelHTTPServer(address, root)
	// Bounded drain (restart-time fix): Shutdown waits for every active
	// connection, and the SSE run/token/console streams hold theirs for as
	// long as the client keeps the page open — a stuck run's stream never
	// ends on its own (the tool ceiling alone is 15 minutes), so the old
	// unbounded Shutdown(context.Background()) turned each restart into a
	// SIGKILL lottery: the process hung in Shutdown until docker's default
	// 10s grace expired (or forever under `go run` + Ctrl-C). Eight seconds
	// is far above any plain request; stream clients reconnect either way —
	// they already survive the SIGKILL this bound replaces.
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			log.Warn("graceful shutdown timed out; closing remaining connections (stream clients reconnect)", "error", err)
			_ = server.Close()
		}
	}()
	bootDone.Store(true)
	log.Info("agent kernel started", "address", address, "task_queue", taskQueue)
	serveErr := server.ListenAndServe()
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		log.Error("serve kernel API", "error", serveErr)
		stop()
		os.Exit(1)
	}
	drainWorker()
}

// kernelRootHandler is the real server's top handler: strip the nginx proxy
// prefix, let the small set of gate-exempt routes through to the mux, rewrite
// /nudge onto its RPC deadline, and hand everything else to the bearer gate.
// The exemptions live here (not in the gate) because they are wiring-level
// facts about this process's surfaces, not auth-policy decisions:
//
//   - /livez and /healthz — liveness/readiness probes (compose healthcheck,
//     orchestrators) carry no tokens; a 401 here read as a dead kernel and
//     flapped the container health forever. Both endpoints expose nothing
//     beyond ok/version, and the boot listener already answered them
//     publicly from the first second — the real server just keeps that
//     contract after the socket swap.
//   - /v1/auth/login, /v1/auth/methods, /v1/auth/oidc/*, /v1/auth/logout —
//     the login surfaces an unauthenticated caller must reach by definition.
//   - /v1/workspace/webhook/* — deliveries authorize against the matched
//     trigger's own token inside the handler.
//
// /nudge is not an exemption: it rides authed, but through the R1 deadline
// wrapper (kernel-wedge-2026-10-21) installed at this wiring point —
// see nudgeWithRPCDeadline and matchesNudgeRPCRoute.
func kernelRootHandler(mux http.Handler, authed http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stripKernelAPIProxyPrefix(r)
		if r.Method == http.MethodGet && (r.URL.Path == "/livez" || r.URL.Path == "/healthz") {
			mux.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/v1/auth/login" {
			mux.ServeHTTP(w, r)
			return
		}
		// Federation login surface (docs/auth-federation.md §5): methods feed
		// the login screen, start/callback drive the OIDC redirect flow, logout
		// must work with a stale cookie. None can exist behind the bearer gate.
		if r.Method == http.MethodGet && r.URL.Path == "/v1/auth/methods" {
			mux.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/auth/oidc/") {
			mux.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/v1/auth/logout" {
			mux.ServeHTTP(w, r)
			return
		}
		// Webhook trigger deliveries authorize against the matched trigger's
		// own token (or fall back to the writer gate inside the handler), so
		// they enter the mux directly — an unknown per-trigger token must
		// reach the handler, not die in the Authenticate middleware.
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/workspace/webhook/") {
			mux.ServeHTTP(w, r)
			return
		}
		if matchesNudgeRPCRoute(r) {
			nudgeWithRPCDeadline(w, r, authed)
			return
		}
		authed.ServeHTTP(w, r)
	}
}

// stripKernelAPIProxyPrefix removes the leading "/kernel-api" proxy prefix
// in place. nginx (debugger/nginx.conf) forwards /kernel-api/ WITHOUT a URI
// part in proxy_pass so that run ids containing encoded slashes (%2F) arrive
// byte-for-byte untouched — the only forwarding style that neither decodes
// nor double-escapes them. The price is the intact prefix, stripped here from
// both Path and RawPath before any routing decision so that http.ServeMux
// wildcard matching (which runs on the escaped path) sees the same request a
// direct caller would. The strip is a no-op when the prefix is absent (vite
// dev proxy and direct :8090 calls).
func stripKernelAPIProxyPrefix(r *http.Request) {
	const proxyPrefix = "/kernel-api"
	if r.URL.Path != proxyPrefix && !strings.HasPrefix(r.URL.Path, proxyPrefix+"/") {
		return
	}
	// Record the prefix for derivations that must address the kernel the way
	// the browser does — the OIDC redirect_uri (docs/auth-federation.md §5.1)
	// is built as publicOrigin + prefix + path.
	if r.Header.Get("X-Forwarded-Prefix") == "" {
		r.Header.Set("X-Forwarded-Prefix", proxyPrefix)
	}
	r.URL.Path = strings.TrimPrefix(r.URL.Path, proxyPrefix)
	if r.URL.Path == "" {
		r.URL.Path = "/"
	}
	if r.URL.RawPath != "" {
		r.URL.RawPath = strings.TrimPrefix(r.URL.RawPath, proxyPrefix)
	}
}

// webhookSignatureValid verifies the HMAC-SHA256 signature of the raw body
// against the trigger secret. Accepted header forms (checked in order):
// X-Temporality-Signature: sha256-<hex> (native, matches the outbound channel
// webhook driver) and X-Hub-Signature-256: sha256=<hex> (GitHub style).
func webhookSignatureValid(r *http.Request, raw []byte, secret string) bool {
	candidate := func(header, prefix string) string {
		value := strings.TrimSpace(r.Header.Get(header))
		if value == "" {
			return ""
		}
		return strings.TrimSpace(strings.TrimPrefix(value, prefix))
	}
	signatures := []string{
		candidate("X-Temporality-Signature", "sha256-"),
		candidate("X-Hub-Signature-256", "sha256="),
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(raw)
	expected := hex.EncodeToString(mac.Sum(nil))
	for _, got := range signatures {
		if got != "" && hmac.Equal([]byte(got), []byte(expected)) {
			return true
		}
	}
	return false
}

// webhookTokenMatches compares a presented per-trigger delivery token with
// the stored sha256 hex hash in constant time.
func webhookTokenMatches(token, storedHash string) bool {
	if token == "" {
		return false
	}
	digest := sha256.Sum256([]byte(token))
	return hmac.Equal([]byte(hex.EncodeToString(digest[:])), []byte(storedHash))
}

// unwrapJSONString undoes accidental double encoding: a config that arrived
// as a JSON *string* holding a JSON document ("\"{\\\"path\\\":…}\"") is
// unwrapped to the embedded object. Anything else — plain objects, plain
// strings, malformed input — passes through unchanged.
func unwrapJSONString(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var inner string
	if json.Unmarshal(raw, &inner) != nil {
		return raw
	}
	trimmed := strings.TrimSpace(inner)
	if !strings.HasPrefix(trimmed, "{") {
		return raw
	}
	var probe json.RawMessage
	if json.Unmarshal([]byte(inner), &probe) != nil {
		return raw
	}
	return json.RawMessage(inner)
}

// webhookStoredTokenHash reads the delivery-token hash out of a stored
// webhook trigger config ("" when absent or unparsable).
func webhookStoredTokenHash(config json.RawMessage) string {
	var cfg workspace.WebhookConfig
	if json.Unmarshal(config, &cfg) != nil {
		return ""
	}
	return cfg.AuthTokenHash
}

// preserveWebhookTokenHash restores the server-stored delivery-token hash
// after a client-supplied config replacement. The hash is managed exclusively
// through the /webhook-token endpoints: a form that round-trips a config it
// never fully saw can neither clobber nor forge it, and a client cannot
// install a hash of its own when none is stored. Non-webhook configs pass
// through untouched.
func preserveWebhookTokenHash(config json.RawMessage, storedHash, triggerType string) json.RawMessage {
	if triggerType != "webhook" {
		return config
	}
	var cfg workspace.WebhookConfig
	if json.Unmarshal(config, &cfg) != nil || cfg.AuthTokenHash == storedHash {
		return config
	}
	cfg.AuthTokenHash = storedHash
	merged, err := json.Marshal(cfg)
	if err != nil {
		return config
	}
	return merged
}

func validateApproval(approval agent.Approval) error {
	if approval.OperationID == "" || approval.ActorID == "" || approval.ArgumentsHash == "" {
		return errors.New("operation_id, arguments_hash and actor_id are required")
	}
	if len(approval.ArgumentsHash) != len("sha256:")+64 || !strings.HasPrefix(approval.ArgumentsHash, "sha256:") {
		return errors.New("arguments_hash must be a sha256 digest")
	}
	for _, char := range strings.TrimPrefix(approval.ArgumentsHash, "sha256:") {
		if !strings.ContainsRune("0123456789abcdef", char) {
			return errors.New("arguments_hash must be a lowercase sha256 digest")
		}
	}
	return nil
}

func querySourceID(r *http.Request, fallback string) string {
	if sourceID := strings.TrimSpace(r.URL.Query().Get("source_id")); sourceID != "" && len(sourceID) <= 256 {
		return sourceID
	}
	return fallback
}

func workflowIDFor(sourceID, project, runID string) string {
	return agent.WorkflowID(sourceID, project, runID)
}

// workflowStatusName maps a Temporal execution status onto the project's
// canonical run status vocabulary. The journal (run.cancelled events),
// workspace_run.status and every UI terminal list use British "cancelled",
// while Temporal reports American "Canceled" — leaking the raw enum name
// broke terminal-state detection in the chat (the spinner never stopped for
// cancelled runs).
func workflowStatusName(status enums.WorkflowExecutionStatus) string {
	switch status {
	case enums.WORKFLOW_EXECUTION_STATUS_COMPLETED:
		return "completed"
	case enums.WORKFLOW_EXECUTION_STATUS_FAILED:
		return "failed"
	case enums.WORKFLOW_EXECUTION_STATUS_CANCELED, enums.WORKFLOW_EXECUTION_STATUS_TERMINATED:
		return "cancelled"
	case enums.WORKFLOW_EXECUTION_STATUS_TIMED_OUT:
		return "failed"
	case enums.WORKFLOW_EXECUTION_STATUS_CONTINUED_AS_NEW:
		return "running"
	default:
		return strings.ToLower(status.String())
	}
}

// firstNonEmpty returns the first non-blank value (webhook event ids / actors
// can arrive in headers or in the payload).
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// bodyString reads a top-level string field from a decoded webhook payload.
func bodyString(body map[string]any, key string) string {
	value, _ := body[key].(string)
	return strings.TrimSpace(value)
}

// isWorkflowExistsError reports whether ExecuteWorkflow failed because the
// workflow id is already running or already completed (duplicate delivery).
func isWorkflowExistsError(err error) bool {
	var exists interface{ Error() string }
	if errors.As(err, &exists) {
		msg := exists.Error()
		return strings.Contains(msg, "workflow execution already started") ||
			strings.Contains(msg, "WorkflowExecutionAlreadyStartedFailure") ||
			strings.Contains(msg, "already exists")
	}
	return false
}

// temporalLiveness reports whether the run's workflow is still executing.
// A missing workflow counts as not running: its events can never complete.
type temporalLiveness struct {
	client client.Client
}

func (t *temporalLiveness) IsWorkflowRunning(ctx context.Context, sourceID, project, runID string) (bool, error) {
	// R1 (kernel-wedge-2026-10-21): this helper is called from the uncertain-
	// operations listing — the describe rides the temporal RPC deadline so a
	// wedged Temporal fails this probe instead of the request; the error
	// keeps its existing handling below.
	rpcCtx, cancel := context.WithTimeout(ctx, temporalRPCTimeout())
	defer cancel()
	description, err := t.client.DescribeWorkflowExecution(rpcCtx, workflowIDFor(sourceID, project, runID), "")
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			return false, nil
		}
		return false, err
	}
	status := description.GetWorkflowExecutionInfo().GetStatus()
	return status == enums.WORKFLOW_EXECUTION_STATUS_RUNNING, nil
}

// ResolveRunOutcome resolves the honest terminal truth of a run's workflow
// for the lifecycle sweep (cmd/agent-kernel/orphansweep.go): a finished
// workflow reports its RunResult (a turn-limit continuation chain reports
// the tail's outcome — that IS the chain head's outcome), a lost workflow
// reports Found=false, and a live one reports Running.
func (t *temporalLiveness) ResolveRunOutcome(ctx context.Context, sourceID, project, runID string) (runOutcome, error) {
	rpcCtx, cancel := context.WithTimeout(ctx, temporalRPCTimeout())
	description, err := t.client.DescribeWorkflowExecution(rpcCtx, workflowIDFor(sourceID, project, runID), "")
	cancel()
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			return runOutcome{}, nil // the workflow is gone entirely
		}
		return runOutcome{}, err
	}
	status := description.GetWorkflowExecutionInfo().GetStatus()
	if status == enums.WORKFLOW_EXECUTION_STATUS_RUNNING {
		return runOutcome{Found: true, Running: true}, nil
	}
	if outcome, done := finishedWorkflowOutcome(workflowStatusName(status)); done {
		if outcome.Status == "failed" {
			// The failure detail rides in Get's error for a failed workflow:
			// the sweep's derived run.failed shows WHY the run died, not just
			// that it did. A detail-fetch hiccup keeps the generic reason —
			// the status is already resolved.
			var discarded agent.RunResult
			getCtx, cancelGet := context.WithTimeout(ctx, temporalRPCTimeout())
			gErr := t.client.GetWorkflow(getCtx, workflowIDFor(sourceID, project, runID), "").Get(getCtx, &discarded)
			cancelGet()
			if gErr != nil && !isTemporalRPCDeadline(gErr) {
				detail := gErr.Error()
				if len(detail) > 500 {
					detail = detail[:500]
				}
				outcome.Error = detail
			}
		}
		return outcome, nil
	}
	if status != enums.WORKFLOW_EXECUTION_STATUS_COMPLETED {
		return runOutcome{Found: true, Running: true}, nil // unknown — treat as in flight
	}
	var result agent.RunResult
	getCtx, cancelGet := context.WithTimeout(ctx, temporalRPCTimeout())
	gErr := t.client.GetWorkflow(getCtx, workflowIDFor(sourceID, project, runID), "").Get(getCtx, &result)
	cancelGet()
	if isTemporalRPCDeadline(gErr) {
		return runOutcome{}, gErr
	}
	if gErr != nil {
		detail := gErr.Error()
		if len(detail) > 500 {
			detail = detail[:500]
		}
		return runOutcome{Found: true, Status: "failed", Error: detail}, nil
	}
	outcome := runOutcome{Found: true, Answer: result.Answer, Turns: result.Turns, Tokens: result.TotalTokens, CostUSD: result.CostUSD}
	switch result.Status {
	case "failed":
		outcome.Status, outcome.Error = "failed", result.Answer
	case "cancelled":
		outcome.Status = "cancelled"
	case "":
		outcome.Status = "completed"
	default:
		// completed, or a forced-finale limit status (turn_limit & co) that
		// still delivered an answer.
		outcome.Status = result.Status
	}
	return outcome, nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

// ensureRunProject blocks run starts aimed at a workspace_project row that is
// not a classic project (docs/entity-model.md §2, §9 P1): Team OS workspaces
// aggregate people across projects, they are not run targets. A missing row is
// allowed — journal-only project ids are legitimate targets until a row exists
// (and DeleteProject husks stay deletable). An empty Kind (in-memory fakes,
// journal merges) reads as a classic project.
func ensureRunProject(ctx context.Context, projects projectKindReader, id string) error {
	p, err := projects.GetProject(ctx, id)
	if err != nil {
		if errors.Is(err, workspace.ErrNotFound) {
			return nil
		}
		return err
	}
	if p.Kind != "" && p.Kind != workspace.ProjectKindProject {
		return fmt.Errorf("%s is a Team OS workspace, not a run target — start runs against a project (docs/entity-model.md §2)", id)
	}
	return nil
}

// projectKindReader is the slice of the store ensureRunProject needs; the
// narrow interface keeps the check unit-testable without a database.
type projectKindReader interface {
	GetProject(ctx context.Context, id string) (workspace.Project, error)
}

// loadProjectTrajectories streams the events of every run in a project and
// extracts agent trajectories from them. The chain endpoints used to walk
// runs strictly one by one — one store round trip each — so wall time grew
// linearly with the project's history (seconds on a busy project). Fetches
// now run through a bounded worker pool; results are assembled in the
// ListRunsByProject order so responses stay deterministic. A run whose events
// cannot be read or are empty yields no trajectory (the chain answers stay
// partial), matching the previous behavior.
func loadProjectTrajectories(ctx context.Context, ws *workspace.Store, projectID string) ([]agent.Trajectory, error) {
	runs, err := ws.ListRunsByProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	results := make([]agent.Trajectory, len(runs))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for i, run := range runs {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, run workspace.Run) {
			defer wg.Done()
			defer func() { <-sem }()
			events, _, err := ws.StreamRunEvents(ctx, run.ProjectID, run.RunID, workspace.StreamCursor{}, 500)
			if err != nil {
				return
			}
			var evLikes []agent.EventLike
			for _, ev := range events {
				var occurredAt time.Time
				if ev.OccurredAt != "" {
					occurredAt, _ = time.Parse(time.RFC3339Nano, ev.OccurredAt)
				}
				el := agent.EventLike{
					EventID: ev.EventID, OccurredAt: occurredAt, Type: ev.Type,
					Context: struct{ Run, Project string }{Run: run.RunID, Project: run.ProjectID},
				}
				if ev.Data != nil {
					_ = json.Unmarshal(ev.Data, &el.Data)
				}
				if el.Data == nil {
					el.Data = make(map[string]any)
				}
				evLikes = append(evLikes, el)
			}
			results[i] = agent.ExtractTrajectory(evLikes)
		}(i, run)
	}
	wg.Wait()
	trajectories := make([]agent.Trajectory, 0, len(results))
	for _, traj := range results {
		if traj.RunID != "" {
			trajectories = append(trajectories, traj)
		}
	}
	return trajectories, nil
}

// resolveAgentSkills loads the agent's skills, builds compact digests for the
// system prompt and records the execution → skill version linkage (immutable:
// later skill edits never re-bind this run, docs/living-skills.md §39).
func resolveAgentSkills(ctx context.Context, ws *workspace.Store, a *workspace.Agent, input *agent.RunInput) {
	if a == nil || len(a.Skills) == 0 {
		return
	}
	// Skills are workspace-global (docs/living-skills.md): resolve them from
	// the shared registry; the run's project only lands in the execution
	// provenance record, never in skill resolution.
	all, _ := ws.ListAllSkills(ctx)
	byID := make(map[string]workspace.Skill, len(all))
	for _, s := range all {
		byID[s.ID] = s
	}
	for _, id := range a.Skills {
		s, ok := byID[id]
		if !ok {
			continue
		}
		// Drafts await human apply (docs/knowledge-evolution.md Wave A): agents
		// never bind unreviewed content, the current revision keeps serving.
		// Disabled skills degrade the same way — the uniform switch (the
		// trigger pattern) pulls the skill out of every new run.
		if s.VersionStatus == workspace.SkillVersionDraft || !s.Enabled {
			continue
		}
		manifest, err := skills.ParseManifest(string(s.Manifest))
		if err != nil {
			// Stored manifests are parsed-JSON; YAML accepts JSON, so this only
			// fails on corrupt rows — degrade to digest without contract fields.
			manifest = skills.Manifest{Name: s.Name, Version: s.Version}
		}
		if manifest.Name == "" {
			manifest.Name = s.Name
		}
		if manifest.Version == "" {
			manifest.Version = s.Version
		}
		input.Skills = append(input.Skills, agent.SkillRef{
			ID: s.ID, Version: s.Version, Name: s.Name,
			Digest: skills.Digest(s.Name, s.Version, s.Markdown, manifest, 1500),
		})
		_ = ws.RecordSkillExecution(ctx, &workspace.SkillExecution{
			SkillID: s.ID, SkillVersion: s.Version, ProjectID: input.Project,
			RunID: input.RunID, AgentID: a.ID, StartedAt: time.Now().UTC(),
		})
	}
}

// resolveAgentMCP binds the agent's MCP servers and tool allowlist to the run
// input. Empty MCPServers keeps the legacy env-configured server; empty Tools
// allows every advertised tool.
func resolveAgentMCP(a *workspace.Agent, input *agent.RunInput) {
	if a == nil {
		return
	}
	input.MCPServers = a.MCPServers
	input.ToolAllowlist = a.Tools
}

// resolveRunAgent resolves the agent for a run: an explicit agent id wins,
// otherwise the project's default agent is used. It returns the effective
// agent id and its config; an empty id with nil config means a legacy
// bare-model run. A missing project default agent degrades to a bare run
// instead of failing, while a missing explicit agent stays an error so
// callers learn about bad references immediately.
// priorTailCap bounds the previous-attempt block: enough events to show how
// far the interrupted attempt got, small enough not to eat the context.
const priorTailCap = 40

// fetchPriorAttemptTail renders the journal tail of the task's last
// interrupted (failed/cancelled) run as a compact system block. Empty string
// means nothing to continue from. Best-effort: a journal hiccup must not
// block starting the new run.
func fetchPriorAttemptTail(ctx context.Context, observationURL, journalToken, taskID string, ws *workspace.Store) string {
	prevRunID, prevStatus, err := ws.LatestInterruptedRun(ctx, taskID)
	if err != nil || prevRunID == "" {
		return ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		observationURL+"/v1/observations/events?"+url.Values{"run": {prevRunID}, "order": {"desc"}, "limit": {strconv.Itoa(priorTailCap)}}.Encode(), nil)
	if err != nil {
		return ""
	}
	if journalToken != "" {
		req.Header.Set("Authorization", "Bearer "+journalToken)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if err != nil || resp.StatusCode != http.StatusOK {
		return ""
	}
	var page struct {
		Events []struct {
			OccurredAt string         `json:"occurred_at"`
			Type       string         `json:"type"`
			Data       map[string]any `json:"data"`
		} `json:"events"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		return ""
	}
	lines := make([]string, 0, len(page.Events))
	for _, event := range page.Events {
		line := event.Type
		if tool, ok := event.Data["tool"].(string); ok && tool != "" {
			line += " · " + tool
		}
		if errMsg, ok := event.Data["error"].(string); ok && errMsg != "" {
			line += " — " + truncateForLog(errMsg, 200)
		} else if answer, ok := event.Data["answer"].(string); ok && answer != "" {
			line += " — " + truncateForLog(answer, 200)
		}
		lines = append(lines, "- "+line)
	}
	if len(lines) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("[Previous attempt of this task was interrupted (status: " + prevStatus + "). Below is the tail of its journal, newest first — continue from where it stopped; do not redo work it already completed:]\n")
	b.WriteString(strings.Join(lines, "\n"))
	return b.String()
}

// runAgentLookup is the store surface resolveRunAgent needs; an interface so
// the disabled-agent rule is testable without a database.
type runAgentLookup interface {
	GetAgent(ctx context.Context, id string) (workspace.Agent, error)
	GetProject(ctx context.Context, id string) (workspace.Project, error)
}

func resolveRunAgent(ctx context.Context, ws runAgentLookup, projectID, agentID string) (string, *workspace.Agent, error) {
	explicit := agentID != ""
	if !explicit {
		proj, err := ws.GetProject(ctx, projectID)
		if err != nil {
			return "", nil, nil
		}
		agentID = proj.DefaultAgentID
	}
	if agentID == "" {
		return "", nil, nil
	}
	a, err := ws.GetAgent(ctx, agentID)
	if err != nil {
		if errors.Is(err, workspace.ErrNotFound) && !explicit {
			return "", nil, nil
		}
		return "", nil, err
	}
	// The uniform switch (the trigger pattern): a disabled agent starts no new
	// runs — every start path (API, intake, webhook and schedule triggers)
	// resolves through here, and a project whose default agent was disabled
	// fails loudly instead of silently losing its configuration.
	if !a.Enabled {
		return "", nil, fmt.Errorf("agent %q is disabled; enable it to start runs", a.ID)
	}
	return agentID, &a, nil
}

// authorizeRunUse enforces operation-level authorization (docs/org-structure.md
// §22): the project must be visible to the caller (org intersection or
// explicit membership) with an effective role of at least writer, and the
// resolved agent plus every skill and MCP server the run touches must be
// org-visible. Admins and service tokens (VisibleUnits == nil) skip the check
// — the runtime must not depend on one person's rights — and the flat token
// gate has already run before this. The 403 answers name the exact reason.
// It returns the effective role the run was authorized under so the execution
// context snapshot can record it (§35).
func authorizeRunUse(ctx context.Context, ws *workspace.Store, r *http.Request, input *agent.RunInput, agentID string, agentCfg *workspace.Agent) (controlplane.Role, error) {
	principal, ok := controlplane.FromContext(r.Context())
	if !ok {
		return controlplane.RoleAdmin, nil
	}
	return authorizeRunUseFor(ctx, ws, &principal, input, agentID, agentCfg)
}

// authorizeRunUseFor is authorizeRunUse against an explicit principal: the
// intake pipeline authorizes the task it starts as the identified sender
// (docs/inbound-messages.md §9), not as the kernel's internal token.
func authorizeRunUseFor(ctx context.Context, ws *workspace.Store, principal *controlplane.Principal, input *agent.RunInput, agentID string, agentCfg *workspace.Agent) (controlplane.Role, error) {
	if principal == nil || principal.Role >= controlplane.RoleAdmin || principal.VisibleUnits == nil {
		return controlplane.RoleAdmin, nil
	}
	// Project: org visibility or explicit membership (§15-16).
	effective, err := projectAccessRole(ctx, ws, principal, input.Project)
	if err != nil {
		return controlplane.RoleNone, err
	}
	if effective < controlplane.RoleWriter {
		return controlplane.RoleNone, fmt.Errorf("effective role %s is not enough to start runs in project %q (writer required)", effective, input.Project)
	}
	// Agent: org visibility plus an effective writer role at its binding.
	if agentCfg != nil && agentCfg.OrgUnitID != "" {
		if !workspace.OrgVisible(agentCfg.OrgUnitID, principal.VisibleUnits) {
			return controlplane.RoleNone, fmt.Errorf("agent %q is not available in your org scope", agentCfg.ID)
		}
		if unit, unitErr := ws.GetOrgUnit(ctx, agentCfg.OrgUnitID); unitErr == nil {
			if at := principal.MaxRoleAt(unit.ID, unit.Path); at < controlplane.RoleWriter {
				return controlplane.RoleNone, fmt.Errorf("effective role %s is not enough to run agent %q (writer required)", at, agentCfg.ID)
			}
		}
	}
	// Skills and MCP servers referenced by the run must be org-visible.
	// Unknown references degrade silently here exactly as resolveAgentSkills
	// and the MCP registry treat them at run time.
	for _, skillID := range input.Skills {
		skill, sErr := ws.GetSkill(ctx, skillID.ID)
		if sErr != nil {
			if errors.Is(sErr, workspace.ErrNotFound) {
				continue
			}
			return controlplane.RoleNone, sErr
		}
		if !workspace.OrgVisible(skill.OrgUnitID, principal.VisibleUnits) {
			return controlplane.RoleNone, fmt.Errorf("skill %q is not available in your org scope", skillID.ID)
		}
	}
	for _, serverID := range input.MCPServers {
		server, sErr := ws.GetMCPServer(ctx, serverID)
		if sErr != nil {
			if errors.Is(sErr, workspace.ErrNotFound) {
				continue
			}
			return controlplane.RoleNone, sErr
		}
		if !workspace.OrgVisible(server.OrgUnitID, principal.VisibleUnits) {
			return controlplane.RoleNone, fmt.Errorf("MCP server %q is not available in your org scope", serverID)
		}
	}
	return effective, nil
}

// projectAccessRole resolves the caller's effective role at a project
// (§13, §15-16): installation role, explicit membership role and org grants on
// the project's units or their ancestors — the maximum wins. It fails when
// the project is not visible at all.
func projectAccessRole(ctx context.Context, ws *workspace.Store, principal *controlplane.Principal, projectID string) (controlplane.Role, error) {
	links, err := ws.ProjectOrgUnits(ctx, projectID)
	if err != nil {
		return controlplane.RoleNone, err
	}
	memberRole := controlplane.RoleNone
	members, err := ws.ListProjectMembers(ctx, projectID)
	if err != nil {
		return controlplane.RoleNone, err
	}
	for _, m := range members {
		if m.UserID != principal.UserID {
			continue
		}
		if role, pErr := controlplane.ParseRole(m.Role); pErr == nil && role > memberRole {
			memberRole = role
		}
	}
	if !workspace.ProjectVisible(links, principal.VisibleUnits, memberRole > controlplane.RoleNone) {
		return controlplane.RoleNone, fmt.Errorf("token %q has no access to project %q", principal.Subject, projectID)
	}
	effective := principal.Role
	if memberRole > effective {
		effective = memberRole
	}
	for _, unitID := range links {
		unit, unitErr := ws.GetOrgUnit(ctx, unitID)
		if unitErr != nil {
			continue // a broken link must not crash the gate
		}
		if at := principal.MaxRoleAt(unit.ID, unit.Path); at > effective {
			effective = at
		}
	}
	return effective, nil
}

// authorizeTriggerUse enforces trigger-save authorization (docs/org-structure.md
// §21): the caller needs writer at the trigger's org unit, access to the
// project, the right to use the agent and the right to choose the execution
// identity — which itself must permit the agent and the project. Admins and
// service tokens skip the checks, exactly as authorizeRunUse does.
func authorizeTriggerUse(ctx context.Context, ws *workspace.Store, r *http.Request, t *workspace.Trigger) error {
	principal, ok := controlplane.FromContext(r.Context())
	if !ok || principal.Role >= controlplane.RoleAdmin || principal.VisibleUnits == nil {
		return nil
	}
	if t.OrgUnitID != "" {
		unit, err := ws.GetOrgUnit(ctx, t.OrgUnitID)
		if err != nil {
			return fmt.Errorf("org unit %q not found", t.OrgUnitID)
		}
		if at := principal.MaxRoleAt(unit.ID, unit.Path); at < controlplane.RoleWriter {
			return fmt.Errorf("effective role %s is not enough to manage triggers in unit %q (writer required)", at, unit.Name)
		}
	}
	effective, err := projectAccessRole(ctx, ws, &principal, t.ProjectID)
	if err != nil {
		return err
	}
	if effective < controlplane.RoleWriter {
		return fmt.Errorf("effective role %s is not enough to manage triggers in project %q (writer required)", effective, t.ProjectID)
	}
	if t.AgentID != "" {
		agent, err := ws.GetAgent(ctx, t.AgentID)
		if err != nil {
			return fmt.Errorf("agent %q not found", t.AgentID)
		}
		if !workspace.OrgVisible(agent.OrgUnitID, principal.VisibleUnits) {
			return fmt.Errorf("agent %q is not available in your org scope", agent.ID)
		}
		if agent.OrgUnitID != "" {
			if unit, unitErr := ws.GetOrgUnit(ctx, agent.OrgUnitID); unitErr == nil {
				if at := principal.MaxRoleAt(unit.ID, unit.Path); at < controlplane.RoleWriter {
					return fmt.Errorf("effective role %s is not enough to use agent %q (writer required)", at, agent.ID)
				}
			}
		}
	}
	if t.ExecutionIdentityID != "" {
		identity, err := ws.GetExecutionIdentity(ctx, t.ExecutionIdentityID)
		if err != nil {
			return fmt.Errorf("execution identity %q not found", t.ExecutionIdentityID)
		}
		if !workspace.OrgVisible(identity.OrgUnitID, principal.VisibleUnits) {
			return fmt.Errorf("execution identity %q is not available in your org scope", identity.ID)
		}
		if err := workspace.IdentityAllows(identity, t.AgentID, t.ProjectID, nil, ""); err != nil {
			return err
		}
	}
	return nil
}

// authorizeTriggerRun re-checks an automated run at every fire (§21): the
// execution identity still exists, still permits the agent, project, MCP
// servers and provider of this specific run, and the agent and MCP servers
// are still visible in the identity's org scope. The returned identity id is
// recorded in the run's execution context snapshot (§35).
func authorizeTriggerRun(ctx context.Context, ws *workspace.Store, t *workspace.Trigger, agentID string, triggerAgent *workspace.Agent, input *agent.RunInput) (string, error) {
	if t.ExecutionIdentityID == "" {
		// Legacy trigger without an identity (pre-wave-D): keeps running as
		// before — identities are opt-in per trigger.
		return "", nil
	}
	identity, err := ws.GetExecutionIdentity(ctx, t.ExecutionIdentityID)
	if err != nil {
		return "", fmt.Errorf("execution identity %q no longer exists", t.ExecutionIdentityID)
	}
	provider := ""
	if triggerAgent != nil {
		provider = triggerAgent.Provider
	}
	if err := workspace.IdentityAllows(identity, agentID, t.ProjectID, input.MCPServers, provider); err != nil {
		return "", err
	}
	// Org visibility re-check under the identity's scope: what the run touches
	// must still be visible from the identity's unit.
	chain, err := ws.UnitChain(ctx, identity.OrgUnitID)
	if err != nil {
		return "", err
	}
	if agentID != "" {
		agent, aErr := ws.GetAgent(ctx, agentID)
		if aErr == nil && !workspace.OrgVisible(agent.OrgUnitID, chain) {
			return "", fmt.Errorf("agent %q is not visible in the org scope of execution identity %q", agentID, identity.ID)
		}
	}
	for _, serverID := range input.MCPServers {
		server, sErr := ws.GetMCPServer(ctx, serverID)
		if sErr == nil && !workspace.OrgVisible(server.OrgUnitID, chain) {
			return "", fmt.Errorf("MCP server %q is not visible in the org scope of execution identity %q", serverID, identity.ID)
		}
	}
	return identity.ID, nil
}

// triggerTestPrompt builds the demo-fire prompt for a trigger — the same text
// a live delivery would send: schedule and event take the configured prompt
// (event appends the demo event context), webhook renders the prompt template
// against the demo payload. Config problems surface as 422-grade errors, not
// as silent empty placeholders.
func triggerTestPrompt(trigger workspace.Trigger, demo map[string]any, actorID string) (string, error) {
	switch trigger.Type {
	case "schedule":
		var cfg workspace.ScheduleConfig
		if err := json.Unmarshal(trigger.Config, &cfg); err != nil || cfg.Prompt == "" {
			return "", errors.New("schedule trigger has no prompt configured")
		}
		return cfg.Prompt, nil
	case "webhook":
		var cfg workspace.WebhookConfig
		if err := json.Unmarshal(trigger.Config, &cfg); err != nil {
			return "", errors.New("webhook trigger config is malformed")
		}
		return renderTriggerTemplate(cfg.PromptTemplate, demo), nil
	case "event":
		var cfg workspace.EventConfig
		if err := json.Unmarshal(trigger.Config, &cfg); err != nil || cfg.Prompt == "" {
			return "", errors.New("event trigger has no prompt configured")
		}
		return cfg.Prompt + "\n\n--- Trigger event ---\n" + eventTriggerContextJSON(observation.Event{
			Schema: observation.Schema, EventID: "test/demo-event", Type: cfg.EventType, OccurredAt: time.Now().UTC(),
			Context: observation.Context{Project: trigger.ProjectID, Actor: observation.Actor{ID: actorID, Type: "user"}},
			Data:    demo,
		}), nil
	default:
		return "", errors.New("unknown trigger type: " + trigger.Type)
	}
}

// runExecContext snapshots the authorization state at run start
// (docs/org-structure.md §34-35): which agent and resources the run touches
// and who authorized it under which effective role. Ids only — the snapshot
// must survive later org-structure changes without resurrecting whole
// resource copies. authorizedAs is the effective role authorizeRunUse
// returned; RoleNone falls back to the flat principal role.
func runExecContext(ctx context.Context, input *agent.RunInput, agentID string, authorizedAs controlplane.Role) map[string]any {
	principal, _ := controlplane.FromContext(ctx)
	return runExecContextFor(principal, input, agentID, authorizedAs)
}

// runExecContextFor is runExecContext with an explicit authorizing principal:
// the intake start-task path attributes the run to the message sender, while
// the request context carries the kernel's internal token.
func runExecContextFor(principal controlplane.Principal, input *agent.RunInput, agentID string, authorizedAs controlplane.Role) map[string]any {
	skillIDs := make([]string, 0, len(input.Skills))
	for _, s := range input.Skills {
		skillIDs = append(skillIDs, s.ID)
	}
	mcpIDs := input.MCPServers
	if mcpIDs == nil {
		mcpIDs = []string{}
	}
	authorizedBy := map[string]any{"user_id": input.ActorID, "role": "", "org_unit_id": ""}
	if principal.UserID != "" || principal.Subject != "" {
		who := principal.UserID
		if who == "" {
			who = principal.Subject
		}
		role := authorizedAs
		if role == controlplane.RoleNone {
			role = principal.Role
		}
		authorizedBy = map[string]any{"user_id": who, "role": role.String(), "org_unit_id": principal.OrgUnitID}
	}
	return map[string]any{
		"agent_id": agentID, "agent_version": input.AgentVersion,
		"skill_ids": skillIDs, "mcp_ids": mcpIDs,
		"model": input.Model, "project_id": input.Project,
		"actor": input.ActorID, "execution_identity_id": "",
		"authorized_by":   authorizedBy,
		"sandbox_profile": sandboxProfileName(input),
	}
}

// cleanupSeededBuiltinAgents removes agents created by the earlier
// auto-seeding model (per-project copies first, then global seeds) — both
// carry the builtin provenance label. Builtins ship as templates now; users
// create them explicitly, so anything still labelled builtin is a leftover.
// Project defaults pointing at a removed agent are cleared first. Best-effort.
func cleanupSeededBuiltinAgents(ctx context.Context, log *slog.Logger, ws *workspace.Store) {
	agents, err := ws.ListAllAgents(ctx)
	if err != nil {
		log.Error("cleanup seeded builtin agents", "error", err)
		return
	}
	var seeded []workspace.Agent
	for _, a := range agents {
		if a.Labels["builtin"] == "true" {
			seeded = append(seeded, a)
		}
	}
	if len(seeded) == 0 {
		return
	}
	removed := map[string]bool{}
	for _, a := range seeded {
		removed[a.ID] = true
	}
	projects, err := ws.ListProjects(ctx)
	if err != nil {
		log.Error("cleanup seeded builtin agents", "error", err)
		return
	}
	for _, p := range projects {
		if p.DefaultAgentID == "" || !removed[p.DefaultAgentID] {
			continue
		}
		p.DefaultAgentID = ""
		if err := ws.UpdateProject(ctx, p); err != nil {
			log.Error("clear project default agent", "project", p.ID, "error", err)
		}
	}
	for _, a := range seeded {
		if err := ws.DeleteAgent(ctx, a.ID); err != nil {
			log.Error("delete seeded builtin agent", "agent", a.ID, "error", err)
		}
	}
	log.Info("removed auto-seeded builtin agents", "count", len(seeded))
}

// requestSubject returns the authenticated token subject for version history.
func requestSubject(r *http.Request) string {
	if principal, ok := controlplane.FromContext(r.Context()); ok {
		return principal.Subject
	}
	return ""
}

// requestUserID resolves the audit actor: the workspace user id when the
// token belongs to one, otherwise the principal subject.
func requestUserID(r *http.Request) string {
	if principal, ok := controlplane.FromContext(r.Context()); ok {
		if principal.UserID != "" {
			return principal.UserID
		}
		return principal.Subject
	}
	return ""
}

// runVisibilityActors resolves the caller's run-initiator scope (docs/
// activity-scoping.md, the operator model) — same contract as the journal's
// resolver: nil = unrestricted (admin / service principal), empty = no runs.
// Fails CLOSED on resolver errors.
func runVisibilityActors(ctx context.Context, ws *workspace.Store, log *slog.Logger, r *http.Request) ([]string, bool) {
	principal, ok := controlplane.FromContext(r.Context())
	if !ok || principal.UserID == "" || principal.Role >= controlplane.RoleAdmin {
		return nil, false
	}
	grantUnits := make([]string, 0, len(principal.OrgRoles))
	for _, grant := range principal.OrgRoles {
		grantUnits = append(grantUnits, grant.UnitID)
	}
	actors, err := ws.RunVisibilityActors(ctx, workspace.PrincipalSeed{
		UserID: principal.UserID, Admin: false, GrantUnits: grantUnits,
	})
	if err != nil {
		log.Warn("run visibility resolver failed; failing closed", "error", err, "user", principal.UserID)
		return []string{}, true
	}
	if actors == nil {
		return nil, false
	}
	return actors, true
}

// runVisible reports whether the run's initiator is inside the allowed actor
// scope. Unrestricted callers always pass.
func runVisible(run workspace.Run, allowed []string) bool {
	if allowed == nil {
		return true
	}
	actor, _ := run.ExecContext["actor"].(string)
	if actor != "" && stringInList(allowed, actor) {
		return true
	}
	if authorized, ok := run.ExecContext["authorized_by"].(map[string]any); ok {
		if userID, _ := authorized["user_id"].(string); userID != "" && stringInList(allowed, userID) {
			return true
		}
	}
	return false
}

func stringInList(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// guardRunVisibility checks a loaded run row against the caller's scope.
// A nil row means the run carries no workspace_run row (delegation/plan
// children): visibility falls back to the run's initiating actor from the
// journal — children inherit it, so the tree of an allowed initiator passes.
// Returns false when the handler already answered (404 — someone else's run
// reads as missing).
func guardRunVisibility(w http.ResponseWriter, r *http.Request, ws *workspace.Store, log *slog.Logger, run *workspace.Run, observationURL, journalToken, runID string) bool {
	allowed, scoped := runVisibilityActors(r.Context(), ws, log, r)
	if !scoped {
		return true
	}
	if run != nil && runVisible(*run, allowed) {
		return true
	}
	if run == nil && childRunVisible(r.Context(), allowed, observationURL, journalToken, runID) {
		return true
	}
	writeError(w, 404, workspace.ErrNotFound)
	return false
}

// childRunVisible resolves a row-less run's initiator through the journal's
// run.started event (children inherit the initiating actor). Best-effort
// transport: a journal outage fails CLOSED — the run reads as missing until
// the journal answers again.
func childRunVisible(ctx context.Context, allowed []string, observationURL, journalToken, runID string) bool {
	if observationURL == "" {
		return false
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	endpoint := strings.TrimRight(observationURL, "/") + "/v1/observations/events?type=run.started&limit=1&run=" + url.QueryEscape(runID)
	request, err := http.NewRequestWithContext(lookupCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return false
	}
	if journalToken != "" {
		request.Header.Set("Authorization", "Bearer "+journalToken)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(response.Body, 1<<16))
	if response.StatusCode != http.StatusOK {
		return false
	}
	var page struct {
		Events []struct {
			Context struct {
				Actor struct {
					ID string `json:"id"`
				} `json:"actor"`
			} `json:"context"`
		} `json:"events"`
	}
	if err := json.Unmarshal(body, &page); err != nil || len(page.Events) == 0 {
		return false
	}
	return stringInList(allowed, page.Events[0].Context.Actor.ID)
}

// validateChannelTypes checks channel rows against the kernel transport
// registry: storage accepts any slug, but a user must not be able to save a
// channel nothing can deliver to.
func validateChannelTypes(channels []workspace.UserChannel) error {
	if len(channels) == 0 {
		return nil
	}
	known := make(map[string]bool, len(channels))
	for _, spec := range agent.ChannelTypes() {
		known[spec.Type] = true
	}
	for _, channel := range channels {
		if !known[channel.Type] {
			return fmt.Errorf("unknown channel type %q — the kernel cannot deliver to it", channel.Type)
		}
	}
	return nil
}

// agentSemanticsChanged reports whether the compiled prompt inputs changed:
// the definition itself or the purpose text that feeds the identity section
// (docs/plan-evaluable-agent.md §2 этап 3).
func agentSemanticsChanged(prev, next workspace.Agent) bool {
	if prev.Description != next.Description {
		return true
	}
	prevDef, _ := json.Marshal(prev.Definition)
	nextDef, _ := json.Marshal(next.Definition)
	return !bytes.Equal(prevDef, nextDef)
}

// loadAgentProposal resolves the agent and one of its proposals for the
// decide endpoints, writing the error response when resolution fails. Org
// visibility stays with the caller: it needs the visibleUnits closure.
func loadAgentProposal(w http.ResponseWriter, r *http.Request, ws *workspace.Store, agentID string, proposalID int64) (workspace.Agent, workspace.AgentProposal, bool) {
	failure := func(status int, err error) (workspace.Agent, workspace.AgentProposal, bool) {
		writeError(w, status, err)
		return workspace.Agent{}, workspace.AgentProposal{}, false
	}
	a, err := ws.GetAgent(r.Context(), agentID)
	if err != nil {
		if errors.Is(err, workspace.ErrNotFound) {
			return failure(404, err)
		}
		return failure(500, err)
	}
	proposal, err := ws.GetAgentProposal(r.Context(), proposalID)
	if err != nil {
		if errors.Is(err, workspace.ErrNotFound) {
			return failure(404, err)
		}
		return failure(500, err)
	}
	return a, proposal, true
}

// agentVersionSnapshot builds the immutable definition snapshot with the
// effective prompt compiled by the same deterministic function runs use
// (docs/plan-evaluable-agent.md, decision 2).
func agentVersionSnapshot(a workspace.Agent, author, promptSource, generatorModel string) workspace.AgentVersion {
	if promptSource == "" {
		promptSource = "manual"
	}
	return workspace.AgentVersion{
		AgentID: a.ID, Version: a.DefinitionVersion, Definition: *a.Definition,
		Description: a.Description,
		CompiledPrompt: agent.EffectiveSystemPrompt(agent.AgentPromptInput{
			Name: a.Name, Description: a.Description, Definition: *a.Definition,
		}, "", a.SystemPrompt),
		PromptSource: promptSource, GeneratorModel: generatorModel,
		Author: author, CreatedAt: time.Now().UTC(),
	}
}

// writeAgentVersion stores the immutable definition snapshot (used by the
// manual-edit paths; the gated proposal apply rides the transactional
// Store.ApplyAgentProposal and passes its snapshot directly).
func writeAgentVersion(ctx context.Context, ws *workspace.Store, a workspace.Agent, author, promptSource, generatorModel string) {
	_ = ws.InsertAgentVersion(ctx, agentVersionSnapshot(a, author, promptSource, generatorModel))
}

// agentPromptPreview returns the effective system prompt shown in the UI:
// override > compiled definition > stored manual prompt (legacy).
func agentPromptPreview(a workspace.Agent) (source, prompt string) {
	if a.Definition != nil {
		if a.Definition.PromptOverride != "" {
			return "override", a.Definition.PromptOverride
		}
		return "definition", agent.CompileAgentPrompt(agent.AgentPromptInput{
			Name: a.Name, Description: a.Description, Definition: *a.Definition,
		})
	}
	if a.SystemPrompt != "" {
		return "legacy", a.SystemPrompt
	}
	return "role", ""
}

// applyAgentConfig copies the resolved agent's settings onto the run input.
// Structured definitions compile the system prompt from semantic components
// and enforce capabilities by removing the corresponding tools and access
// (docs/evaluable-agent.md §6; plan §4.1 — enforcement is hard, never
// prompt-only).
// agentRefLookup is the storage surface resolveAgentRef needs; the fake in
// tests satisfies the same contract.
type agentRefLookup interface {
	GetAgent(ctx context.Context, id string) (workspace.Agent, error)
	FindAgentsByName(ctx context.Context, name, projectID string) ([]workspace.Agent, error)
}

// resolveAgentRef resolves a delegation target reference: the exact id first,
// then a case-insensitive display-name match scoped to the project (globals +
// the project's own agents, mirroring ListAgentsByProject scope). Models
// derive ids from display names ("Lead" → "lead") and miss on non-slug ids;
// an unambiguous name match saves the failed round-trip, an ambiguous one
// reports the candidate ids so the delegating agent can disambiguate with the
// agents tool. A miss returns ErrNotFound — indistinguishable from an unknown
// id on purpose (existence of agents in other projects is not leaked).
func resolveAgentRef(ctx context.Context, ws agentRefLookup, ref, project string) (workspace.Agent, error) {
	a, err := ws.GetAgent(ctx, ref)
	if err == nil {
		// Delegation targets respect the same switch: a disabled agent is not
		// launchable, not even from inside another run.
		if !a.Enabled {
			return workspace.Agent{}, fmt.Errorf("agent %q is disabled; enable it to start runs", a.ID)
		}
		return a, nil
	}
	if !errors.Is(err, workspace.ErrNotFound) {
		return workspace.Agent{}, err
	}
	matches, mErr := ws.FindAgentsByName(ctx, ref, project)
	if mErr != nil {
		return workspace.Agent{}, mErr
	}
	switch len(matches) {
	case 0:
		return workspace.Agent{}, workspace.ErrNotFound
	case 1:
		return matches[0], nil
	default:
		ids := make([]string, 0, len(matches))
		for _, m := range matches {
			ids = append(ids, m.ID)
		}
		return workspace.Agent{}, fmt.Errorf("agent name %q matches multiple agents (%s); use an exact agent_id — list valid ids with the agents tool", ref, strings.Join(ids, ", "))
	}
}

// validateAgentSandboxProfile guards agent save endpoints: an empty value is
// the installation default; anything else must be a registry profile id. The
// dead restricted/standard/privileged triple is rejected with a pointer to
// what replaced it (docs/sandbox-profiles.md §9).
func validateAgentSandboxProfile(ctx context.Context, ws *workspace.Store, value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	switch value {
	case "restricted", "standard", "privileged":
		return fmt.Errorf("sandbox_profile %q is retired: assign a sandbox profile from the registry (Settings → Sandbox profiles)", value)
	}
	if _, err := ws.GetSandboxProfile(ctx, value); err != nil {
		return fmt.Errorf("unknown sandbox profile %q", value)
	}
	return nil
}

func applyAgentConfig(ctx context.Context, ws *workspace.Store, a *workspace.Agent, input *agent.RunInput) error {
	if a == nil {
		return nil
	}
	if a.Model != "" {
		input.Model = a.Model
	}
	// The agent's explicit provider binding is the routing contract (docs/agents.md
	// §routing): the run must call THAT provider. An agent WITHOUT a provider is
	// not runnable — its model name would route to whichever provider happens
	// to declare it first (the duplicate-model hijack) or to the env legacy
	// default. The 409 names the fix: set the provider in the agent card.
	if a.Provider == "" {
		return fmt.Errorf("agent %q has no provider configured — open its card and pick one; provider-less agents are not runnable", a.Name)
	}
	input.ProviderID = a.Provider
	// The agent card's turn budget is part of the enforced run configuration:
	// honoring it here carries the configured budget through every path that
	// resolves an agent (task runs, triggers, delegation via run-config)
	// instead of silently falling back to the workflow default.
	if a.MaxTurns != nil && *a.MaxTurns > 0 {
		input.MaxTurns = *a.MaxTurns
	}
	// The auto-continuation switch is enforced config too: every run path
	// (task runs, triggers, delegation) inherits the agent's restart budget.
	if a.TurnLimitRestarts != nil && *a.TurnLimitRestarts > 0 {
		input.TurnLimitRestarts = *a.TurnLimitRestarts
	}
	// The vision keep-window is enforced config too: every run path inherits
	// the agent's screenshot policy (docs/harness-settings.md).
	if a.VisionKeepImages != nil && *a.VisionKeepImages > 0 {
		input.VisionKeepImages = *a.VisionKeepImages
	}
	if a.SystemPrompt != "" {
		input.SystemPrompt = a.SystemPrompt
	}
	if a.NetworkAccess != nil && *a.NetworkAccess {
		input.NetworkAccess = true
	}
	input.AgentID = a.ID
	input.AgentVersion = a.DefinitionVersion
	useSkills := true
	if a.Definition != nil {
		input.SystemPrompt = agent.EffectiveSystemPrompt(agent.AgentPromptInput{
			Name: a.Name, Description: a.Description, Definition: *a.Definition,
		}, input.Role, a.SystemPrompt)
		caps := a.Definition.Capabilities
		if !caps.Cap(caps.ModifyFiles) {
			input.ReadOnly = true
			// The native file tools bypass the sandbox container mount, so
			// read-only runs must deny them here too (defense-in-depth beside
			// the activity-side read-only check).
			input.DenyTools = append(input.DenyTools, "write_file", "edit_file")
		}
		if !caps.Cap(caps.RunCommands) {
			input.DenyTools = append(input.DenyTools, "run_command")
		}
		if !caps.Cap(caps.Network) {
			input.NetworkAccess = false
		}
		useSkills = caps.Cap(caps.Skills)
		if !caps.Cap(caps.Knowledge) {
			input.SkipKnowledge = true
		}
		// Image handling (docs/harness-settings.md): switched off, the vision
		// tools are denied and screenshot blocks stay out of the conversation
		// (the workflow keeps only their metadata).
		if !caps.Cap(caps.Vision) {
			input.DenyTools = append(input.DenyTools, "view_image", "fetch_image", "inspect_image")
			input.VisionDisabled = true
		} else if caps.VisionDescribe != nil && *caps.VisionDescribe {
			// Describe-only mode (docs/harness-settings.md): tools return text
			// inspections, pixels never reach the conversation.
			input.VisionDescribe = true
		}
	}
	// Delegation is an explicitly granted capability (docs/agent-delegation.md):
	// nil or false denies the delegate tool, and agents without a structured
	// definition never get it by default. The agents roster rides along: an
	// agent that cannot delegate has no use for the target list.
	if a.Definition == nil || a.Definition.Capabilities.Delegation == nil || !*a.Definition.Capabilities.Delegation {
		input.DenyTools = append(input.DenyTools, "delegate", "plan", "agents")
	}
	// Trigger management is explicitly granted too (docs/agent-behavior-
	// monitoring.md §8): a runaway trigger burns the token budget on every
	// fire, so create/update/delete stay denied unless the human ticked the
	// capability. list_triggers stays available — it is read-only.
	if a.Definition == nil || a.Definition.Capabilities.Triggers == nil || !*a.Definition.Capabilities.Triggers {
		input.DenyTools = append(input.DenyTools, "create_trigger", "update_trigger", "delete_trigger")
	}
	if a.ReadOnly != nil && *a.ReadOnly {
		input.ReadOnly = true
	}
	// Agent-level tool approval (docs/approval-model.md): 'prompt', 'manual'
	// or 'tools' forces every consequential tool through human confirmation —
	// the sandbox auto-approval policy (sandbox.workspace.v1) stops applying.
	// 'auto' and empty keep the default posture. Org policy still wins:
	// applyRunPolicy runs after this and re-sets RequireToolApproval.
	// Control levels (docs/approval-model.md Decision levels + docs/agent-
	// behavior-monitoring.md): 'monitored' keeps the default auto-approvals
	// but turns on the oversight judge for every completed turn; 'strict'
	// (and the legacy 'prompt'/'manual'/'tools') additionally asks a human
	// before every consequential tool; 'autonomous'/empty keeps the plain
	// default posture.
	agentApprovalMode := ""
	if a.ApprovalMode != nil {
		agentApprovalMode = *a.ApprovalMode
	}
	switch strings.TrimSpace(strings.ToLower(agentApprovalMode)) {
	case "monitored":
		input.BehaviorMonitor = true
	case "strict", "prompt", "manual", "tools":
		input.RequireToolApproval = true
		input.BehaviorMonitor = true
		input.AutoApproveTools = nil
	}
	resolveAgentSandbox(ctx, ws, a, input)
	if useSkills {
		resolveAgentSkills(ctx, ws, a, input)
	}
	resolveAgentMCP(a, input)
	// Granted secret names ride the run config (docs/secrets-management.md §8):
	// values are resolved per tool call at the execution boundary, so a rotated
	// value applies mid-run and nothing secret persists in the workflow.
	input.Secrets = a.Secrets
	return nil
}

// applyAgentDefaults merges an agent card into a run input coming from a
// direct API caller (POST /v1/agent/runs). Unlike applyAgentConfig — used by
// paths that build the input server-side and therefore own every field —
// it treats the caller's explicit fields as overrides: model, turn budget,
// system prompt, skills and MCP servers only fill in what the caller left
// unset. Capability enforcement (read-only, denied tools, network off
// without the capability, knowledge skip, delegation deny, granted secrets)
// always applies — those are policy, not defaults. One deliberate
// limitation, matching every other run path: the caller cannot force
// network off for an agent whose card grants it.
func applyAgentDefaults(ctx context.Context, ws *workspace.Store, a *workspace.Agent, input *agent.RunInput) {
	if a == nil {
		return
	}
	if input.Model == "" {
		input.Model = a.Model
	}
	if input.MaxTurns == 0 && a.MaxTurns != nil && *a.MaxTurns > 0 {
		input.MaxTurns = *a.MaxTurns
	}
	if input.TurnLimitRestarts == 0 && a.TurnLimitRestarts != nil && *a.TurnLimitRestarts > 0 {
		input.TurnLimitRestarts = *a.TurnLimitRestarts
	}
	if input.VisionKeepImages == 0 && a.VisionKeepImages != nil && *a.VisionKeepImages > 0 {
		input.VisionKeepImages = *a.VisionKeepImages
	}
	// Card-granted network rides in as a default: the caller's bare false
	// (zero value) means "unset", and — matching every other run path —
	// there is no way to force network off for a network agent via this API.
	// The caps check below can still clamp it off.
	if a.NetworkAccess != nil && *a.NetworkAccess {
		input.NetworkAccess = true
	}
	callerPrompt := input.SystemPrompt
	input.AgentID = a.ID
	input.AgentVersion = a.DefinitionVersion
	useSkills := true
	if a.Definition != nil {
		// A caller-provided prompt wins verbatim; otherwise the compiled
		// effective prompt (definition + card prompt) applies as-is.
		if callerPrompt == "" {
			input.SystemPrompt = agent.EffectiveSystemPrompt(agent.AgentPromptInput{
				Name: a.Name, Description: a.Description, Definition: *a.Definition,
			}, input.Role, a.SystemPrompt)
		}
		caps := a.Definition.Capabilities
		if !caps.Cap(caps.ModifyFiles) {
			input.ReadOnly = true
			// The native file tools bypass the sandbox container mount, so
			// read-only runs must deny them here too (defense-in-depth beside
			// the activity-side read-only check).
			input.DenyTools = append(input.DenyTools, "write_file", "edit_file")
		}
		if !caps.Cap(caps.RunCommands) {
			input.DenyTools = append(input.DenyTools, "run_command")
		}
		if !caps.Cap(caps.Network) {
			input.NetworkAccess = false
		}
		useSkills = caps.Cap(caps.Skills)
		if !caps.Cap(caps.Knowledge) {
			input.SkipKnowledge = true
		}
		// Image handling (docs/harness-settings.md): switched off, the vision
		// tools are denied and screenshot blocks stay out of the conversation
		// (the workflow keeps only their metadata).
		if !caps.Cap(caps.Vision) {
			input.DenyTools = append(input.DenyTools, "view_image", "fetch_image", "inspect_image")
			input.VisionDisabled = true
		} else if caps.VisionDescribe != nil && *caps.VisionDescribe {
			// Describe-only mode (docs/harness-settings.md): tools return text
			// inspections, pixels never reach the conversation.
			input.VisionDescribe = true
		}
	} else if callerPrompt == "" && a.SystemPrompt != "" {
		input.SystemPrompt = a.SystemPrompt
	}
	// Delegation is an explicitly granted capability (docs/agent-delegation.md):
	// nil or false denies the delegate tool, and agents without a structured
	// definition never get it by default. The agents roster rides along: an
	// agent that cannot delegate has no use for the target list.
	if a.Definition == nil || a.Definition.Capabilities.Delegation == nil || !*a.Definition.Capabilities.Delegation {
		input.DenyTools = append(input.DenyTools, "delegate", "plan", "agents")
	}
	if a.Definition == nil || a.Definition.Capabilities.Triggers == nil || !*a.Definition.Capabilities.Triggers {
		input.DenyTools = append(input.DenyTools, "create_trigger", "update_trigger", "delete_trigger")
	}
	if a.ReadOnly != nil && *a.ReadOnly {
		input.ReadOnly = true
	}
	resolveAgentSandbox(ctx, ws, a, input)
	if useSkills {
		resolveAgentSkills(ctx, ws, a, input)
		input.Skills = dedupeSkillRefs(input.Skills)
	}
	if len(input.MCPServers) == 0 {
		input.MCPServers = a.MCPServers
	}
	if len(input.ToolAllowlist) == 0 {
		input.ToolAllowlist = a.Tools
	}
	input.DenyTools = dedupeStrings(input.DenyTools)
	input.Secrets = a.Secrets
}

// resolveAgentSandbox carries the agent's sandbox profile into the run input
// (docs/sandbox-profiles.md §3.2). An empty card value keeps nil — the runner's
// installation image and the legacy Go cache env, exactly the pre-profile
// behavior. A missing profile row or an unbuilt image yields a spec without
// an image: run_command then fails with an explicit profile-not-built error
// instead of silently substituting another toolchain (§4.3).
func resolveAgentSandbox(ctx context.Context, ws *workspace.Store, a *workspace.Agent, input *agent.RunInput) {
	if a == nil || strings.TrimSpace(a.SandboxProfile) == "" {
		return
	}
	spec := &agent.SandboxSpec{Profile: a.SandboxProfile}
	if profile, err := ws.GetSandboxProfile(ctx, a.SandboxProfile); err == nil {
		// The uniform switch: a disabled profile fails the run at its first
		// command with an explicit disabled-profile error instead of landing
		// in another toolchain (§4.3).
		if !profile.Enabled {
			spec.Disabled = true
			input.Sandbox = spec
			return
		}
		if profile.Image != "" {
			spec.Image = profile.Image
			spec.Memory = profile.Memory
			spec.CPUs = profile.CPUs
			spec.ScratchSize = profile.ScratchSize
			spec.TmpSize = profile.TmpSize
			spec.CacheEnv = profile.CacheEnv
			spec.DockerSocket = profile.DockerSocket
			spec.RuntimeMode = profile.RuntimeMode
		}
	}
	input.Sandbox = spec
}

// sandboxProfileName returns the run's sandbox profile id for the exec
// context snapshot; empty means the installation default.
func sandboxProfileName(input *agent.RunInput) string {
	if input.Sandbox == nil {
		return ""
	}
	return input.Sandbox.Profile
}

// sandboxReadinessVerdict decides the readiness check sandbox_image from the
// two REAL capability sources (docs/onboarding-readiness): the installation-
// default image (the onboarding build / KERNEL_SANDBOX_IMAGE) and the built,
// enabled sandbox profiles (each serves the agents assigned to it). Pure
// function — the trap it closes used to leave the check red forever on an
// installation where the onboarding build was skipped but profiles were built
// one after another on the Sandbox page: their agents ran commands fine while
// the banner insisted there was no sandbox and tools were unavailable.
func sandboxReadinessVerdict(defaultImageOK bool, builtProfiles int) (ok bool, fix, detail string) {
	const defaultFix = "Press «Build image» in this banner (same build as onboarding), or set KERNEL_SANDBOX_IMAGE"
	switch {
	case defaultImageOK:
		return true, defaultFix, ""
	case builtProfiles > 0:
		// Honest split: profile agents run fine, profile-less runs do not —
		// the status is green because the installation serves real work, but
		// the fix and detail name what is still missing.
		return true,
			fmt.Sprintf("%d built sandbox profile(s) serve their agents; build the default image for runs without a profile, or assign profiles to every agent", builtProfiles),
			"default image is not built — agents without an assigned sandbox profile cannot run commands"
	default:
		return false, defaultFix, ""
	}
}

func dedupeStrings(values []string) []string {
	if len(values) < 2 {
		return values
	}
	seen := make(map[string]struct{}, len(values))
	out := values[:0]
	for _, v := range values {
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

func dedupeSkillRefs(refs []agent.SkillRef) []agent.SkillRef {
	if len(refs) < 2 {
		return refs
	}
	seen := make(map[string]struct{}, len(refs))
	out := refs[:0]
	for _, ref := range refs {
		if _, dup := seen[ref.ID]; dup {
			continue
		}
		seen[ref.ID] = struct{}{}
		out = append(out, ref)
	}
	return out
}

// applyProjectModel fills input.Model from the project default model when the
// agent did not carry one.
func applyProjectModel(ctx context.Context, ws *workspace.Store, projectID string, input *agent.RunInput) {
	if input.Model != "" {
		return
	}
	proj, err := ws.GetProject(ctx, projectID)
	if err != nil {
		return
	}
	if proj.DefaultModel != "" {
		input.Model = proj.DefaultModel
	}
}

// applyRunPolicy resolves the effective policy for a run's org position
// (docs/org-structure.md §24) and enforces it on the run input: the project's
// units, the acting user's unit (manual runs) and the trigger's unit
// (automated runs) each expand to their ancestor chain and merge
// restrictively. A model outside the allowlist rejects the run; disallowed
// MCP servers drop out; deny/read_only/tools modes clamp the input; caps and
// the model's prices land in the workflow-enforced budget fields.
func applyRunPolicy(ctx context.Context, ws *workspace.Store, prices cost.Config, projectID, actorUnitID, triggerUnitID string, input *agent.RunInput) error {
	units := []string{actorUnitID, triggerUnitID}
	if projectID != "" {
		links, err := ws.ProjectOrgUnits(ctx, projectID)
		if err != nil {
			return err
		}
		units = append(units, links...)
	}
	effective, sources, err := ws.EffectivePolicy(ctx, units...)
	if err != nil {
		return err
	}
	// Monthly caps gate the run BEFORE it starts: each source row judges the
	// month-to-date usage of its own org scope (§24). Nothing else here reads
	// the usage rows, so the check stays beside the fold that produces them.
	if effective.MonthlyMaxTokens != nil || effective.MonthlyMaxBudgetUSD != nil {
		if err := enforceMonthlyCaps(ctx, ws, sources); err != nil {
			return err
		}
	}
	// An empty model means the kernel default (TEMPORALITY_MODEL_ID): the policy
	// must judge the model the run will actually use.
	model := input.Model
	if model == "" {
		model = strings.TrimSpace(os.Getenv("TEMPORALITY_MODEL_ID"))
	}
	if effective.AllowedModels != nil && model != "" && !workspace.PolicyAllowsList(effective.AllowedModels, model) {
		return fmt.Errorf("model %q is not allowed by policy in this org scope", model)
	}
	if effective.AllowedMCP != nil {
		kept := make([]string, 0, len(input.MCPServers))
		for _, serverID := range input.MCPServers {
			if workspace.PolicyAllowsList(effective.AllowedMCP, serverID) {
				kept = append(kept, serverID)
			}
		}
		input.MCPServers = kept
	}
	if effective.NetworkMode == "deny" {
		input.NetworkAccess = false
	}
	if effective.SandboxMode == "read_only" {
		input.ReadOnly = true
	}
	if effective.ApprovalMode == "tools" {
		input.RequireToolApproval = true
		input.BehaviorMonitor = true
	}
	if effective.MaxTokens != nil {
		input.TokenBudget = *effective.MaxTokens
	}
	if effective.MaxBudgetUSD != nil {
		input.MaxBudgetUSD = *effective.MaxBudgetUSD
		if price, ok := prices.Price(model); ok {
			input.ModelPromptPricePer1M = price.PromptPer1M
			input.ModelCompPricePer1M = price.CompPer1M
		}
	}
	if effective.TimeoutSeconds != nil {
		input.TimeoutSeconds = *effective.TimeoutSeconds
	}
	// Memory quota caps (the model gate): frozen like the filesystem snapshot
	// so a delegation child inherits the same unit scope instead of re-resolving
	// it (§6.2–§6.3: changes mid-flight never widen a running tree). The gate
	// tracks every admitted run under this scope until the run releases it.
	if effective.MaxConcurrentRuns != nil {
		input.MaxConcurrentRuns = *effective.MaxConcurrentRuns
	}
	if effective.MemoryBudgetMB != nil {
		input.MemoryBudgetMB = *effective.MemoryBudgetMB
	}
	// Filesystem policy (docs/filesystem-policy.md §6): freeze the effective
	// file rules once, at run start. The layered form is the runtime authority
	// (MergePolicies deliberately leaves the flat dimension unmerged); the
	// version fingerprints the snapshot for the audit trail, and delegation
	// inherits this exact snapshot instead of re-resolving (§6.2–§6.3).
	filesystem := workspace.MergeFilesystem(sources)
	input.Filesystem = &filesystem
	input.PolicyVersion = filesystem.Version()
	return nil
}

// mcpConfig converts a stored workspace.MCPServer into a registry config.
func mcpConfig(m workspace.MCPServer) mcpclient.ServerConfig {
	return mcpclient.ServerConfig{
		ID: m.ID, Name: m.Name, Type: m.Type,
		Command: m.Command, Args: m.Args, Env: m.Env,
		URL: m.URL, Headers: m.Headers,
		Allow: m.AllowedTools, Approval: m.ApprovalTools,
		Enabled: m.Enabled, TimeoutMs: m.TimeoutMs,
	}
}

// mcpServerRequest is the API payload for creating/updating MCP servers.
type mcpServerRequest struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	Type          string            `json:"type"`
	URL           string            `json:"url"`
	Command       string            `json:"command"`
	Args          []string          `json:"args"`
	Env           []string          `json:"env"`
	Headers       map[string]string `json:"headers"`
	AllowedTools  []string          `json:"allowed_tools"`
	ApprovalTools []string          `json:"approval_tools"`
	Enabled       *bool             `json:"enabled"`
	// TimeoutMs caps one tool call against this server (seconds × 1000 from
	// the card's seconds field). 0 = the kernel default ceiling (10 minutes).
	TimeoutMs int    `json:"timeout_ms"`
	OrgUnitID string `json:"org_unit_id"` // only set on create; updates keep the stored binding
}

func (req mcpServerRequest) toServer(id string) workspace.MCPServer {
	serverID := id
	if serverID == "" {
		serverID = req.ID
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	return workspace.MCPServer{
		ID: serverID, Name: req.Name, Type: strings.ToLower(strings.TrimSpace(req.Type)),
		URL: strings.TrimSpace(req.URL), Command: strings.TrimSpace(req.Command),
		Args: req.Args, Env: req.Env, Headers: req.Headers,
		AllowedTools: req.AllowedTools, ApprovalTools: req.ApprovalTools,
		Enabled: enabled, TimeoutMs: req.TimeoutMs, OrgUnitID: req.OrgUnitID,
	}
}

// secretRequest is the API payload for secret create/update. Value is
// write-only: it is accepted on create/update/rotation and never returned.
type secretRequest struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Provider    string `json:"provider"` // builtin (default) | env
	ExternalRef string `json:"external_ref"`
	Description string `json:"description"`
	OrgUnitID   string `json:"org_unit_id"` // only set on create; updates keep the stored binding
	Value       string `json:"value"`
}

// maxArtifactContentBytes caps a builtin artifact body (docs/artifact-registry.md
// §5): the registry holds reference documents, not file storage.
const maxArtifactContentBytes = 2 << 20 // 2 MiB

type artifactRequest struct {
	ID          string  `json:"id"`
	Title       string  `json:"title"`
	Description string  `json:"description"`
	Provider    string  `json:"provider"` // builtin (default) | url
	ExternalRef string  `json:"external_ref"`
	Content     string  `json:"content"`
	MimeType    string  `json:"mime_type"`
	Kind        string  `json:"kind"`    // reference (default) | work
	SagaID      *string `json:"saga_id"` // saga link; nil = keep on edit, "" = detach
	OriginRun   string  `json:"origin_run"`
	OrgUnitID   string  `json:"org_unit_id"` // only set on create; updates keep the stored binding
	// Project attribution (agent artifact tools send it from the run's own
	// context): non-empty pins the artifact to that project's catalog view;
	// empty = registry-global.
	ProjectID string `json:"project_id"`
	// Actor is the run's human starter, sent by the agent artifact tools.
	// The kernel service identity has no author of its own: without it
	// agent-authored artifacts carry no attribution, and the author /
	// author-unit filters cannot find them.
	Actor string `json:"actor"`
	// Tags are catalog labels: normalized (trimmed, deduped, lowercased by
	// normalize()) and filtered with AND semantics in the list endpoint.
	Tags []string `json:"tags,omitempty"`
}

// keepArtifactEditsOnEmpty fills omitted fields with the stored artifact
// BEFORE validation: an UPDATE is a partial edit (artifact_update patches
// fragments — a title-less edit must not 422 on the create-time validator,
// and an omitted field must never blank what is stored). The create path
// never calls this: there it is nothing to keep.
func keepArtifactEditsOnEmpty(req *artifactRequest, current workspace.Artifact) {
	if strings.TrimSpace(req.Title) == "" {
		req.Title = current.Title
	}
	if strings.TrimSpace(req.Description) == "" {
		req.Description = current.Description
	}
	if strings.TrimSpace(req.Provider) == "" {
		req.Provider = current.Provider
	}
	if strings.TrimSpace(req.MimeType) == "" {
		req.MimeType = current.MimeType
	}
	if strings.TrimSpace(req.ExternalRef) == "" {
		req.ExternalRef = current.ExternalRef
	}
	// Omitted tags inherit the stored set (the agent tool never sends them —
	// without this backfill every artifact_update wiped the catalog labels).
	// An explicit array still replaces: "[]" clears, per SetArtifactTags.
	if req.Tags == nil {
		req.Tags = current.Tags
	}
	// A url artifact keeps its body outside the registry: only backfill the
	// body of builtin ones — backfilling a url artifact would trip its
	// "content must be empty" rule and break the provider contract.
	if req.Content == "" && current.Provider != "url" {
		req.Content = current.Content
	}
}

// toArtifact validates the request and converts it into a workspace.Artifact.
// ID is optional here (create derives it from the title); the caller sets or
// checks it. Errors land in 422 responses, so every message names the field.
func (r artifactRequest) toArtifact(id string) (workspace.Artifact, error) {
	if r.Provider == "" {
		r.Provider = "builtin"
	}
	if r.Provider != "builtin" && r.Provider != "url" {
		return workspace.Artifact{}, fmt.Errorf("provider must be builtin or url (got %q)", r.Provider)
	}
	if strings.TrimSpace(r.Title) == "" {
		return workspace.Artifact{}, errors.New("title is required")
	}
	if id == "" {
		id = r.ID
	}
	if r.Provider == "url" {
		ref, err := url.Parse(r.ExternalRef)
		if err != nil || ref.Scheme != "http" && ref.Scheme != "https" || ref.Host == "" {
			return workspace.Artifact{}, errors.New("external_ref must be an absolute http(s) URL for provider=url")
		}
		if r.Content != "" {
			return workspace.Artifact{}, errors.New("content must be empty for provider=url: the body lives outside the registry")
		}
	}
	if r.Provider == "builtin" && len(r.Content) == 0 {
		return workspace.Artifact{}, errors.New("content is required for provider=builtin")
	}
	if r.Provider == "builtin" && len(r.Content) > maxArtifactContentBytes {
		return workspace.Artifact{}, fmt.Errorf("content exceeds %d bytes", maxArtifactContentBytes)
	}
	if r.Kind == "" {
		r.Kind = workspace.ArtifactKindReference
	}
	if r.Kind != workspace.ArtifactKindReference && r.Kind != workspace.ArtifactKindWork {
		return workspace.Artifact{}, fmt.Errorf("kind must be reference or work (got %q)", r.Kind)
	}
	return workspace.Artifact{
		ID:          id,
		Title:       strings.TrimSpace(r.Title),
		Description: strings.TrimSpace(r.Description),
		Provider:    r.Provider,
		ExternalRef: r.ExternalRef,
		Content:     r.Content,
		MimeType:    strings.TrimSpace(r.MimeType),
		Kind:        r.Kind,
		SagaID:      derefString(r.SagaID),
		OriginRun:   strings.TrimSpace(r.OriginRun),
		OrgUnitID:   strings.TrimSpace(r.OrgUnitID),
		ProjectID:   strings.TrimSpace(r.ProjectID),
		Tags:        r.Tags,
	}, nil
}

// artifactRange parses the offset/limit query pair for the artifact read
// API. Negative values collapse to zero; limit=0 means "the whole body".
func artifactRange(r *http.Request) (offset, limit int) {
	offset, _ = strconv.Atoi(r.URL.Query().Get("offset"))
	limit, _ = strconv.Atoi(r.URL.Query().Get("limit"))
	if offset < 0 {
		offset = 0
	}
	if limit < 0 {
		limit = 0
	}
	return offset, limit
}

// storeSecretValue encrypts and persists one secret value.
func storeSecretValue(ctx context.Context, ws *workspace.Store, masterKey []byte, secretID, value string) error {
	if masterKey == nil {
		return errors.New("KERNEL_SECRET_MASTER_KEY is not configured: values cannot be stored")
	}
	ciphertext, nonce, err := workspace.SealSecret(masterKey, []byte(value))
	if err != nil {
		return err
	}
	return ws.SetSecretValue(ctx, secretID, ciphertext, nonce)
}

// builtinToolInfo lists kernel tools (plus run_command when the sandbox is
// configured) in the registry ToolInfo shape, so the agent tools panel shows
// the exact tool surface the kernel would advertise.
func builtinToolInfo(a *agent.Activities) []mcpclient.ToolInfo {
	defs := a.BuiltinToolDefs()
	result := make([]mcpclient.ToolInfo, 0, len(defs))
	for _, def := range defs {
		result = append(result, mcpclient.ToolInfo{Name: def.Name, Description: def.Description, ModelName: def.Name})
	}
	return result
}

// loadMCPServers applies every stored MCP server to the registry and starts a
// periodic refresher so restarted servers and changed tool sets stay current.
// secret:// references in env and headers are resolved here, at apply time:
// the registry only ever sees plaintext connection credentials, while the
// stored config keeps the references.
// loadMCPServers reconciles the workspace MCP server registry at startup and
// keeps it fresh on a ticker. The returned func re-runs the reconcile on
// demand — PrepareRun's self-heal calls it when a requested server has no
// discovered tools. The ticker is a safety net, not the only loader.
func loadMCPServers(ctx context.Context, log *slog.Logger, ws *workspace.Store, registry *mcpclient.Registry, masterKey []byte) func() {
	apply := func() {
		servers, err := ws.ListAllMCPServers(context.Background())
		if err != nil {
			log.Error("list mcp servers", "error", err)
			return
		}
		// Per-server isolation: every server reconciles on its own goroutine —
		// one dead or hung server must never delay or block the registration of
		// the others. The registry starts empty at boot, so a stalled pass used
		// to leave every agent of every run without its mcp tools.
		var wg sync.WaitGroup
		for _, server := range servers {
			server := server
			wg.Add(1)
			go func() {
				defer wg.Done()
				cfg, rErr := resolveMCPConfigSecrets(context.Background(), ws, mcpConfig(server), masterKey)
				if rErr != nil {
					log.Error("resolve mcp server secrets", "server", server.ID, "error", rErr)
					return
				}
				if err := registry.Apply(context.Background(), cfg); err != nil {
					log.Error("apply mcp server", "server", server.ID, "error", err)
				}
			}()
		}
		wg.Wait()
	}
	// The first reconcile runs in the background: at kernel boot the MCP
	// containers themselves are usually still coming up (a Streamable HTTP
	// handshake into a not-ready server parks the whole 30s dial timeout), and
	// blocking boot on it bought nothing — the ticker re-runs the reconcile
	// within a minute and PrepareRun self-heals a run's own server on demand.
	go apply()
	go func() {
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				apply()
			}
		}
	}()
	return apply
}

// loadSecretMasterKey reads the envelope-encryption key (32 bytes, hex or
// base64). Resolution order: KERNEL_SECRET_MASTER_KEY env var (always wins,
// so operators can pin the key explicitly), then the workspace_setting row
// "secret_master_key" (bootstrapped on first start, survives restarts).
// When neither exists the key is generated, persisted to the database and a
// loud warning is logged: a fresh installation should work out of the box
// while production installs are nudged to set the env var.
func loadSecretMasterKey(ctx context.Context, log *slog.Logger, ws *workspace.Store) []byte {
	if err := controlplane.LoadFileSecrets("KERNEL_SECRET_MASTER_KEY"); err != nil {
		log.Error("load KERNEL_SECRET_MASTER_KEY_FILE", "error", err)
		return nil
	}
	raw := strings.TrimSpace(os.Getenv("KERNEL_SECRET_MASTER_KEY"))
	if raw != "" {
		key, err := decodeSecretKey(raw)
		if err != nil {
			log.Error("KERNEL_SECRET_MASTER_KEY must be 32 bytes of hex or base64", "error", err)
			return nil
		}
		return key
	}
	stored, err := ws.GetSetting(ctx, "secret_master_key")
	if err != nil && !errors.Is(err, workspace.ErrNotFound) {
		log.Error("read secret_master_key setting", "error", err)
		return nil
	}
	if stored != "" {
		key, dErr := decodeSecretKey(stored)
		if dErr != nil {
			log.Error("stored secret_master_key is not 32 bytes of hex or base64; set KERNEL_SECRET_MASTER_KEY to override", "error", dErr)
			return nil
		}
		return key
	}
	generated := make([]byte, 32)
	if _, gErr := rand.Read(generated); gErr != nil {
		log.Error("generate secret master key", "error", gErr)
		return nil
	}
	encoded := hex.EncodeToString(generated)
	if sErr := ws.SetSetting(ctx, "secret_master_key", encoded); sErr != nil {
		log.Error("persist generated secret master key", "error", sErr)
		return nil
	}
	log.Warn("KERNEL_SECRET_MASTER_KEY is not set: generated a new master key and stored it in workspace_setting.secret_master_key — set the env var in production to pin the key explicitly (the env var always wins)")
	return generated
}

func decodeSecretKey(raw string) ([]byte, error) {
	if decoded, err := hex.DecodeString(raw); err == nil && len(decoded) == 32 {
		return decoded, nil
	}
	decoded, err := base64.StdEncoding.DecodeString(raw)
	if err != nil || len(decoded) != 32 {
		return nil, errors.New("key must decode to exactly 32 bytes")
	}
	return decoded, nil
}

func secretCacheTTL() time.Duration {
	if seconds, err := strconv.Atoi(strings.TrimSpace(os.Getenv("KERNEL_SECRET_CACHE_TTL_SECONDS"))); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	return time.Minute
}

// resolveMCPConfigSecrets substitutes secret://<name>[#key] references in env
// entries and header values with plaintext, decrypting builtin values with the
// master key. The returned config is for live connections only — it must never
// be written back to storage or API responses.
func resolveMCPConfigSecrets(ctx context.Context, ws *workspace.Store, cfg mcpclient.ServerConfig, masterKey []byte) (mcpclient.ServerConfig, error) {
	if !configHasSecretRefs(cfg) {
		return cfg, nil
	}
	if masterKey == nil {
		return cfg, errors.New("KERNEL_SECRET_MASTER_KEY is not configured")
	}
	env := make([]string, len(cfg.Env))
	for i, entry := range cfg.Env {
		resolved, err := resolveSecretEnvEntry(ctx, ws, entry, masterKey)
		if err != nil {
			return cfg, err
		}
		env[i] = resolved
	}
	cfg.Env = env
	if len(cfg.Headers) > 0 {
		headers := make(map[string]string, len(cfg.Headers))
		for name, value := range cfg.Headers {
			if ref, ok := workspace.ParseSecretReference(value); ok {
				resolved, err := resolveSecretValue(ctx, ws, ref, masterKey)
				if err != nil {
					return cfg, fmt.Errorf("header %q: %w", name, err)
				}
				value = resolved
			}
			headers[name] = value
		}
		cfg.Headers = headers
	}
	return cfg, nil
}

func configHasSecretRefs(cfg mcpclient.ServerConfig) bool {
	for _, entry := range cfg.Env {
		if _, ok := workspace.ParseSecretReference(envEntryValue(entry)); ok {
			return true
		}
	}
	for _, value := range cfg.Headers {
		if _, ok := workspace.ParseSecretReference(value); ok {
			return true
		}
	}
	return false
}

// envEntryValue returns the VALUE part of KEY=VALUE; secret references are
// recognized there (KEY=secret://name).
func envEntryValue(entry string) string {
	if idx := strings.IndexByte(entry, '='); idx >= 0 {
		return entry[idx+1:]
	}
	return entry
}

func resolveSecretEnvEntry(ctx context.Context, ws *workspace.Store, entry string, masterKey []byte) (string, error) {
	idx := strings.IndexByte(entry, '=')
	if idx < 0 {
		return entry, nil
	}
	key, value := entry[:idx], entry[idx+1:]
	ref, ok := workspace.ParseSecretReference(value)
	if !ok {
		return entry, nil
	}
	resolved, err := resolveSecretValue(ctx, ws, ref, masterKey)
	if err != nil {
		return "", fmt.Errorf("env %q: %w", key, err)
	}
	return key + "=" + resolved, nil
}

// providerEnvNameRe matches UPPER_SNAKE identifiers — the env-var name shape
// api_key_ref may carry (e.g. XIAOMI_API_KEY). A literal provider key (sk-…,
// ghp_…) never matches, so the env lookup cannot shadow a legacy literal.
var providerEnvNameRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// resolveProviderAPIKey turns a provider's api_key_ref into the bearer key for
// model calls. Three shapes, in order:
//   - secret://name[#key] — a workspace secret (builtin envelope or env-backed);
//   - an UPPER_SNAKE env var name that is set in this process;
//   - a legacy literal key stored in the column as-is.
//
// Resolution happens here, at the routing boundary, so plaintext keys live
// only in memory and never in the database (docs/secrets-management.md §4).
// workspaceDraftModel picks a model client for workspace-level LLM features
// (the agent wizard) on installs that have no env gateway: the first
// provider (by ID, for determinism) that lists models, first chat-capable
// model in its catalog. Mirrors the run-path routing contract — provider
// credentials resolve at the boundary — without inventing a "default model"
// setting.
//
// "First model" needs the chat filter: catalogs are alphabetical
// (normalizeModelIDs), and gateways that also serve speech or image models
// (xiaomi lists MiMo-ASR next to MiMo-VL) would otherwise hand the wizard
// an ASR model, failing every draft call at the provider.
func workspaceDraftModel(ctx context.Context, lister providerLister, resolveKey func(ctx context.Context, ref string) (string, error)) (*llm.Client, error) {
	providers, err := lister.ListProviders(ctx)
	if err != nil {
		return nil, fmt.Errorf("list providers for the agent wizard: %w", err)
	}
	sort.Slice(providers, func(i, j int) bool { return providers[i].ID < providers[j].ID })
	clientFor := func(p workspace.Provider, model string) (*llm.Client, error) {
		apiKey, kErr := resolveKey(ctx, p.APIKeyRef)
		if kErr != nil {
			return nil, fmt.Errorf("provider %q credential: %w", p.ID, kErr)
		}
		// OptionalConfigFromEnv keeps the shared defaults (timeouts,
		// MaxOutputTokens=16384) without requiring an env endpoint — the same
		// contract run routing applies. A zero config here would send
		// max_tokens=0 and 400 at the provider.
		config, cErr := llm.OptionalConfigFromEnv()
		if cErr != nil {
			return nil, fmt.Errorf("provider %q model config: %w", p.ID, cErr)
		}
		config.BaseURL = p.BaseURL
		config.Model = model
		config.APIKey = apiKey
		config.AnthropicOAuth = p.Auth == workspace.ProviderAuthAnthropicOAuth
		config.ProviderID = p.ID
		config.MaxConcurrentRequests = p.EffectiveMaxConcurrentRequests()
		return llm.New(config), nil
	}
	for _, p := range providers {
		if len(p.Models) == 0 {
			continue
		}
		if model := pickChatModel(p.Models); model != "" {
			return clientFor(p, model)
		}
	}
	// Nothing in any catalog looks chat-capable (unusual naming): keep the
	// historic pick — first provider with models, first model — rather than
	// inventing a new failure mode. The provider's own error on a wrong
	// model is the operator's signal.
	for _, p := range providers {
		if len(p.Models) == 0 {
			continue
		}
		return clientFor(p, p.Models[0])
	}
	return nil, errors.New("no model configured for the agent wizard: add a provider with models (Providers page) or set TEMPORALITY_MODEL_BASE_URL and TEMPORALITY_MODEL_ID")
}

// draftNonChatHints are name fragments that reliably mark a catalog entry as
// not a text-in/text-out chat model: speech recognition and synthesis,
// audio-language, embeddings, rerankers, moderation classifiers and
// image/video generators. The wizard speaks chat completions only, so one of
// these picked as "first model" 400s every draft call. Deliberately a
// blocklist, not an allowlist: chat naming across gateways is too diverse to
// enumerate, while these fragments mark non-chat ids across vendors.
var draftNonChatHints = []string{
	"asr", "whisper", "stt", "tts", "speech", "voice", "transcribe", "transcription",
	"audio", "music",
	"embed", "rerank",
	"moderation", "guard", "shield",
	"image", "diffusion", "dall", "flux", "imagen", "sdxl",
	"video", "sora", "veo", "kling",
}

// looksLikeNonChatModel matches case-insensitively on substrings: families
// tokenize inconsistently ("MiMo-ASR", "whisper-large-v3",
// "text-embedding-3-small"), and the fragments are distinctive enough that
// plain containment has no known chat-model collisions.
func looksLikeNonChatModel(id string) bool {
	id = strings.ToLower(id)
	for _, hint := range draftNonChatHints {
		if strings.Contains(id, hint) {
			return true
		}
	}
	return false
}

// pickChatModel returns the first catalog entry that looks chat-capable, or
// "" when none does — the caller then falls back to the historic first-model
// pick instead of refusing to work.
func pickChatModel(models []string) string {
	for _, model := range models {
		if !looksLikeNonChatModel(model) {
			return model
		}
	}
	return ""
}

type providerLister interface {
	ListProviders(ctx context.Context) ([]workspace.Provider, error)
}

func resolveProviderAPIKey(ctx context.Context, ws *workspace.Store, ref string, masterKey []byte) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", nil
	}
	if secretRef, ok := workspace.ParseSecretReference(ref); ok {
		return resolveSecretValue(ctx, ws, secretRef, masterKey)
	}
	if providerEnvNameRe.MatchString(ref) {
		if value := strings.TrimSpace(os.Getenv(ref)); value != "" {
			return value, nil
		}
	}
	return ref, nil
}

// resolveSecretValue decrypts a builtin secret by name. Sub-keys (#key) select
// a field of a JSON-valued secret.
func resolveSecretValue(ctx context.Context, ws *workspace.Store, ref workspace.SecretReference, masterKey []byte) (string, error) {
	secret, err := ws.GetSecretByName(ctx, ref.Name)
	if err != nil {
		if errors.Is(err, workspace.ErrNotFound) {
			return "", fmt.Errorf("secret %q is not configured", ref.Name)
		}
		return "", err
	}
	var value string
	switch secret.Provider {
	case "env":
		value = strings.TrimSpace(os.Getenv("SECRET_" + strings.ToUpper(strings.ReplaceAll(ref.Name, "-", "_"))))
		if value == "" {
			return "", fmt.Errorf("env secret %q is not set", "SECRET_"+strings.ToUpper(strings.ReplaceAll(ref.Name, "-", "_")))
		}
	default:
		ciphertext, nonce, vErr := ws.GetSecretValue(ctx, secret.ID)
		if vErr != nil {
			return "", fmt.Errorf("secret %q has no stored value", ref.Name)
		}
		plaintext, dErr := workspace.OpenSecret(masterKey, ciphertext, nonce)
		if dErr != nil {
			return "", fmt.Errorf("decrypt secret %q: %w", ref.Name, dErr)
		}
		value = string(plaintext)
	}
	if ref.Key == "" {
		return value, nil
	}
	var structured map[string]any
	if jErr := json.Unmarshal([]byte(value), &structured); jErr != nil {
		return "", fmt.Errorf("secret %q is not a JSON object, cannot extract key %q", ref.Name, ref.Key)
	}
	parts := strings.Split(ref.Key, ":")
	current := any(structured)
	for _, part := range parts {
		mapping, ok := current.(map[string]any)
		if !ok {
			return "", fmt.Errorf("secret %q: key path %q not found", ref.Name, ref.Key)
		}
		current, ok = mapping[part]
		if !ok {
			return "", fmt.Errorf("secret %q: key path %q not found", ref.Name, ref.Key)
		}
	}
	switch typed := current.(type) {
	case string:
		return typed, nil
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64), nil
	default:
		encoded, _ := json.Marshal(typed)
		return string(encoded), nil
	}
}

// skillRequest is the API shape for skill create/update: manifest arrives as
// YAML text (skill.yaml) and is stored parsed.
type skillRequest struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Description  string `json:"description"`
	Version      string `json:"version"`
	Markdown     string `json:"markdown"`
	ManifestYAML string `json:"manifest_yaml"`
	OrgUnitID    string `json:"org_unit_id"` // only set on create; updates keep the stored binding
	// Draft=true stores the first version as a draft awaiting human apply
	// (docs/knowledge-evolution.md Wave A). Provenance fields record who
	// authored the change and which runs produced it.
	Draft         bool     `json:"draft"`
	Origin        string   `json:"origin"`
	SourceRuns    []string `json:"source_runs"`
	EvidenceRefs  []string `json:"evidence_refs"`
	KnowledgeIDs  []string `json:"knowledge_ids"`
	ChangeSummary string   `json:"change_summary"`
	// Evolution proposal anatomy (docs/living-skills.md §21).
	ObservedProblem string `json:"observed_problem"`
	ProposedChange  string `json:"proposed_change"`
	ExpectedEffect  string `json:"expected_effect"`
}

func (req skillRequest) provenance(defaultOrigin string) workspace.SkillProvenance {
	origin := req.Origin
	if origin != workspace.SkillOriginAgentProposal && origin != workspace.SkillOriginHumanEdit && origin != workspace.SkillOriginInitial {
		origin = defaultOrigin
	}
	return workspace.SkillProvenance{
		Origin: origin, SourceRuns: req.SourceRuns, EvidenceRefs: req.EvidenceRefs,
		KnowledgeIDs: req.KnowledgeIDs, ChangeSummary: req.ChangeSummary,
		ObservedProblem: req.ObservedProblem, ProposedChange: req.ProposedChange, ExpectedEffect: req.ExpectedEffect,
	}
}

// parse decodes the manifest, falling back to legacy inference from SKILL.md
// when no skill.yaml is provided (docs/living-skills.md §40).
func (req skillRequest) parse() (skills.Manifest, []skills.Issue) {
	manifest, err := skills.ParseManifest(req.ManifestYAML)
	if err != nil {
		return manifest, []skills.Issue{{Field: "manifest_yaml", Message: err.Error()}}
	}
	if manifest.ID == "" && manifest.Name == "" {
		manifest = skills.InferFromMarkdown(req.Markdown)
	}
	if manifest.ID == "" {
		manifest.ID = slugify(req.Name)
	}
	if manifest.Name == "" {
		manifest.Name = req.Name
	}
	if manifest.Description == "" {
		manifest.Description = req.Description
	}
	if manifest.Version == "" {
		manifest.Version = "1.0.0"
	}
	return manifest, manifest.Validate()
}

func (req skillRequest) toSkill(skillID string) (workspace.Skill, error) {
	manifest, issues := req.parse()
	if len(issues) > 0 {
		messages := make([]string, 0, len(issues))
		for _, issue := range issues {
			messages = append(messages, issue.Field+": "+issue.Message)
		}
		return workspace.Skill{}, errors.New("invalid skill manifest: " + strings.Join(messages, "; "))
	}
	id := req.ID
	if skillID != "" {
		id = skillID
	}
	name := req.Name
	if name == "" {
		name = manifest.Name
	}
	version := req.Version
	if version == "" {
		version = manifest.Version
	}
	return workspace.Skill{
		ID: id, Name: name, Description: req.Description,
		Version: version, Markdown: req.Markdown, Manifest: skills.MarshalJSONForStorage(manifest),
		OrgUnitID: req.OrgUnitID,
	}, nil
}

// teamRequest is the create/update payload for a team. The manifest arrives as
// structured JSON (protocol + slots + defaults) and is validated against the
// spec vocabulary before storage; team.yaml never appears in the API surface.
type teamRequest struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Version     string          `json:"version"`
	Manifest    json.RawMessage `json:"manifest"`
	OrgUnitID   string          `json:"org_unit_id"` // only set on create; updates keep the stored binding
	Draft       bool            `json:"draft"`
}

func (req teamRequest) toTeam(teamID string) (workspace.Team, workspace.TeamProvenance, error) {
	if strings.TrimSpace(req.Name) == "" {
		return workspace.Team{}, workspace.TeamProvenance{}, errors.New("name is required")
	}
	if err := workspace.ValidateTeamManifest(req.Manifest); err != nil {
		return workspace.Team{}, workspace.TeamProvenance{}, err
	}
	id := req.ID
	if teamID != "" {
		id = teamID
	}
	if id == "" {
		id = slugify(req.Name)
	}
	version := req.Version
	if version == "" {
		version = "1.0.0"
	}
	return workspace.Team{
		ID: id, Name: req.Name, Description: req.Description,
		Version: version, Manifest: req.Manifest, OrgUnitID: req.OrgUnitID,
	}, workspace.TeamProvenance{Origin: workspace.TeamOriginInitial}, nil
}

// teamVersionRequest proposes a draft version (docs/agent-teams.md §12):
// evolution proposals carry the observed problem, the proposed change and the
// expected effect so the version chain stays explainable.
type teamVersionRequest struct {
	Version  string          `json:"version"`
	Manifest json.RawMessage `json:"manifest"`
	Origin   string          `json:"origin"`
	// Evolution proposal anatomy.
	SourceRuns      []string `json:"source_runs"`
	ChangeSummary   string   `json:"change_summary"`
	ObservedProblem string   `json:"observed_problem"`
	ProposedChange  string   `json:"proposed_change"`
	ExpectedEffect  string   `json:"expected_effect"`
}

func (req teamVersionRequest) provenance() workspace.TeamProvenance {
	origin := req.Origin
	if origin != workspace.TeamOriginAgentProposal && origin != workspace.TeamOriginHumanEdit && origin != workspace.TeamOriginInitial {
		origin = workspace.TeamOriginAgentProposal
	}
	return workspace.TeamProvenance{
		Origin: origin, SourceRuns: req.SourceRuns, ChangeSummary: req.ChangeSummary,
		ObservedProblem: req.ObservedProblem, ProposedChange: req.ProposedChange, ExpectedEffect: req.ExpectedEffect,
	}
}

// skillMemory returns knowledge linked to a skill: knowledge.proposed events
// carrying data.skill_id, enriched with current state from the knowledge
// projection. Skills are workspace-global, so events are scanned without a
// project filter and states are fetched for every project the skill ran in.
func skillMemory(ctx context.Context, observationURL, apiToken, skillID string) ([]map[string]any, error) {
	query := func(path string) ([]byte, error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, observationURL+path, nil)
		if err != nil {
			return nil, err
		}
		if apiToken != "" {
			request.Header.Set("Authorization", "Bearer "+apiToken)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return nil, err
		}
		defer response.Body.Close()
		body, err := io.ReadAll(io.LimitReader(response.Body, 8<<20))
		if err != nil {
			return nil, err
		}
		if response.StatusCode != 200 {
			return nil, fmt.Errorf("journal %s: %s", path, strings.TrimSpace(string(body)))
		}
		return body, nil
	}
	// Current states from the knowledge projection, per project the matched
	// events belong to (the endpoint requires a project).
	states := map[string]string{}
	fetchStates := func(project string) {
		if project == "" {
			return
		}
		body, err := query("/v1/observations/knowledge?project=" + url.QueryEscape(project))
		if err != nil {
			return
		}
		var projection struct {
			Knowledge []struct {
				ID    string `json:"id"`
				State string `json:"state"`
			} `json:"knowledge"`
		}
		if json.Unmarshal(body, &projection) == nil {
			for _, item := range projection.Knowledge {
				states[item.ID] = item.State
			}
		}
	}
	stateProjects := map[string]bool{}
	var result []map[string]any
	cursor := ""
	for {
		path := "/v1/observations/events?type=knowledge.proposed&limit=500"
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		body, err := query(path)
		if err != nil {
			return nil, err
		}
		var page struct {
			Events []struct {
				EventID    string `json:"event_id"`
				OccurredAt string `json:"occurred_at"`
				Context    struct {
					Run     string `json:"run"`
					Project string `json:"project"`
				} `json:"context"`
				Data map[string]any `json:"data"`
			} `json:"events"`
			NextCursor string `json:"next_cursor"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, err
		}
		for _, event := range page.Events {
			if id, _ := event.Data["skill_id"].(string); id != skillID {
				continue
			}
			if !stateProjects[event.Context.Project] {
				stateProjects[event.Context.Project] = true
				fetchStates(event.Context.Project)
			}
			knowledgeID, _ := event.Data["knowledge_id"].(string)
			item := map[string]any{
				"knowledge_id": knowledgeID,
				"proposition":  event.Data["proposition"],
				"capability":   event.Data["capability"],
				"run_id":       event.Context.Run,
				"project":      event.Context.Project,
				"event_id":     event.EventID,
				"occurred_at":  event.OccurredAt,
			}
			if state, ok := states[knowledgeID]; ok {
				item["state"] = state
			} else {
				item["state"] = "proposed"
			}
			result = append(result, item)
		}
		if page.NextCursor == "" || len(result) >= 500 {
			break
		}
		cursor = page.NextCursor
	}
	return result, nil
}

// actorFromRequest resolves the applying user for skill lifecycle events;
// anonymous when the auth gate is disabled.
func actorFromRequest(r *http.Request) observation.Actor {
	if principal, ok := controlplane.FromContext(r.Context()); ok {
		return observation.Actor{ID: principal.Subject, Type: "human"}
	}
	return observation.Actor{ID: "anonymous", Type: "human"}
}

// overviewVisibleProjects resolves which projects the caller may see in the
// cost projects overview, with their org units — the same resolution as
// GET /v1/workspace/projects: admins, service tokens and org-unassigned users
// (nil org chain) get every project, an org-scoped user gets their visible
// list. A resolution failure must surface as a 500 upstream: an empty map is
// never allowed to degrade into "show everything" for a user who sees
// nothing.
func overviewVisibleProjects(r *http.Request, ws *workspace.Store) (map[string][]string, error) {
	var userID string
	var isAdmin bool
	units := candidateVisibleUnits(r)
	if principal, ok := controlplane.FromContext(r.Context()); ok {
		isAdmin = principal.Role >= controlplane.RoleAdmin
		// Try to find user by token to get their ID
		token, _ := controlplane.BearerToken(r)
		if token != "" {
			if user, err := ws.GetUserByToken(r.Context(), token); err == nil {
				userID = user.ID
			}
		}
	}
	projects, err := ws.ListProjectsForUser(r.Context(), userID, isAdmin, units)
	if err != nil {
		return nil, err
	}
	visible := make(map[string][]string, len(projects))
	for _, p := range projects {
		visible[p.ID] = p.OrgUnitIDs
	}
	return visible, nil
}

// TokenDoneEvent is the terminal frame of the ephemeral token stream.
var TokenDoneEvent = agent.TokenEvent{Type: "done"}

// emitSkillLifecycleEvent records skill.proposed / skill.applied in the
// journal so the evolution chain is observable (docs/knowledge-evolution.md
// §12). Best-effort: a journal outage must not fail the workspace write —
// the version rows remain the source of truth.
func emitSkillLifecycleEvent(ctx context.Context, observationURL, token, eventType, skillID, skillName string, version workspace.SkillVersion, actor observation.Actor) {
	if observationURL == "" {
		return
	}
	digest := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%d", eventType, skillID, version.Version, time.Now().UnixNano())))
	event := observation.Event{
		Schema:     observation.Schema,
		EventID:    fmt.Sprintf("skill/%s/%s", eventType, hex.EncodeToString(digest[:10])),
		OccurredAt: time.Now().UTC(),
		Source:     observation.Source{ID: "workspace", Integration: "agent-kernel", Version: "1"},
		Context: observation.Context{
			Run:   firstNonEmpty(version.SourceRuns...),
			Actor: actor,
		},
		Type: eventType,
		Data: map[string]any{
			"skill_id":       skillID,
			"skill_name":     skillName,
			"version":        version.Version,
			"origin":         version.Origin,
			"change_summary": version.ChangeSummary,
			"source_runs":    version.SourceRuns,
		},
	}
	if err := event.Validate(); err != nil {
		return
	}
	payload, err := json.Marshal(map[string]any{"events": []observation.Event{event}})
	if err != nil {
		return
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, observationURL+"/v1/observations/events", bytes.NewReader(payload))
	if err != nil {
		return
	}
	request.Header.Set("Content-Type", "application/json")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
}

// emitAgentDefinitionEvent records agent.definition.proposed/applied/rejected
// in the journal so proposal decisions stay observable (docs/plan-evaluable-agent.md
// §2.2 stage 10). Best-effort: the proposal row remains the source of truth.
func emitAgentDefinitionEvent(ctx context.Context, observationURL, token, eventType string, a workspace.Agent, proposal workspace.AgentProposal, actor observation.Actor, extra map[string]any) {
	if observationURL == "" {
		return
	}
	digest := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%d\x00%d", eventType, a.ID, proposal.ID, time.Now().UnixNano())))
	data := map[string]any{
		"agent_id":     a.ID,
		"agent_name":   a.Name,
		"proposal_id":  proposal.ID,
		"base_version": proposal.BaseVersion,
		"problem":      proposal.Problem,
		"change":       proposal.Change,
		"effect":       proposal.Effect,
		"evidence":     proposal.Evidence,
		"author":       proposal.Author,
	}
	for key, value := range extra {
		data[key] = value
	}
	// The first run-scoped evidence ref becomes the event's run context.
	runRef := ""
	for _, ref := range proposal.Evidence {
		if id, ok := strings.CutPrefix(ref, "run:"); ok {
			runRef = id
			break
		}
	}
	event := observation.Event{
		Schema:     observation.Schema,
		EventID:    fmt.Sprintf("agent-definition/%s/%s", eventType, hex.EncodeToString(digest[:10])),
		OccurredAt: time.Now().UTC(),
		Source:     observation.Source{ID: "workspace", Integration: "agent-kernel", Version: "1"},
		Context: observation.Context{
			Run:   runRef,
			Actor: actor,
		},
		Type: eventType,
		Data: data,
	}
	if err := event.Validate(); err != nil {
		return
	}
	payload, err := json.Marshal(map[string]any{"events": []observation.Event{event}})
	if err != nil {
		return
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, observationURL+"/v1/observations/events", bytes.NewReader(payload))
	if err != nil {
		return
	}
	request.Header.Set("Content-Type", "application/json")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
}

// hitlOutbox is the durable-outbox surface the verdict emission needs;
// *outbox.Outbox satisfies it and tests provide fakes.
type hitlOutbox interface {
	Enqueue(context.Context, observation.Event) error
}

// emitHitlVerdict records hitl.verdict.recorded (specs/quality-loop.md §9)
// on every terminal human_request transition that carries a verdict.
// Best-effort: the human_request row stays the source of truth. Event ids
// include UnixNano (§8 idempotency note), so journal duplicates are impossible.
func emitHitlVerdict(ctx context.Context, events hitlOutbox, req workspace.HumanRequest) {
	verdictType := workspace.Verdict(req)
	if verdictType == "" || events == nil {
		return
	}
	item := observation.Event{
		Schema:     observation.Schema,
		EventID:    fmt.Sprintf("hitl-verdict/%s/%d", req.ID, time.Now().UnixNano()),
		OccurredAt: time.Now().UTC(),
		Source:     observation.Source{ID: "workspace", Integration: "agent-kernel", Version: "1"},
		Context: observation.Context{
			Project: req.ProjectID, Run: req.RunID,
			Actor: observation.Actor{ID: req.AnsweredBy, Type: "human"},
		},
		Type: "hitl.verdict.recorded",
		Data: map[string]any{
			"run_id":        req.RunID,
			"agent_id":      req.AgentID,
			"agent_version": req.AgentVersion,
			"type":          verdictType,
			"source":        workspace.VerdictSourceHumanRequest,
			"answered_by":   req.AnsweredBy,
			// The response IS the decision — without it the trace row explains
			// that a decision happened but not what the human actually said.
			"response":   req.Response,
			"question":   req.Question,
			"request_id": req.ID,
		},
	}
	if err := events.Enqueue(ctx, item); err != nil {
		slog.Warn("emit hitl verdict", "operation", req.ID, "error", err)
	}
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func requiredEnv(name string) string {
	value := os.Getenv(name)
	if value == "" {
		panic(name + " is required")
	}
	return value
}

// cronMatches does a simple cron field check. Supports:
//
//	"* * * * *" — every minute
//	"0 9 * * 1-5" — weekdays at 9:00
//	"*/5 * * * *" — every 5 minutes
//
// Format: minute hour dayOfMonth month dayOfWeek (standard 5-field cron).
func cronMatches(expr string, t time.Time) bool {
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return false
	}
	checks := []struct {
		value  int
		ranges [2]int // min, max
	}{
		{t.Minute(), [2]int{0, 59}},
		{t.Hour(), [2]int{0, 23}},
		{t.Day(), [2]int{1, 31}},
		{int(t.Month()), [2]int{1, 12}},
		{int(t.Weekday()), [2]int{0, 6}},
	}
	for i, field := range fields {
		if field == "*" {
			continue
		}
		if strings.HasPrefix(field, "*/") {
			step, err := strconv.Atoi(strings.TrimPrefix(field, "*/"))
			if err != nil || step <= 0 {
				return false
			}
			if checks[i].value%step != 0 {
				return false
			}
			continue
		}
		if strings.Contains(field, "-") {
			parts := strings.SplitN(field, "-", 2)
			lo, err1 := strconv.Atoi(parts[0])
			hi, err2 := strconv.Atoi(parts[1])
			if err1 != nil || err2 != nil || checks[i].value < lo || checks[i].value > hi {
				return false
			}
			continue
		}
		if strings.Contains(field, ",") {
			match := false
			for _, part := range strings.Split(field, ",") {
				if v, err := strconv.Atoi(strings.TrimSpace(part)); err == nil && v == checks[i].value {
					match = true
					break
				}
			}
			if !match {
				return false
			}
			continue
		}
		v, err := strconv.Atoi(field)
		if err != nil || v != checks[i].value {
			return false
		}
	}
	return true
}

// translit maps Cyrillic runes to Latin so uploaded file names survive
// slugification (slugify itself only keeps [a-z0-9]).
func translit(s string) string {
	var b strings.Builder
	// translitMap only covers lowercase Cyrillic, so fold the input to
	// lowercase first; callers feed the result into slugify which is
	// case-insensitive anyway.
	for _, r := range strings.ToLower(s) {
		if lat, ok := translitMap[r]; ok {
			b.WriteString(lat)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

var translitMap = map[rune]string{
	'а': "a", 'б': "b", 'в': "v", 'г': "g", 'д': "d", 'е': "e", 'ё': "e",
	'ж': "zh", 'з': "z", 'и': "i", 'й': "y", 'к': "k", 'л': "l", 'м': "m",
	'н': "n", 'о': "o", 'п': "p", 'р': "r", 'с': "s", 'т': "t", 'у': "u",
	'ф': "f", 'х': "kh", 'ц': "ts", 'ч': "ch", 'ш': "sh", 'щ': "shch",
	'ъ': "", 'ы': "y", 'ь': "", 'э': "e", 'ю': "yu", 'я': "ya",
}

// derefString unwraps an optional request field (nil → "").
func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(*p)
}

func slugify(name string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && (r == ' ' || r == '-' || r == '_') {
			b.WriteByte('-')
			prevDash = true
		}
	}
	// Trim both ends: a title opening with an emoji or quote used to leave a
	// leading dash ("-12-cpu-2026…" run ids).
	result := strings.Trim(b.String(), "-")
	if result == "" {
		return "untitled"
	}
	return result
}

func shortID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return fmt.Sprintf("%x", b)
}

func generateToken() string {
	b := make([]byte, 32)
	rand.Read(b)
	return hex.EncodeToString(b)
}
