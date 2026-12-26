// Package sandbox runs model-authored commands in a constrained Docker
// container. The caller supplies one workspace path below an administrator-
// configured root; the host is never mounted wholesale.
package sandbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	maxCommandArgs = 128
	// maxArgBytes keeps any single argv element within exec() limits while
	// leaving room for substantial inline scripts (sed/awk programs, small
	// heredocs). File payloads belong to the native write_file tool, which has
	// no shell argument cap.
	maxArgBytes    = 32 << 10
	maxTotalArgs   = 128 << 10
	maxOutputBytes = 64 << 10
	// defaultTimeout covers the calls where the model did not pass
	// timeout_sec: 60s killed legitimate builds and e2e suites mid-run («
	// sandbox command exceeded 60 second timeout»), while the ceiling stays
	// the real limit for anything longer.
	defaultTimeout = 300
)

// maxTimeoutSeconds caps one sandbox command. 15 minutes: e2e suites and
// builds legitimately run long (the model passes timeout_sec per call).
// Overridable per deployment; the run_tool activity timeout must stay above
// it (see kernel/agent.ToolActivityTimeout).
var maxTimeoutSeconds = func() int {
	const fallback = 900
	raw := strings.TrimSpace(os.Getenv("KERNEL_TOOL_MAX_SECONDS"))
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < defaultTimeout {
		return fallback
	}
	return value
}()

// CommandTimeout is the exported view of commandTimeout for callers outside
// the package — the FOREGROUND budget (the attach path uses the background
// variant for detached commands).
func CommandTimeout(requested int) int { return commandTimeout(requested, false) }

// CommandTimeoutBackground is the exported background-command budget: the
// detached ceiling applies (the workflow's activity window and the attach
// deadline both derive from it).
func CommandTimeoutBackground(requested int) int { return commandTimeout(requested, true) }

// DefaultTimeout is the exported default sandbox command cap (seconds) — the
// foreground-operation timeout when the model passes none.
const DefaultTimeout = defaultTimeout

// DefaultBackgroundTimeout is the detached-command default (docs/agent-
// async-operations.md): a background install/build the model started without
// an explicit timeout_sec gets the old foreground ceiling — 15 minutes is a
// sane detached default, while the background CEILING stretches to an hour.
const DefaultBackgroundTimeout = 900

func maxTimeout() int { return maxTimeoutSeconds }

// maxBackgroundTimeoutSeconds caps one DETACHED (background: true) sandbox
// command. One hour: detaching exists exactly for the long installs, builds
// and suites that outgrow the 15-minute foreground ceiling — keeping that
// ceiling for the detached path would make background: true pointless for
// the very workloads it was added for. Overridable per deployment
// (KERNEL_BG_TOOL_MAX_SECONDS); the floor is the foreground ceiling, and the
// run_tool activity window (timeout + 10 min head room) must stay above it.
var maxBackgroundTimeoutSeconds = func() int {
	const fallback = 3600
	raw := strings.TrimSpace(os.Getenv("KERNEL_BG_TOOL_MAX_SECONDS"))
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < maxTimeoutSeconds {
		return fallback
	}
	return value
}()

func maxBackgroundTimeout() int { return maxBackgroundTimeoutSeconds }

type Request struct {
	Workspace      string
	Command        []string
	TimeoutSeconds int
	// WorkingDir is the workspace-relative folder the command starts in
	// (the run's `@folder:` mention, docs/chat-mentions.md). Empty = the
	// workspace root, the pre-mention behavior. Validated to stay inside the
	// workspace — the working folder narrows where a run STARTS, never what
	// it can reach.
	WorkingDir string
	// Background marks a detached command (docs/agent-async-operations.md):
	// it gets the background default (900s) and the background ceiling (1h)
	// instead of the foreground 300s/15-minute budgets, and the wrapper runs
	// with the pid/code bookkeeping in the run scratch.
	Background bool
	ReadOnly   bool
	Network    string // "" (use Docker default), "none", "bridge"
	// Env carries injected environment variables (KEY=VALUE) for this command —
	// e.g. agent-granted secrets resolved at the execution boundary. They pass
	// through exec argv (no shell), but keys still get validated to keep docker
	// CLI argument parsing unambiguous.
	Env []string
	// Sandbox-profile fields (docs/sandbox-profiles.md §3.3): empty values
	// fall back to the runner's installation defaults, so requests without a
	// profile behave exactly as before the registry existed.
	Image       string // digest-pinned override of the runner image
	Memory      string // --memory override
	CPUs        string // --cpus override
	PIDs        int    // --pids-limit override
	ScratchSize string // /scratch tmpfs size override
	TmpSize     string // /tmp tmpfs size override
	// CacheEnv replaces the legacy Go cache env set with the profile's cache
	// pointers (KEY=VALUE against /cache). Empty keeps GOCACHE/GOMODCACHE.
	CacheEnv []string
	// ScratchKey makes /scratch run-scoped instead of per-command tmpfs: a
	// host directory (under the sandbox root) bind-mounted read-write, so
	// files survive between run_command calls of one run and are swept by age
	// afterwards. Sanitized by the caller; empty keeps the ephemeral tmpfs.
	ScratchKey string
	// DockerSocket mounts the host daemon socket into the sandbox
	// (Docker-out-of-Docker, docs/sandbox-profiles.md §5.3). Opt-in per
	// custom profile: the socket is host-root-equivalent, so only profiles an
	// operator explicitly flagged get it. Forbidden in RuntimeSysbox mode —
	// the inner engine owns /var/run/docker.sock exclusively (§4.3).
	DockerSocket bool
	// RuntimeMode selects the outer container's OCI runtime contour
	// (docs/sysbox-sandbox.md §2): ""/standard is the classic Docker
	// container, sysbox launches a system container with an inner Docker
	// Engine. Part of the container fingerprint — switching modes must retire
	// the reused container (§3.2, recreation on mode change).
	RuntimeMode RuntimeMode
	// Filesystem is the run's frozen filesystem policy (docs/filesystem-
	// policy.md §5.3): when it restricts anything, every command runs under
	// the landlock launcher with the compiled ruleset — one policy, one
	// semantics for the kernel gateway and the OS layer (§5.4). Nil/zero =
	// the pre-filesystem contour, wrapper-free.
	Filesystem *FilesystemPolicy
	// PolicyVersion fingerprints the snapshot — it rides into the launcher
	// env and the container fingerprint (a reused container must never serve
	// a different policy).
	PolicyVersion string
	// LauncherPath is the kernel-side path of the landlock launcher binary;
	// it is staged into the sandbox root and mounted read-only into every
	// container (host path == container path discipline, like the root).
	LauncherPath string
	// Labels tag the container for observability (docker --label): the health
	// endpoint lists running sandboxes with their run/agent/actor so the
	// dashboard can show who consumes the host. Keys are used verbatim.
	Labels map[string]string
	// OnOutput, when set, receives stdout/stderr chunks as the command runs —
	// the live console stream of the run_command special scenario
	// (docs/specs/trassirovka-vkladka-zapuski/v2-consolidated.md §6). The two
	// streams arrive separately, matching the runner's own split buffers.
	// Chunks are ephemeral: they never enter the journal, the database or
	// files (§11.1 — persistent storage of output is deferred). Nil keeps the
	// classic wait-for-completion behavior.
	OnOutput func(stream string, chunk []byte)
}

type Result struct {
	Output   string        `json:"output"`
	ExitCode int           `json:"exit_code"`
	Duration time.Duration `json:"duration"`
}

type Runner interface {
	SandboxRoot() string
	// DefaultImage is the runner's installation-default image (digest-pinned);
	// empty on a root-only runner whose runs bring their own profile image.
	DefaultImage() string
	ResolveWorkspace(path string) (string, error)
	Execute(context.Context, Request) (Result, error)
	// RunScratchDir maps a "<project>/<run>" scratch key onto the host
	// directory the runner mounts at /scratch (run-scoped scratch).
	RunScratchDir(key string) string
	// OperationState probes a background operation (docs/agent-async-operations.md):
	// running / finished (with exit code) / gone.
	OperationState(scratchKey, operationID string) (OperationState, error)
	// KillOperation terminates a background operation's process tree inside
	// the run container. Reports whether a live tree was found and signalled.
	KillOperation(scratchKey, operationID string) (bool, error)
}

type Docker struct {
	Root        string
	Image       string
	Binary      string
	Memory      string
	CPUs        string
	PIDs        int
	UID         int
	GID         int
	ScratchSize string
	TmpSize     string
	Network     string // "none" (default) or "bridge" for network access

	// networkMu guards networkChecked: the networks whose presence (and, for
	// the internal variant, --internal flag) ensureNetwork has already
	// verified in this process. Keyed by resolved network name; a failed run
	// forgets its entry so the next command re-verifies — a compose rebuild
	// can delete the network under a live kernel.
	networkMu      sync.Mutex
	networkChecked map[string]bool

	// runs is the registry of live keep-alive containers keyed by the run's
	// ScratchKey ("<project>/<run>"): the first command of a run pays one
	// `docker run -d`, every further command execs into the same container
	// instead of paying the full run+rm cycle again. runMu guards the map and
	// every entry's counters; createMu serializes container creation and
	// teardown (docker run -d costs hundreds of ms, and two concurrent
	// creators for one key must not race two containers into one slot).
	runMu    sync.Mutex
	runs     map[string]*runContainer
	createMu sync.Mutex
	// idleTTL is how long an unused run container survives before the reaper
	// stops it (KERNEL_SANDBOX_CONTAINER_IDLE). Zero disables the reaper —
	// the default for directly-constructed runners, so tests stay
	// deterministic; newDocker fills it from the environment.
	idleTTL    time.Duration
	reaperOnce sync.Once
}

// runContainer is one live keep-alive container of the run registry.
type runContainer struct {
	// key is the run identity the container serves (the ScratchKey); name is
	// the random docker name it was created with.
	key         string
	name        string
	fingerprint string
	// lastUsed dates the START of the most recent command: the reaper's idle
	// clock measures quiet time between commands, not their length.
	lastUsed time.Time
	// busy counts in-flight commands. evict marks an entry whose container
	// must die as soon as the last in-flight command releases it — an exec
	// is never killed from underneath by our own cleanup.
	busy  int
	evict bool
}

// keepAliveCommand holds a run container open between the commands of one
// run. Every supported base ships sleep and accepts "infinity" (the alpine
// profiles run busybox, the playwright profile GNU coreutils), so the flag
// tail needs no shell and no entrypoint override; with --init the sleeper
// sits under tini, so `docker rm --force` reaches it cleanly.
var keepAliveCommand = []string{"sleep", "infinity"}

