package agent

import (
	"strings"
	"testing"
)

// The fields-mode input types validate before any CDP call: negative indexes
// and unknown types are refused, and the enumeration JS is one shared
// contract between list/fill/click — a divergence would make index 3 mean
// different elements in different calls.
func TestBrowserFormInputValidationFailsClosed(t *testing.T) {
	a := &Activities{BrowserCDPURL: "http://lightpanda:9222"}

	// Without an active help window EVERYTHING is refused first — the window
	// is the authorization, checked before any type or tab work.
	err := a.BrowserLiveInput(t.Context(), "run-1", BrowserInput{Type: "typewriter"})
	if err == nil || !strings.Contains(err.Error(), "no active browser help") {
		t.Fatalf("input without an active help window must be refused, got %v", err)
	}

	// With the window open but no tab, the unknown type still loses to the
	// missing tab (the tab check precedes the type switch).
	a.BeginBrowserHelp("run-1", 0)
	for _, typ := range []string{"typewriter", "fill_field", "click_element"} {
		err := a.BrowserLiveInput(t.Context(), "run-1", BrowserInput{Type: typ, Index: 0})
		if err == nil || !strings.Contains(err.Error(), "no open browser tab") {
			t.Fatalf("type %q without a tab must be refused, got %v", typ, err)
		}
	}

	// Negative indexes are refused by the fill/click helpers themselves.
	if err := a.browserFillFieldByIndex(t.Context(), nil, -1, "x"); err == nil || !strings.Contains(err.Error(), "non-negative") {
		t.Fatalf("negative field index must be refused, got %v", err)
	}
	if err := a.browserClickElementByIndex(t.Context(), nil, -1); err == nil || !strings.Contains(err.Error(), "non-negative") {
		t.Fatalf("negative element index must be refused, got %v", err)
	}
}

// The enumeration JS is shared verbatim by list/fill/click — pin that it
// filters hidden controls and skips submit-type inputs (they are buttons,
// listed in the buttons array).
func TestBrowserFormEnumJSContract(t *testing.T) {
	for _, fragment := range []string{
		"getBoundingClientRect",
		"el.disabled",
		"type === 'hidden'",
		"label[for=",
		"aria-label",
	} {
		if !strings.Contains(browserFormEnumJS, fragment) {
			t.Fatalf("enumeration JS lost %q", fragment)
		}
	}
	// Both fill and click re-run the SAME visibility filter — the index in
	// the list must mean the same element in the action.
	if !strings.Contains(browserFormEnumJS, "'submit'") {
		t.Fatal("submit-type inputs must be excluded from fields (they are buttons)")
	}
}
