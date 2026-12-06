package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/kernel/sandbox"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

// Sandbox profile registry routes (docs/sandbox-profiles.md §6): list with
// local availability, custom create/update/delete and builtin image build.
// Building an image changes what model-authored commands may execute, so
// builds are writer-only and audited.

// sandboxProfileStore is the storage surface this router needs;
// *workspace.Store satisfies it and tests provide fakes.
type sandboxProfileStore interface {
	ListSandboxProfiles(ctx context.Context) ([]workspace.SandboxProfile, error)
	GetSandboxProfile(ctx context.Context, id string) (workspace.SandboxProfile, error)
	CreateSandboxProfile(ctx context.Context, p *workspace.SandboxProfile) error
	UpdateSandboxProfile(ctx context.Context, p workspace.SandboxProfile) error
	SetSandboxProfileImage(ctx context.Context, id, image string) error
	SetCustomProfileImage(ctx context.Context, id, image string) error
	SetExternalProfileImage(ctx context.Context, id, image string) error
	DeleteSandboxProfile(ctx context.Context, id string) error
	RecordAccessAudit(ctx context.Context, actor, action, entityKind, entityID string, details map[string]any) error
}

// sandboxProfileOutbox is the durable-outbox surface for registry events.
type sandboxProfileOutbox interface {
	Enqueue(context.Context, observation.Event) error
}

// sandboxProfileBuilders abstracts the docker-facing operations: availability
// probing and image builds. Production wires the real docker binary; tests
// stub both.
type sandboxProfileBuilders interface {
	ImageAvailable(ctx context.Context, ref string) bool
	Build(ctx context.Context, def sandbox.ProfileDefinition) (string, error)
	Pull(ctx context.Context, reference string) (string, error)
}

type dockerProfileBuilder struct {
	binary string
}

func (b dockerProfileBuilder) ImageAvailable(ctx context.Context, ref string) bool {
	return sandbox.ImageAvailable(ctx, b.binary, ref)
}

func (b dockerProfileBuilder) Build(ctx context.Context, def sandbox.ProfileDefinition) (string, error) {
	return sandbox.BuildDefinition(ctx, b.binary, def)
}

func (b dockerProfileBuilder) Pull(ctx context.Context, reference string) (string, error) {
	return sandbox.PullImage(ctx, b.binary, reference)
}

func sandboxDockerBinary() string {
	if v := os.Getenv("KERNEL_DOCKER_BINARY"); v != "" {
		return v
	}
	return "docker"
}

// sandboxProfileView is the API shape: a registry row plus the local
// availability flag (the image exists in the docker store — --pull=never
// runs require it).
type sandboxProfileView struct {
	workspace.SandboxProfile
	Available bool `json:"available"`
}

func emitSandboxProfileEvent(ctx context.Context, events sandboxProfileOutbox, eventType, profileID string, data map[string]any) {
	if events == nil {
		return
	}
	item := observation.Event{
		Schema:     observation.Schema,
		EventID:    fmt.Sprintf("sandbox-profile/%s/%s/%d", profileID, eventType, time.Now().UnixNano()),
		OccurredAt: time.Now().UTC(),
		Source:     observation.Source{ID: "workspace", Integration: "agent-kernel", Version: "1"},
		Context:    observation.Context{Actor: observation.Actor{ID: "workspace", Type: "system"}},
		Type:       eventType,
		Data:       data,
	}
	if err := events.Enqueue(ctx, item); err != nil {
		slog.Warn("emit sandbox profile event", "profile", profileID, "type", eventType, "error", err)
	}
}

func writeSandboxProfileError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, workspace.ErrNotFound):
		writeError(w, 404, err)
	case errors.Is(err, workspace.ErrProfileBuiltin):
		writeError(w, 409, err)
	case errors.Is(err, workspace.ErrProfileInUse):
		writeError(w, 409, err)
	case errors.Is(err, workspace.ErrProfileUnprocessable):
		// Recipe-source violations (D2.1/D2.4): the request is well-formed
		// but semantically inconsistent — explicit 422, never a silent fix.
		writeError(w, 422, err)
	default:
		writeError(w, 400, err)
	}
}

