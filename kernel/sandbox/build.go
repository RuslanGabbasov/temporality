package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// sandboxProfileIDPattern mirrors workspace's profile id shape: lowercase
// latin/digits/dash, 2-32 chars — the same pattern travels into local build
// tags, which must be valid docker references.
var sandboxProfileIDPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)

// EmbeddedDockerfile mirrors sandbox/Dockerfile (kernel/sandbox/embedded_test.go
// fails when the two drift). The kernel image does not carry the sandbox/
// directory in its build context, so the Dockerfile travels as this constant:
// first-run onboarding builds the sandbox image from the UI through
// POST /v1/setup/sandbox/build without touching the repository checkout.
const EmbeddedDockerfile = `FROM golang:1.27-alpine
# curl: agents fetch URLs without falling back to hand-written python
# scripts; jq: idiomatic JSON handling for HTTP API responses.
# bash: model-authored heredocs and scripts assume a POSIX-plus shell — plain
# ash breaks them in subtle ways.
# python3: the scripting runtime agents reach for most; its absence forced
# byte-by-byte file surgery via sh.
# ripgrep: fast code search without fragile grep -r invocations.
RUN apk add --no-cache git openssh-client ca-certificates curl jq bash python3 ripgrep
`

// BuildImageTag is the tag the runtime build lands on before pinning.
const BuildImageTag = "temporality-sandbox:latest"

// SysboxImageTag is the tag the sysbox sandbox image lands on before pinning
// (docs/sysbox-sandbox.md §11) — the same temporality-sandbox-* convention as
// the standard and profile tags.
const SysboxImageTag = "temporality-sandbox-sysbox:latest"

// sysboxEntrypointScript is the source of truth of the sysbox image
// entrypoint: the inner-engine boot sequence of a system container
// (docs/sysbox-sandbox.md §4.2). sandbox/sysbox-entrypoint.sh mirrors this
// constant and the image embeds it as base64 — a sync test keeps the file, the
// constant and the decoded payload byte-identical.
//
// The order is fixed and total (§4.2): prepare the writable trees, start the
// inner Docker Engine, wait until it answers, and only then exec the payload —
// the agent must never get control of a system whose engine is still booting.
// A fatal startup problem exits non-zero with a diagnostic; the container dies
// and the outer layer surfaces `docker logs` instead of exec'ing into a broken
// system.
const sysboxEntrypointScript = `#!/bin/sh
# temporality-sysbox-init — the entrypoint of the sysbox sandbox image
# (docs/sysbox-sandbox.md §4.2). One mechanism, one fixed order:
#
#   1. prepare /run, /var/lib/docker and /var/lib/containerd;
#   2. start the inner Docker Engine (dockerd) in the background;
#   3. wait until the unix socket answers 'docker info' (60s budget);
#   4. exec the payload — the one-shot command, or 'sleep infinity' for a
#      keep-alive run container.
#
# This file mirrors the embedded Go constant sysboxEntrypointScript
# (kernel/sandbox/build.go); the image embeds the same script as base64 so a
# stdin-only build needs no build context. A sync test keeps all three copies
# identical.
set -eu

DATA_ROOT=/var/lib/docker
CONTAINERD_ROOT=/var/lib/containerd
SOCKET=/var/run/docker.sock
READY_BUDGET=60

# 1. The outer container runs with a read-only rootfs: only these mounts are
# writable. The daemon's socket and pid files live in /run (tmpfs), and both
# engine state trees live in storage owned by this sandbox (§5.2) — nested
# volumes, images and build cache die with the sandbox, never on the host.
mkdir -p /run /var/run "$DATA_ROOT" "$CONTAINERD_ROOT"

# 2. The engine: a plain unix socket, no TLS (§4.3), the graph under the
# bind-mounted data root. Its stdout/stderr stay attached so 'docker logs'
# carries the daemon's own diagnostics (§10).
dockerd --host="unix://$SOCKET" --data-root="$DATA_ROOT" &
daemon_pid=$!

# 3. Readiness gate: poll the engine itself (never the socket file alone — the
# file appears before the daemon can serve). A dead dockerd fails fast instead
# of waiting out the budget.
deadline=$(( $(date +%s) + READY_BUDGET ))
until docker info >/dev/null 2>&1; do
	if ! kill -0 "$daemon_pid" 2>/dev/null; then
		echo "temporality-sysbox-init: dockerd exited before the engine became ready" >&2
		echo "temporality-sysbox-init: the daemon output above carries the reason" >&2
		exit 1
	fi
	if [ "$(date +%s)" -ge "$deadline" ]; then
		echo "temporality-sysbox-init: inner Docker Engine failed to become ready within ${READY_BUDGET}s" >&2
		echo "temporality-sysbox-init: the daemon output above carries the reason" >&2
		exit 1
	fi
	sleep 1
done

# 4. Hand over: the payload becomes the main process and dies with the
# container. The default keeps a keep-alive container open when the caller
# passed no command.
[ "$#" -gt 0 ] || set -- sleep infinity
exec "$@"
`