func NewFromEnv() (*Docker, error) {
	image := strings.TrimSpace(os.Getenv("KERNEL_SANDBOX_IMAGE"))
	root := strings.TrimSpace(os.Getenv("KERNEL_SANDBOX_ROOT"))
	if image == "" {
		// A configured root without an image is legitimate and must still yield
		// a RUNNER: workspaces, the native file tools, uploads and scratch all
		// live under the root and never start a container. The old behavior
		// (nil runner) hid the whole sandbox surface from every agent the
		// moment the onboarding default image was skipped — including agents
		// whose own profile was built. run_command capability is now decided
		// per run (sandboxRunCapable): the assigned profile's image first, the
		// installation default second — the runner's own image may stay empty.
		if root == "" {
			return nil, nil
		}
		return newDockerWithoutImage(root)
	}
	if root == "" {
		return nil, errors.New("KERNEL_SANDBOX_IMAGE requires KERNEL_SANDBOX_ROOT")
	}
	if err := validateByteSize(strings.TrimSpace(os.Getenv("KERNEL_SANDBOX_SCRATCH_SIZE"))); err != nil {
		return nil, err
	}
	if err := validateByteSize(strings.TrimSpace(os.Getenv("KERNEL_SANDBOX_SCRATCH_SIZE"))); err != nil {
		return nil, err
	}
	// The root is created when missing: an operator pinning the path in env
	// states *where* the sandbox lives, not that they pre-created it. MkdirAll
	// is idempotent, and a typo still fails loudly one line below.
	return newDocker(image, root, true)
}

// New builds a runner from an explicit image and root (first-run onboarding
// bootstraps the image reference from workspace_setting.sandbox_image and the
// default root). Unlike the env path it creates the root directory: the
// default ./.sandbox is only correct if the kernel can materialize it.
func New(image, root string) (*Docker, error) {
	return newDocker(image, root, true)
}

func newDocker(image, root string, createRoot bool) (*Docker, error) {
	// An empty image is legitimate: a root-only runner serves workspaces, the
	// file tools and scratch without any installation default — per-run
	// capability comes from the agent's own profile image.
	if image != "" {
		if err := validateImage(image); err != nil {
			return nil, err
		}
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve KERNEL_SANDBOX_ROOT: %w", err)
	}
	if createRoot {
		if err := os.MkdirAll(rootAbs, 0o777); err != nil {
			return nil, fmt.Errorf("create KERNEL_SANDBOX_ROOT: %w", err)
		}
	}
	resolved, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return nil, fmt.Errorf("resolve KERNEL_SANDBOX_ROOT: %w", err)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return nil, errors.New("KERNEL_SANDBOX_ROOT must be an existing directory")
	}
	runner := &Docker{Root: resolved, Image: image, Binary: env("KERNEL_DOCKER_BINARY", "docker"), Memory: env("KERNEL_SANDBOX_MEMORY", "1g"), CPUs: clampCPUs(env("KERNEL_SANDBOX_CPUS", "2"), runtime.NumCPU()), PIDs: pidsFromEnv("KERNEL_SANDBOX_PIDS", 512), UID: os.Getuid(), GID: os.Getgid(), ScratchSize: env("KERNEL_SANDBOX_SCRATCH_SIZE", "512m"), TmpSize: env("KERNEL_SANDBOX_TMP_SIZE", "256m"), idleTTL: containerIdleTTL()}
	// The reaper starts with the runner, not with the first command: a
	// kernel restart previously left whole deploy windows without a reaper.
	runner.StartReaper()
	return runner, nil
}

// newDockerWithoutImage builds a root-only runner: workspace resolution, the
// native file tools, scratch dirs and the reaper all work, but there is no
// installation-default image — run_command executes only runs that carry their
// own built profile image (Execute fails closed for everything else with an
// explicit error naming both fixes).
func newDockerWithoutImage(root string) (*Docker, error) {
	return newDocker("", root, true)
}

// cleanWorkingDir normalizes a requested working folder to a workspace-
// relative path, or "" when the request names none (or names something that
// would escape the workspace — the folder narrows where a command STARTS, it
// must never widen what a run can reach).
func cleanWorkingDir(dir string) string {
	dir = strings.TrimSpace(dir)
	dir = strings.TrimPrefix(dir, "/workspace")
	dir = strings.TrimPrefix(dir, "/")
	if dir == "" {
		return ""
	}
	clean := filepath.Clean(dir)
	if clean == "." || clean == ".." || strings.Contains(clean, "..") || strings.HasPrefix(clean, "~") {
		return ""
	}
	return filepath.ToSlash(clean)
}

// commandTimeout resolves the effective per-command budget: the request's
// value, the default when the model passed none (300s foreground / 900s
// detached), capped at the ceiling — the foreground 15-minute cap for regular
// commands, the one-hour background cap for detached ones.
func commandTimeout(requested int, background bool) int {
	timeout := requested
	if timeout <= 0 {
		timeout = defaultTimeout
		if background {
			timeout = DefaultBackgroundTimeout
		}
	}
	ceiling := maxTimeout()
	if background {
		ceiling = maxBackgroundTimeout()
	}
	if timeout > ceiling {
		timeout = ceiling
	}
	return timeout
}

// CommandTimeoutError reports the wall-clock kill of a sandbox command. The
// typed error lets the background attach path tell "the budget ran out"
// (definitive for this attempt — never retried) from transport failures
// (attachable — the retry re-attaches instead of re-running).
type CommandTimeoutError struct {
	Timeout int
}

func (e *CommandTimeoutError) Error() string {
	return fmt.Sprintf("sandbox command exceeded %d second timeout", e.Timeout)
}

// defaultContainerIdle keeps an unused run container alive for a quarter
// hour: runs idle between turns (model calls, human input) for minutes, so
// anything shorter would tear down containers the next turn still needs.
const defaultContainerIdle = 15 * time.Minute

// containerIdleTTL parses KERNEL_SANDBOX_CONTAINER_IDLE: plain minutes
// ("15") or a duration ("90s", "2m"). Zero disables the idle reaper
// entirely; junk falls back to the default rather than silently disabling
// the cleanup an operator asked for.
func containerIdleTTL() time.Duration {
	raw := strings.TrimSpace(os.Getenv("KERNEL_SANDBOX_CONTAINER_IDLE"))
	if raw == "" {
		return defaultContainerIdle
	}
	if minutes, err := strconv.Atoi(raw); err == nil {
		if minutes < 0 {
			return defaultContainerIdle
		}
		return time.Duration(minutes) * time.Minute
	}
	if duration, err := time.ParseDuration(raw); err == nil && duration >= 0 {
		return duration
	}
	return defaultContainerIdle
}

// pidsFromEnv parses the --pids-limit override; a missing, malformed or
// non-positive value keeps the default. 512 processes fit real development
// work (a full `go test ./...` fans out compilers and test binaries by the
// dozen); the old hardcoded 128 killed exactly that.
func pidsFromEnv(name string, fallback int) int {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	pids, err := strconv.Atoi(value)
	if err != nil || pids <= 0 {
		return fallback
	}
	return pids
}

// clampCPUs keeps the --cpus quota inside what the docker daemon accepts.
// The daemon rejects any quota above the CPUs it can see ("range of CPUs is
// from 0.01 to N.00"), so a default or configured "2" on a 1-CPU host bricks
// every run_command with a docker error. Values that do not parse stay
// untouched — docker must surface that misconfiguration, not us.
func clampCPUs(requested string, available int) string {
	quota, err := strconv.ParseFloat(strings.TrimSpace(requested), 64)
	if err != nil || quota <= 0 || quota <= float64(available) {
		return requested
	}
	return strconv.FormatFloat(float64(available), 'f', -1, 64)
}

func validateImage(image string) error {
	marker := strings.LastIndex(image, "@sha256:")
	if marker <= 0 || len(image)-marker-len("@sha256:") != 64 {
		return errors.New("KERNEL_SANDBOX_IMAGE must be pinned by a sha256 digest")
	}
	for _, char := range image[marker+len("@sha256:"):] {
		if !strings.ContainsRune("0123456789abcdefABCDEF", char) {
			return errors.New("KERNEL_SANDBOX_IMAGE has an invalid sha256 digest")
		}
	}
	return nil
}

// validateByteSize accepts docker tmpfs size values (plain bytes or a k/m/g
// unit) so misconfiguration fails at startup instead of mid-run.
func validateByteSize(value string) error {
	if value == "" {
		return nil
	}
	if value == "0" {
		return errors.New("scratch size must be positive")
	}
	digits := strings.TrimRight(value, "bBkKmMgG")
	if digits == "" || strings.Trim(digits, "0123456789") != "" {
		return fmt.Errorf("size %q must be bytes or a number with a k/m/g unit, e.g. 512m", value)
	}
	return nil
}

// SandboxRoot returns the configured sandbox root directory.
func (d *Docker) SandboxRoot() string {
	if d == nil {
		return ""
	}
	return d.Root
}

// DefaultImage is the runner's installation-default image (digest-pinned).
// Empty on a root-only runner (onboarding skipped, no KERNEL_SANDBOX_IMAGE):
// runs execute only with their own built profile image.
func (d *Docker) DefaultImage() string {
	if d == nil {
		return ""
	}
	return d.Image
}

func (d *Docker) ResolveWorkspace(path string) (string, error) {
	if d == nil {
		return "", errors.New("sandbox is not configured")
	}
	if !filepath.IsAbs(path) {
		return "", errors.New("workspace path must be absolute")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("resolve workspace: %w", err)
	}
	root, err := filepath.EvalSymlinks(d.Root)
	if err != nil {
		return "", fmt.Errorf("resolve sandbox root: %w", err)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", errors.New("workspace must be an existing directory")
	}
	if strings.ContainsAny(resolved, ":,") {
		return "", errors.New("workspace path cannot contain ':' or ','")
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("workspace must be within KERNEL_SANDBOX_ROOT")
	}
	return resolved, nil
}

