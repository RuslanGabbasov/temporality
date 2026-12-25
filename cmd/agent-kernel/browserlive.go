package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/kernel/agent"
)

// Browser handoff live surface (docs/interactive-HITL.md §9): the human-facing
// endpoints behind the «Открыть браузер» button on a browser_help question.
// The view streams one screenshot of the run's tab plus where it is; the
// input endpoint forwards the human's clicks, typed text and special keys
// into that same tab over CDP. When the human is done they answer the
// question through the ordinary approval endpoint and the agent continues in
// the same tab with the session they established.
//
// Authorization mirrors the approval endpoint — this is the human who was
// ASKED to help, not a bystander:
//   - operator role + project scope (gate), same as answering the question;
//   - an ACTIVE browser-help window for this run (the agent's request_help
//     opened it; it closes the moment the question resolves) — nobody can
//     drive an agent's tab that never asked for help;
//   - typed text is never journaled, logged or echoed anywhere: it may be a
//     password, and it goes straight into the page.

type browserLiveDeps struct {
	activities *agent.Activities
	gate       *controlplane.Gate
}

func registerBrowserLiveRoutes(mux *http.ServeMux, deps browserLiveDeps) {
	authorize := func(w http.ResponseWriter, r *http.Request) (runID, project string, ok bool) {
		runID = r.PathValue("runID")
		project = r.URL.Query().Get("project")
		if project == "" {
			writeError(w, 400, errors.New("project query parameter is required"))
			return "", "", false
		}
		if !gateAllowsOperator(w, r, deps.gate, project) {
			return "", "", false
		}
		if deps.activities == nil || !deps.activities.BrowserHelpActive(runID) {
			writeError(w, 409, errors.New("no active browser help request for this run — input is allowed only while the agent waits for help in the browser"))
			return "", "", false
		}
		return runID, project, true
	}

	// One screenshot of the run's tab + where it is + the CSS viewport size
	// the panel needs to map displayed clicks onto page coordinates. The
	// panel polls this (~1s) while open — headless CDP has no push, and a
	// one-second cadence is plenty for a login/captcha flow.
	mux.HandleFunc("GET /v1/agent/runs/{runID}/browser/live", func(w http.ResponseWriter, r *http.Request) {
		runID, project, ok := authorize(w, r)
		if !ok {
			return
		}
		state, err := deps.activities.BrowserLiveView(r.Context(), runID)
		if err != nil {
			writeError(w, httpStatusForBrowser(err), err)
			return
		}
		writeJSON(w, 200, map[string]any{
			"project":    project,
			"run_id":     runID,
			"url":        state.URL,
			"title":      state.Title,
			"css_width":  state.CSSWidth,
			"css_height": state.CSSHeight,
			// The screenshot as a data URL: the panel renders it in an <img>
			// without a second authenticated fetch (same auth problem as
			// storage file previews, solved the same way — bytes inline).
			"image": "data:image/png;base64," + base64.StdEncoding.EncodeToString(state.PNG),
		})
	})

	// Human input into the run's tab: click / text / key / scroll / fill_field /
	// click_element, validated and translated to CDP by the activity. The
	// body's text field may carry a password — it is forwarded to the page and
	// NEVER logged or journaled.
	mux.HandleFunc("POST /v1/agent/runs/{runID}/browser/input", func(w http.ResponseWriter, r *http.Request) {
		runID, _, ok := authorize(w, r)
		if !ok {
			return
		}
		var input agent.BrowserInput
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&input); err != nil {
			writeError(w, 400, err)
			return
		}
		if err := deps.activities.BrowserLiveInput(r.Context(), runID, input); err != nil {
			writeError(w, httpStatusForBrowser(err), err)
			return
		}
		// The response is deliberately empty of what was typed: type only.
		writeJSON(w, 200, map[string]any{"ok": true, "type": input.Type})
	})

	// Form-fields mode: the visible form controls of the tab (inputs with
	// labels, buttons with text). The handoff panel's escape hatch for pages
	// that render unstyled (Lightpanda's CSS limitation): fill fields from a
	// labeled list and press buttons by name instead of pixel hunting.
	mux.HandleFunc("GET /v1/agent/runs/{runID}/browser/fields", func(w http.ResponseWriter, r *http.Request) {
		runID, project, ok := authorize(w, r)
		if !ok {
			return
		}
		listing, err := deps.activities.BrowserLiveFormListing(r.Context(), runID)
		if err != nil {
			writeError(w, httpStatusForBrowser(err), err)
			return
		}
		writeJSON(w, 200, map[string]any{
			"project": project,
			"run_id":  runID,
			"url":     listing.URL,
			"title":   listing.Title,
			"fields":  listing.Fields,
			"buttons": listing.Buttons,
		})
	})
}

// gateAllowsOperator mirrors the approval endpoint's authorization: the human
// asked to help is the operator who may also answer — same role, same scope.
func gateAllowsOperator(w http.ResponseWriter, r *http.Request, gate *controlplane.Gate, project string) bool {
	return gate.Allow(w, r, controlplane.RoleOperator, project)
}

// httpStatusForBrowser maps the handoff's application errors onto honest
// statuses: a gone tab is a 404 (the run finished, the sweep closed it), an
// inactive help window is a 409 (checked in authorize already), everything
// else is a backend problem.
func httpStatusForBrowser(err error) int {
	var app interface {
		Type() string
		NonRetryable() bool
	}
	if errors.As(err, &app) {
		switch app.Type() {
		case "NoBrowserTab", "BrowserUnavailable":
			return 404
		case "BrowserHelpNotActive":
			return 409
		case "InvalidBrowserInput":
			return 400
		}
	}
	return 502
}