// SysboxDockerfile is the embedded build recipe of the sysbox sandbox image
// (docs/sysbox-sandbox.md §11). It is generated deterministically from
// sysboxEntrypointScript — the base64 payload IS the entrypoint — and mirrored
// byte-for-byte by sandbox/Dockerfile.sysbox (the sync test fails on drift).
// The kernel image does not carry the sandbox/ directory in its build context,
// so the entrypoint cannot travel as a file: it is embedded inline and the
// recipe builds from stdin with no build context at all.
var SysboxDockerfile = sysboxDockerfile(sysboxEntrypointScript)

func sysboxDockerfile(entrypoint string) string {
	return `FROM alpine:3.21
# Sysbox sandbox image (docs/sysbox-sandbox.md §4.2, §11): a system container
# with its own inner Docker Engine. The base is a pinned alpine release — its
# frozen package repository fixes the engine/CLI/Compose versions, so rebuilds
# stay reproducible until the pin moves.
# Engine layer: docker (dockerd + docker CLI + containerd for the inner
# engine), docker-cli-compose (the Compose plugin the agent drives its stacks
# with), docker-cli-buildx (BuildKit — RUN --mount=type=cache in operator recipes
# only works under it).
# Shared CLI layer of every sandbox image, in parity with sandbox/Dockerfile
# and EmbeddedDockerfile: git/curl/jq/bash/python3/ripgrep plus the archive
# pair agents reach for.
# Debug toolkit (§17 — a full Linux environment where the agent operates its
# own services): network forensics (dig, ss, nc, socat, tcpdump, openssl),
# process and syscall inspection (ps, lsof, strace), data-store clients for
# the classic compose services (psql/pg_dump, redis-cli, mysql, sqlite3) and
# quick Python test clients (pip, yaml, requests).
RUN apk add --no-cache docker docker-cli-compose docker-cli-buildx git openssh-client ca-certificates curl jq bash python3 py3-pip py3-yaml py3-requests ripgrep unzip tar p7zip vim less tree file procps lsof strace bind-tools iproute2 netcat-openbsd socat openssl tcpdump postgresql-client redis mariadb-client sqlite
# The daemon writes its socket to /var/run/docker.sock (§4.3) while the only
# writable runtime dir is the /run tmpfs — pin the symlink at build time so the
# socket path resolves onto it; both engine state trees pre-exist so the
# read-only rootfs never blocks their bind mounts (§5.2).
RUN mkdir -p /var/lib/docker /var/lib/containerd && rm -rf /var/run && ln -s /run /var/run
# The entrypoint (the inner-engine boot sequence) is embedded as base64: the
# kernel builds this recipe from stdin with no build context (BuildDefinition),
# so COPY cannot reach a sibling file. sandbox/sysbox-entrypoint.sh mirrors the
# embedded script; a sync test keeps script, constant and base64 identical.
RUN echo '` + base64.StdEncoding.EncodeToString([]byte(entrypoint)) + `' | base64 -d > /usr/local/bin/temporality-sysbox-init && chmod +x /usr/local/bin/temporality-sysbox-init
ENTRYPOINT ["/usr/local/bin/temporality-sysbox-init"]
CMD ["sleep", "infinity"]
`
}

// ProfileDefinition is the build recipe of one builtin sandbox profile
// (docs/sandbox-profiles.md §5). Dockerfiles live in code — the kernel image
// does not carry the sandbox/ directory in its build context.
type ProfileDefinition struct {
	Profile    string
	Tag        string
	Dockerfile string
	// RuntimeMode names the runtime contour the recipe serves
	// (docs/sysbox-sandbox.md §2): empty/standard is the classic sandbox image,
	// sysbox renders the nested-Docker template. Default standard.
	RuntimeMode RuntimeMode
}

// ProfileDefinitions maps builtin profile ids to their build recipes. The
// id set mirrors workspace.BuiltinSandboxProfiles; a cmd-level test keeps
// the two catalogs from drifting apart.
func ProfileDefinitions() map[string]ProfileDefinition {
	return map[string]ProfileDefinition{
		"node": {
			Profile: "node",
			Tag:     "temporality-sandbox-node:latest",
			Dockerfile: `FROM node:22-alpine
` + apkTools,
		},
		"python": {
			Profile: "python",
			Tag:     "temporality-sandbox-python:latest",
			Dockerfile: `FROM python:3.12-alpine
` + apkTools,
		},
		"browser-e2e": {
			Profile: "browser-e2e",
			Tag:     "temporality-sandbox-browser-e2e:latest",
			// The official Playwright image ships Node and the matching browser
			// build — assembling the pair by hand (alpine + apk chromium) breaks on
			// every Playwright upgrade.
			Dockerfile: `FROM mcr.microsoft.com/playwright:v1.49.0-jammy
` + aptTools,
		},
	}
}

