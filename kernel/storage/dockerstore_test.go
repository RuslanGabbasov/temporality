package storage

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The fake docker binary dispatches on the subcommand and appends every
// invocation to calls.log, so tests can assert both what the readers parsed
// and which mutating commands (rm / builder prune) actually ran.

func writeFakeDocker(t *testing.T, df, ps, inspect, onRm, onPrune string) (binary, calls string) {
	t.Helper()
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls.log")
	script := "#!/bin/sh\n" +
		"echo \"$@\" >> " + calls + "\n" +
		"if [ \"$1\" = \"system\" ]; then\n  echo '" + df + "'\n  exit " + onPruneFailExit(df) + "\nfi\n" +
		"if [ \"$1\" = \"ps\" ]; then\n  echo '" + ps + "'\nfi\n" +
		"if [ \"$1\" = \"inspect\" ]; then\n  echo '" + inspect + "'\nfi\n" +
		"if [ \"$1\" = \"rm\" ]; then\n  echo '" + onRm + "'\nfi\n" +
		"if [ \"$1\" = \"builder\" ]; then\n  echo 'Deleted build cache objects:'\n  echo 'abc'\n  echo \"" + onPrune + "\"\nfi\n" +
		"exit 0\n"
	path := filepath.Join(dir, "docker")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path, calls
}

// onPruneFailExit keeps the unavailable-daemon test honest: an empty df means
// the script exits 1 instead of printing nothing.
func onPruneFailExit(df string) string {
	if df == "" {
		return "1"
	}
	return "0"
}

const fakeDFRows = `{"Active":"1","Count":"11","Size":"11.096GB","Reclaimable":"2.81GB (25%)","Type":"Images"}
{"Active":"2","Count":"24","Size":"68.9GB","Reclaimable":"40.2GB (58%)","Type":"Containers"}
{"Active":"0","Count":"3","Size":"0B","Reclaimable":"0B (0%)","Type":"Local Volumes"}
{"Active":"0","Count":"148","Size":"85.3GB","Reclaimable":"85.3GB (100%)","Type":"Build Cache"}`

const fakeDFRowsNumeric = `{"Active":0,"Count":148,"Size":91605585920,"Reclaimable":91605585920,"Type":"Build Cache"}`

const fakePsAll = `{"Command":"\"sleep 30\"","CreatedAt":"2026-12-28 10:00:00 +0000 UTC","ID":"a1","Image":"temporality-sandbox:latest","Labels":"temporality.project=omni","Names":"temporality-sandbox-a1","SizeRw":"123MB","State":"running","Status":"Up 2 hours"}
{"Command":"\"sleep 5\"","CreatedAt":"2026-12-20 08:00:00 +0000 UTC","ID":"b2","Image":"temporality-sandbox:latest","Labels":"temporality.project=omni","Names":"temporality-sandbox-b2","SizeRw":"1.5GB","State":"exited","Status":"Exited (0) 8 days ago"}
{"Command":"\"nginx\"","CreatedAt":"2026-12-01 00:00:00 +0000 UTC","ID":"c3","Image":"nginx:1.29","Labels":"","Names":"stack-nginx","SizeRw":"10MB","State":"running","Status":"Up 4 weeks"}`

// inspect answers in the same order as the ps names the reader passes.
const fakeInspectStates = `{"Status":"running","Running":true,"FinishedAt":"0001-01-01T00:00:00Z"}
{"Status":"exited","Running":false,"FinishedAt":"2026-12-21T08:30:00Z"}`

func readCalls(t *testing.T, calls string) string {
	t.Helper()
	raw, err := os.ReadFile(calls)
	if err != nil {
		t.Fatalf("read calls.log: %v", err)
	}
	return string(raw)
}

func TestReadDockerStoreRows(t *testing.T) {
	binary, _ := writeFakeDocker(t, fakeDFRows, "", "", "", "Total reclaimed space: 3.452GB")
	report := ReadDockerStore(context.Background(), binary)
	if !report.Available || report.Error != "" {
		t.Fatalf("available/error = %v/%q", report.Available, report.Error)
	}
	if len(report.Rows) != 4 {
		t.Fatalf("rows = %+v, want 4", report.Rows)
	}
	containers := report.Rows[1]
	if containers.Type != "Containers" || containers.Count != 24 || containers.SizeBytes != 68_900_000_000 || containers.ReclaimableBytes != 40_200_000_000 {
		t.Errorf("containers row = %+v", containers)
	}
	cache := report.Rows[3]
	if cache.Type != "Build Cache" || cache.ReclaimableBytes != 85_300_000_000 {
		t.Errorf("build cache row = %+v", cache)
	}
}

