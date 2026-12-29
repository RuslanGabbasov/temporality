package main

// The docker store routes over a fake docker binary: ps lists one running and
// one finished sandbox container, inspect gives their exit times, rm and
// builder prune record their invocations in calls.log. The tests assert the
// dry-run plan picks only the expired exited container, the real run removes
// exactly that container in the background, and the policy fields round-trip
// and drive the sweeper cycle.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/temporality-project/temporality/controlplane"
)

// writeDockerFake writes a docker stub that logs every invocation and answers
// the five subcommands the routes and the sweeper phase use.
func writeDockerFake(t *testing.T, ps, inspect, df, pruneOutput string) (binary, calls string) {
	t.Helper()
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls.log")
	script := "#!/bin/sh\n" +
		"echo \"$@\" >> " + calls + "\n" +
		"if [ \"$1\" = \"ps\" ]; then\n  echo '" + ps + "'\nfi\n" +
		"if [ \"$1\" = \"inspect\" ]; then\n  echo '" + inspect + "'\nfi\n" +
		"if [ \"$1\" = \"system\" ]; then\n  echo '" + df + "'\nfi\n" +
		"if [ \"$1\" = \"builder\" ]; then\n  echo \"Total reclaimed space: " + pruneOutput + "\"\nfi\n" +
		"exit 0\n"
	path := filepath.Join(dir, "docker")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path, calls
}

func readDockerCalls(t *testing.T, calls string) string {
	t.Helper()
	raw, err := os.ReadFile(calls)
	if err != nil {
		if os.IsNotExist(err) {
			// The stub writes the log on its first invocation — no file means
			// docker was never called, which some tests assert as success.
			return ""
		}
		t.Fatal(err)
	}
	return string(raw)
}

func hasCall(log, needle string) bool {
	for _, line := range strings.Split(log, "\n") {
		if strings.TrimSpace(line) == needle {
			return true
		}
	}
	return false
}

const dockerTestPS = `{"Command":"\"sleep 30\"","CreatedAt":"2026-12-28 10:00:00 +0000 UTC","ID":"a1","Image":"temporality-sandbox:latest","Names":"temporality-sandbox-live","SizeRw":"40MB","State":"running","Status":"Up 2 hours"}
{"Command":"\"sleep 5\"","CreatedAt":"2026-12-01 08:00:00 +0000 UTC","ID":"b2","Image":"temporality-sandbox:latest","Names":"temporality-sandbox-dead","SizeRw":"1.5GB","State":"exited","Status":"Exited (0) 27 days ago"}
{"Command":"\"sleep 5\"","CreatedAt":"2026-12-28 08:00:00 +0000 UTC","ID":"c3","Image":"temporality-sandbox:latest","Names":"temporality-sandbox-fresh","SizeRw":"900MB","State":"exited","Status":"Exited (0) 4 hours ago"}`

const dockerTestInspect = `{"Status":"running","Running":true,"FinishedAt":"0001-01-01T00:00:00Z"}
{"Status":"exited","Running":false,"FinishedAt":"2026-12-02T08:30:00Z"}
{"Status":"exited","Running":false,"FinishedAt":"2026-12-28T09:30:00Z"}`

const dockerTestDF = `{"Active":"1","Count":"2","Size":"1GB","Reclaimable":"0.2GB (20%)","Type":"Images"}
{"Active":"0","Count":"148","Size":"85.3GB","Reclaimable":"85.3GB (100%)","Type":"Build Cache"}`

func newDockerStoreTestServer(t *testing.T, dockerBinary string, store storageSweepStore, events sandboxProfileOutbox) *httptest.Server {
	t.Helper()
	gate, err := controlplane.NewGate("readertoken:reader:reader:*\nwritertoken:writer:writer:*\noperatortoken:operator:operator:*")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerDockerStoreRoutes(mux, gate, dockerBinary, store, events)
	return httptest.NewServer(gate.Authenticate(mux))
}

func dockerGet(t *testing.T, server *httptest.Server, token, path string) (int, string) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, server.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(raw)
}

func dockerPost(t *testing.T, server *httptest.Server, token, path, body string) (int, string) {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(raw)
}

func decodeDockerPrune(t *testing.T, body string) dockerPruneResponse {
	t.Helper()
	var view dockerPruneResponse
	if err := json.Unmarshal([]byte(body), &view); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return view
}

func TestDockerStoreViewOverFakeDocker(t *testing.T) {
	binary, _ := writeDockerFake(t, dockerTestPS, dockerTestInspect, dockerTestDF, "")
	server := newDockerStoreTestServer(t, binary, newFakeStorageSweepStore(), &captureProfileOutbox{})
	defer server.Close()

	code, body := dockerGet(t, server, "readertoken", "/v1/system/docker")
	if code != 200 {
		t.Fatalf("GET /v1/system/docker = %d: %s", code, body)
	}
	var view dockerStoreView
	if err := json.Unmarshal([]byte(body), &view); err != nil {
		t.Fatal(err)
	}
	if !view.Available || len(view.Rows) != 2 || len(view.Containers) != 3 {
		t.Fatalf("view = %+v", view)
	}
	// The finished container carries its exit time; the running one none.
	var finished, running bool
	for _, c := range view.Containers {
		if c.Name == "temporality-sandbox-dead" {
			finished = c.State == "exited" && c.FinishedAt == "2026-12-02T08:30:00Z" && c.SizeRwBytes == 1_500_000_000
		}
		if c.Name == "temporality-sandbox-live" {
			running = c.State == "running" && c.FinishedAt == ""
		}
	}
	if !finished || !running {
		t.Fatalf("containers = %+v", view.Containers)
	}
}

