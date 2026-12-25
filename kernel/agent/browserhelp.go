package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"go.temporal.io/sdk/temporal"
)

// Browser handoff (docs/interactive-HITL.md §9): the agent hits a captcha or
// a login wall and calls `browser` with action `request_help` + a question.
// The run pauses like an ask_human question — but the human answers by
// actually WORKING in the agent's tab: the Temporality UI shows a live view
// of the page and forwards clicks, typed text and special keys into it over
// CDP. When the human is done, the run resumes and the agent continues in
// the SAME tab — cookies and session set by the human are still there.
//
// Security posture: input forwarding is gated on an ACTIVE help request for
// this run (the agent explicitly asked), operator role and project scope at
// the HTTP layer. Typed text may be a password — it goes straight into the
// page over CDP and is NEVER journaled, logged or echoed into events.

// browserHelpTTL bounds one handoff window: the human solving a captcha gets
// a generous default, and the tab must not stay hostage forever.
const browserHelpTTL = 30 * time.Minute

// browserHelpRegistry tracks runs with an open browser-help request: runID →
// deadline. In-process like the console and the tab registry themselves —
// the whole handoff lives and dies with the kernel process that owns the
// tabs (a kernel restart drops both, honestly).
type browserHelpRegistry struct {
	mu      sync.Mutex
	deadlin map[string]time.Time
}

func (r *browserHelpRegistry) begin(runID string, ttl time.Duration) {
	if ttl <= 0 {
		ttl = browserHelpTTL
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.deadlin == nil {
		r.deadlin = map[string]time.Time{}
	}
	r.deadlin[runID] = time.Now().Add(ttl)
}

func (r *browserHelpRegistry) end(runID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.deadlin, runID)
}

// active reports whether the run has an unexpired help window; expired
// entries are swept on read.
func (r *browserHelpRegistry) active(runID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	deadline, ok := r.deadlin[runID]
	if !ok {
		return false
	}
	if time.Now().After(deadline) {
		delete(r.deadlin, runID)
		return false
	}
	return true
}

// browserHelpRequested reports whether a browser tool call is the help
// request the workflow must intercept before normal execution.
func browserHelpRequested(args map[string]any) bool {
	action, _ := args["action"].(string)
	return strings.EqualFold(strings.TrimSpace(action), "request_help")
}

// ── Live view and input dispatch (called from the HTTP layer) ───────────────

// BrowserViewState is one snapshot of the run's tab for the human handoff
// panel: the page (PNG), where it is, and the CSS viewport size the panel
// needs to map clicks from the displayed image onto page coordinates.
type BrowserViewState struct {
	PNG       []byte `json:"-"`
	URL       string `json:"url"`
	Title     string `json:"title"`
	CSSWidth  int    `json:"css_width"`
	CSSHeight int    `json:"css_height"`
}

