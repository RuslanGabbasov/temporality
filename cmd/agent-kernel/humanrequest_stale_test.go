package main

import (
	"testing"
	"time"

	"github.com/temporality-project/temporality/workspace"
)

// The 2026-12-25 incident: a browser_help question whose matrix delivery
// failed got a human_request row in status «failed» — and the approval
// endpoint refused the human's answer with «request is failed — the answer
// is not applied again», while the workflow was still waiting and the card
// was right there in the web UI. «failed» means DELIVERY failed, not the
// question closed: the answer is accepted until the expiry.
func TestHumanRequestStaleReasonAcceptsFailedDelivery(t *testing.T) {
	now := time.Now()
	expired := now.Add(-time.Minute)
	future := now.Add(time.Minute)

	cases := []struct {
		name       string
		status     string
		expiresAt  *time.Time
		wantStale  bool
		wantReason string
	}{
		{"pending — open", workspace.HumanStatusPending, nil, false, ""},
		{"delivered — open", workspace.HumanStatusDelivered, nil, false, ""},
		{"failed delivery, still within TTL — answerable", "failed", &future, false, ""},
		{"failed delivery, no TTL — answerable", "failed", nil, false, ""},
		{"failed delivery, expired — stale", "failed", &expired, true, "expired"},
		{"answered — stale", workspace.HumanStatusAnswered, nil, true, "already_decided"},
		{"cancelled — stale", workspace.HumanStatusCancelled, nil, true, "cancelled"},
		{"expired — stale", workspace.HumanStatusExpired, nil, true, "expired"},
		{"rejected — stale", workspace.HumanStatusRejected, nil, true, "rejected"},
		{"unknown — stale", "something-else", nil, true, "already_closed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := workspace.HumanRequest{ID: "op-1", Status: tc.status, ExpiresAt: tc.expiresAt}
			reason, stale := humanRequestStaleReason(row, now)
			if stale != tc.wantStale {
				t.Fatalf("stale = %v, want %v", stale, tc.wantStale)
			}
			if reason != tc.wantReason {
				t.Fatalf("reason = %q, want %q", reason, tc.wantReason)
			}
		})
	}
}