func (d *Docker) Execute(parent context.Context, request Request) (result Result, runErr error) {
	if d == nil {
		return Result{}, errors.New("sandbox is not configured")
	}
	// Fail closed on the image before any container work: the runner may be
	// root-only (no installation default — onboarding was skipped), in which
	// case only a run carrying its own built profile image may execute. The
	// old code path reached docker run with an EMPTY image argument.
	if firstNonEmpty(request.Image, d.Image) == "" {
		return Result{}, errors.New("no sandbox image for this run: build the agent's sandbox profile in Settings → Sandbox profiles, or build the default sandbox image (onboarding / Settings → Sandbox), or set KERNEL_SANDBOX_IMAGE")
	}
	// Fail-closed runtime contour checks (docs/sysbox-sandbox.md §4): an
	// unknown mode is a refusal, never a silent downgrade; the host docker
	// socket is forbidden where the sandbox owns its socket exclusively (§4.3);
	// and a sysbox run is refused outright when the host cannot serve the
	// sysbox-runc runtime — automatic fallback to standard is forbidden (§4.1),
	// the agent must never get a different capability or isolation level than
	// the one that was requested.
	mode, err := ParseRuntimeMode(string(request.RuntimeMode))
	if err != nil {
		return Result{}, err
	}
	if mode == RuntimeSysbox && request.DockerSocket {
		return Result{}, ErrHostSocketForbidden
	}
	if mode == RuntimeSysbox {
		if err := d.RuntimeReady(parent, mode); err != nil {
			return Result{}, err
		}
	}
	if err := validateCommand(request.Command); err != nil {
		return Result{}, err
	}
	if err := validateEnv(request.Env); err != nil {
		return Result{}, err
	}
	// A profile image must obey the same digest rule as the runner image
	// (docs/sandbox-security-matrix.md): a mutable tag could drift under the
	// sandbox between two commands of one run.
	if request.Image != "" {
		if err := validateImage(request.Image); err != nil {
			return Result{}, fmt.Errorf("sandbox profile image: %w", err)
		}
	}
	if err := validateEnv(request.CacheEnv); err != nil {
		return Result{}, fmt.Errorf("sandbox cache env: %w", err)
	}
	for _, size := range []struct{ field, value string }{
		{"memory", request.Memory}, {"cpus", request.CPUs}, {"scratch_size", request.ScratchSize}, {"tmp_size", request.TmpSize},
	} {
		if err := validateByteSize(size.value); err != nil {
			return Result{}, fmt.Errorf("sandbox profile %s: %w", size.field, err)
		}
	}
	workspace, err := d.ResolveWorkspace(request.Workspace)
	if err != nil {
		return Result{}, err
	}
	// Resolved up front so a broken socket request fails the command with a
	// clear message instead of a baffling docker-run mount error.
	var socketArgs []string
	if request.DockerSocket {
		info, statErr := os.Stat(dockerSocketPath)
		if statErr != nil {
			return Result{}, fmt.Errorf("docker socket mount requested but %s is not accessible: %w", dockerSocketPath, statErr)
		}
		socketArgs, err = socketMountArgs(dockerSocketPath, info)
		if err != nil {
			return Result{}, err
		}
	}
	if request.landlock() {
		// Stage before any container work: a configured policy with an
		// unstageable launcher must refuse the command outright (§5.3.6).
		if _, err := d.stageLauncher(request); err != nil {
			return Result{}, err
		}
	}
	network := d.effectiveNetwork(request)
	timeout := commandTimeout(request.TimeoutSeconds, request.Background)
	if request.ScratchKey == "" {
		// No stable run identity to reuse a container against (direct runner
		// callers, unit-test harnesses): the one-shot lifecycle stays.
		return d.executeOneShot(parent, request, workspace, socketArgs, network, timeout)
	}
	return d.executeReused(parent, request, workspace, socketArgs, timeout)
}

// executeOneShot is the classic per-command lifecycle: one `docker run` with
// the full flag set, the command as the container's payload, `docker rm
// --force` right after. 0.4-1.3s of daemon overhead per command; kept for
// requests without a ScratchKey.
func (d *Docker) executeOneShot(parent context.Context, request Request, workspace string, socketArgs []string, network string, timeout int) (result Result, runErr error) {
	ctx, cancel := context.WithTimeout(parent, time.Duration(timeout)*time.Second)
	defer cancel()
	name, err := containerName()
	if err != nil {
		return Result{}, err
	}
	args := d.arguments(workspace, request, name, socketArgs)
	if request.RuntimeMode == RuntimeSysbox {
		// Pre-create the inner-engine storage the flags above bind-mount: docker
		// would create the sources root-owned otherwise (same discipline as the
		// scratch dir in createRunContainer).
		graph, containerd := d.sysboxEngineDirs(request, name)
		for _, dir := range []string{graph, containerd} {
			if err := os.MkdirAll(dir, 0o777); err != nil {
				return Result{}, fmt.Errorf("sysbox engine directory: %w", err)
			}
		}
	}
	if err := d.ensureNetwork(network); err != nil {
		return Result{}, err
	}
	defer func() {
		if cleanupErr := d.removeContainer(name); cleanupErr != nil {
			runErr = errors.Join(runErr, cleanupErr)
		}
		if request.RuntimeMode == RuntimeSysbox {
			// §5.2: the one-shot inner-engine tree is throwaway — its volumes,
			// images and build cache die with the run, never linger on the host.
			_ = os.RemoveAll(d.sysboxEngineBase(request, name))
		}
	}()
	started := time.Now()
	var stdout, stderr limitedBuffer
	stdout.onChunk, stderr.onChunk = request.OnOutput, request.OnOutput
	stdout.stream, stderr.stream = "stdout", "stderr"
	cmd := exec.CommandContext(ctx, d.Binary, args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	if err != nil {
		// The failed run may be the network's fault (deleted under a live
		// kernel) — drop the memoized state so the next command re-verifies.
		d.forgetNetwork(network)
	}
	result = Result{Duration: time.Since(started)}
	if cmd.ProcessState != nil {
		result.ExitCode = cmd.ProcessState.ExitCode()
	}
	result.Output = commandOutput(&stdout, &stderr)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return result, &CommandTimeoutError{Timeout: timeout}
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return result, nil
		}
		return result, fmt.Errorf("start sandbox: %w", err)
	}
	return result, nil
}

// createFailure carries a refused container creation as the failed-command
// result the one-shot path produced for the same daemon error (a missing
// image surfaced as exit 125 plus the daemon text, not an Execute error).
type createFailure struct{ result Result }

func (e *createFailure) Error() string { return strings.TrimSpace(e.result.Output) }

// executeReused runs one command of a run against the run's keep-alive
// container: the first command of the run pays one `docker run -d`, every
// further command is a `docker exec` into it — the per-command overhead
// drops from a full container create/remove cycle to one exec call. Timeouts
// and confirmed daemon deaths evict the container; the next command
// recreates it.
func (d *Docker) executeReused(parent context.Context, request Request, workspace string, socketArgs []string, timeout int) (Result, error) {
	ctx, cancel := context.WithTimeout(parent, time.Duration(timeout)*time.Second)
	defer cancel()
	d.startReaper()
	for attempt := 0; ; attempt++ {
		rc, err := d.acquireRunContainer(ctx, request, workspace, socketArgs, timeout)
		if err != nil {
			var cf *createFailure
			if errors.As(err, &cf) {
				return cf.result, nil
			}
			return Result{}, err
		}
		result, execErr := d.execCommand(ctx, rc, request)
		d.releaseRunContainer(rc)
		if execErr == nil {
			return result, nil
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			// A timed-out exec has no kill switch of its own — docker exec
			// cannot address the process it started. Stop the whole container
			// (rm --force = stop + remove, nothing lingers) and evict it: the
			// next command of the run starts clean.
			d.evictRunContainer(rc)
			return result, &CommandTimeoutError{Timeout: timeout}
		}
		var exitErr *exec.ExitError
		if !errors.As(execErr, &exitErr) {
			return result, fmt.Errorf("exec sandbox command: %w", execErr)
		}
		// The docker CLI ran and exited non-zero. Daemon refusals print their
		// phrasing into our stderr capture; a dead container gets exactly one
		// recreate-and-retry. The confirm step keeps a command that merely
		// printed the phrase (grep -r "is not running" over logs) from being
		// rerun against a healthy container.
		if attempt == 0 && deadContainerOutput(result.Output) && d.containerDead(rc) {
			d.evictRunContainer(rc)
			continue
		}
		// Plain command failure — or the retry failed again: non-zero exit is
		// a result, not an error, the same contract the one-shot path has.
		return result, nil
	}
}

// execCommand runs one command in the run container via `docker exec`. The
// raw CLI error is returned for the caller to classify: a non-zero exit is a
// command result, anything else is infrastructure.
func (d *Docker) execCommand(ctx context.Context, rc *runContainer, request Request) (Result, error) {
	started := time.Now()
	var stdout, stderr limitedBuffer
	stdout.onChunk, stderr.onChunk = request.OnOutput, request.OnOutput
	stdout.stream, stderr.stream = "stdout", "stderr"
	cmd := exec.CommandContext(ctx, d.Binary, d.execArgs(rc, request)...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	result := Result{Duration: time.Since(started)}
	if cmd.ProcessState != nil {
		result.ExitCode = cmd.ProcessState.ExitCode()
	}
	result.Output = commandOutput(&stdout, &stderr)
	return result, err
}

// deadContainerOutput recognizes the daemon refusal texts `docker exec`
// prints when the target container is gone, stopped or paused. It is a hint,
// never the verdict — the containerDead inspect decides.
func deadContainerOutput(output string) bool {
	lower := strings.ToLower(output)
	return strings.Contains(lower, "is not running") ||
		strings.Contains(lower, "no such container") ||
		strings.Contains(lower, "is paused") ||
		strings.Contains(lower, "cannot exec in a stopped container")
}

// containerDead asks the daemon whether the container still exists and runs.
// Only dead-container-looking exec failures pay this one inspect, so the
// recovery path never reruns a command whose output merely contained the
// phrase.
func (d *Docker) containerDead(rc *runContainer) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, d.Binary, "inspect", "-f", "{{.State.Running}}", rc.name).CombinedOutput()
	if err != nil {
		// No such container — or a daemon that cannot answer. Either way the
		// recreate below is the recovery path.
		return true
	}
	return strings.TrimSpace(string(out)) != "true"
}

// acquireRunContainer returns the run's live container with one busy mark
// taken. The happy path is a registry hit under runMu; only a miss (first
// command of the run, or the container was evicted) pays the serialized
// creation. A live entry with a different fingerprint — the run switched
// profile or read-only mode mid-way — is retired, never silently reused for
// execs it was not created for.
func (d *Docker) acquireRunContainer(ctx context.Context, request Request, workspace string, socketArgs []string, timeout int) (*runContainer, error) {
	fingerprint := d.containerFingerprint(workspace, request)
	if rc := d.lookupRun(request.ScratchKey, fingerprint); rc != nil {
		return rc, nil
	}
	d.createMu.Lock()
	defer d.createMu.Unlock()
	if rc := d.lookupRun(request.ScratchKey, fingerprint); rc != nil {
		return rc, nil
	}
	// A registry miss may mean a kernel restart, not a dead container:
	// recover the mapping from the container's durable labels before
	// retiring anything. The recovered entry goes through the same
	// fingerprint discipline — a profile switch retires it below.
	if d.recoverRun(request.ScratchKey) != nil {
		if rc := d.lookupRun(request.ScratchKey, fingerprint); rc != nil {
			return rc, nil
		}
	}
	d.TeardownRun(request.ScratchKey)
	return d.createRunContainer(ctx, request, workspace, socketArgs, timeout)
}