func TestReadDockerStoreLenientNumericFields(t *testing.T) {
	// Some docker versions emit numbers instead of humanized strings.
	binary, _ := writeFakeDocker(t, fakeDFRowsNumeric, "", "", "", "")
	report := ReadDockerStore(context.Background(), binary)
	if !report.Available || len(report.Rows) != 1 {
		t.Fatalf("report = %+v", report)
	}
	if report.Rows[0].Count != 148 || report.Rows[0].SizeBytes != 91_605_585_920 || report.Rows[0].ReclaimableBytes != 91_605_585_920 {
		t.Errorf("row = %+v", report.Rows[0])
	}
}

func TestReadDockerStoreUnavailable(t *testing.T) {
	binary, _ := writeFakeDocker(t, "", "", "", "", "")
	report := ReadDockerStore(context.Background(), binary)
	if report.Available || report.Error == "" {
		t.Fatalf("report = %+v, want unavailable with error", report)
	}
	if len(report.Rows) != 0 {
		t.Errorf("rows = %+v, want none", report.Rows)
	}
}

func TestReadDockerSandboxesStitchesPsAndInspect(t *testing.T) {
	binary, _ := writeFakeDocker(t, fakeDFRows, fakePsAll, fakeInspectStates, "", "")
	containers, err := ReadDockerSandboxes(context.Background(), binary)
	if err != nil {
		t.Fatal(err)
	}
	// The foreign nginx container must not appear; both temporality ones must.
	if len(containers) != 2 {
		t.Fatalf("containers = %+v, want 2", containers)
	}
	running, exited := containers[0], containers[1]
	if running.Name != "temporality-sandbox-a1" || running.State != "running" {
		t.Errorf("running = %+v", running)
	}
	if running.SizeRwBytes != 123_000_000 || running.FinishedAt != "" {
		t.Errorf("running container must have a writable size and no finish time: %+v", running)
	}
	if exited.Name != "temporality-sandbox-b2" || exited.State != "exited" {
		t.Errorf("exited = %+v", exited)
	}
	if exited.SizeRwBytes != 1_500_000_000 {
		t.Errorf("size rw = %d", exited.SizeRwBytes)
	}
	if exited.CreatedAt != "2026-12-20T08:00:00Z" {
		t.Errorf("created at = %q", exited.CreatedAt)
	}
	if exited.FinishedAt != "2026-12-21T08:30:00Z" {
		t.Errorf("finished at = %q", exited.FinishedAt)
	}
}

func TestRemoveDockerContainerLogsPlainRm(t *testing.T) {
	binary, calls := writeFakeDocker(t, "", "", "", "temporality-sandbox-b2", "")
	if err := RemoveDockerContainer(context.Background(), binary, "temporality-sandbox-b2"); err != nil {
		t.Fatal(err)
	}
	if got := readCalls(t, calls); !containsLine(got, "rm temporality-sandbox-b2") {
		t.Fatalf("calls = %q, want a plain rm", got)
	}
}

func TestPruneDockerBuildCacheParsesReclaimed(t *testing.T) {
	binary, calls := writeFakeDocker(t, "", "", "", "", "Total reclaimed space: 3.452GB")
	freed, err := PruneDockerBuildCache(context.Background(), binary, 168*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if freed != 3_452_000_000 {
		t.Errorf("freed = %d, want 3452000000", freed)
	}
	if got := readCalls(t, calls); !containsLine(got, "builder prune --force --keep-duration 168h0m0s") {
		t.Fatalf("calls = %q, want the keep-duration flag", got)
	}
}

func containsLine(haystack, needle string) bool {
	for _, line := range splitLines(haystack) {
		if line == needle {
			return true
		}
	}
	return false
}

func splitLines(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			lines = append(lines, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}