// apkTools is the shared CLI layer over alpine bases: the base image's own
// comment block (sandbox/Dockerfile) explains each package.
// unzip/tar/p7zip: the office skill pack (docs/builtin-skills.md §2.1) needs
// the archive trio on every profile — the archive skill's whole flow (inspect,
// extract, ZipCrypto passwords via unzip, AES via 7z) depends on them.
// python3+py3-pip: the same pack's bundled scripts (pdf_tool, docx_tool,
// xlsx_tool, pptx_tool, fill_template) are Python — a profile without python
// makes half the pack inert; libraries install through the egress proxy.
const apkTools = `# curl: agents fetch URLs without falling back to hand-written python
# scripts; jq: idiomatic JSON handling for HTTP API responses.
# bash: model-authored heredocs and scripts assume a POSIX-plus shell — plain
# ash breaks them in subtle ways.
# ripgrep: fast code search without fragile grep -r invocations.
# unzip/tar/p7zip + python3/py3-pip: office skill pack baseline (docs/builtin-skills.md).
RUN apk add --no-cache git openssh-client ca-certificates curl jq bash ripgrep unzip tar p7zip python3 py3-pip
`

// aptTools is the same CLI layer for debian-based bases (browser profile).
const aptTools = `# Same CLI layer as the alpine profiles on a debian base.
RUN apt-get update && apt-get install -y --no-install-recommends git openssh-client ca-certificates curl jq bash ripgrep && rm -rf /var/lib/apt/lists/*
`

// buildTimeout bounds the whole docker build: pulling golang:1.27-alpine on a
// slow link is the slow part; the apk layer is small.
const buildTimeout = 15 * time.Minute

// BaseDefinition returns the build recipe of a known base: the three builtin
// profiles plus "base" — the embedded minimal alpine recipe. Custom profiles
// compose on one of these; they never invent a base image.
func BaseDefinition(base string) (ProfileDefinition, bool) {
	if base == "base" {
		return ProfileDefinition{Profile: "base", Tag: BuildImageTag, Dockerfile: EmbeddedDockerfile}, true
	}
	def, ok := ProfileDefinitions()[base]
	return def, ok
}

// validPackageName allows only characters that appear in apk/apt package
// names (lowercase latin, digits, dot, plus, dash, underscore). Names are
// interpolated into the recipe's RUN line, so the allowlist doubles as shell
// injection protection.
var validPackageName = regexp.MustCompile(`^[a-z0-9][a-z0-9.+_-]*$`)

// ValidPackageName reports whether name is a safe OS package name.
func ValidPackageName(name string) bool { return validPackageName.MatchString(name) }

// maxRecipePackages bounds one recipe's extra package list; a sane Dockerfile
// layer never needs more.
const maxRecipePackages = 64

// aptToApkNames maps the Debian/Ubuntu package names models and developers
// reach for by habit onto their alpine equivalents: the apk index has no such
// names, and the build would waste minutes pulling layers before dying with
// a bare «no such package». The custom-profile validator turns every hit
// into an actionable error before any docker call.
var aptToApkNames = map[string]string{
	"golang-go":       "go",
	"docker.io":       "docker-cli",
	"docker-compose":  "docker-cli-compose",
	"build-essential": "build-base",
	"python3-pip":     "py3-pip",
	"python3-venv":    "python3",
	"libssl-dev":      "openssl-dev",
	"libpq-dev":       "postgresql-dev",
	"pkg-config":      "pkgconf",
}

// apkToAptNames is the reverse check for the debian-based browser-e2e base.
var apkToAptNames = map[string]string{
	"go":                 "golang-go",
	"docker-cli":         "docker.io",
	"docker-cli-compose": "docker-compose",
	"build-base":         "build-essential",
	"py3-pip":            "python3-pip",
	"openssl-dev":        "libssl-dev",
	"postgresql-dev":     "libpq-dev",
	"pkgconf":            "pkg-config",
}

// packageManagerMismatch reports the correct name when package is a valid
// name of the OTHER distro: the builtin bases are alpine (apk) except
// browser-e2e (apt), and Debian names are written far more often than alpine
// ones.
func packageManagerMismatch(base, name string) (string, bool) {
	if base == "browser-e2e" {
		if apt, ok := apkToAptNames[name]; ok {
			return apt, true
		}
		return "", false
	}
	if apk, ok := aptToApkNames[name]; ok {
		return apk, true
	}
	return "", false
}

// CustomDefinition composes the build recipe for a custom profile: the base
// recipe plus one extra package-install layer using the base distro's package
// manager. profileID names the local tag so rebuilds overwrite in place.
//
// mode is optional and defaults to standard (docs/sysbox-sandbox.md §2):
// RuntimeSysbox renders the sysbox template instead of the base recipe — the
// base argument is IGNORED then, the sysbox contour always composes on the
// sysbox base, and its packages install with apk like every alpine base.
func CustomDefinition(profileID, base string, packages []string, modes ...RuntimeMode) (ProfileDefinition, error) {
	mode := RuntimeStandard
	if len(modes) > 0 {
		mode = modes[0]
	}
	resolved, err := ParseRuntimeMode(string(mode))
	if err != nil {
		return ProfileDefinition{}, err
	}
	if !sandboxProfileIDPattern.MatchString(profileID) {
		return ProfileDefinition{}, fmt.Errorf("profile id %q does not match %s", profileID, sandboxProfileIDPattern.String())
	}
	if len(packages) > maxRecipePackages {
		return ProfileDefinition{}, fmt.Errorf("too many packages: %d > %d", len(packages), maxRecipePackages)
	}
	if resolved == RuntimeSysbox {
		if err := validateRecipePackages("sysbox", "", packages); err != nil {
			return ProfileDefinition{}, err
		}
		dockerfile := SysboxDockerfile
		if len(packages) > 0 {
			dockerfile += "\n# Extra packages requested by the custom profile.\n" + packageInstallLine("sysbox", packages)
		}
		return ProfileDefinition{
			Profile:     profileID,
			Tag:         "temporality-sandbox-" + profileID + ":latest",
			Dockerfile:  dockerfile,
			RuntimeMode: resolved,
		}, nil
	}
	baseDef, ok := BaseDefinition(base)
	if !ok {
		return ProfileDefinition{}, fmt.Errorf("unknown sandbox base %q", base)
	}
	if err := validateRecipePackages(base, base, packages); err != nil {
		return ProfileDefinition{}, err
	}
	dockerfile := baseDef.Dockerfile
	if len(packages) > 0 {
		dockerfile += "\n# Extra packages requested by the custom profile.\n" + packageInstallLine(base, packages)
	}
	return ProfileDefinition{
		Profile:     profileID,
		Tag:         "temporality-sandbox-" + profileID + ":latest",
		Dockerfile:  dockerfile,
		RuntimeMode: resolved,
	}, nil
}