// lookupRun returns the run's registered container when its fingerprint
// matches, marking it busy and dating the start of this command.
func (d *Docker) lookupRun(key, fingerprint string) *runContainer {
	d.runMu.Lock()
	defer d.runMu.Unlock()
	rc := d.runs[key]
	if rc == nil || rc.fingerprint != fingerprint {
		return nil
	}
	rc.busy++
	rc.lastUsed = time.Now()
	return rc
}

// createRunContainer materializes the run's keep-alive container with the
// full isolation contour of a one-shot run and registers it busy (the
// calling command owns one count).
func (d *Docker) createRunContainer(ctx context.Context, request Request, workspace string, socketArgs []string, timeout int) (*runContainer, error) {
	// Run-scoped /scratch: the host directory must exist before the bind
	// mount (docker would create it root-owned otherwise, and the sandbox
	// user could not write into it).
	if err := os.MkdirAll(d.runScratchDir(request.ScratchKey), 0o777); err != nil {
		return nil, fmt.Errorf("run scratch directory: %w", err)
	}
	network := d.effectiveNetwork(request)
	if err := d.ensureNetwork(network); err != nil {
		return nil, err
	}
	name, err := containerName()
	if err != nil {
		return nil, err
	}
	if request.RuntimeMode == RuntimeSysbox {
		// The bind-mounted inner-engine storage must pre-exist — same discipline
		// as the scratch dir above (§5.2).
		graph, containerd := d.sysboxEngineDirs(request, name)
		for _, dir := range []string{graph, containerd} {
			if err := os.MkdirAll(dir, 0o777); err != nil {
				return nil, fmt.Errorf("sysbox engine directory: %w", err)
			}
		}
	}
	var output limitedBuffer
	cmd := exec.CommandContext(ctx, d.Binary, d.keepAliveArgs(workspace, request, name, socketArgs)...)
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Run(); err != nil {
		d.forgetNetwork(network)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, &CommandTimeoutError{Timeout: timeout}
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return nil, &createFailure{result: Result{ExitCode: cmd.ProcessState.ExitCode(), Duration: 0, Output: commandOutput(&output, &limitedBuffer{})}}
		}
		return nil, fmt.Errorf("create sandbox container: %w: %s", err, strings.TrimSpace(output.String()))
	}
	if request.RuntimeMode == RuntimeSysbox {
		// §8.1.8: the agent must not get a system container whose inner Docker
		// Engine is still booting — commands would exec into a world with no
		// docker socket. Poll the engine through the container until it answers;
		// a timeout tears the container down and fails the command with the
		// daemon's own log tail. One-shot runs need no gate: the image entrypoint
		// execs the command only after the engine is up.
		if err := d.waitInnerEngine(ctx, name, timeout); err != nil {
			_ = d.removeContainer(name)
			return nil, err
		}
	}
	rc := &runContainer{key: request.ScratchKey, name: name, fingerprint: d.containerFingerprint(workspace, request), lastUsed: time.Now(), busy: 1}
	d.storeRun(rc)
	return rc, nil
}

const (
	// defaultSysboxReadyTimeout bounds the inner Docker Engine's boot inside a
	// fresh system container: pull-free startup is seconds, but a slow disk or
	// a first-run iptables setup can stretch — 90s is generous without hiding a
	// dead engine behind a hung command.
	defaultSysboxReadyTimeout = 90 * time.Second
	// sysboxReadyPoll is the readiness probe interval (docs/sysbox-sandbox.md
	// §8.1.8). The gate runs once per container create, so a tight poll costs
	// nothing at command scale.
	sysboxReadyPoll = 500 * time.Millisecond
)

// sysboxReadyTimeout parses KERNEL_SANDBOX_SYSBOX_READY_TIMEOUT with the same
// grammar as containerIdleTTL (plain minutes or a duration). Unlike the idle
// TTL, zero or junk keeps the default instead of disabling the wait: the
// readiness gate is a correctness boundary (§4.2), never an optimization that
// can be silently switched off.
func sysboxReadyTimeout() time.Duration {
	raw := strings.TrimSpace(os.Getenv("KERNEL_SANDBOX_SYSBOX_READY_TIMEOUT"))
	if raw == "" {
		return defaultSysboxReadyTimeout
	}
	if minutes, err := strconv.Atoi(raw); err == nil {
		if minutes <= 0 {
			return defaultSysboxReadyTimeout
		}
		return time.Duration(minutes) * time.Minute
	}
	if duration, err := time.ParseDuration(raw); err == nil && duration > 0 {
		return duration
	}
	return defaultSysboxReadyTimeout
}

// waitInnerEngine polls the inner Docker Engine through the system container
// (`docker exec <name> docker info`) until it answers or the budget runs out
// (docs/sysbox-sandbox.md §4.2, §8.1.8). The verdict is the engine's own
// answer, not the socket file — the file appears before the daemon is able to
// serve. On timeout the daemon's log tail rides the error (§9.1: every startup
// stage failure must be diagnosable).
func (d *Docker) waitInnerEngine(ctx context.Context, name string, timeout int) error {
	budget := sysboxReadyTimeout()
	deadline := time.Now().Add(budget)
	for {
		probe, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := exec.CommandContext(probe, d.Binary, "exec", name, "docker", "info").Run()
		cancel()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return &CommandTimeoutError{Timeout: timeout}
		}
		if !time.Now().Before(deadline) {
			// Fresh context: the container logs must come out even when the
			// caller's budget is nearly gone.
			logCtx, logCancel := context.WithTimeout(context.Background(), 10*time.Second)
			logs, _ := exec.CommandContext(logCtx, d.Binary, "logs", name).CombinedOutput()
			logCancel()
			return fmt.Errorf("inner Docker Engine failed to become ready within %s%s", budget, commandTail(logs))
		}
		time.Sleep(sysboxReadyPoll)
	}
}

func (d *Docker) storeRun(rc *runContainer) {
	d.runMu.Lock()
	defer d.runMu.Unlock()
	if d.runs == nil {
		d.runs = make(map[string]*runContainer)
	}
	d.runs[rc.key] = rc
}

// runContainerRef is one sandbox container discovered by a `docker ps`
// listing: its name and id plus the durable identity labels. Listings fill
// what they carry — recovery needs the labels, the reaper needs the id.
type runContainerRef struct {
	id          string
	name        string
	key         string
	fingerprint string
	runID       string
	project     string
}

// listRunContainers lists the running containers this runner may own: the
// sandbox name prefix plus the durable identity labels. Labelled and
// unlabelled rows both come back — recovery and the orphan sweeper decide
// per row what is provable.
func (d *Docker) listRunContainers(ctx context.Context) ([]runContainerRef, error) {
	out, err := exec.CommandContext(ctx, d.Binary, "ps",
		"--filter", "name="+SandboxNamePrefix,
		"--format", runContainersFormat).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("list sandbox containers: %w: %s", err, strings.TrimSpace(string(out)))
	}
	var refs []runContainerRef
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.SplitN(strings.TrimSpace(line), "\t", 6)
		if len(fields) != 6 {
			continue
		}
		refs = append(refs, runContainerRef{id: fields[0], name: fields[1], key: fields[2], fingerprint: fields[3], runID: fields[4], project: fields[5]})
	}
	return refs, nil
}

// recoverRun rebuilds one registry entry from the container's durable labels
// after a kernel restart (docs/agent-async-operations.md). Identity must be
// provable: exactly one live container carries this ScratchKey label together
// with the sandbox marker and a fingerprint. An unlabelled, partially labelled
// or ambiguous container is never re-attached to — "run container not found"
// is the honest answer then, and the operation resolves as lost/unknown.
// Returns the registered entry (an existing one wins if another goroutine
// stored it first).
func (d *Docker) recoverRun(key string) *runContainer {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	refs, err := d.listRunContainers(ctx)
	if err != nil {
		return nil
	}
	var found *runContainerRef
	for i := range refs {
		ref := refs[i]
		if ref.key != key {
			continue
		}
		if !strings.HasPrefix(ref.name, SandboxNamePrefix) || ref.fingerprint == "" {
			continue // identity not provable from labels alone
		}
		if found != nil {
			return nil // two containers claim one key: refuse to guess
		}
		found = &ref
	}
	if found == nil {
		return nil
	}
	rc := &runContainer{key: key, name: found.name, fingerprint: found.fingerprint, lastUsed: time.Now()}
	d.runMu.Lock()
	defer d.runMu.Unlock()
	if existing := d.runs[key]; existing != nil {
		return existing
	}
	if d.runs == nil {
		d.runs = make(map[string]*runContainer)
	}
	d.runs[key] = rc
	return rc
}

// claimRunEntry marks the registry's container for one key busy (one count
// for the caller, released through releaseRunContainer).
func (d *Docker) claimRunEntry(key string) *runContainer {
	d.runMu.Lock()
	defer d.runMu.Unlock()
	rc := d.runs[key]
	if rc == nil {
		return nil
	}
	rc.busy++
	rc.lastUsed = time.Now()
	return rc
}

// releaseRunContainer hands the container back: the last release of an
// evicted entry stops it.
func (d *Docker) releaseRunContainer(rc *runContainer) {
	d.runMu.Lock()
	rc.busy--
	evict := rc.evict && rc.busy <= 0
	d.runMu.Unlock()
	if evict {
		_ = d.removeContainer(rc.name)
	}
}

// evictRunContainer drops the entry from the registry and stops its
// container — after a timeout (a runaway exec cannot be killed alone) or a
// confirmed daemon death. A container with in-flight commands cannot die
// yet; the evict flag makes its last releasing command do it.
func (d *Docker) evictRunContainer(rc *runContainer) {
	d.runMu.Lock()
	if cur := d.runs[rc.key]; cur == rc {
		delete(d.runs, rc.key)
	}
	if rc.busy > 0 {
		rc.evict = true
		d.runMu.Unlock()
		return
	}
	d.runMu.Unlock()
	_ = d.removeContainer(rc.name)
}

