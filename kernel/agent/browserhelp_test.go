package agent

import (
	"strings"
	"testing"
	"time"
)

// The handoff window lifecycle: opened by the agent's request_help, closed
// when the question resolves, and never outliving its TTL.
func TestBrowserHelpRegistryLifecycle(t *testing.T) {
	var registry browserHelpRegistry

	if registry.active("run-1") {
		t.Fatal("a fresh registry must not be active")
	}
	registry.begin("run-1", time.Minute)
	if !registry.active("run-1") {
		t.Fatal("the window must be active after begin")
	}
	if registry.active("run-2") {
		t.Fatal("another run must not be active")
	}
	registry.end("run-1")
	if registry.active("run-1") {
		t.Fatal("the window must close with the question")
	}
}

func TestBrowserHelpRegistryExpires(t *testing.T) {
	var registry browserHelpRegistry
	registry.begin("run-1", 10*time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	if registry.active("run-1") {
		t.Fatal("an expired window must read inactive")
	}
	// The expired entry is swept on read: a second check stays inactive.
	if registry.active("run-1") {
		t.Fatal("the swept entry must stay inactive")
	}
}

func TestBrowserHelpRegistryDefaultTTL(t *testing.T) {
	var registry browserHelpRegistry
	registry.begin("run-1", 0) // 0 → the generous default
	if !registry.active("run-1") {
		t.Fatal("begin with a zero ttl must open the default window")
	}
}

// The workflow intercepts browser+request_help and nothing else: ordinary
// browser actions must flow through normal execution untouched.
func TestBrowserHelpRequested(t *testing.T) {
	if !browserHelpRequested(map[string]any{"action": "request_help", "question": "help"}) {
		t.Fatal("request_help must be detected")
	}
	if !browserHelpRequested(map[string]any{"action": " Request_Help "}) {
		t.Fatal("the action match must be case-insensitive and trimmed")
	}
	for _, args := range []map[string]any{
		{"action": "open"}, {"action": "screenshot"}, {"action": "close"}, {},
	} {
		if browserHelpRequested(args) {
			t.Fatalf("action %v must not be intercepted as a help request", args)
		}
	}
}

// The human.requested payload of a browser-help question: kind drives the UI,
// url names the page, images is omitted when the capture failed — the
// journal never carries "images": null.
func TestBrowserHelpEventData(t *testing.T) {
	data := browserHelpEventData("op-1", "hash", "alice", "Пройди капчу", "https://example.com/login", nil, 1800)
	if data["kind"] != "browser_help" {
		t.Fatalf("kind = %v, want browser_help", data["kind"])
	}
	if data["url"] != "https://example.com/login" {
		t.Fatalf("url = %v", data["url"])
	}
	if data["recipient"] != "alice" {
		t.Fatalf("recipient = %v, want alice", data["recipient"])
	}
	if _, hasImages := data["images"]; hasImages {
		t.Fatal("a failed capture must omit the images key, not send null")
	}

	refs := []TraceImageRef{{Name: "op-1-0.png", MIMEType: "image/png"}}
	data = browserHelpEventData("op-1", "hash", "alice", "q", "u", refs, 1800)
	images, ok := data["images"].([]TraceImageRef)
	if !ok || len(images) != 1 {
		t.Fatalf("successful capture must carry the refs, got %v", data["images"])
	}
}

// The URL extraction from a screenshot result: the browser-help interception
// and the agent both read it from the same content line.
func TestFirstLineAfter(t *testing.T) {
	content := "image attached: image/png 800x600, 1234 bytes\nurl: https://example.com/login?a=1\n"
	if got := firstLineAfter(content, "url:"); got != "https://example.com/login?a=1" {
		t.Fatalf("got %q", got)
	}
	if got := firstLineAfter("image attached: no url here", "url:"); got != "" {
		t.Fatalf("missing line must yield empty, got %q", got)
	}
}

// Special keys offered by the panel map onto real CDP key events; anything
// else is refused instead of silently typing garbage.
func TestBrowserKeyEventsClosedSet(t *testing.T) {
	for _, key := range []string{"Enter", "Tab", "Backspace", "Escape", "ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight"} {
		if _, ok := browserKeyEvents[key]; !ok {
			t.Fatalf("key %q must be supported", key)
		}
	}
	for _, key := range []string{"F12", "a", ""} {
		if _, ok := browserKeyEvents[key]; ok {
			t.Fatalf("key %q must not be in the closed set", key)
		}
	}
}

// The input validation is fail-closed: without an active help window, a
// missing tab, or an unknown input type, the input is refused — the gate the
// HTTP layer advertises is real, not decorative.
func TestBrowserLiveInputFailsClosed(t *testing.T) {
	a := &Activities{}
	// No browser backend at all.
	if err := a.BrowserLiveInput(t.Context(), "run-1", BrowserInput{Type: "click"}); err == nil {
		t.Fatal("input without a browser backend must fail")
	}
	// Backend configured but no active help window: refused before any tab
	// lookup — the window is the authorization, not the tab's existence.
	a.BrowserCDPURL = "http://lightpanda:9222"
	if err := a.BrowserLiveInput(t.Context(), "run-1", BrowserInput{Type: "click"}); err == nil || !strings.Contains(err.Error(), "no active browser help") {
		t.Fatalf("input without an active help window must be refused, got %v", err)
	}
	// Active window but no tab: refused with the honest reason.
	a.BeginBrowserHelp("run-1", time.Minute)
	if err := a.BrowserLiveInput(t.Context(), "run-1", BrowserInput{Type: "click"}); err == nil || !strings.Contains(err.Error(), "no open browser tab") {
		t.Fatalf("input without a tab must be refused, got %v", err)
	}
	// The live view also refuses to conjure a blank tab.
	if _, err := a.BrowserLiveView(t.Context(), "run-1"); err == nil || !strings.Contains(err.Error(), "no open browser tab") {
		t.Fatalf("view without a tab must be refused, got %v", err)
	}
	// The window closes with the question: end → input refused again.
	a.EndBrowserHelp("run-1")
	if a.BrowserHelpActive("run-1") {
		t.Fatal("the window must read inactive after end")
	}
}