// BrowserLiveView captures the run's current tab without creating one: a
// handoff view must never open a blank tab under a human's hands.
func (a *Activities) BrowserLiveView(ctx context.Context, runID string) (BrowserViewState, error) {
	if a.BrowserCDPURL == "" {
		return BrowserViewState{}, temporal.NewNonRetryableApplicationError("browser backend is not configured", "BrowserUnavailable", nil)
	}
	tab, err := a.browserExistingTab(runID)
	if err != nil {
		return BrowserViewState{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, browserActionTimeout)
	defer cancel()
	result, err := a.browserEngine().call(ctx, "Page.captureScreenshot", map[string]any{"format": "png"}, tab.sessionID)
	if err != nil {
		return BrowserViewState{}, fmt.Errorf("screenshot: %w", err)
	}
	var captured struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(result, &captured); err != nil || captured.Data == "" {
		return BrowserViewState{}, fmt.Errorf("screenshot: unexpected reply")
	}
	png, err := base64.StdEncoding.DecodeString(captured.Data)
	if err != nil {
		return BrowserViewState{}, fmt.Errorf("screenshot: decode: %w", err)
	}
	// The viewport size in CSS pixels — the panel scales displayed clicks by
	// it, so a retina screenshot still clicks where the human pointed.
	sizeJSON := a.browserEvalString(ctx, tab, "JSON.stringify({w: window.innerWidth, h: window.innerHeight})")
	var size struct{ W, H int }
	_ = json.Unmarshal([]byte(sizeJSON), &size)
	return BrowserViewState{
		PNG:       png,
		URL:       currentTabURL(ctx, a, tab),
		Title:     a.browserEvalString(ctx, tab, "document.title"),
		CSSWidth:  size.W,
		CSSHeight: size.H,
	}, nil
}

// BrowserInput is one human input event destined for the run's tab. Type is
// one of click | text | key | scroll; the fields are per-type. Coordinates
// are CSS viewport pixels (the panel does the display scaling).
type BrowserInput struct {
	Type   string  `json:"type"`
	X      float64 `json:"x,omitempty"`
	Y      float64 `json:"y,omitempty"`
	Text   string  `json:"text,omitempty"`
	Key    string  `json:"key,omitempty"`
	DeltaY float64 `json:"delta_y,omitempty"`
}

// BrowserLiveInput dispatches one human input event into the run's tab. The
// caller (HTTP layer) has already checked role, project scope and the active
// help window; here the event is validated and translated to CDP.
func (a *Activities) BrowserLiveInput(ctx context.Context, runID string, input BrowserInput) error {
	if a.BrowserCDPURL == "" {
		return temporal.NewNonRetryableApplicationError("browser backend is not configured", "BrowserUnavailable", nil)
	}
	if !a.browserHelp.active(runID) {
		return temporal.NewNonRetryableApplicationError("no active browser help request for this run", "BrowserHelpNotActive", nil)
	}
	tab, err := a.browserExistingTab(runID)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, browserActionTimeout)
	defer cancel()
	switch strings.ToLower(strings.TrimSpace(input.Type)) {
	case "click":
		return a.browserDispatchClick(ctx, tab, input.X, input.Y)
	case "text":
		if input.Text == "" {
			return temporal.NewNonRetryableApplicationError("text input is empty", "InvalidBrowserInput", nil)
		}
		// insertText types into whatever element has focus — the human clicks
		// a field first (the click lands as a real CDP mouse event and focuses
		// it), then types. The text is deliberately never logged or journaled.
		if _, err := a.browserEngine().call(ctx, "Input.insertText", map[string]any{"text": input.Text}, tab.sessionID); err != nil {
			return fmt.Errorf("insert text: %w", err)
		}
		return nil
	case "key":
		return a.browserDispatchKey(ctx, tab, input.Key)
	case "scroll":
		if _, err := a.browserEngine().call(ctx, "Input.dispatchMouseEvent", map[string]any{
			"type": "mouseWheel", "x": input.X, "y": input.Y, "deltaX": 0, "deltaY": input.DeltaY,
		}, tab.sessionID); err != nil {
			return fmt.Errorf("scroll: %w", err)
		}
		return nil
	default:
		return temporal.NewNonRetryableApplicationError(
			fmt.Sprintf("unknown browser input type %q (click, text, key, scroll)", input.Type), "InvalidBrowserInput", nil)
	}
}

// browserDispatchClick sends a real mouse press+release at viewport
// coordinates — the same CDP path the agent's own click action uses, so
// focus, hover states and JS handlers behave identically.
func (a *Activities) browserDispatchClick(ctx context.Context, tab *browserTab, x, y float64) error {
	if x < 0 || y < 0 {
		return temporal.NewNonRetryableApplicationError("click coordinates must be non-negative", "InvalidBrowserInput", nil)
	}
	press := map[string]any{"type": "mousePressed", "x": x, "y": y, "button": "left", "clickCount": 1}
	release := map[string]any{"type": "mouseReleased", "x": x, "y": y, "button": "left", "clickCount": 1}
	if _, err := a.browserEngine().call(ctx, "Input.dispatchMouseEvent", press, tab.sessionID); err != nil {
		return fmt.Errorf("click press: %w", err)
	}
	if _, err := a.browserEngine().call(ctx, "Input.dispatchMouseEvent", release, tab.sessionID); err != nil {
		return fmt.Errorf("click release: %w", err)
	}
	return nil
}