// TeardownRun stops and forgets the run's keep-alive container. The idle
// reaper is the by-age safety net; this is the deterministic counterpart,
// called when the run's scratch tree is swept — scratch and container share
// the "<project>/<run>" key, so the sweep is the one moment the run is known
// to be over. A container with an in-flight command is flagged instead of
// force-removed; its releasing command stops it. Containers the registry lost
// (a restart dropped it while the container stayed) retire the same way —
// unless one still hosts unfinished background work, which the orphan reaper
// keeps until its operation resolves.
func (d *Docker) TeardownRun(key string) {
	deferredName := ""
	d.runMu.Lock()
	rc := d.runs[key]
	delete(d.runs, key)
	if rc != nil && rc.busy > 0 {
		rc.evict = true
		deferredName = rc.name
		rc = nil
	}
	d.runMu.Unlock()
	// A recovered container can host a background operation nobody in this
	// process is watching (busy is 0 after a restart): an operation that never
	// recorded its exit code protects the container — the orphan reaper
	// retires it precisely once the operation's state resolves.
	unfinished := d.scratchHasUnfinishedOps(key)
	if rc != nil && !unfinished {
		_ = d.removeContainer(rc.name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	refs, err := d.listRunContainers(ctx)
	if err != nil {
		return
	}
	for _, ref := range refs {
		if ref.key != key || ref.name == deferredName || unfinished {
			continue
		}
		_ = d.removeContainer(ref.name)
	}
}

// ScratchContainerInfo is one live sandbox container the kernel owns, keyed
// by its run's ScratchKey ("<project>/<run>") — the run-aware janitor's view
// of the fleet.
type ScratchContainerInfo struct {
	Key  string
	Name string
	// RunID and Project come from the observability labels (temporality.run,
	// temporality.project): the real identifiers, with the slashes the scratch
	// key lost to sanitization. Empty on ancient/foreign containers without
	// the labels.
	RunID   string
	Project string
}

// ListScratchContainers lists every running sandbox container with its
// ScratchKey label. Containers without the label (ancient or foreign) come
// back with an empty key and are the caller's signal to skip them.
func (d *Docker) ListScratchContainers(ctx context.Context) ([]ScratchContainerInfo, error) {
	refs, err := d.listRunContainers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ScratchContainerInfo, 0, len(refs))
	for _, ref := range refs {
		out = append(out, ScratchContainerInfo{Key: ref.key, Name: ref.name, RunID: ref.runID, Project: ref.project})
	}
	return out, nil
}

// ForceRemoveRunContainers removes every container serving the scratch key —
// the registry's keep-alive container, any labelled strays, busy or not, and
// regardless of unfinished background-operation markers. The run-aware
// janitor uses it once the RUN is terminal: an unanswered "is there still
// work?" only protects containers whose run can still resume, and a terminal
// run never does — abandoned op markers and leftover processes are exactly
// the leak this guard was never meant to protect forever.
func (d *Docker) ForceRemoveRunContainers(key string) {
	if key == "" {
		return
	}
	d.runMu.Lock()
	rc := d.runs[key]
	delete(d.runs, key)
	if rc != nil && rc.busy > 0 {
		rc.evict = true // an in-flight exec finishes; the flag retires the container at release
	}
	d.runMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	refs, err := d.listRunContainers(ctx)
	if err != nil {
		return
	}
	for _, ref := range refs {
		if ref.key != key {
			continue
		}
		_ = d.removeContainer(ref.name)
	}
}

// startReaper is the lazy fallback: the production constructors call
// StartReaper at runner creation, so this only covers a runner whose ticker
// somehow did not start (older assembled instances). Disabled with idleTTL 0.
func (d *Docker) startReaper() {
	if d.idleTTL <= 0 {
		return
	}
	reapOnce(d, &d.reaperOnce)
}

// orphanTTL is the age floor of the orphan reaper. It follows idleTTL when
// that is positive; a disabled idle reaper (KERNEL_SANDBOX_CONTAINER_IDLE=0)
// must not disable the orphan safety net too — that coupling once let a day
// of abandoned containers pile up while the operator believed cleanup was
// merely gentler.
const defaultOrphanTTL = time.Hour

func (d *Docker) orphanTTL() time.Duration {
	if d.idleTTL > 0 {
		return d.idleTTL
	}
	return defaultOrphanTTL
}

// StartReaper turns the reaper ticker on for this runner. Production
// entrypoints call it right after the runner exists (boot install,
// onboarding swap, env construction) — the previous lazy-only start (first
// sandbox command) left whole rebuild windows without a reaper: a kernel
// restarted between agent runs never reaped anything, and abandoned
// containers piled up until a human ran a cleanup script by hand.
func (d *Docker) StartReaper() {
	reapOnce(d, &d.reaperOnce)
}

// reapOnce starts the ticker exactly once per runner. The period follows
// idleTTL/2 capped at a minute; a disabled idle reaper (idleTTL 0) still
// ticks for the orphan sweep on the orphanTTL floor.
func reapOnce(d *Docker, once *sync.Once) {
	once.Do(func() {
		period := d.idleTTL / 2
		if period <= 0 || period > time.Minute {
			period = time.Minute
		}
		go func() {
			ticker := time.NewTicker(period)
			defer ticker.Stop()
			for range ticker.C {
				// idleTTL 0 disables the registered-container teardown for the
				// automatic ticker (the operator's «never kill run containers»
				// contract); the orphan sweep carries on on its own floor.
				if d.idleTTL > 0 {
					d.reapIdle()
				} else {
					_, seen, kept := d.reapOrphans()
					if seen > 0 {
						slog.Info("sandbox orphan sweep", "orphans_seen", seen, "orphans_kept_work", kept)
					}
				}
			}
		}()
	})
}

func (d *Docker) reapIdle() {
	removed, keptWork := d.reapRegistered()
	orphans, orphanRemoved, orphanKept := d.reapOrphans()
	if removed+orphanRemoved > 0 || orphans > 0 {
		// Observability for the «похоронный сервис не сработал» class: every
		// pass names what it saw, what it removed and what is still being
		// held, so an operator can tell a working reaper from a dead one
		// without a hand-written cleanup script.
		slog.Info("sandbox reaper pass", "removed", removed, "kept_work", keptWork,
			"orphans_seen", orphans, "orphans_removed", orphanRemoved, "orphans_kept_work", orphanKept,
			"idle_ttl", d.idleTTL.String(), "orphan_ttl", d.orphanTTL().String())
	}
}

// SandboxMarkerLabel marks every container this runner creates — observability
// for humans; the orphan sweeper keys on the NAME prefix instead, because
// containers created by kernels built before the marker existed carry no
// label but always carry the sandbox name.
const SandboxMarkerLabel = "temporality.sandbox"

// ScratchKeyLabel and FingerprintLabel are the durable identity of a run
// container (docs/agent-async-operations.md): the in-memory registry lives
// only as long as the kernel process, while the container and its background
// operations survive a restart. The labels let a restarted kernel recover the
// ScratchKey → container mapping and verify identity before re-attaching —
// an unlabelled or ambiguous container is never trusted with a re-attach.
const (
	ScratchKeyLabel  = "temporality.scratch_key"
	FingerprintLabel = "temporality.run_fingerprint"
	// RunLabel and ProjectLabel carry the real identifiers the scratch key
	// sanitizes away: a delegated child's run id (root/delegate/01) loses its
	// slashes in the key, but the label keeps it verbatim — the run-aware
	// janitor resolves the row by it.
	RunLabel     = "temporality.run"
	ProjectLabel = "temporality.project"
)

// runContainersFormat is the docker ps --format template behind
// listRunContainers. A package var so the template-parse regression test can
// reach it: a missing closing brace here silently killed the sandbox janitor,
// the orphan reaper and run recovery at once (docker fails the whole ps on a
// bad template; CI has no docker daemon, so only the server's warn logs saw
// it).
var runContainersFormat = strings.Join([]string{
	"{{.ID}}",
	"{{.Names}}",
	`{{.Label "` + ScratchKeyLabel + `"}}`,
	`{{.Label "` + FingerprintLabel + `"}}`,
	`{{.Label "` + RunLabel + `"}}`,
	`{{.Label "` + ProjectLabel + `"}}`,
}, "\t")

// SandboxNamePrefix is the deterministic name prefix of every sandbox
// container this runner creates (see newSandboxContainerName). The orphan
// sweeper lists docker by it: name covers the pre-marker orphans too.
const SandboxNamePrefix = "temporality-sandbox-"

// reapOrphans stops and removes sandbox containers the CURRENT process does
// not know about. After a kernel rebuild the in-process run registry is
// empty while the previous process's keep-alive containers keep running —
// the idle reaper only walks the registry, so those orphans lived forever
// (a day of rebuilds piled up 34 idle containers against 3 live runs).
// Ownership = the sandbox name prefix. Absence from the registry is NOT the
// verdict (docs/agent-async-operations.md): after a restart a container can
// still be running a command or a background operation, so the reaper only
// reaps when age AND durable operation markers AND the live process table
// all agree the container is abandoned. Uncertainty keeps the container.
func (d *Docker) reapOrphans() (seen, removed, keptWork int) {
	ttl := d.orphanTTL()
	known := map[string]bool{}
	d.runMu.Lock()
	for _, rc := range d.runs {
		known[rc.name] = true
	}
	d.runMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	list, err := exec.CommandContext(ctx, d.Binary, "ps",
		"--filter", "name="+SandboxNamePrefix,
		"--format", "{{.ID}}\t{{.Names}}\t{{.RunningFor}}\t{{.Label \""+ScratchKeyLabel+"\"}}").CombinedOutput()
	if err != nil {
		return // listing must never break the reaper pass
	}
	for _, line := range strings.Split(string(list), "\n") {
		fields := strings.SplitN(strings.TrimSpace(line), "\t", 4)
		if len(fields) != 4 {
			continue
		}
		id, name, runningFor, scratchKey := fields[0], fields[1], fields[2], fields[3]
		if known[name] || !strings.HasPrefix(name, SandboxNamePrefix) {
			continue
		}
		seen++
		// Age gates the candidate; it is never the sole criterion for
		// inactivity — RunningFor measures the container, not its work.
		age, ok := dockerRunningForAge(runningFor)
		if !ok || age <= ttl {
			continue
		}
		if d.containerHasWork(runContainerRef{id: id, name: name, key: scratchKey}) {
			keptWork++
			continue
		}
		if err := d.removeContainer(id); err == nil {
			removed++
		}
	}
	return seen, removed, keptWork
}

// containerHasWork is the orphan reaper's "is anything still using this?"
// verdict. A background operation that never recorded its exit code is asked
// directly whether it is still alive (the durable markers plus a liveness
// probe in the container); anything beyond the keep-alive sleeper chain in
// the process table is work too. An answer it cannot trust keeps the
// container — the reaper is a janitor, never an execution-critical decision.
func (d *Docker) containerHasWork(ref runContainerRef) bool {
	if ref.key != "" && d.liveOps(ref) {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, d.Binary, "top", ref.name).CombinedOutput()
	if err != nil {
		return true
	}
	return !keepAliveProcessesOnly(string(out))
}

// keepAliveProcessesOnly reports whether a `docker top` listing shows nothing
// but the keep-alive sleeper chain (init layers + the "sleep infinity"
// hold-open): an idle run container between commands. Matching is per
// process — a command whose ARGV merely mentions "sleep infinity" (a
// model-authored `bash -lc "sleep infinity && build"`) is work, not the
// hold-open sleeper. An unparseable or empty listing reports false (keep the
// container).
func keepAliveProcessesOnly(top string) bool {
	lines := strings.Split(top, "\n")
	if len(lines) < 2 {
		return false
	}
	sawProcess := false
	for _, line := range lines[1:] { // the first line is the ps header
		fields := strings.Fields(line)
		if len(fields) < 4 {
			if len(fields) > 0 {
				return false // unparseable row → keep the container
			}
			continue
		}
		command := strings.Join(fields[3:], " ") // PID USER TIME COMMAND
		if !isKeepAliveProcess(command) {
			return false
		}
		sawProcess = true
	}
	return sawProcess
}

// backgroundProcessNames are the engine and init processes a sysbox system
// container runs beside the hold-open sleeper (docs/sysbox-sandbox.md §4.2):
// the inner Docker Engine stack (dockerd, containerd, its shims) and the
// entrypoint/init layers. They are infrastructure, not work — counting them as
// work made every sysbox run container look busy forever, so the idle reaper
// never fired for the nested-Docker contour. Matched on the executable's base
// name; containerd-shim variants (containerd-shim-runc-v2) match by prefix.
var backgroundProcessNames = []string{"dockerd", "containerd", "docker-init", "temporality-sysbox-init", "pause"}

// isKeepAliveProcess recognizes the hold-open chain: the sleeper itself
// (any path — docker top renders /usr/bin/sleep infinity on debian bases and
// bare "sleep infinity" on busybox; the exact-match-only version read the
// pathed sleeper as WORK, so every idle run container survived the orphan
// reaper forever — 31 stale sandboxes against 8 live runs) and the
// init/entrypoint layers wrapping it, plus the inner-engine processes above.
// A command whose ARGV merely MENTIONS sleep infinity (`bash -lc "sleep
// infinity && build"`) is still work: it only matches when sleep infinity is
// the ENTIRE tail argument.
func isKeepAliveProcess(command string) bool {
	fields := strings.Fields(strings.TrimSpace(command))
	if len(fields) == 0 {
		return false
	}
	base := filepath.Base(fields[0])
	if slices.Contains(backgroundProcessNames, base) || strings.HasPrefix(base, "containerd-shim") {
		return true
	}
	// The sleeper: [path/]sleep infinity — nothing else in ARGV.
	sleeper := strings.HasSuffix(fields[len(fields)-1], "infinity") && len(fields) >= 2 &&
		(strings.HasSuffix(fields[len(fields)-2], "sleep") || strings.HasSuffix(filepath.Base(fields[len(fields)-2]), "sleep"))
	if len(fields) == 2 {
		return sleeper
	}
	// An init/entrypoint wrapper around the sleeper: docker-init -- sleep infinity.
	return sleeper && (strings.Contains(command, "docker-init") || strings.Contains(command, "tini") || strings.Contains(command, "docker-entrypoint"))
}

// dockerRunningForAge parses docker ps RunningFor ("3 minutes ago",
// "About a minute ago", "2 hours ago", "5 days ago") into a duration.
func dockerRunningForAge(s string) (time.Duration, bool) {
	s = strings.TrimSpace(strings.ToLower(s))
	s = strings.TrimSuffix(s, " ago")
	s = strings.TrimPrefix(s, "about ")
	fields := strings.Fields(s)
	if len(fields) != 2 {
		return 0, false
	}
	// "a minute ago" / "an hour ago": the article reads as 1.
	n := 1
	if fields[0] != "a" && fields[0] != "an" {
		parsed, err := strconv.Atoi(fields[0])
		if err != nil || parsed < 0 {
			return 0, false
		}
		n = parsed
	}
	switch {
	case strings.HasPrefix(fields[1], "second"):
		return time.Duration(n) * time.Second, true
	case strings.HasPrefix(fields[1], "minute"):
		return time.Duration(n) * time.Minute, true
	case strings.HasPrefix(fields[1], "hour"):
		return time.Duration(n) * time.Hour, true
	case strings.HasPrefix(fields[1], "day"):
		return time.Duration(n) * 24 * time.Hour, true
	case strings.HasPrefix(fields[1], "week"):
		return time.Duration(n) * 7 * 24 * time.Hour, true
	case strings.HasPrefix(fields[1], "month"):
		return time.Duration(n) * 30 * 24 * time.Hour, true
	}
	return 0, false
}

// idleContainers picks the registry entries whose last command started
// longer than idleTTL ago, removing them from the registry. Busy containers
// always stay: lastUsed only dates the START of the current command, and a
// long build must never be rm -f'd mid-flight. A recovered entry whose
// background operation never recorded its exit code stays too — the marker
// is the durable "may still be working" signal (the scratch sweep's
// TeardownRun retires it precisely once the state resolves).
func (d *Docker) idleContainers(now time.Time) []*runContainer {
	d.runMu.Lock()
	defer d.runMu.Unlock()
	var idle []*runContainer
	for _, rc := range d.runs {
		if rc.busy == 0 && now.Sub(rc.lastUsed) > d.idleTTL && !d.scratchHasUnfinishedOps(rc.key) {
			delete(d.runs, rc.key)
			idle = append(idle, rc)
		}
	}
	return idle
}

// reapRegistered tears down the registry entries idle past the TTL and
// returns (removed, kept-for-work) counts for the pass log. A disabled idle
// reaper (idleTTL 0) keeps the operator's «never tear down run containers»
// contract: this part no-ops, the orphan sweep carries on on its own floor.
// reapRegistered tears down the registry entries idle past the TTL and
// returns (removed, kept-for-work) counts for the pass log. Called directly
// (reapIdle) it is the explicit janitor pass — age-gated regardless of the
// idleTTL=0 contract, which only governs the automatic ticker.
func (d *Docker) reapRegistered() (removed, keptWork int) {
	for _, rc := range d.idleContainers(time.Now()) {
		d.evictRunContainer(rc)
		removed++
	}
	return removed, 0
}

// SandboxNetworkName is the dedicated bridge for network-needing sandboxes:
// isolated from compose networks and host workloads, stable across stack
// rebuilds. KERNEL_SANDBOX_NETWORK overrides the mapping entirely.
const SandboxNetworkName = "temporality-sandbox"

// SandboxInternalNetworkName is the egress-controlled variant (docs/agent-
// behavior-monitoring.md §7): created with docker --internal, so containers
// on it have no route to the internet or the LAN at all — the only way out
// is the egress proxy container attached to the same network. The activities
// layer picks this network when the egress stack is deployed.
const SandboxInternalNetworkName = "temporality-sandbox-internal"

// dockerSocketPath is the daemon socket both inside the kernel container and
// on the host: sandbox bind mounts need the path to mean the same thing in
// both namespaces (the same discipline as the sandbox root mount).
const dockerSocketPath = "/var/run/docker.sock"

// socketMountArgs renders the Docker-out-of-Docker passthrough: the socket
// volume plus a supplementary group carrying the socket's own group id, so
// the sandbox user gains exactly the access the host granted to that group —
// nothing more. DOCKER_HOST is pinned so an installed CLI talks to the
// passthrough even if an operator image carries a daemon default.
func socketMountArgs(path string, info os.FileInfo) ([]string, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, fmt.Errorf("docker socket mount requested but %s has no unix group id", path)
	}
	return []string{
		"--volume", path + ":" + path,
		"--group-add", strconv.FormatUint(uint64(stat.Gid), 10),
		"--env", "DOCKER_HOST=unix://" + path,
	}, nil
}

