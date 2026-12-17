package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/workspace"
)

// ── Live console of run_command (GET /v1/agent/console/…) ────────────────────
//
// The backend of the trace-rework special scenario (docs/specs/
// trassirovka-vkladka-zapuski/v2-consolidated.md §6): the Runs tab's
// expanded run_command row watches stdout/stderr while the command runs and
// reads the tail afterwards. The bytes live only in the in-memory registry
// (agent.Console) inside the kernel process — §11.1 defers persistent
// storage by customer decision, so nothing here writes to the journal, the
// database or files. Authorization mirrors GET /v1/agent/runs: the project
// query parameter is mandatory and the control-plane gate checks the reader
// role plus the principal's project scope (AllowQuery's exact checks for a
// non-empty project).

type consoleDeps struct {
	console *agent.Console
	gate    *controlplane.Gate
	// audit — необязательный журнал аудита чувствительного чтения (§5.3):
	// *workspace.Store.RecordAccessAudit. nil (например, пока точка врезки в
	// main.go не подключена) — аудит тихо пропускается, чтение не блокируется.
	audit func(ctx context.Context, actor, action, entityKind, entityID string, details map[string]any) error
}

// registerConsoleRoutes mounts:
//   - GET /v1/agent/console/{operationID}?project=…   — JSON tail snapshot
//     (включая last_seq/oldest_seq — cursor потока, §9.1);
//   - GET /v1/agent/console/{operationID}/stream?project=…&tail=…&from_seq=…
//     — SSE frames event: stdout|stderr|dropped|done, data: {"chunk": …,
//     "seq": …}. from_seq — продолжение потока с курсора после переподключения
//     (§9.1): дубли исключены позиционно, потеря чанков честно маркируется
//     фреймом dropped {"from_seq","to_seq","dropped"}.
func registerConsoleRoutes(mux *http.ServeMux, deps consoleDeps) {
	mux.HandleFunc("GET /v1/agent/console/{operationID}", func(w http.ResponseWriter, r *http.Request) {
		project, ok := consoleProject(w, r, deps.gate)
		if !ok {
			return
		}
		state, found := deps.console.Snapshot(project, r.PathValue("operationID"))
		if !found {
			writeError(w, 404, fmt.Errorf("no console for operation %q in project %q", r.PathValue("operationID"), project))
			return
		}
		// §5.4: маскирование секретов до передачи клиенту.
		state.StdoutTail = redactSensitiveText(state.StdoutTail)
		state.StderrTail = redactSensitiveText(state.StderrTail)
		consoleAuditAccess(r, deps.audit, r.PathValue("operationID"),
			sensitiveFingerprint(state.StdoutTail, state.StderrTail))
		writeJSON(w, 200, state)
	})
	mux.HandleFunc("GET /v1/agent/console/{operationID}/stream", func(w http.ResponseWriter, r *http.Request) {
		project, ok := consoleProject(w, r, deps.gate)
		if !ok {
			return
		}
		operationID := r.PathValue("operationID")
		flusher, ok := w.(http.Flusher)
		if !ok {
			writeError(w, 500, errors.New("streaming not supported"))
			return
		}
		// Курсор возобновления (§9.1): ?from_seq=N — продолжить строго после
		// последнего полученного клиентом sequence. Валидируем до заголовков
		// SSE — ошибка ещё может уйти обычным статусом.
		fromSeq := int64(-1)
		if raw := r.URL.Query().Get("from_seq"); raw != "" {
			parsed, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || parsed < 0 {
				writeError(w, 400, errors.New("from_seq must be a non-negative integer"))
				return
			}
			fromSeq = parsed
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		// R2 exemption (kernel-wedge-2026-10-21), same as /stream and
		// /tokens: the server-wide WriteTimeout would sever this stream once
		// its budget runs out; a command may legitimately outlive 120s and
		// the stream lives as long as the subscriber wants.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
		// tail accepts "true"/"1" — the stream client sends ?tail=1.
		tailOnly, _ := strconv.ParseBool(r.URL.Query().Get("tail"))
		var sub agent.ConsoleSubscription
		var found bool
		if fromSeq >= 0 {
			sub, found = deps.console.SubscribeFrom(project, operationID, fromSeq)
		} else {
			sub, found = deps.console.Subscribe(project, operationID, tailOnly)
		}
		if !found {
			// Only a nil registry lands here; SSE headers are already out,
			// so the miss travels as a framed error event rather than a
			// status code.
			writeSSE(w, flusher, "error", map[string]string{"error": fmt.Sprintf("no console for operation %q in project %q", operationID, project)})
			return
		}
		defer sub.Cancel()
		// Полный контракт потока (§9.1): фреймы вывода с sequence, маркеры
		// потери (включая хвостовые) и done с кодом выхода и финальным
		// курсором (last_seq) — см. agent.StreamConsole.
		agent.StreamConsole(sub,
			func() (agent.ConsoleState, bool) { return deps.console.Snapshot(project, operationID) },
			func(event string, payload map[string]any) {
				// §5.4: секреты маскируются до передачи клиенту — и в потоке
				// тоже, не только в снапшоте.
				if event == "stdout" || event == "stderr" {
					if text, ok := payload["chunk"].(string); ok {
						payload["chunk"] = redactSensitiveText(text)
					}
				}
				writeSSE(w, flusher, event, payload)
			})
	})
}

// consoleProject authorizes one console request the way GET /v1/agent/runs
// does: the project query parameter is required and the gate enforces both
// the reader role and the principal's project scope. The console tail is
// operation stdout/stderr — sensitive output (§5.1), so serving it also
// requires the explicit View Sensitive Output permission (§5.2: an admin role
// does not carry it automatically).
func consoleProject(w http.ResponseWriter, r *http.Request, gate *controlplane.Gate) (string, bool) {
	project := r.URL.Query().Get("project")
	if project == "" {
		writeError(w, 400, errors.New("project query parameter is required"))
		return "", false
	}
	if !allowPermission(w, r, gate, PermViewSensitiveOutput, project) {
		return "", false
	}
	return project, true
}

// consoleAuditAccess — аудит фактического чтения вывода консоли (§5.3):
// sensitive_output.viewed с гранулярностью open/page/export и дедупликацией
// повторных UI-кадров (тот же отпечаток содержимого не записывается повторно).
func consoleAuditAccess(r *http.Request, audit func(context.Context, string, string, string, string, map[string]any) error, operationID, fingerprint string) {
	if audit == nil {
		return
	}
	auditSensitiveView(r.Context(), accessAuditFunc(audit), r, workspace.AuditSensitiveOutputViewed, workspace.SensitiveViewAccess{
		DataType: "console_output", EntityKind: "operation", EntityID: operationID,
	}, fingerprint)
}

// accessAuditFunc адаптирует функцию записи аудита к accessAuditor.
type accessAuditFunc func(ctx context.Context, actor, action, entityKind, entityID string, details map[string]any) error

func (f accessAuditFunc) RecordAccessAudit(ctx context.Context, actor, action, entityKind, entityID string, details map[string]any) error {
	return f(ctx, actor, action, entityKind, entityID, details)
}

// writeSSE emits one SSE frame; the payload is JSON-encoded so chunks with
// newlines or quotes cannot break the framing. Marshal of these payload
// shapes cannot fail, and a dropped frame beats a stalled stream.
func writeSSE(w http.ResponseWriter, flusher http.Flusher, event string, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		return
	}
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
	flusher.Flush()
}