func TestDockerPruneRequiresOperator(t *testing.T) {
	binary, _ := writeDockerFake(t, dockerTestPS, dockerTestInspect, dockerTestDF, "1GB")
	server := newDockerStoreTestServer(t, binary, newFakeStorageSweepStore(), &captureProfileOutbox{})
	defer server.Close()

	// A reader must not be able to prune anything.
	code, _ := dockerPost(t, server, "readertoken", "/v1/system/docker/prune", `{"dry_run":true,"containers":true}`)
	if code != 403 {
		t.Fatalf("reader prune = %d, want 403", code)
	}
}

func TestDockerPruneDryRunPlansOnlyExpiredExited(t *testing.T) {
	binary, calls := writeDockerFake(t, dockerTestPS, dockerTestInspect, dockerTestDF, "1GB")
	server := newDockerStoreTestServer(t, binary, newFakeStorageSweepStore(), &captureProfileOutbox{})
	defer server.Close()

	code, body := dockerPost(t, server, "operatortoken", "/v1/system/docker/prune",
		`{"dry_run":true,"containers":true,"build_cache":true,"container_ttl_hours":168,"build_cache_ttl_hours":168}`)
	if code != 200 {
		t.Fatalf("prune = %d: %s", code, body)
	}
	view := decodeDockerPrune(t, body)
	if !view.DryRun || view.Plan == nil || len(*view.Plan) != 2 {
		t.Fatalf("plan = %+v", view)
	}
	// 168h window: temporality-sandbox-dead (exited 2026-12-02) is in,
	// the fresh exit and the running container are out, build cache is the
	// df estimate. No rm may run during a dry run.
	kinds := map[string]int64{}
	for _, e := range *view.Plan {
		kinds[e.Kind] += e.Bytes
	}
	if kinds["container"] != 1_500_000_000 || kinds["build_cache"] != 85_300_000_000 {
		t.Fatalf("plan bytes = %+v (%+v)", kinds, *view.Plan)
	}
	if log := readDockerCalls(t, calls); strings.Contains(log, " rm ") || strings.Contains(log, "builder") {
		t.Fatalf("dry run must not delete: %q", log)
	}
}

func TestDockerPruneRealRunRemovesInBackground(t *testing.T) {
	binary, calls := writeDockerFake(t, dockerTestPS, dockerTestInspect, dockerTestDF, "2.5GB")
	store := newFakeStorageSweepStore()
	outbox := &captureProfileOutbox{}
	server := newDockerStoreTestServer(t, binary, store, outbox)
	defer server.Close()

	code, body := dockerPost(t, server, "operatortoken", "/v1/system/docker/prune",
		`{"dry_run":false,"containers":true,"build_cache":true,"container_ttl_hours":168,"build_cache_ttl_hours":168}`)
	if code != 200 {
		t.Fatalf("prune = %d: %s", code, body)
	}
	view := decodeDockerPrune(t, body)
	if !view.Async || view.Removed != 1 {
		t.Fatalf("answer = %+v", view)
	}
	storageSweepAsyncWG.Wait()

	log := readDockerCalls(t, calls)
	// The expired container goes, the fresh exit and the running one stay.
	if !hasCall(log, "rm temporality-sandbox-dead") {
		t.Fatalf("calls = %q, want the expired container removed", log)
	}
	if hasCall(log, "rm temporality-sandbox-fresh") || hasCall(log, "rm temporality-sandbox-live") {
		t.Fatalf("calls = %q, only the expired container may go", log)
	}
	if !hasCall(log, "builder prune --force --keep-duration 168h0m0s") {
		t.Fatalf("calls = %q, want the keep-duration prune", log)
	}
	events := outbox.byType("docker.pruned")
	if len(events) != 1 {
		t.Fatalf("events = %d", len(events))
	}
	final := events[len(events)-1].Data
	if final["removed"] != 1 || final["freed_bytes"].(int64) == 0 {
		t.Fatalf("final event = %+v", final)
	}
	if len(store.audits) != 1 || store.audits[0].action != auditDockerPruned {
		t.Fatalf("audits = %+v", store.audits)
	}
	// The journal must carry the removals: one container row + the cache.
	if len(outbox.byType("storage.evicted")) != 2 {
		t.Fatalf("evicted rows = %+v", outbox.byType("storage.evicted"))
	}
}