// ensureNetwork idempotently materializes the dedicated sandbox network
// before a run that needs it: an inspect hit is a no-op, a create race
// («already exists») is a win. Only the dedicated name triggers this —
// «none» and explicit operator overrides pass through untouched. A real
// failure fails the run loudly: a missing network would otherwise surface
// as a baffling per-command network error.
//
// The docker CLI inspection is memoized per network for the process lifetime:
// the first network-needing command pays for it, the rest skip straight to
// `docker run` (every poll-cycle command used to run one — two for the
// egress network — before even starting). The cache forgets an entry when a
// run fails (forgetNetwork), so a network deleted under a live kernel is
// re-created on the next command instead of failing forever.
func (d *Docker) ensureNetwork(network string) error {
	if network != SandboxNetworkName && network != SandboxInternalNetworkName {
		return nil
	}
	if d.verifiedNetwork(network) {
		return nil
	}
	if err := d.inspectOrCreateNetwork(network); err != nil {
		return err
	}
	d.rememberNetwork(network)
	return nil
}

// inspectOrCreateNetwork is ensureNetwork's uncached body: one `docker
// network inspect` presence probe (plus the Internal-flag verification for
// the egress variant — once per process thanks to the memoization above).
func (d *Docker) inspectOrCreateNetwork(network string) error {
	inspect := exec.Command(d.Binary, "network", "inspect", network)
	if err := inspect.Run(); err != nil {
		// Absent (or broken) — create. The internal variant MUST be --internal:
		// the whole egress design rests on the sandbox network having no route
		// to the internet or the LAN.
		createArgs := []string{"network", "create"}
		if network == SandboxInternalNetworkName {
			createArgs = append(createArgs, "--internal")
		}
		create := exec.Command(d.Binary, append(createArgs, network)...)
		if out, err := create.CombinedOutput(); err != nil && !strings.Contains(string(out), "already exists") {
			if len(out) > 300 {
				out = out[:300]
			}
			return fmt.Errorf("create sandbox network %q: %s", network, string(out))
		}
		return nil
	}
	// Exists: for the internal variant verify it really is internal — an
	// older deployment created it as a plain bridge (internet-routed), which
	// would silently bypass the egress proxy. Recreate once; sandboxes are
	// ephemeral so there is nothing to migrate.
	if network == SandboxInternalNetworkName {
		out, err := exec.Command(d.Binary, "network", "inspect", network, "--format", "{{.Internal}}").Output()
		if err == nil && strings.TrimSpace(string(out)) == "false" {
			_ = exec.Command(d.Binary, "network", "rm", network).Run()
			create := exec.Command(d.Binary, "network", "create", "--internal", network)
			if cOut, cErr := create.CombinedOutput(); cErr != nil {
				return fmt.Errorf("recreate sandbox network %q as internal: %s", network, string(cOut))
			}
		}
	}
	return nil
}

// verifiedNetwork reports whether ensureNetwork already materialized this
// network in the current process.
func (d *Docker) verifiedNetwork(network string) bool {
	d.networkMu.Lock()
	defer d.networkMu.Unlock()
	return d.networkChecked[network]
}

func (d *Docker) rememberNetwork(network string) {
	d.networkMu.Lock()
	defer d.networkMu.Unlock()
	if d.networkChecked == nil {
		d.networkChecked = make(map[string]bool)
	}
	d.networkChecked[network] = true
}