// validateRecipePackages checks the extra package list before it reaches a
// recipe's RUN line. baseLabel names the base in error messages;
// mismatchBase selects the distro whose names are expected — the sysbox base
// is alpine regardless of what the caller passed, because the base argument is
// ignored for the sysbox contour.
func validateRecipePackages(baseLabel, mismatchBase string, packages []string) error {
	for _, name := range packages {
		if len(name) > 64 || !ValidPackageName(name) {
			return fmt.Errorf("package name %q is not a valid apk/apt package", name)
		}
		if fix, mismatch := packageManagerMismatch(mismatchBase, name); mismatch {
			distro, manager := "alpine", "apk"
			wrong := "Debian (apt)"
			if mismatchBase == "browser-e2e" {
				distro, manager = "debian", "apt"
				wrong = "alpine (apk)"
			}
			return fmt.Errorf("package %q is an %s name and does not exist in %s repositories; the %q base installs with %s — use %q instead", name, wrong, distro, baseLabel, manager, fix)
		}
	}
	return nil
}

// packageInstallLine renders the RUN layer for extra packages. The package
// manager follows the base image's distro: apk for alpine bases, apt for the
// debian browser-e2e image (mirroring the shared CLI layer above).
func packageInstallLine(base string, packages []string) string {
	list := strings.Join(packages, " ")
	switch base {
	case "browser-e2e":
		return "RUN apt-get update && apt-get install -y --no-install-recommends " + list + " && rm -rf /var/lib/apt/lists/*"
	default: // alpine bases: base, node, python
		return "RUN apk add --no-cache " + list
	}
}

// F-06: sanitization of captured docker output. The build/pull/verify log is
// untrusted (a mutable or external FROM can emit anything from a layer), and
// it travels into error messages, server logs and the UI: raw control bytes
// there mean forged log lines (CR overwrite), ANSI escapes rendered in a
// terminal or less, and broken error markup. Every docker output that
// reaches an error text goes through sanitizeDockerOutput exactly once, at
// capture; classification and formatting then work on the sanitized text.
const (
	// dockerOutputLimit caps the docker output embedded in an error message:
	// a runaway build must not blow up server logs or the UI error panel.
	dockerOutputLimit = 16384
	// outputTruncationMarker marks the cut in front of a kept tail. The tail
	// is what gets kept: the build failure summary lives at the end of the
	// log, not at the start.
	outputTruncationMarker = "[output truncated by Agent Kernel; showing the tail]\n"
)

// sanitizeDockerOutput strips everything from captured docker CLI output that
// must never reach an error message or a log line (F-06):
//   - ANSI/VT escape sequences: CSI (ESC [ … final), OSC/DCS/SOS/PM/APC string
//     sequences (terminated by BEL or ST) and the remaining ESC forms;
//   - C0 control bytes except \n and \t, DEL (U+007F) and C1 (U+0080–U+009F);
//   - CR rewrites: \r\n and a lone \r both become \n, so a hostile log cannot
//     overwrite an already rendered line;
//   - invalid UTF-8 byte sequences (dropped, not replaced).
//
// The result is capped at dockerOutputLimit bytes keeping the tail, with a
// truncation marker up front; the cut lands on a rune boundary.
func sanitizeDockerOutput(s string) string {
	s = stripEscapeSequences(s)
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.ToValidUTF8(s, "")
	var kept strings.Builder
	kept.Grow(len(s))
	for _, r := range s {
		// Keep \n and \t, printable ASCII (U+0020–U+007E) and everything
		// above U+009F; drop C0 (except \n/\t), DEL and the C1 range.
		if r == '\n' || r == '\t' || r >= 0x20 && r <= 0x7E || r >= 0xA0 {
			kept.WriteRune(r)
		}
	}
	s = kept.String()
	if len(s) <= dockerOutputLimit {
		return s
	}
	tail := s[len(s)-(dockerOutputLimit-len(outputTruncationMarker)):]
	// The byte cut may split a multi-byte rune; skip continuation bytes so
	// the tail starts at a rune boundary.
	for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
		tail = tail[1:]
	}
	return outputTruncationMarker + tail
}