// RegisterSandboxProfileRoutes mounts the profile registry API.
func RegisterSandboxProfileRoutes(mux *http.ServeMux, gate *controlplane.Gate, ws sandboxProfileStore, events sandboxProfileOutbox, builders sandboxProfileBuilders) {
	mux.HandleFunc("GET /v1/workspace/sandbox-profiles", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleReader) {
			return
		}
		profiles, err := ws.ListSandboxProfiles(r.Context())
		if err != nil {
			writeError(w, 500, err)
			return
		}
		views := make([]sandboxProfileView, 0, len(profiles))
		for _, p := range profiles {
			available := p.Image != "" && builders.ImageAvailable(r.Context(), p.Image)
			views = append(views, sandboxProfileView{SandboxProfile: p, Available: available})
		}
		writeJSON(w, 200, map[string]any{"profiles": views})
	})

	mux.HandleFunc("POST /v1/workspace/sandbox-profiles", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var p workspace.SandboxProfile
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&p); err != nil {
			writeError(w, 400, err)
			return
		}
		if err := ws.CreateSandboxProfile(r.Context(), &p); err != nil {
			writeSandboxProfileError(w, err)
			return
		}
		actor := requestSubject(r)
		_ = ws.RecordAccessAudit(r.Context(), actor, workspace.AuditSandboxProfileCreated, "sandbox_profile", p.ID, map[string]any{"image": p.Image, "runtime_mode": p.RuntimeMode})
		emitSandboxProfileEvent(r.Context(), events, "sandbox.profile.created", p.ID, map[string]any{"profile": p.ID, "by": actor, "image": p.Image, "runtime_mode": p.RuntimeMode})
		writeJSON(w, 201, p)
	})

	mux.HandleFunc("PUT /v1/workspace/sandbox-profiles/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var p workspace.SandboxProfile
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&p); err != nil {
			writeError(w, 400, err)
			return
		}
		p.ID = r.PathValue("id")
		if err := ws.UpdateSandboxProfile(r.Context(), p); err != nil {
			writeSandboxProfileError(w, err)
			return
		}
		actor := requestSubject(r)
		// The audit shows the canonical mode ("" is "standard", docs/sysbox-
		// sandbox.md §12) — what actually landed, not the raw request form.
		runtimeMode, _ := sandbox.ParseRuntimeMode(p.RuntimeMode)
		_ = ws.RecordAccessAudit(r.Context(), actor, workspace.AuditSandboxProfileUpdated, "sandbox_profile", p.ID, map[string]any{"image": p.Image, "memory": p.Memory, "cpus": p.CPUs, "runtime_mode": runtimeMode.String()})
		emitSandboxProfileEvent(r.Context(), events, "sandbox.profile.updated", p.ID, map[string]any{"profile": p.ID, "by": actor, "image": p.Image, "memory": p.Memory, "cpus": p.CPUs, "runtime_mode": runtimeMode.String()})
		// Respond with the stored row: a builtin PUT carries only resource
		// overrides, the merged identity lives in the store.
		updated, err := ws.GetSandboxProfile(r.Context(), p.ID)
		if err != nil {
			writeSandboxProfileError(w, err)
			return
		}
		writeJSON(w, 200, updated)
	})

	mux.HandleFunc("DELETE /v1/workspace/sandbox-profiles/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		id := r.PathValue("id")
		if err := ws.DeleteSandboxProfile(r.Context(), id); err != nil {
			writeSandboxProfileError(w, err)
			return
		}
		actor := requestSubject(r)
		_ = ws.RecordAccessAudit(r.Context(), actor, workspace.AuditSandboxProfileDeleted, "sandbox_profile", id, nil)
		emitSandboxProfileEvent(r.Context(), events, "sandbox.profile.deleted", id, map[string]any{"profile": id, "by": actor})
		writeJSON(w, 200, map[string]any{"deleted": id})
	})

	mux.HandleFunc("POST /v1/workspace/sandbox-profiles/preview", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		var req struct {
			Base               string   `json:"base"`
			Packages           []string `json:"packages"`
			DockerfileOverride string   `json:"dockerfile_override"`
			// RuntimeMode (docs/sysbox-sandbox.md §3.1) rides along so the
			// preview shows the recipe a mode-aware build would actually run.
			RuntimeMode string `json:"runtime_mode"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		// Runtime mode (docs/sysbox-sandbox.md §3.1): parsed fail-closed at the
		// boundary — an unknown value is a 422, never a silent fallback to the
		// standard contour. It travels into the definition so the preview shows
		// the recipe a mode-aware build would actually run (a sysbox build
		// renders the nested-Docker template, §4.2).
		mode, err := sandbox.ParseRuntimeMode(req.RuntimeMode)
		if err != nil {
			writeError(w, 422, err)
			return
		}
		// The composed recipe without touching Docker: the layer-builder UI
		// shows the operator exactly what a build would produce (docs/
		// sandbox-profiles.md §5.1) before any image exists. An operator
		// override (D1) travels verbatim through the same strict validation
		// and is echoed back only when valid.
		if strings.TrimSpace(req.DockerfileOverride) != "" {
			if strings.TrimSpace(req.Base) != "" || len(req.Packages) > 0 {
				writeError(w, 422, errors.New("dockerfile_override excludes base and packages — preview one recipe source at a time"))
				return
			}
			def, err := sandbox.OverrideDefinition("preview", req.DockerfileOverride, mode)
			if err != nil {
				writeError(w, 422, err)
				return
			}
			writeJSON(w, 200, map[string]any{"dockerfile": def.Dockerfile})
			return
		}
		def, err := sandbox.CustomDefinition("preview", req.Base, req.Packages, mode)
		if err != nil {
			writeError(w, 422, err)
			return
		}
		writeJSON(w, 200, map[string]any{"dockerfile": def.Dockerfile})
	})

	mux.HandleFunc("POST /v1/workspace/sandbox-profiles/{id}/pull", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		id := r.PathValue("id")
		var req struct {
			Reference string `json:"reference"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, 400, err)
			return
		}
		profile, err := ws.GetSandboxProfile(r.Context(), id)
		if err != nil {
			writeSandboxProfileError(w, err)
			return
		}
		if profile.Builtin || profile.Base != "" {
			writeError(w, 409, fmt.Errorf("profile %q composes on a recipe; use build, not pull", id))
			return
		}
		pullCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 20*time.Minute)
		defer cancel()
		ref, err := builders.Pull(pullCtx, req.Reference)
		if err != nil {
			writeError(w, 502, err)
			return
		}
		if err := ws.SetExternalProfileImage(r.Context(), id, ref); err != nil {
			writeSandboxProfileError(w, err)
			return
		}
		actor := requestSubject(r)
		_ = ws.RecordAccessAudit(r.Context(), actor, workspace.AuditSandboxProfileBuilt, "sandbox_profile", id, map[string]any{"image": ref, "pulled": true})
		emitSandboxProfileEvent(r.Context(), events, "sandbox.profile.built", id, map[string]any{"profile": id, "image": ref, "by": actor, "pulled": true})
		updated, gErr := ws.GetSandboxProfile(r.Context(), id)
		if gErr != nil {
			writeError(w, 500, gErr)
			return
		}
		writeJSON(w, 200, updated)
	})

	mux.HandleFunc("POST /v1/workspace/sandbox-profiles/{id}/build", func(w http.ResponseWriter, r *http.Request) {
		if !gate.Allow(w, r, controlplane.RoleWriter) {
			return
		}
		id := r.PathValue("id")
		custom := false
		def, ok := sandbox.ProfileDefinitions()[id]
		if !ok {
			// Not a builtin recipe: a custom profile may compose on a known
			// base; anything else references an external image and has nothing
			// to build locally.
			profile, err := ws.GetSandboxProfile(r.Context(), id)
			if err != nil {
				writeSandboxProfileError(w, err)
				return
			}
			if profile.Base == "" && strings.TrimSpace(profile.DockerfileOverride) == "" {
				writeError(w, 409, fmt.Errorf("profile %q has no build recipe; set its image reference directly", id))
				return
			}
			// Runtime mode (docs/sysbox-sandbox.md §3.1) rides into the build
			// definition: the constructors parse it fail-closed (a 422 on junk,
			// no silent fallback) and a sysbox definition renders the nested-
			// Docker template (§4.2) — a standard build must not.
			mode, err := sandbox.ParseRuntimeMode(profile.RuntimeMode)
			if err != nil {
				writeError(w, 422, err)
				return
			}
			if strings.TrimSpace(profile.DockerfileOverride) != "" {
				// Operator recipe (D1): the exact stored text, same strict
				// validation, same tag convention as composed recipes.
				def, err = sandbox.OverrideDefinition(profile.ID, profile.DockerfileOverride, mode)
				if err != nil {
					writeError(w, 422, err)
					return
				}
			} else {
				def, err = sandbox.CustomDefinition(profile.ID, profile.Base, profile.Packages, mode)
				if err != nil {
					writeError(w, 422, err)
					return
				}
			}
			custom = true
		}
		// One docker build at a time across the base and profile surfaces: the
		// progress registry is a single slot, and the daemon serializes builds
		// anyway. The response stays synchronous (digest or error) — the build
		// simply records its progress for the status endpoint while running.
		if !sandbox.TryBeginBuild() {
			writeError(w, 409, errors.New("a sandbox image build is already running"))
			return
		}
		// The build outlives the HTTP request: clients time out in seconds
		// while a cold docker build runs for minutes. WithoutCancel keeps it
		// running to completion — the digest lands in the row and the next
		// status poll reports the profile ready.
		buildCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 20*time.Minute)
		defer cancel()
		ref, buildErr := builders.Build(buildCtx, def)
		sandbox.FinishBuild(ref, buildErr)
		if buildErr != nil {
			writeError(w, 500, buildErr)
			return
		}
		var err error
		if custom {
			err = ws.SetCustomProfileImage(r.Context(), id, ref)
		} else {
			err = ws.SetSandboxProfileImage(r.Context(), id, ref)
		}
		if err != nil {
			writeSandboxProfileError(w, err)
			return
		}
		actor := requestSubject(r)
		_ = ws.RecordAccessAudit(r.Context(), actor, workspace.AuditSandboxProfileBuilt, "sandbox_profile", id, map[string]any{"image": ref, "recipe": !custom})
		emitSandboxProfileEvent(r.Context(), events, "sandbox.profile.built", id, map[string]any{"profile": id, "image": ref, "by": actor, "recipe": !custom})
		updated, err := ws.GetSandboxProfile(r.Context(), id)
		if err != nil {
			writeError(w, 500, err)
			return
		}
		writeJSON(w, 200, updated)
	})
}
