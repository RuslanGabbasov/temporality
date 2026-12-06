package workspace

import (
	"strings"
	"testing"
)

// Runtime-only edits (limits, cache env, socket, name/description) must not
// un-build a profile: «нужна сборка» — только после изменения рецепта.
// The edit form sends no image for recipe profiles (it is build output, not
// a form field), so the update must preserve the stored pin itself.
func TestPrepareSandboxProfileUpdateKeepsImageOnRuntimeEdits(t *testing.T) {
	digest := "registry.local/toolbox@sha256:" + strings.Repeat("a", 64)

	// Recipe profile: resource-only PUT (the form's shape: image empty).
	existing := SandboxProfile{ID: "p1", Name: "Custom", Base: "node", Packages: []string{"git"}, Image: digest}
	incoming := SandboxProfile{ID: "p1", Name: "Custom", Base: "node", Packages: []string{"git"}, Memory: "4g", CPUs: "2"}
	if got := prepareSandboxProfileUpdate(existing, incoming); got.Image != digest {
		t.Errorf("runtime edit un-built the recipe profile: image = %q", got.Image)
	}

	// Recipe change still invalidates the pin.
	changed := SandboxProfile{ID: "p1", Name: "Custom", Base: "node", Packages: []string{"git", "curl"}}
	if got := prepareSandboxProfileUpdate(existing, changed); got.Image != "" {
		t.Errorf("recipe change must clear the pin, got %q", got.Image)
	}

	// Dockerfile-override profile: resource edit keeps the pin, edit does not.
	existing = SandboxProfile{ID: "p2", DockerfileOverride: "FROM alpine", Image: digest}
	incoming = SandboxProfile{ID: "p2", DockerfileOverride: "FROM alpine", ScratchSize: "2g"}
	if got := prepareSandboxProfileUpdate(existing, incoming); got.Image != digest {
		t.Errorf("runtime edit un-built the override profile: image = %q", got.Image)
	}
	incoming = SandboxProfile{ID: "p2", DockerfileOverride: "FROM alpine:3.20"}
	if got := prepareSandboxProfileUpdate(existing, incoming); got.Image != "" {
		t.Errorf("override change must clear the pin, got %q", got.Image)
	}

	// External-image profile: a blank image in a resource PUT keeps the pin…
	existing = SandboxProfile{ID: "p3", Image: digest}
	incoming = SandboxProfile{ID: "p3", Memory: "2g"}
	if got := prepareSandboxProfileUpdate(existing, incoming); got.Image != digest {
		t.Errorf("runtime edit un-built the external profile: image = %q", got.Image)
	}
	// …while an explicit new digest is an intentional re-point.
	other := "registry.local/toolbox@sha256:" + strings.Repeat("b", 64)
	incoming = SandboxProfile{ID: "p3", Image: other}
	if got := prepareSandboxProfileUpdate(existing, incoming); got.Image != other {
		t.Errorf("explicit image swap must land, got %q", got.Image)
	}
}

// A runtime_mode switch is a recipe change (docs/sysbox-sandbox.md §3.1): a
// standard image carries no inner Docker Engine and a sysbox image bakes one
// in, so the pinned digest must be cleared for rebuild — while runtime-only
// edits and old payloads (empty means standard, §12) keep it.
func TestPrepareSandboxProfileUpdateRuntimeMode(t *testing.T) {
	digest := "registry.local/toolbox@sha256:" + strings.Repeat("a", 64)

	// Mode switch in either direction clears the pin, recipe unchanged.
	for existingMode, incomingMode := range map[string]string{"standard": "sysbox", "sysbox": "standard"} {
		existing := SandboxProfile{ID: "p1", Name: "Custom", Base: "node", Packages: []string{"git"}, Image: digest, RuntimeMode: existingMode}
		incoming := SandboxProfile{ID: "p1", Name: "Custom", Base: "node", Packages: []string{"git"}, RuntimeMode: incomingMode}
		if got := prepareSandboxProfileUpdate(existing, incoming); got.Image != "" {
			t.Errorf("runtime_mode %s→%s must clear the pin, got %q", existingMode, incomingMode, got.Image)
		}
	}

	// An old payload with no mode means "standard": a PUT onto a standard
	// profile is not a mode change and keeps the pin.
	existing := SandboxProfile{ID: "p1", Name: "Custom", Base: "node", Image: digest, RuntimeMode: "standard"}
	incoming := SandboxProfile{ID: "p1", Name: "Custom", Base: "node"}
	if got := prepareSandboxProfileUpdate(existing, incoming); got.Image != digest {
		t.Errorf("empty runtime_mode must mean standard and keep the pin, got %q", got.Image)
	}

	// Runtime-only edits on a sysbox profile keep the pin and the mode.
	existing = SandboxProfile{ID: "p1", Name: "Custom", Base: "node", Image: digest, RuntimeMode: "sysbox"}
	incoming = SandboxProfile{ID: "p1", Name: "Custom", Base: "node", RuntimeMode: "sysbox", Memory: "8g", CacheEnv: []string{"NPM_CONFIG_CACHE=/cache/npm"}}
	got := prepareSandboxProfileUpdate(existing, incoming)
	if got.Image != digest {
		t.Errorf("runtime edit un-built the sysbox profile: image = %q", got.Image)
	}
	if got.RuntimeMode != "sysbox" {
		t.Errorf("runtime_mode = %q, want sysbox", got.RuntimeMode)
	}

	// The fold canonicalizes the stored mode: an empty value never lands in
	// the row (the column CHECK knows only standard/sysbox).
	got = prepareSandboxProfileUpdate(SandboxProfile{ID: "p1", Base: "node"}, SandboxProfile{ID: "p1", Base: "node"})
	if got.RuntimeMode != "standard" {
		t.Errorf("folded runtime_mode = %q, want standard", got.RuntimeMode)
	}

	// A builtin keeps its catalog mode and image even when a PUT asks for
	// another runtime — the catalog ships standard recipes only.
	existing = SandboxProfile{ID: "node", Builtin: true, Image: digest, RuntimeMode: "standard"}
	incoming = SandboxProfile{ID: "node", Builtin: true, RuntimeMode: "sysbox"}
	got = prepareSandboxProfileUpdate(existing, incoming)
	if got.Image != digest || got.RuntimeMode != "standard" {
		t.Errorf("builtin runtime_mode must stay locked: image = %q, mode = %q", got.Image, got.RuntimeMode)
	}
}
