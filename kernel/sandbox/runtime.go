package sandbox

// Runtime mode selection (docs/sysbox-sandbox.md §2, §3.1). The mode is a
// property of the sandbox configuration, not a separate provider: both modes
// share the Runner interface, the lifecycle, the filesystem model and the
// network contour — only the way the outer container is launched differs.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// RuntimeMode names the OCI runtime contour of a sandbox container.
type RuntimeMode string

const (
	// RuntimeStandard is the classic Docker container (runc): commands, file
	// work, builds and tests, no Docker daemon inside. Default for every
	// sandbox and every pre-existing configuration (docs/sysbox-sandbox.md §2.1).
	RuntimeStandard RuntimeMode = "standard"
	// RuntimeSysbox launches the outer container through the Sysbox OCI
	// runtime as a system container: it runs its own inner Docker Engine, so
	// the agent gets full Docker CLI / Docker Compose inside its own isolated
	// environment (docs/sysbox-sandbox.md §2.2).
	RuntimeSysbox RuntimeMode = "sysbox"
)

// SysboxRuntimeName is the OCI runtime name registered with the host Docker
// daemon by the Sysbox installation (`--runtime=sysbox-runc`).
const SysboxRuntimeName = "sysbox-runc"

// ParseRuntimeMode normalizes a wire value: the empty string means standard
// (backwards compatibility — pre-existing sandboxes carry no mode and must
// keep their behavior untouched, §12), unknown values are rejected instead of
// silently downgrading the isolation contour.
func ParseRuntimeMode(s string) (RuntimeMode, error) {
	switch RuntimeMode(strings.TrimSpace(s)) {
	case "":
		return RuntimeStandard, nil
	case RuntimeStandard:
		return RuntimeStandard, nil
	case RuntimeSysbox:
		return RuntimeSysbox, nil
	default:
		return "", fmt.Errorf("unknown sandbox runtime mode %q (want %q or %q)", s, RuntimeStandard, RuntimeSysbox)
	}
}

// String renders the wire form (JSON/text) of the mode.
func (m RuntimeMode) String() string {
	if m == "" {
		return string(RuntimeStandard)
	}
	return string(m)
}

// Valid reports whether the mode is one of the known values ("" is valid and
// means standard).
func (m RuntimeMode) Valid() bool {
	_, err := ParseRuntimeMode(string(m))
	return err == nil
}

// MarshalJSON renders the canonical wire form: "" never leaks to clients.
func (m RuntimeMode) MarshalJSON() ([]byte, error) {
	return json.Marshal(m.String())
}

// RuntimeReady verifies that the host infrastructure can serve the requested
// mode before any container is created (docs/sysbox-sandbox.md §4.1). It is
// called at Sandbox Manager startup and on every create; a failure must be a
// controlled, diagnosable error — automatic fallback to another mode is
// forbidden: the agent must never get a different capability or isolation
// level than the one that was requested.
func (d *Docker) RuntimeReady(ctx context.Context, mode RuntimeMode) error {
	resolved, err := ParseRuntimeMode(string(mode))
	if err != nil {
		return err
	}
	if resolved == RuntimeStandard {
		// The default OCI runtime is part of every Docker installation.
		return nil
	}
	// Sysbox: the host daemon must advertise the sysbox-runc OCI runtime.
	probe, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probe, d.Binary, "info", "--format", "{{json .Runtimes}}")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("sandbox runtime %q: probe host docker daemon: %w%s", resolved, err, commandTail(out))
	}
	var runtimes map[string]json.RawMessage
	if err := json.Unmarshal(out, &runtimes); err != nil {
		return fmt.Errorf("sandbox runtime %q: parse docker info runtimes: %w%s", resolved, err, commandTail(out))
	}
	if _, ok := runtimes[SysboxRuntimeName]; !ok {
		names := make([]string, 0, len(runtimes))
		for name := range runtimes {
			names = append(names, name)
		}
		return fmt.Errorf("sandbox runtime %q requested, but the host docker daemon has no %q OCI runtime registered (available: %s) — install Sysbox or create the sandbox with runtime_mode %q; automatic fallback is forbidden",
			resolved, SysboxRuntimeName, strings.Join(names, ", "), RuntimeStandard)
	}
	return nil
}

// ErrHostSocketForbidden is returned when a request asks for the host Docker
// socket in a mode that must own its socket exclusively (docs/sysbox-sandbox.md
// §4.3: the inner /var/run/docker.sock belongs to the inner engine alone).
var ErrHostSocketForbidden = errors.New("host docker socket passthrough is forbidden in this runtime mode: the sandbox runs its own inner Docker Engine")

// commandTail renders a bounded tail of combined output for error context.
func commandTail(out []byte) string {
	const max = 512
	s := strings.TrimSpace(string(out))
	if s == "" {
		return ""
	}
	if len(s) > max {
		s = s[len(s)-max:]
	}
	return ": " + s
}
