package main

// Inbound pipeline (docs/inbound-messages.md): initiative channel messages
// are registered durably, deduplicated and rejected politely where the
// closed world says so — then served by the conversation runtime
// (docs/conversational-runtime-refactoring.md §12.5). The legacy intake
// engine (the "intake" system project, its classification agent and its
// dialog tools) is gone: routing is assistant-first and background work
// goes through start_background_task.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/observation"
	"github.com/temporality-project/temporality/workspace"
)

// IntakeProjectID is a HISTORICAL anchor, nothing more: the retired intake
// engine executed its runs in this system project, so legacy rows
// (workspace_run.project_id, open human_request asks) still reference it.
// No code creates it or starts work in it — the references keep old runs
// addressable and old asks answerable while they drain.
const IntakeProjectID = "intake"

// hasUserProjects reports whether the installation has at least one
// user-created project (the retired system "intake" project must not count
// as "already set up" — rows from old installs linger archived).
func hasUserProjects(projects []workspace.Project) bool {
	for _, p := range projects {
		if p.ID != IntakeProjectID {
			return true
		}
	}
	return false
}

// inboundExpiryTTL bounds how long a message may sit in received/clarifying
// before the lazy sweep expires it (docs/inbound-messages.md §6.1): longer
// than any reasonable clarification dialog, shorter than forever.
const inboundExpiryTTL = 48 * time.Hour

// intakeEventEnqueuer journals the inbound pipeline's lifecycle events
// (intake.received / intake.rejected …) to the durable observation stream —
// the administrative trace of what the pipeline accepted, refused and why.
func intakeEventEnqueuer(enqueue func(context.Context, observation.Event) error, sourceID string) func(context.Context, string, agent.InboundMessage, string, map[string]any) {
	return func(ctx context.Context, eventType string, message agent.InboundMessage, senderUserID string, data map[string]any) {
		if data == nil {
			data = map[string]any{}
		}
		data["message_id"] = message.ID
		data["channel"] = message.Channel
		data["sender"] = message.Sender
		data["room"] = message.ChatID
		if senderUserID != "" {
			data["sender_user_id"] = senderUserID
		}
		event := observation.Event{
			Schema: observation.Schema, EventID: eventType + "/" + message.Channel + "/" + message.ID,
			OccurredAt: time.Now().UTC(),
			Source:     observation.Source{ID: sourceID, Integration: "temporality-agent-kernel", Version: "0.1"},
			Context:    observation.Context{Project: IntakeProjectID, Actor: observation.Actor{ID: senderUserID, Type: "human"}},
			Type:       eventType, Data: data,
		}
		if err := enqueue(ctx, event); err != nil {
			// Losing a pipeline event degrades observability, not correctness.
			_ = err
		}
	}
}

// senderUser loads the workspace user behind the closed-world sender match.
func senderUser(ctx context.Context, ws *workspace.Store, userID string) (workspace.User, error) {
	user, err := ws.GetUser(ctx, userID)
	if err != nil {
		return user, err
	}
	if !user.Active {
		return user, fmt.Errorf("user %q is not active", userID)
	}
	return user, nil
}

// intakeEnabledFromEnv reads the pipeline switch: the loop records and
// rejects messages even when disabled, but never processes them further.
func intakeEnabledFromEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("KERNEL_INTAKE_ENABLED"))) {
	case "false", "0", "off", "no":
		return false
	}
	return true
}

// intakeRatePerHourFromEnv caps a sender's initiative messages per hour
// (docs/inbound-messages.md §12 phase 4); 0 disables the check.
func intakeRatePerHourFromEnv() int {
	raw := strings.TrimSpace(os.Getenv("KERNEL_INTAKE_MAX_PER_HOUR"))
	if raw == "" {
		return 10
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil || parsed < 0 {
		return 10
	}
	return parsed
}

// intakeRetentionDaysFromEnv is how long message bodies live before the
// retention sweep scrubs them (PII); 0 = keep forever.
func intakeRetentionDaysFromEnv() int {
	raw := strings.TrimSpace(os.Getenv("KERNEL_INTAKE_RETENTION_DAYS"))
	if raw == "" {
		return 30
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil || parsed < 0 {
		return 30
	}
	return parsed
}

// sweepInboundRetention is the lazy inbound hygiene both inbox handlers run
// before listing: expiry of unrouted messages (docs/inbound-messages.md §6.1)
// and the PII body scrub past the retention window (§12 phase 4) — bodies are
// blanked, the rows stay as the audit chain. An unvisited inbox retires
// slowly, which is fine: nothing reads those rows either.
func sweepInboundRetention(ctx context.Context, ws *workspace.Store, log *slog.Logger) {
	if err := ws.ExpireStaleInboundMessages(ctx, inboundExpiryTTL); err != nil {
		log.Warn("sweep inbound messages", "error", err)
	}
	if days := intakeRetentionDaysFromEnv(); days > 0 {
		retired, rErr := ws.RetireInboundMessages(ctx, time.Now().UTC().AddDate(0, 0, -days))
		if rErr != nil {
			log.Warn("retire inbound messages", "error", rErr)
		} else if len(retired) > 0 {
			// Staged attachments were kept for the audit trail; with the body
			// gone they are PII without a purpose. Inbox copies inside projects
			// are work artifacts and stay.
			if root, sErr := sandboxRoot(); sErr == nil {
				for _, id := range retired {
					_ = os.RemoveAll(filepath.Join(root, "inbound", inboundStagingKey(id)))
				}
			}
			log.Info("retired inbound messages", "count", len(retired))
		}
	}
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dest any) error {
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(dest)
}