func TestDockerPruneValidatesTargetsAndTTL(t *testing.T) {
	binary, _ := writeDockerFake(t, dockerTestPS, dockerTestInspect, dockerTestDF, "1GB")
	server := newDockerStoreTestServer(t, binary, newFakeStorageSweepStore(), &captureProfileOutbox{})
	defer server.Close()

	cases := []struct{ body, want string }{
		{`{"dry_run":true}`, "at least one target"},
		{`{"dry_run":true,"containers":true,"container_ttl_hours":0}`, "between 1"},
		{`{"dry_run":true,"build_cache":true,"build_cache_ttl_hours":-5}`, "between 1"},
	}
	for _, c := range cases {
		code, body := dockerPost(t, server, "operatortoken", "/v1/system/docker/prune", c.body)
		if code != 422 || !strings.Contains(body, c.want) {
			t.Fatalf("prune %s = %d %q, want 422 %q", c.body, code, body, c.want)
		}
	}
}

func TestStoragePolicyDockerFieldsRoundTrip(t *testing.T) {
	server := newStorageSweepTestServer(t, t.TempDir(), map[string][]string{}, newFakeStorageSweepStore(), &captureProfileOutbox{})
	defer server.Close()

	code, body := policyPut(t, server, "writertoken", `{"enabled":true,"cache_ttl_hours":168,"docker_container_ttl_hours":24,"docker_build_cache_hours":336}`)
	if code != 200 {
		t.Fatalf("PUT = %d: %s", code, body)
	}
	var stored storagePolicy
	if err := json.Unmarshal([]byte(body), &stored); err != nil {
		t.Fatal(err)
	}
	if stored.DockerContainerTTLHours != 24 || stored.DockerBuildCacheHours != 336 {
		t.Fatalf("policy = %+v", stored)
	}
	code, body = dockerGet(t, server, "writertoken", "/v1/workspace/storage/policies")
	if code != 200 {
		t.Fatalf("GET policies = %d: %s", code, body)
	}
	var readBack storagePolicy
	if err := json.Unmarshal([]byte(body), &readBack); err != nil {
		t.Fatal(err)
	}
	if readBack.DockerContainerTTLHours != 24 || readBack.DockerBuildCacheHours != 336 {
		t.Fatalf("read back = %+v", readBack)
	}
	code, _ = policyPut(t, server, "writertoken", `{"docker_container_ttl_hours":-1}`)
	if code != 422 {
		t.Fatalf("negative ttl = %d, want 422", code)
	}
}

func TestSweepCycleDockerPhaseRemovesExpiredContainers(t *testing.T) {
	binary, calls := writeDockerFake(t, dockerTestPS, dockerTestInspect, dockerTestDF, "3GB")
	store := newFakeStorageSweepStore()
	if err := store.SetSetting(context.Background(), storagePolicyKey,
		`{"enabled":true,"cache_ttl_hours":0,"workspace_stale_hours":0,"scratch_ttl_hours":0,"docker_container_ttl_hours":168,"docker_build_cache_hours":168}`); err != nil {
		t.Fatal(err)
	}
	outbox := &captureProfileOutbox{}
	root := t.TempDir()
	runStorageSweepCycle(context.Background(), root, &storageSnapshotCache{}, store, outbox, binary)
	storageSweepAsyncWG.Wait()

	log := readDockerCalls(t, calls)
	if !hasCall(log, "rm temporality-sandbox-dead") {
		t.Fatalf("calls = %q, want the expired container removed", log)
	}
	if hasCall(log, "rm temporality-sandbox-fresh") || hasCall(log, "rm temporality-sandbox-live") {
		t.Fatalf("calls = %q, only the expired container may go", log)
	}
	if !hasCall(log, "builder prune --force --keep-duration 168h0m0s") {
		t.Fatalf("calls = %q, want the build cache prune", log)
	}
	events := outbox.byType("storage.evicted")
	var containerRow bool
	for _, e := range events {
		if e.Data["area"] == dockerContainerArea && e.Data["path"] == "temporality-sandbox-dead" {
			containerRow = true
		}
	}
	if !containerRow {
		t.Fatalf("evicted = %+v", events)
	}
	if len(outbox.byType("storage.swept")) == 0 {
		t.Fatal("the cycle must journal its storage.swept summary")
	}
}

func TestSweepCycleDockerPhaseSkippedWithoutPolicy(t *testing.T) {
	binary, calls := writeDockerFake(t, dockerTestPS, dockerTestInspect, dockerTestDF, "3GB")
	store := newFakeStorageSweepStore()
	// Policy on, but both docker fields at 0 = выкл: no docker call at all.
	if err := store.SetSetting(context.Background(), storagePolicyKey,
		`{"enabled":true,"cache_ttl_hours":0,"workspace_stale_hours":0,"scratch_ttl_hours":0}`); err != nil {
		t.Fatal(err)
	}
	runStorageSweepCycle(context.Background(), t.TempDir(), &storageSnapshotCache{}, store, &captureProfileOutbox{}, binary)
	storageSweepAsyncWG.Wait()

	if log := readDockerCalls(t, calls); log != "" {
		t.Fatalf("docker must not be invoked without a docker policy: %q", log)
	}
}