// browserKeyEvents maps the special keys a handoff panel offers onto CDP key
// events: name → (key, code, windowsVirtualKeyCode). Printable text goes
// through insertText instead — this is only for keys that need real key
// semantics (form submission, focus movement, deletion).
var browserKeyEvents = map[string]struct {
	Key, Code string
	VK        int
}{
	"Enter":      {"Enter", "Enter", 13},
	"Tab":        {"Tab", "Tab", 9},
	"Backspace":  {"Backspace", "Backspace", 8},
	"Escape":     {"Escape", "Escape", 27},
	"ArrowUp":    {"ArrowUp", "ArrowUp", 38},
	"ArrowDown":  {"ArrowDown", "ArrowDown", 40},
	"ArrowLeft":  {"ArrowLeft", "ArrowLeft", 37},
	"ArrowRight": {"ArrowRight", "ArrowRight", 39},
}

func (a *Activities) browserDispatchKey(ctx context.Context, tab *browserTab, name string) error {
	event, ok := browserKeyEvents[strings.TrimSpace(name)]
	if !ok {
		return temporal.NewNonRetryableApplicationError(
			fmt.Sprintf("unsupported key %q (Enter, Tab, Backspace, Escape, ArrowUp/Down/Left/Right)", name), "InvalidBrowserInput", nil)
	}
	down := map[string]any{"type": "keyDown", "key": event.Key, "code": event.Code, "windowsVirtualKeyCode": event.VK}
	up := map[string]any{"type": "keyUp", "key": event.Key, "code": event.Code, "windowsVirtualKeyCode": event.VK}
	if _, err := a.browserEngine().call(ctx, "Input.dispatchKeyEvent", down, tab.sessionID); err != nil {
		return fmt.Errorf("key down: %w", err)
	}
	if _, err := a.browserEngine().call(ctx, "Input.dispatchKeyEvent", up, tab.sessionID); err != nil {
		return fmt.Errorf("key up: %w", err)
	}
	return nil
}

// browserExistingTab returns the run's open tab without creating one: the
// human-facing endpoints must see exactly the page the agent works in, never
// conjure a blank one.
func (a *Activities) browserExistingTab(runID string) (*browserTab, error) {
	a.browserTabsMu.Lock()
	defer a.browserTabsMu.Unlock()
	tab, ok := a.browserTabs[runID]
	if !ok {
		return nil, temporal.NewNonRetryableApplicationError(
			"no open browser tab for this run — the agent has not opened a page (or the tab was closed)", "NoBrowserTab", nil)
	}
	tab.lastUsed = time.Now()
	return tab, nil
}

// browserHelpEventData shapes the human.requested payload of a browser-help
// question: kind drives the UI (the «Открыть браузер» panel), url names the
// page the agent is stuck on, images carries the persisted screenshot
// original (metadata only — the blob stays behind the trace-image endpoint).
// The images key is omitted when the capture failed: the journal never
// carries "images": null.
func browserHelpEventData(operationID, argumentsHash, recipient, question, pageURL string, imageRefs []TraceImageRef, timeoutSeconds int) map[string]any {
	data := map[string]any{
		"operation_id":    operationID,
		"arguments_hash":  argumentsHash,
		"recipient":       recipient,
		"question":        question,
		"context":         pageURL,
		"options":         []string{},
		"kind":            "browser_help",
		"url":             pageURL,
		"timeout_seconds": timeoutSeconds,
		"timeout_policy":  "fallback",
	}
	if len(imageRefs) > 0 {
		data["images"] = imageRefs
	}
	return data
}

// BrowserHelpActive exposes the help-window check to the HTTP layer.
func (a *Activities) BrowserHelpActive(runID string) bool {
	return a.browserHelp.active(runID)
}

// BeginBrowserHelp opens (or extends) the handoff window for a run — the
// workflow's request_help interception calls this through the help_begin
// action, and the input activity refreshes it while the human works.
func (a *Activities) BeginBrowserHelp(runID string, ttl time.Duration) {
	a.browserHelp.begin(runID, ttl)
}

// EndBrowserHelp closes the handoff window: the question was answered,
// cancelled or timed out.
func (a *Activities) EndBrowserHelp(runID string) {
	a.browserHelp.end(runID)
}