// stripEscapeSequences removes ANSI/VT escape sequences from s: CSI (ESC [ …
// final byte 0x40–0x7E), the string sequences OSC/DCS/SOS/PM/APC (ESC ] P X
// ^ _ … terminated by BEL or ST) and every other ESC form (optional
// intermediate bytes 0x20–0x2F plus one final byte 0x30–0x7E — covers
// ESC 7, ESC M, ESC ( B, ESC = …). A dangling or malformed ESC tail is
// dropped along with the ESC itself.
func stripEscapeSequences(s string) string {
	if !strings.ContainsRune(s, '\x1b') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] != 0x1b {
			b.WriteByte(s[i])
			i++
			continue
		}
		i++ // consume the ESC itself
		if i >= len(s) {
			break
		}
		switch s[i] {
		case '[': // CSI: parameter/intermediate bytes, then one final byte
			i++
			for i < len(s) && (s[i] < 0x40 || s[i] > 0x7E) {
				i++
			}
			if i < len(s) {
				i++ // the final byte
			}
		case ']', 'P', 'X', '^', '_': // OSC/DCS/SOS/PM/APC string sequence
			i++
			for i < len(s) {
				if s[i] == 0x07 {
					i++
					break
				}
				if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
					i += 2 // ST = ESC \
					break
				}
				i++
			}
		default: // other ESC forms: intermediates then a final byte
			for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2F {
				i++
			}
			if i < len(s) && s[i] >= 0x30 && s[i] <= 0x7E {
				i++
			}
		}
	}
	return b.String()
}

// Package-manager refusal patterns (D4): apk names the missing package as
// «sqlmap (no such package)», apt as «E: Unable to locate package sqlmap».
// The apk pattern is deliberately unanchored: buildkit prefixes every log
// line with a step stamp (#6 0.725 …), so the package name is found as the
// token right before the refusal. A bare build failure is unactionable — the
// operator gets the raw log but not which of the packages (or why) died.
var (
	apkMissingPackage = regexp.MustCompile(`(\S+) \(no such package\)`)
	aptMissingPackage = regexp.MustCompile(`(?m)E: Unable to locate package (\S+)`)
)

// packageInstallFailure turns an apk/apt «no such package» refusal into an
// error that names the package, the base image and the apt↔apk alias when
// the name belongs to the other distro, on top of the build log. The log is
// expected to be already sanitized by sanitizeDockerOutput (F-06): the
// caller captures it once and classification/formatting share that text.
func packageInstallFailure(def ProfileDefinition, output string) error {
	var manager, rawName string
	switch {
	case strings.Contains(output, "unable to select packages"):
		match := apkMissingPackage.FindStringSubmatch(output)
		if match == nil {
			return nil
		}
		manager, rawName = "apk", match[1]
	case aptMissingPackage.MatchString(output):
		manager = "apt"
		rawName = strings.TrimSpace(aptMissingPackage.FindStringSubmatch(output)[1])
	default:
		return nil
	}
	name := strings.TrimSuffix(strings.TrimSuffix(rawName, ":"), ",")
	alias := ""
	if fix, ok := packageManagerAlias(manager, name); ok {
		alias = fmt.Sprintf("; подсказка: %s — имя другой пакетной системы, в %s пакет называется %q", name, manager, fix)
	}
	base := strings.TrimSpace(firstFromImage(def.Dockerfile))
	if base == "" {
		base = def.Profile
	}
	return fmt.Errorf("пакет %q не найден в репозиториях %s базы %q; проверьте имя пакета%s\n\n--- docker build log ---\n%s",
		name, manager, base, alias, output)
}

// packageManagerAlias resolves a name from the other distro's index to its
// equivalent in the manager that failed: apk failures consult the
// Debian→alpine map, apt failures the reverse.
func packageManagerAlias(manager, name string) (string, bool) {
	if manager == "apk" {
		fix, ok := aptToApkNames[name]
		return fix, ok
	}
	fix, ok := apkToAptNames[name]
	return fix, ok
}

// firstFromImage returns the image reference of the first FROM instruction —
// the build's actual base, whether composed from the catalog or typed by the
// operator.
func firstFromImage(dockerfile string) string {
	for _, raw := range strings.Split(dockerfile, "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if strings.ToUpper(fields[0]) != "FROM" {
			continue
		}
		for _, field := range fields[1:] {
			if strings.HasPrefix(field, "--") {
				continue
			}
			return field
		}
	}
	return ""
}

// PreflightSocket proves the daemon socket is usable by the current kernel
// user before a build or run is attempted, and turns the two deployment-level
// failures into instructions an operator can follow straight from the UI:
// a plain Linux host mounts the socket as root:docker, and the kernel's
// non-root user needs the host docker group GID added to the container.
func PreflightSocket(ctx context.Context, binary string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	probe := exec.CommandContext(ctx, binary, "version", "--format", "{{.Server.Version}}")
	var output limitedBuffer
	probe.Stdout, probe.Stderr = &output, &output
	if err := probe.Run(); err != nil {
		return socketError(strings.TrimSpace(sanitizeDockerOutput(output.String())), err, os.Getuid())
	}
	return nil
}

