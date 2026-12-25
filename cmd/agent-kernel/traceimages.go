package main

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/kernel/storage"
)

// Trace image originals (docs/harness-settings.md): serves the persisted
// pixels of vision blocks a run's tools produced, for the human run trace —
// the agent may have received only a text inspection (describe-only mode),
// but the person reading the trace sees the original. The blob lives under
// <KERNEL_SANDBOX_ROOT>/trace-images/<project>/<run>/<name>; only metadata
// rides the journal event.
//
// Authorization mirrors the storage file routes: reader role, project scope
// through the control-plane gate plus the viewer's visible-projects set —
// whoever may read the run's trace may see its images, nobody else.

func registerTraceImageRoutes(mux *http.ServeMux, gate *controlplane.Gate, visibleProjects func(*http.Request) (map[string][]string, error), root string) {
	mux.HandleFunc("GET /v1/agent/runs/{runID}/trace-images/{name}", func(w http.ResponseWriter, r *http.Request) {
		if root == "" {
			writeError(w, 503, errors.New("trace image access requires KERNEL_SANDBOX_ROOT to be configured"))
			return
		}
		project := r.URL.Query().Get("project")
		if project == "" {
			writeError(w, 400, errors.New("project query parameter is required"))
			return
		}
		if err := storage.ValidProjectID(project); err != nil {
			writeError(w, 400, err)
			return
		}
		if !gate.Allow(w, r, controlplane.RoleReader, project) {
			return
		}
		if visibleProjects != nil {
			visible, err := visibleProjects(r)
			if err != nil {
				writeError(w, 500, err)
				return
			}
			if _, known := visible[project]; !known {
				writeError(w, 404, fmt.Errorf("project %q is not visible", project))
				return
			}
		}
		// Path tokens are sanitized BEFORE joining: runID and name come from
		// the URL, and only the exact characters persistTraceImages writes may
		// pass — no separators, no dots-dots, no absolute paths.
		runID, name := r.PathValue("runID"), r.PathValue("name")
		if !safeTraceToken(runID) || !safeTraceToken(name) {
			writeError(w, 400, errors.New("invalid trace image path"))
			return
		}
		contentType, ok := agent.TraceImageContentType(name)
		if !ok {
			writeError(w, 404, errors.New("unknown trace image"))
			return
		}
		abs := filepath.Join(root, "trace-images", project, runID, name)
		// Belt over braces: the joined path must still sit under the run's
		// own directory (sanitize already guarantees it, this keeps it true).
		dir := filepath.Join(root, "trace-images", project, runID)
		if !strings.HasPrefix(abs, dir+string(filepath.Separator)) {
			writeError(w, 400, errors.New("invalid trace image path"))
			return
		}
		raw, err := os.ReadFile(abs)
		if err != nil {
			if os.IsNotExist(err) {
				writeError(w, 404, errors.New("trace image not found — it may have been swept by age"))
				return
			}
			writeError(w, 500, err)
			return
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "private, max-age=3600")
		_, _ = w.Write(raw)
	})
}

// safeTraceToken accepts exactly the character set persistTraceImages writes
// (sanitizeFileToken's output): latin letters, digits, dash, underscore, dot —
// and forbids the two dot-only directory entries outright.
func safeTraceToken(token string) bool {
	if token == "" || token == "." || token == ".." || len(token) > 200 {
		return false
	}
	for _, r := range token {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
		default:
			return false
		}
	}
	return true
}
