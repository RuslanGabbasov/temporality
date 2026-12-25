package main

import (
	"strings"
	"testing"
)

// The skip-onboarding trap (this test is its tombstone): an installation where
// the onboarding build was skipped used to keep the sandbox_image readiness
// check red FOREVER, no matter how many sandbox profiles were built later on
// the Sandbox page — although the agents assigned to those profiles ran
// commands fine. The verdict now counts both real capability sources.
func TestSandboxReadinessVerdict(t *testing.T) {
	cases := []struct {
		name          string
		defaultImage  bool
		builtProfiles int
		wantOK        bool
		wantFixPart   string
		wantDetail    bool
	}{
		{
			name:         "default image built — configured, nothing to say",
			defaultImage: true,
			wantOK:       true,
			wantFixPart:  "Build image",
		},
		{
			name:          "the user's exact case: onboarding skipped, profiles built — configured",
			defaultImage:  false,
			builtProfiles: 3,
			wantOK:        true,
			wantFixPart:   "3 built sandbox profile(s)",
			wantDetail:    true,
		},
		{
			name:         "nothing built at all — not configured, onboarding fix",
			defaultImage: false,
			wantOK:       false,
			wantFixPart:  "Build image",
		},
		{
			name:          "both sources present — configured on the default",
			defaultImage:  true,
			builtProfiles: 2,
			wantOK:        true,
			wantFixPart:   "Build image",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, fix, detail := sandboxReadinessVerdict(tc.defaultImage, tc.builtProfiles)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !strings.Contains(fix, tc.wantFixPart) {
				t.Fatalf("fix = %q, want it to contain %q", fix, tc.wantFixPart)
			}
			if tc.wantDetail != (detail != "") {
				t.Fatalf("detail = %q, want present = %v", detail, tc.wantDetail)
			}
		})
	}
}