// forgetNetwork drops the memoized state for one network: the run that just
// failed may have failed because of it (a stack rebuild deletes the network
// under a live kernel), so the next command must re-inspect instead of
// failing forever. Over-invalidating — any run error clears the entry — is
// deliberate and cheap: one extra `docker network inspect` per failed
// command.
func (d *Docker) forgetNetwork(network string) {
	d.networkMu.Lock()
	defer d.networkMu.Unlock()
	delete(d.networkChecked, network)
}

// effectiveNetwork resolves the run's network: the request override, the
// runner default, then none — with bridge-needing runs mapped onto the
// dedicated sandbox network.
func (d *Docker) effectiveNetwork(request Request) string {
	network := request.Network
	if network == "" {
		network = d.Network
	}
	if network == "" {
		network = "none"
	}
	if network == "bridge" {
		return SandboxNetworkName
	}
	return network
}

// containerFingerprint captures everything baked into a container at
// `docker run -d` time. Two commands of one run share one container only
// when their shapes match: a run that switches profile (a writable build
// step, then a read-only review step), image, network or runtime mode gets a
// fresh container — a mode change must retire the reused container, its whole
// isolation contour is different (docs/sysbox-sandbox.md §3.2, recreation).
// Per-command inputs deliberately stay out — env/secrets ride on
// exec, command and timeout are exec arguments, labels are observability
// only (the first command's labels stay for the container's lifetime).
func (d *Docker) containerFingerprint(workspace string, request Request) string {
	return fmt.Sprintf("%t|%q|%q|%q|%q|%d|%q|%q|%q|%t|%q|%d:%d|%q|%q",
		request.ReadOnly, workspace, request.Image, request.Memory, request.CPUs, request.PIDs,
		request.ScratchSize, request.TmpSize, fmt.Sprint(request.CacheEnv), request.DockerSocket,
		d.effectiveNetwork(request), d.UID, d.GID, request.PolicyVersion, request.RuntimeMode.String())
}

// landlock reports whether commands run under the filesystem-policy
// launcher: only when the snapshot actually restricts something.
func (r Request) landlock() bool {
	return r.Filesystem != nil && !r.Filesystem.Unrestricted()
}

// landlockContainerPath is where the launcher is mounted inside every
// sandbox container.
const landlockContainerPath = "/usr/local/bin/temporality-landlock"

// launcherHostPath is the staged launcher location under the sandbox root —
// the only tree the docker daemon can mount back into the container.
func (d *Docker) launcherHostPath() string {
	return filepath.Join(d.Root, ".bin", "landlock-launcher")
}

// stageLauncher copies the launcher binary into the sandbox root (the
// kernel container's own filesystem is invisible to the docker daemon —
// only the shared root follows the host-path == container-path discipline)
// and re-copies on content drift, so a kernel upgrade swaps the launcher.
// Failure is fail-closed: a configured policy without a launcher refuses
// the command instead of running it unconfined (§5.3.6).
func (d *Docker) stageLauncher(request Request) (string, error) {
	if strings.TrimSpace(request.LauncherPath) == "" {
		return "", errors.New("filesystem policy requires the landlock launcher (KERNEL_SANDBOX_LAUNCHER is empty) — refusing to run without enforcement")
	}
	source, err := os.ReadFile(request.LauncherPath)
	if err != nil {
		return "", fmt.Errorf("landlock launcher %s: %w", request.LauncherPath, err)
	}
	dest := d.launcherHostPath()
	if existing, err := os.ReadFile(dest); err == nil && bytes.Equal(existing, source) {
		return dest, nil
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", fmt.Errorf("landlock launcher staging: %w", err)
	}
	tmp := dest + ".tmp"
	if err := os.WriteFile(tmp, source, 0o755); err != nil {
		return "", fmt.Errorf("landlock launcher staging: %w", err)
	}
	if err := os.Rename(tmp, dest); err != nil {
		os.Remove(tmp)
		return "", fmt.Errorf("landlock launcher staging: %w", err)
	}
	return dest, nil
}

// wrappedCommand prefixes the payload with the landlock launcher so the
// command process starts restricted and every child inherits the ruleset.
func (r Request) wrappedCommand() []string {
	if !r.landlock() {
		return r.Command
	}
	return append([]string{landlockContainerPath, "--"}, r.Command...)
}

// commandEnv carries the per-command env plus the policy snapshot for the
// launcher (compact JSON — the policy is configuration, not a secret).
func (r Request) commandEnv() []string {
	if !r.landlock() {
		return r.Env
	}
	encoded, err := json.Marshal(r.Filesystem)
	if err != nil {
		return r.Env // unreachable for the wire type
	}
	return append(append([]string{}, r.Env...),
		"TEMPORALITY_FS_POLICY="+string(encoded),
		"TEMPORALITY_FS_POLICY_VERSION="+r.PolicyVersion)
}

// runFlags renders every docker run argument before the image reference: the
// isolation contour (read-only root, cap-drop, resource limits), the mounts
// and the baked environment. detach marks the keep-alive creation (`docker
// run -d`). Everything per-command by nature — injected env/secrets, the
// command itself — never lands here: it rides on `docker exec` over the
// reused container instead.
func (d *Docker) runFlags(workspace string, request Request, name string, socketArgs []string, detach bool) []string {
	mode := "rw"
	if request.ReadOnly {
		mode = "ro"
	}
	// /scratch is the exec-capable writable area every command needs: build
	// tools compile and execute artifacts there (go test binaries, npm/pip
	// caches). /tmp stays noexec for plain temp files. HOME and TMPDIR point
	// at /scratch so toolchain defaults work even when the workspace is
	// mounted read-only (reviewer/qa roles).
	// With a ScratchKey the area becomes run-scoped: a host directory under
	// the sandbox root bind-mounted at /scratch, so files survive between
	// commands of one run (a heredoc-then-curl sequence no longer needs to be
	// one command) and the storage sweeper reclaims them by age afterwards.
	// Bind mounts are exec-allowed by default; the size cap of the tmpfs is
	// replaced by the storage sweeper + disk quotas of the sandbox root.
	scratchSize := firstNonEmpty(request.ScratchSize, d.ScratchSize, "512m")
	var scratchArgs []string
	if request.ScratchKey != "" {
		scratchArgs = []string{"--volume", d.runScratchDir(request.ScratchKey) + ":/scratch:rw"}
	} else {
		scratchArgs = []string{"--tmpfs", "/scratch:rw,exec,nosuid,size=" + scratchSize}
	}
	// Toolchains that ignore TMPDIR (some linkers, cgo, packaging steps)
	// still land their temporaries in /tmp; 64m was too tight for real
	// builds, so the cap is configurable and defaults to a size that
	// survives a link step.
	tmpSize := firstNonEmpty(request.TmpSize, d.TmpSize, "256m")
	network := d.effectiveNetwork(request)
	memory := firstNonEmpty(request.Memory, d.Memory)
	cpus := firstNonEmpty(request.CPUs, d.CPUs)
	pids := d.PIDs
	if request.PIDs > 0 {
		pids = request.PIDs
	}
	args := []string{"run"}
	if detach {
		args = append(args, "-d")
	}
	// Sysbox contour (docs/sysbox-sandbox.md §4): the outer container is a
	// system container on the Sysbox OCI runtime. Root inside it is the point
	// (§4.3: full root inside the sandbox's own system environment), and
	// sysbox manages the capability set of a system container itself, so the
	// classic --user/--cap-drop pair does not apply here. Everything else stays
	// the same contour — read-only root, no-new-privileges and every resource
	// limit: the outer container remains the single place where limits are
	// enforced (§7), and the nested engine inherits its cgroup.
	if request.RuntimeMode == RuntimeSysbox {
		args = append(args, "--runtime="+SysboxRuntimeName)
	}
	args = append(args, "--init", "--pull=never", "--name", name, "--network="+network, "--read-only")
	if request.RuntimeMode != RuntimeSysbox {
		args = append(args, "--cap-drop=ALL")
	}
	args = append(args, "--security-opt=no-new-privileges", "--pids-limit", strconv.Itoa(pids), "--memory", memory, "--memory-swap", memory, "--cpus", cpus, "--ulimit", "nofile=1024:1024")
	if request.RuntimeMode != RuntimeSysbox {
		args = append(args, "--user", fmt.Sprintf("%d:%d", d.UID, d.GID))
	}
	// The working directory: /workspace by default, or the run's `@folder:`
	// mention (validated to stay inside the workspace — it narrows where a
	// command STARTS, never what it can reach). Docker would refuse a missing
	// workdir, so the folder must exist; PrepareRun creates it.
	workdir := "/workspace"
	if folder := cleanWorkingDir(request.WorkingDir); folder != "" {
		workdir = "/workspace/" + folder
	}
	args = append(args, "--workdir", workdir, "--tmpfs", "/tmp:rw,noexec,nosuid,size="+tmpSize)
	args = append(args, scratchArgs...)
	if request.RuntimeMode == RuntimeSysbox {
		// The inner engine's writable state (§5.2): /run carries its socket and
		// pid files (the rootfs stays read-only), and the engine graph +
		// containerd trees live in the SANDBOX's own storage — under the run's
		// scratch dir, or a throwaway dir removed with the one-shot run — so no
		// nested volume or build cache can spend host disk outside the sandbox's
		// budget, and destroying the sandbox destroys them (§5.2, §8.3).
		graph, containerd := d.sysboxEngineDirs(request, name)
		args = append(args, "--tmpfs", "/run:rw,exec,nosuid,size=64m",
			"--volume", graph+":/var/lib/docker:rw",
			"--volume", containerd+":/var/lib/containerd:rw")
	}
	args = append(args, "--env", "HOME=/scratch", "--env", "TMPDIR=/scratch", "--volume", workspace+":/workspace:"+mode)
	if request.landlock() {
		// The launcher rides from the sandbox root: the daemon can only mount
		// host paths, and only the shared root follows the path discipline.
		args = append(args, "--volume", d.launcherHostPath()+":"+landlockContainerPath+":ro")
	}
	// Socket passthrough flags land with the other volume/env flags — before
	// the image, where every docker argument must stay.
	args = append(args, socketArgs...)
	// Per-project persistent cache: a host directory under the sandbox root,
	// outside any git workspace, so `git clean` and workspace resets cannot
	// destroy toolchain caches. Toolchains see it at /cache; it stays writable
	// even for read-only workspaces because it never carries project files.
	// A profile's CacheEnv replaces the legacy Go-only pointers with its own
	// toolchain caches; GOTMPDIR is a /scratch concern, not a cache one, so it
	// stays for everyone.
	if cache := d.projectCacheDir(workspace, request.CacheEnv); cache != "" {
		args = append(args, "--volume", cache+":/cache:rw", "--env", "GOTMPDIR=/scratch")
		cacheEnv := request.CacheEnv
		if len(cacheEnv) == 0 {
			cacheEnv = []string{"GOCACHE=/cache/go-build", "GOMODCACHE=/cache/go-mod"}
		}
		for _, entry := range cacheEnv {
			args = append(args, "--env", entry)
		}
	}
	// Labels sorted by key: identical requests must produce identical argv,
	// matching the deterministic-argv discipline of the rest of the runner.
	for _, key := range slices.Sorted(maps.Keys(request.Labels)) {
		args = append(args, "--label", key+"="+request.Labels[key])
	}
	// The permanent ownership marker: the orphan sweeper identifies every
	// Temporality sandbox by it, independent of the per-run request labels.
	args = append(args, "--label", SandboxMarkerLabel+"=1")
	// Durable run identity for registry recovery after a kernel restart.
	// Only run-scoped containers carry it: one-shot containers have no
	// ScratchKey and nothing to recover.
	if request.ScratchKey != "" {
		args = append(args, "--label", ScratchKeyLabel+"="+request.ScratchKey)
		args = append(args, "--label", FingerprintLabel+"="+d.containerFingerprint(workspace, request))
	}
	return args
}

