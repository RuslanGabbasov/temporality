package sandbox

import (
	"context"
	"strings"
	"testing"
)

// The wire-value gate of docs/sysbox-sandbox.md §3.1/§12: the empty string
// means standard (pre-existing sandboxes carry no mode and must keep their
// behavior), and unknown values are refused instead of silently downgrading
// the isolation contour.
func TestParseRuntimeMode(t *testing.T) {
	cases := []struct {
		in   string
		want RuntimeMode
		ok   bool
	}{
		{"", RuntimeStandard, true},
		{"   ", RuntimeStandard, true},
		{"standard", RuntimeStandard, true},
		{"sysbox", RuntimeSysbox, true},
		{" sysbox ", RuntimeSysbox, true},
		{"Sysbox", "", false},
		{"kvm", "", false},
		{"sysbox-runc", "", false},
		{"standard,sysbox", "", false},
	}
	for _, tc := range cases {
		got, err := ParseRuntimeMode(tc.in)
		if !tc.ok {
			if err == nil {
				t.Errorf("ParseRuntimeMode(%q) = %q, want refusal", tc.in, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("ParseRuntimeMode(%q) = %q, %v, want %q", tc.in, got, err, tc.want)
		}
	}
	// "" and "standard" render identically on the wire and are the same
	// contour — a caller flipping between them must not churn containers.
	if (RuntimeMode("")).String() != string(RuntimeStandard) {
		t.Error("empty mode must render as standard")
	}
	if !RuntimeMode("").Valid() || !RuntimeStandard.Valid() || !RuntimeSysbox.Valid() || RuntimeMode("junk").Valid() {
		t.Error("Valid must agree with ParseRuntimeMode")
	}
}

// RuntimeReady probes the host daemon's registered OCI runtimes before any
// container is created (docs/sysbox-sandbox.md §4.1) — a missing sysbox-runc is
// a controlled, diagnosable refusal, never an automatic fallback.
func TestRuntimeReadyProbesHostRuntimes(t *testing.T) {
	withSysbox := fakeDocker(t, "case \"$1\" in\ninfo) echo '{\"runc\":{},\"sysbox-runc\":{}}';;\nesac\nexit 0\n")
	if err := (&Docker{Binary: withSysbox}).RuntimeReady(context.Background(), RuntimeSysbox); err != nil {
		t.Fatalf("a registered sysbox-runc must be ready: %v", err)
	}
	without := fakeDocker(t, "case \"$1\" in\ninfo) echo '{\"runc\":{}}';;\nesac\nexit 0\n")
	err := (&Docker{Binary: without}).RuntimeReady(context.Background(), RuntimeSysbox)
	if err == nil || !strings.Contains(err.Error(), SysboxRuntimeName) {
		t.Fatalf("missing runtime must fail naming %q, got %v", SysboxRuntimeName, err)
	}
	broken := fakeDocker(t, "echo 'Cannot connect to the Docker daemon' >&2\nexit 1\n")
	if err := (&Docker{Binary: broken}).RuntimeReady(context.Background(), RuntimeSysbox); err == nil {
		t.Fatal("a failing docker info must fail the probe")
	}
	// Standard is served by every Docker installation — no probe, and a broken
	// daemon cannot refuse the default mode here.
	if err := (&Docker{Binary: broken}).RuntimeReady(context.Background(), RuntimeStandard); err != nil {
		t.Fatalf("standard mode must be ready without a probe: %v", err)
	}
	// An unknown mode never reaches the probe.
	if err := (&Docker{Binary: withSysbox}).RuntimeReady(context.Background(), "kvm"); err == nil {
		t.Fatal("an unknown runtime mode must refuse")
	}
}
