package main

import "testing"

// Run-scratch retention is always on: an unset/zero scratch_ttl_hours means
// "use the default" (env/3-day), never "disabled" — unlike the cache/workspace
// fields where 0 = выкл (docs/sandbox-storage.md).
func TestPolicyAgeForScratchDefault(t *testing.T) {
	p := storagePolicy{}
	if got := policyAgeFor(p, "scratch"); got != defaultScratchTTLHours() {
		t.Errorf("unset scratch ttl = %d, want default %d", got, defaultScratchTTLHours())
	}
	p.ScratchTTLHours = 24
	if got := policyAgeFor(p, "scratch"); got != 24 {
		t.Errorf("explicit scratch ttl = %d, want 24", got)
	}
}