// socketError classifies a failed daemon probe. Testable pure helper.
func socketError(output string, err error, uid int) error {
	first := output
	if idx := strings.IndexAny(output, "\r\n"); idx >= 0 {
		first = output[:idx]
	}
	switch {
	case strings.Contains(output, "permission denied"):
		return fmt.Errorf("docker daemon socket is not accessible for the kernel container user (uid=%d): %s\n"+
			"The entrypoint normally attaches the socket's group automatically — recreate the container with the current image: docker compose up -d --build agent-kernel. "+
			"If it persists, the socket is likely not group-accessible (ls -l /var/run/docker.sock should show srw-rw---- with a group, not 0600), or set TEMPORALITY_DOCKER_GID in .env to that group's GID", uid, first)
	case strings.Contains(output, "Cannot connect to the Docker daemon"), strings.Contains(output, "Is the docker daemon running?"):
		return fmt.Errorf("docker daemon is not reachable from the kernel container: %s\n"+
			"Check that /var/run/docker.sock is mounted into the agent-kernel service", first)
	default:
		return fmt.Errorf("docker daemon probe failed: %w: %s", err, first)
	}
}

// BuildEmbedded builds the embedded Dockerfile with the local Docker daemon
// and returns the digest-pinned reference (temporality-sandbox@sha256:…).
// The build context is the Dockerfile alone, sent over stdin — no host
// directory is ever mounted or sent to the daemon.
func BuildEmbedded(ctx context.Context, binary string) (string, error) {
	return BuildDefinition(ctx, binary, ProfileDefinition{Profile: "base", Tag: BuildImageTag, Dockerfile: EmbeddedDockerfile})
}

// SysboxDefinition is the build recipe of the sysbox sandbox image: the
// nested-Docker system container of docs/sysbox-sandbox.md §4.2. Kept out of
// the profile catalog on purpose — it serves the runtime mode, not a user
// profile.
func SysboxDefinition() ProfileDefinition {
	return ProfileDefinition{Profile: "sysbox", Tag: SysboxImageTag, Dockerfile: SysboxDockerfile, RuntimeMode: RuntimeSysbox}
}

// BuildSysbox builds the sysbox sandbox image with the local Docker daemon and
// returns its digest-pinned reference (temporality-sandbox-sysbox@sha256:…)
// — same stdin-only context, pinning and verification contract as
// BuildEmbedded. The verify probe overrides the entrypoint off (--entrypoint
// true), so probing never boots an inner dockerd.
func BuildSysbox(ctx context.Context, binary string) (string, error) {
	return BuildDefinition(ctx, binary, SysboxDefinition())
}

// BuildDefinition builds one profile recipe: same preflight, stdin-only
// context, digest pinning and --pull=never verification as the base build.
// Every output line feeds the package-level progress registry (the status
// endpoint renders it while the build runs). An operator dockerfile_override
// travels verbatim — the recipe source is whoever composed it (base+packages
// render, or the operator's own text).
func BuildDefinition(ctx context.Context, binary string, def ProfileDefinition) (string, error) {
	if strings.TrimSpace(def.Dockerfile) == "" || strings.TrimSpace(def.Tag) == "" {
		return "", fmt.Errorf("sandbox profile definition is incomplete")
	}
	// Fail closed on an unknown runtime mode instead of building a recipe whose
	// contour nobody can reason about (docs/sysbox-sandbox.md §4.1).
	if _, err := ParseRuntimeMode(string(def.RuntimeMode)); err != nil {
		return "", err
	}
	if err := PreflightSocket(ctx, binary); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, buildTimeout)
	defer cancel()
	// --progress=plain pins the machine-readable "#N [k/total]" step lines the
	// progress parser keys on (a tty would emit the animated variant).
	build := exec.CommandContext(ctx, binary, "build", "--progress=plain", "-t", def.Tag, "-")
	build.Stdin = strings.NewReader(def.Dockerfile)
	var output limitedBuffer
	stdout, pipeErr := build.StdoutPipe()
	if pipeErr != nil {
		return "", pipeErr
	}
	stderr, pipeErr := build.StderrPipe()
	if pipeErr != nil {
		return "", pipeErr
	}
	if err := build.Start(); err != nil {
		return "", fmt.Errorf("sandbox image build: %w", err)
	}
	// Docker writes the build narrative to stderr; stdout carries the tagged
	// digests. Both feed the capture buffer (errors) and the live progress.
	var wg sync.WaitGroup
	scan := func(r io.Reader) {
		defer wg.Done()
		scanner := bufio.NewScanner(r)
		scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for scanner.Scan() {
			line := scanner.Text()
			output.WriteString(line + "\n")
			recordBuildLine(line)
		}
	}
	wg.Add(2)
	go scan(stdout)
	go scan(stderr)
	waitErr := build.Wait()
	wg.Wait()
	if waitErr != nil {
		ctxErr := ctx.Err()
		if ctxErr != nil {
			return "", fmt.Errorf("sandbox image build timed out after %s: %w", buildTimeout, ctxErr)
		}
		// F-06: sanitize exactly once at capture — the classification and
		// both error formats below only ever see the sanitized text.
		log := sanitizeDockerOutput(output.String())
		if actionable := packageInstallFailure(def, log); actionable != nil {
			return "", fmt.Errorf("sandbox image build: %w: %s", waitErr, actionable.Error())
		}
		return "", fmt.Errorf("sandbox image build: %w: %s", waitErr, log)
	}
	ref, err := pinnedRef(ctx, binary, def.Tag)
	if err != nil {
		return "", err
	}
	if err := verifyPinned(ctx, binary, ref); err != nil {
		return "", err
	}
	return ref, nil
}

