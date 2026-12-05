package main

// Inbound pipeline tests (docs/inbound-messages.md): the small pure pieces
// of the retired-intake successor pipeline.

import (
	"testing"

	"github.com/temporality-project/temporality/workspace"
)

func TestHasUserProjects(t *testing.T) {
	if hasUserProjects(nil) {
		t.Fatal("empty list must not count as set up")
	}
	if hasUserProjects([]workspace.Project{{ID: IntakeProjectID, Name: "Intake (system)"}}) {
		t.Fatal("intake-only install must still need setup")
	}
	if !hasUserProjects([]workspace.Project{{ID: IntakeProjectID}, {ID: "p1", Name: "Первый проект"}}) {
		t.Fatal("a user project means setup is done")
	}
}