// arguments renders the one-shot `docker run`: the full flag set, the image,
// and the command as the container payload — including the per-command env.
func (d *Docker) arguments(workspace string, request Request, name string, socketArgs []string) []string {
	args := d.runFlags(workspace, request, name, socketArgs, false)
	for _, entry := range request.commandEnv() {
		args = append(args, "--env", entry)
	}
	image := firstNonEmpty(request.Image, d.Image)
	args = append(args, image)
	return append(args, request.wrappedCommand()...)
}

// keepAliveArgs renders the `docker run -d` that creates a run container:
// the same isolation contour and mounts as a one-shot run, but no command —
// the keep-alive PID1 holds the container open for the whole run's execs.
// Injected env/secrets stay out on purpose: they are per-command and go
// through exec (execArgs), so one command's secret never bakes into the
// environment of every later command of the run.
func (d *Docker) keepAliveArgs(workspace string, request Request, name string, socketArgs []string) []string {
	args := d.runFlags(workspace, request, name, socketArgs, true)
	args = append(args, firstNonEmpty(request.Image, d.Image))
	return append(args, keepAliveCommand...)
}

// execArgs renders `docker exec` over a live run container. Docker exec
// supports no resource, network, mount or security flags — those are baked
// into the container at creation (runFlags) and cover every exec
// automatically. What moves here from the old per-command run flags is the
// per-command part: injected env/secrets, plus the workdir and user that
// used to be run flags and must therefore be restated on every exec.
func (d *Docker) execArgs(rc *runContainer, request Request) []string {
	args := []string{"exec"}
	for _, entry := range request.commandEnv() {
		args = append(args, "--env", entry)
	}
	args = append(args, "--workdir", "/workspace")
	if request.RuntimeMode != RuntimeSysbox {
		args = append(args, "--user", fmt.Sprintf("%d:%d", d.UID, d.GID))
	}
	args = append(args, rc.name)
	return append(args, request.wrappedCommand()...)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// RunScratchDir is the exported form of runScratchDir: the file tools map
// /scratch/… paths onto the same host tree run_command mounts at /scratch.
func (d *Docker) RunScratchDir(key string) string { return d.runScratchDir(key) }

// runScratchDir is the host directory behind a run-scoped /scratch: under the
// sandbox root, keyed by "<project>/<run>" so different runs never share
// files and the storage sweeper can reclaim whole trees by age.
func (d *Docker) runScratchDir(key string) string {
	project, run := "_", key
	if i := strings.IndexByte(key, '/'); i >= 0 {
		project, run = key[:i], key[i+1:]
	}
	return filepath.Join(d.Root, "scratch", SanitizeScratchToken(project), SanitizeScratchToken(run))
}

// sysboxEngineBase is the host directory owning the inner Docker Engine's
// state for one container (docs/sysbox-sandbox.md §5.2): engine data must live
// — and die — in the storage space of the specific sandbox. Run-scoped
// requests get the run's own scratch tree (it survives between commands and is
// swept with the run); a one-shot run gets a throwaway directory keyed by the
// container name and removed right after the run.
func (d *Docker) sysboxEngineBase(request Request, name string) string {
	if request.ScratchKey != "" {
		return d.runScratchDir(request.ScratchKey)
	}
	return filepath.Join(d.Root, "scratch", ".oneshot", name)
}

// sysboxEngineDirs are the host bind sources mounted at /var/lib/docker and
// /var/lib/containerd in RuntimeSysbox mode — hidden subdirectories of
// sysboxEngineBase, so the engine's images, volumes and build cache never
// escape the sandbox's storage accounting.
func (d *Docker) sysboxEngineDirs(request Request, name string) (graph, containerd string) {
	base := d.sysboxEngineBase(request, name)
	return filepath.Join(base, ".docker"), filepath.Join(base, ".containerd")
}

// SanitizeScratchToken keeps filename-safe characters so a hostile project or
// run id can never traverse out of the scratch tree.
func SanitizeScratchToken(s string) string {
	if s == "" {
		return "_"
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "_"
	}
	return b.String()
}

// projectCacheDir returns the host directory mounted at /cache for the
// workspace's project, creating its toolchain subdirectories when needed.
// Empty means "no cache mount": the runner has no root (unit-test harness) or
// the workspace lives outside it (defensive; Execute resolves workspaces
// first, so this never triggers in production). Subdirectories come from the
// profile's cache env — the legacy Go pair without a profile, the profile's
// own toolchains with one.
func (d *Docker) projectCacheDir(workspace string, cacheEnv []string) string {
	if d.Root == "" || workspace == "" {
		return ""
	}
	rel, err := filepath.Rel(d.Root, workspace)
	if err != nil || rel == ".." || rel == "." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	// The workspace base name is the project id; per-project caches never mix.
	cache := filepath.Join(d.Root, "cache", filepath.Base(workspace))
	subs := []string{"go-build", "go-mod"}
	if len(cacheEnv) > 0 {
		subs = cacheSubdirs(cacheEnv)
	}
	for _, sub := range subs {
		if err := os.MkdirAll(filepath.Join(cache, sub), 0o777); err != nil {
			return ""
		}
	}
	return cache
}

// cacheSubdirs extracts the /cache subdirectories referenced by cache env
// entries so the mount pre-creates them: "NPM_CONFIG_CACHE=/cache/npm"
// yields "npm".
func cacheSubdirs(cacheEnv []string) []string {
	seen := make(map[string]bool)
	var dirs []string
	for _, entry := range cacheEnv {
		idx := strings.IndexByte(entry, '=')
		if idx < 0 {
			continue
		}
		value := strings.TrimSuffix(strings.TrimPrefix(entry[idx+1:], "/cache/"), "/")
		if value == "" || strings.Contains(value, "/") || seen[value] {
			continue
		}
		seen[value] = true
		dirs = append(dirs, value)
	}
	return dirs
}

func containerName() (string, error) {
	var random [12]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", fmt.Errorf("create sandbox container identity: %w", err)
	}
	return "temporality-sandbox-" + hex.EncodeToString(random[:]), nil
}

func (d *Docker) removeContainer(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, d.Binary, "rm", "--force", name).CombinedOutput()
	if err == nil {
		return nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && strings.Contains(strings.ToLower(string(output)), "no such container") {
		return nil
	}
	return fmt.Errorf("remove sandbox container: %w: %s", err, strings.TrimSpace(string(output)))
}

// validateEnv keeps injected variables within docker --env expectations: a
// non-empty KEY of [A-Za-z_][A-Za-z0-9_]* followed by = and any value. The
// total size is capped like command arguments so a huge secret cannot blow up
// argv limits.
func validateEnv(entries []string) error {
	total := 0
	for _, entry := range entries {
		equals := strings.IndexByte(entry, '=')
		if equals <= 0 {
			return fmt.Errorf("env entry %q must be KEY=VALUE", entry)
		}
		key := entry[:equals]
		for i := 0; i < len(key); i++ {
			c := key[i]
			alpha := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_'
			if i == 0 && !alpha || i > 0 && !(alpha || c >= '0' && c <= '9') {
				return fmt.Errorf("env key %q has invalid characters", key)
			}
		}
		total += len(entry)
	}
	if total > maxTotalArgs {
		return errors.New("env exceeds total size limit")
	}
	return nil
}

func validateCommand(args []string) error {
	if len(args) == 0 || len(args) > maxCommandArgs {
		return fmt.Errorf("command must contain 1 to %d arguments", maxCommandArgs)
	}
	if strings.TrimSpace(args[0]) == "" {
		return errors.New("command executable is required")
	}
	total := 0
	for _, arg := range args {
		if len(arg) > maxArgBytes {
			return errors.New("command argument exceeds size limit")
		}
		total += len(arg)
	}
	if total > maxTotalArgs {
		return errors.New("command exceeds total size limit")
	}
	return nil
}

type limitedBuffer struct {
	bytes.Buffer
	truncated bool
	// stream names this buffer's data for onChunk ("stdout" | "stderr").
	// onChunk, when set, sees every byte written — before the 64 KiB result
	// truncation below, because the console tail keeps its own, larger budget
	// (v2-consolidated.md §6: 256 KiB / 2000 lines per stream). The final
	// Result.Output stays bounded as before.
	stream  string
	onChunk func(stream string, chunk []byte)
}

// ReadFrom shadows the bytes.Buffer.ReadFrom promoted by embedding:
// os/exec copies process output with io.Copy, which prefers io.ReaderFrom.
// The promoted method would fill the buffer directly, bypassing Write —
// and with it both onChunk streaming and the maxOutputBytes truncation.
func (b *limitedBuffer) ReadFrom(r io.Reader) (int64, error) {
	// struct{io.Writer} strips ReaderFrom, forcing io.Copy's chunked Write loop.
	return io.Copy(struct{ io.Writer }{b}, r)
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.onChunk != nil && len(p) > 0 {
		b.onChunk(b.stream, p)
	}
	n := len(p)
	remaining := maxOutputBytes - b.Len()
	if remaining > 0 {
		if len(p) > remaining {
			_, _ = b.Buffer.Write(p[:remaining])
			b.truncated = true
		} else {
			_, _ = b.Buffer.Write(p)
		}
	} else if len(p) > 0 {
		b.truncated = true
	}
	return n, nil
}

// commandOutput merges the two stream buffers into Result.Output the way it
// has always been carried: stdout, then stderr, then the truncation marker.
func commandOutput(stdout, stderr *limitedBuffer) string {
	output := stdout.String()
	if stderr.Len() > 0 {
		if output != "" {
			output += "\n"
		}
		output += stderr.String()
	}
	if stdout.truncated || stderr.truncated {
		output += "\n[output truncated by Agent Kernel]"
	}
	return output
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