// ── Build progress registry ─────────────────────────────────────────────────
//
// A cold sandbox build downloads the base image and runs for minutes while
// the UI showed only a silent «Building…». One build runs at a time (the
// docker daemon serializes them anyway), so the registry is a single global
// slot: TryBeginBuild gates new starts, BuildDefinition's output lines feed
// the parser, FinishBuild closes the slot. The status endpoint snapshots it;
// the client polls and renders a progress bar with the log tail.

type BuildProgress struct {
	Running   bool      `json:"running"`
	StartedAt time.Time `json:"started_at,omitempty"`
	Done      bool      `json:"done"`
	Failed    bool      `json:"failed,omitempty"`
	Error     string    `json:"error,omitempty"`
	Image     string    `json:"image,omitempty"`
	// Phase: pull (downloading the base image — the slow part), build (the
	// dockerfile steps), export (writing and pinning the layers).
	Phase     string `json:"phase,omitempty"`
	Step      int    `json:"step,omitempty"`
	Total     int    `json:"total,omitempty"`
	LastLine  string `json:"last_line,omitempty"`
	ElapsedMS int64  `json:"elapsed_ms,omitempty"`
}

const buildLogTail = 30

var (
	buildProgressMu sync.Mutex
	buildProgress   = struct {
		running bool
		started time.Time
		done    bool
		failed  bool
		err     string
		image   string
		phase   string
		step    int
		total   int
		lastLine string
		tail    []string
	}{}
)

// TryBeginBuild claims the single build slot; false = a build is running.
func TryBeginBuild() bool {
	buildProgressMu.Lock()
	defer buildProgressMu.Unlock()
	if buildProgress.running {
		return false
	}
	buildProgress.running = true
	buildProgress.started = time.Now().UTC()
	buildProgress.done, buildProgress.failed, buildProgress.err = false, false, ""
	buildProgress.image, buildProgress.phase = "", "pull"
	buildProgress.step, buildProgress.total = 0, 0
	buildProgress.tail = nil
	return true
}

// FinishBuild closes the slot. Safe to call twice — only the first finish
// after a begin records the outcome.
func FinishBuild(image string, buildErr error) {
	buildProgressMu.Lock()
	defer buildProgressMu.Unlock()
	if !buildProgress.running {
		return
	}
	buildProgress.running = false
	buildProgress.done = true
	buildProgress.failed = buildErr != nil
	if buildErr != nil {
		buildProgress.err = buildErr.Error()
	} else {
		buildProgress.image = image
	}
}

// recordBuildLine folds one docker output line into the progress: phase
// transitions, "#N [k/total]" step markers and the log tail.
func recordBuildLine(line string) {
	line = strings.TrimSpace(line)
	if line == "" {
		return
	}
	buildProgressMu.Lock()
	defer buildProgressMu.Unlock()
	buildProgress.tail = append(buildProgress.tail, line)
	if len(buildProgress.tail) > buildLogTail {
		buildProgress.tail = buildProgress.tail[len(buildProgress.tail)-buildLogTail:]
	}
	buildProgress.lastLine = line
	// A dockerfile step line dominates: it names the phase the build is in
	// right now. Pull/export lines never overwrite a step phase — the base
	// image pull happens BEFORE the steps, the export AFTER them; re-detecting
	// a late pull inside a step phase would flip the bar backwards.
	if m := buildStepRe.FindStringSubmatch(line); m != nil {
		buildProgress.phase = "build"
		buildProgress.step, _ = strconv.Atoi(m[1])
		if total, err := strconv.Atoi(m[2]); err == nil && total > buildProgress.total {
			buildProgress.total = total
		}
		return
	}
	lower := strings.ToLower(line)
	if strings.Contains(lower, "exporting") || strings.Contains(lower, "naming to") {
		buildProgress.phase = "export"
		return
	}
	if strings.Contains(lower, "pull") || strings.Contains(lower, "downloading") || strings.Contains(lower, "extracting") {
		if buildProgress.phase == "" || buildProgress.phase == "pull" {
			buildProgress.phase = "pull"
		}
	}
}

// buildStepRe matches buildkit's step lines: "#12 [2/4] RUN apk add …".
var buildStepRe = regexp.MustCompile(`^#\d+ \[(\d+)/(\d+)\]`)

