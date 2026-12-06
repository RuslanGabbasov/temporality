package sandbox

import (
	"context"
	"encoding/base64"
	"os"
	"regexp"
	"strings"
	"testing"
)

// The sysbox recipe has three copies that must never drift: the file the
// operator builds (sandbox/Dockerfile.sysbox), the constant the kernel builds
// from (SysboxDockerfile), and the entrypoint payload inside the base64 blob —
// the script the image actually executes (sandbox/sysbox-entrypoint.sh mirrors
// sysboxEntrypointScript). When they drift, one build path ships a different
// sandbox than the other with no visible failure.
func TestSysboxDockerfileMatchesFile(t *testing.T) {
	if os.Getenv("KERNEL_SANDBOX_SKIP_FILE_SYNC") != "" {
		t.Skip("file sync check disabled")
	}
	raw, err := os.ReadFile("../../sandbox/Dockerfile.sysbox")
	if err != nil {
		t.Skipf("sandbox/Dockerfile.sysbox not available: %v", err)
	}
	if got := strings.TrimSpace(string(raw)); got != strings.TrimSpace(SysboxDockerfile) {
		t.Fatalf("sandbox/Dockerfile.sysbox and kernel/sandbox SysboxDockerfile drifted:\n--- file ---\n%s\n--- embedded ---\n%s", got, SysboxDockerfile)
	}
}

func TestSysboxEntrypointMatchesFile(t *testing.T) {
	if os.Getenv("KERNEL_SANDBOX_SKIP_FILE_SYNC") != "" {
		t.Skip("file sync check disabled")
	}
	raw, err := os.ReadFile("../../sandbox/sysbox-entrypoint.sh")
	if err != nil {
		t.Skipf("sandbox/sysbox-entrypoint.sh not available: %v", err)
	}
	if got := strings.TrimSpace(string(raw)); got != strings.TrimSpace(sysboxEntrypointScript) {
		t.Fatalf("sandbox/sysbox-entrypoint.sh and kernel/sandbox sysboxEntrypointScript drifted:\n--- file ---\n%s\n--- embedded ---\n%s", got, sysboxEntrypointScript)
	}
}

// sysboxEmbeddedPayload pulls the base64 blob out of the recipe's RUN line.
var sysboxEmbeddedPayload = regexp.MustCompile(`echo '([A-Za-z0-9+/=]*)' \| base64 -d`)

func TestSysboxDockerfileEmbedsEntrypoint(t *testing.T) {
	match := sysboxEmbeddedPayload.FindStringSubmatch(SysboxDockerfile)
	if match == nil {
		t.Fatal("the sysbox recipe carries no base64 entrypoint payload")
	}
	decoded, err := base64.StdEncoding.DecodeString(match[1])
	if err != nil {
		t.Fatalf("the embedded payload is not base64: %v", err)
	}
	if string(decoded) != sysboxEntrypointScript {
		t.Fatalf("the embedded payload drifted from sysboxEntrypointScript:\n--- decoded ---\n%s\n--- constant ---\n%s", decoded, sysboxEntrypointScript)
	}
	// The recipe builds from stdin with no build context (BuildDefinition):
	// COPY/ADD without a --from cannot work and must never appear.
	for _, line := range strings.Split(SysboxDockerfile, "\n") {
		instruction := strings.ToUpper(strings.TrimSpace(line))
		if strings.HasPrefix(instruction, "COPY") || strings.HasPrefix(instruction, "ADD") {
			t.Fatalf("a stdin-only build has no context — %q cannot work", line)
		}
	}
}

// The sysbox contour always composes on the sysbox base — the base argument is
// ignored (docs/sysbox-sandbox.md §4.2) and packages install with apk like any
// alpine base.
func TestCustomDefinitionSysboxRendersSysboxBase(t *testing.T) {
	def, err := CustomDefinition("qa-docker", "browser-e2e", []string{"make"}, RuntimeSysbox)
	if err != nil {
		t.Fatal(err)
	}
	if def.RuntimeMode != RuntimeSysbox || def.Tag != "temporality-sandbox-qa-docker:latest" {
		t.Fatalf("unexpected definition identity: %#v", def)
	}
	if !strings.HasPrefix(def.Dockerfile, "FROM alpine:3.21") {
		t.Fatalf("the base must be ignored for the sysbox contour:\n%s", def.Dockerfile)
	}
	if !strings.Contains(def.Dockerfile, "apk add --no-cache make") {
		t.Fatalf("packages install through the sysbox base's package manager:\n%s", def.Dockerfile)
	}
	if !strings.Contains(def.Dockerfile, "temporality-sysbox-init") {
		t.Fatal("the composed recipe must keep the embedded entrypoint")
	}
	// A debian name on the (always alpine) sysbox base is rejected up front,
	// with the apk equivalent named.
	if _, err := CustomDefinition("qa-docker", "", []string{"build-essential"}, RuntimeSysbox); err == nil || !strings.Contains(err.Error(), `"build-base"`) {
		t.Fatalf("expected the apk equivalent in the error, got %v", err)
	}
	// An unknown mode refuses — no recipe is composed for it.
	if _, err := CustomDefinition("qa-docker", "base", nil, "kvm"); err == nil {
		t.Fatal("an unknown runtime mode must refuse")
	}

	// Standard composition stays exactly what it was (§12).
	std, err := CustomDefinition("qa-tools", "python", []string{"gcc"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(std.Dockerfile, "FROM python:3.12-alpine") || !strings.Contains(std.Dockerfile, "apk add --no-cache gcc") {
		t.Fatalf("standard composition changed:\n%s", std.Dockerfile)
	}
	if strings.Contains(std.Dockerfile, "temporality-sysbox-init") {
		t.Fatal("standard recipes must not grow the sysbox entrypoint")
	}
}

// A dockerfile_override is used as-is — the operator owns the recipe — and the
// mode only rides along as metadata.
func TestOverrideDefinitionKeepsOperatorRecipeVerbatim(t *testing.T) {
	def, err := OverrideDefinition("op-recipe", "FROM alpine:3.21\n", RuntimeSysbox)
	if err != nil {
		t.Fatal(err)
	}
	if def.Dockerfile != "FROM alpine:3.21\n" {
		t.Fatalf("the operator recipe must travel verbatim, got %q", def.Dockerfile)
	}
	if def.RuntimeMode != RuntimeSysbox {
		t.Fatalf("the mode must ride along as metadata, got %q", def.RuntimeMode)
	}
	if _, err := OverrideDefinition("op-recipe", "FROM alpine:3.21\n", "kvm"); err == nil {
		t.Fatal("an unknown runtime mode must refuse")
	}
}

// The build path refuses an unknown mode before any docker call.
func TestBuildDefinitionRejectsUnknownRuntimeMode(t *testing.T) {
	_, err := BuildDefinition(context.Background(), "/nonexistent/docker", ProfileDefinition{
		Profile: "x", Tag: "temporality-sandbox-x:latest", Dockerfile: "FROM alpine:3.21\n", RuntimeMode: "kvm",
	})
	if err == nil || !strings.Contains(err.Error(), "runtime mode") {
		t.Fatalf("expected the mode refusal before any docker call, got %v", err)
	}
}

func TestSysboxDefinition(t *testing.T) {
	def := SysboxDefinition()
	if def.Profile != "sysbox" || def.Tag != SysboxImageTag || def.RuntimeMode != RuntimeSysbox {
		t.Fatalf("unexpected sysbox definition identity: %#v", def)
	}
	if def.Dockerfile != SysboxDockerfile {
		t.Fatal("the sysbox definition must build the embedded recipe")
	}
}