// BuildProgressSnapshot copies the current progress for the status endpoint;
// elapsed is computed here so the client renders a clock without math.
func BuildProgressSnapshot() BuildProgress {
	buildProgressMu.Lock()
	defer buildProgressMu.Unlock()
	out := BuildProgress{
		Running: buildProgress.running, StartedAt: buildProgress.started,
		Done: buildProgress.done, Failed: buildProgress.failed, Error: buildProgress.err,
		Image: buildProgress.image, Phase: buildProgress.phase,
		Step: buildProgress.step, Total: buildProgress.total,
		LastLine: buildProgress.lastLine,
	}
	if !buildProgress.started.IsZero() {
		out.ElapsedMS = time.Since(buildProgress.started).Milliseconds()
	}
	return out
}

// ImageAvailable reports whether the local Docker store holds the exact
// digest-pinned image (--pull=never runs require it).
func ImageAvailable(ctx context.Context, binary, ref string) bool {
	inspect := exec.CommandContext(ctx, binary, "image", "inspect", ref)
	return inspect.Run() == nil
}

// PullImage pulls an external image reference, resolves it to the local
// digest (repo@sha256:…) and verifies it runs exactly the way the kernel
// will (--pull=never). A mutable tag reference is accepted on pull — the
// point is to pin whatever the tag resolves to today — but the returned
// reference is always digest-pinned, so runs stay reproducible until the
// next explicit pull.
func PullImage(ctx context.Context, binary, reference string) (string, error) {
	reference = strings.TrimSpace(reference)
	if reference == "" {
		return "", fmt.Errorf("image reference is required")
	}
	if err := PreflightSocket(ctx, binary); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, buildTimeout)
	defer cancel()
	pull := exec.CommandContext(ctx, binary, "pull", reference)
	var output limitedBuffer
	pull.Stdout, pull.Stderr = &output, &output
	if err := pull.Run(); err != nil {
		ctxErr := ctx.Err()
		if ctxErr != nil {
			return "", fmt.Errorf("image pull timed out after %s: %w", buildTimeout, ctxErr)
		}
		return "", fmt.Errorf("image pull: %w: %s", err, sanitizeDockerOutput(output.String()))
	}
	// A tag reference needs the local tag→digest resolution; a digest-pinned
	// input is already its own answer but still gets verified below.
	ref := reference
	if !strings.Contains(ref, "@sha256:") {
		pinned, err := pinnedRef(ctx, binary, ref)
		if err != nil {
			return "", err
		}
		ref = pinned
	}
	if err := verifyPinned(ctx, binary, ref); err != nil {
		return "", err
	}
	return ref, nil
}

// pinnedRef resolves a tag to its digest-pinned reference. The repository
// name is derived from the tag (temporality-sandbox-node:latest →
// temporality-sandbox-node), so profile builds pin under their own repo.
func pinnedRef(ctx context.Context, binary, tag string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var out bytes.Buffer
	inspect := exec.CommandContext(ctx, binary, "image", "inspect", "--format", "{{.Id}}", tag)
	inspect.Stdout = &out
	if err := inspect.Run(); err != nil {
		return "", fmt.Errorf("inspect built sandbox image: %w", err)
	}
	digest := strings.TrimSpace(out.String())
	if !strings.HasPrefix(digest, "sha256:") || len(digest) != len("sha256:")+64 {
		return "", fmt.Errorf("unexpected image id %q for %s", digest, tag)
	}
	repo := tag
	if idx := strings.IndexByte(tag, ':'); idx > 0 {
		repo = tag[:idx]
	}
	return repo + "@" + digest, nil
}

// verifyRunArgs builds the verification probe for a pinned reference
// (D7.3): --entrypoint overrides the image's own entrypoint, so the image
// config never executes on the check step — a daemon-like ENTRYPOINT would
// otherwise start running on the host the moment the digest is probed.
// PATH resolution of "true" still happens inside the image (F-05), so the
// probe runs under the full sandbox isolation contour mirrored from the
// runtime flags in docker.go (read-only rootfs, --cap-drop=ALL,
// no-new-privileges, pids-limit, --network=none, an unprivileged user): the
// image's own executable gains nothing beyond an ordinary sandbox run. The
// flags sit before the image, where every docker run flag must stay.
func verifyRunArgs(ref string) []string {
	return []string{"run", "--rm", "--pull=never",
		"--network=none", "--read-only", "--cap-drop=ALL",
		"--security-opt=no-new-privileges",
		"--pids-limit", strconv.Itoa(verifyPidsLimit),
		"--user", verifyUser,
		"--entrypoint", "true", ref}
}

// verifyPidsLimit and verifyUser pin the probe to the runtime defaults
// (docker.go: KERNEL_SANDBOX_PIDS fallback and an unprivileged uid/gid): the
// probe needs no tunables, only the same ceiling as a sandbox run.
const (
	verifyPidsLimit = 512
	verifyUser      = "65534:65534"
)

// verifyPinned proves the digest reference resolves in the local store by
// running it exactly the way the kernel will (--pull=never), with the
// image's entrypoint overridden off.
func verifyPinned(ctx context.Context, binary, ref string) error {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	run := exec.CommandContext(ctx, binary, verifyRunArgs(ref)...)
	var output limitedBuffer
	run.Stdout, run.Stderr = &output, &output
	if err := run.Run(); err != nil {
		return fmt.Errorf("verify built sandbox image %s: %w: %s", ref, err, sanitizeDockerOutput(output.String()))
	}
	return nil
}
