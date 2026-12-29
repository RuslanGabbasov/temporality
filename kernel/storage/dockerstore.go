package storage

// Docker store accounting (docs/sandbox-storage.md §3.5): the `.sandbox`
// inventory sees only what lives under KERNEL_SANDBOX_ROOT, while on a busy
// install most of the disk is docker's own store — the writable layers of
// finished sandbox containers and the build cache. These readers shell out to
// the same docker binary the kernel already uses for sandboxes and, like
// every host probe here, degrade instead of failing: an unreachable daemon
// yields Available=false and the dashboard shows dashes, not errors.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// DockerStoreRow is one `docker system df` line: the Images, Containers,
// Local Volumes and Build Cache stores with how much of each is reclaimable.
type DockerStoreRow struct {
	Type             string `json:"type"`
	Count            int64  `json:"count"`
	SizeBytes        int64  `json:"size_bytes"`
	ReclaimableBytes int64  `json:"reclaimable_bytes"`
}

// DockerStoreReport is the store accounting answer. Available=false means the
// binary or daemon was unreachable — the numbers must not be trusted then.
type DockerStoreReport struct {
	Available bool             `json:"available"`
	Error     string           `json:"error,omitempty"`
	Rows      []DockerStoreRow `json:"rows,omitempty"`
}

// ReadDockerStore asks `docker system df` for the per-store footprint.
// Short timeout: the Storage page must never hang on an unresponsive daemon.
func ReadDockerStore(ctx context.Context, binary string) DockerStoreReport {
	if binary == "" {
		binary = "docker"
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(callCtx, binary, "system", "df", "--format", "{{json .}}").Output()
	if err != nil {
		return DockerStoreReport{Available: false, Error: err.Error()}
	}
	rows, perr := parseDockerStoreDF(out)
	if perr != nil {
		return DockerStoreReport{Available: false, Error: perr.Error()}
	}
	return DockerStoreReport{Available: true, Rows: rows}
}

// parseDockerStoreDF reads the one-JSON-object-per-line df output. Docker
// versions disagree whether Count/Size/Reclaimable are numbers or humanized
// strings, so every field goes through the lenient parsers.
func parseDockerStoreDF(out []byte) ([]DockerStoreRow, error) {
	var rows []DockerStoreRow
	scanner := bufio.NewScanner(strings.NewReader(string(out)))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var raw struct {
			Type        string          `json:"Type"`
			Count       json.RawMessage `json:"Count"`
			Size        json.RawMessage `json:"Size"`
			Reclaimable json.RawMessage `json:"Reclaimable"`
		}
		if err := json.Unmarshal([]byte(line), &raw); err != nil || raw.Type == "" {
			continue
		}
		rows = append(rows, DockerStoreRow{
			Type:             raw.Type,
			Count:            parseDockerCount(raw.Count),
			SizeBytes:        parseDockerSize(raw.Size),
			ReclaimableBytes: parseDockerSize(raw.Reclaimable),
		})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("docker system df returned no rows")
	}
	return rows, nil
}

// parseDockerCount accepts 5 and "5" alike.
func parseDockerCount(raw json.RawMessage) int64 {
	text := strings.TrimSpace(string(raw))
	if text == "" || text == "null" {
		return 0
	}
	if s, err := strconv.Unquote(text); err == nil {
		text = strings.TrimSpace(s)
	}
	n, _ := strconv.ParseInt(text, 10, 64)
	return n
}

// DockerSandboxContainer is one Temporality sandbox container in any state —
// the prune story needs the finished ones with their writable-layer sizes and
// exit times, which plain `docker ps` does not report (inspect does).
type DockerSandboxContainer struct {
	Name  string `json:"name"`
	Image string `json:"image"`
	// State is docker's lifecycle state: running, exited, created, paused, dead.
	State string `json:"state"`
	// Status is docker's human string ("Up 3 hours", "Exited (0) 2 days ago").
	Status string `json:"status"`
	// CreatedAt and FinishedAt are best-effort RFC3339; empty when unknown.
	CreatedAt  string `json:"created_at,omitempty"`
	FinishedAt string `json:"finished_at,omitempty"`
	// SizeRwBytes is the container's writable layer — the bytes `docker rm`
	// actually frees (the image layers are shared and stay).
	SizeRwBytes int64 `json:"size_rw_bytes"`
}

// ReadDockerSandboxes lists every Temporality sandbox container in any state
// with writable-layer sizes (docker ps -a -s) and exit times (one batched
// inspect). A failed inspect degrades to empty FinishedAt values — the prune
// planner then simply has no exit time to act on and never deletes blindly.
func ReadDockerSandboxes(ctx context.Context, binary string) ([]DockerSandboxContainer, error) {
	if binary == "" {
		binary = "docker"
	}
	callCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	out, err := exec.CommandContext(callCtx, binary, "ps", "-a", "-s", "--filter", "name="+ContainerNamePrefix, "--format", "{{json .}}").Output()
	if err != nil {
		return nil, fmt.Errorf("list sandbox containers: %w", err)
	}
	containers := make([]DockerSandboxContainer, 0, 8)
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var row struct {
			Names     string          `json:"Names"`
			Image     string          `json:"Image"`
			State     string          `json:"State"`
			Status    string          `json:"Status"`
			CreatedAt string          `json:"CreatedAt"`
			SizeRw    json.RawMessage `json:"SizeRw"`
		}
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			continue
		}
		if !strings.HasPrefix(row.Names, ContainerNamePrefix) {
			continue
		}
		containers = append(containers, DockerSandboxContainer{
			Name:        row.Names,
			Image:       row.Image,
			State:       row.State,
			Status:      row.Status,
			CreatedAt:   parseDockerTimestamp(row.CreatedAt),
			SizeRwBytes: parseDockerSize(row.SizeRw),
		})
	}
	finished := dockerFinishedStates(callCtx, binary, containers)
	for i := range containers {
		if at, ok := finished[containers[i].Name]; ok && !at.IsZero() {
			containers[i].FinishedAt = at.UTC().Format(time.RFC3339)
		}
	}
	return containers, nil
}

// dockerFinishedStates batches `docker inspect --format {{json .State}}` over
// the given containers and returns their FinishedAt instants. Any failure
// yields an empty map: callers degrade to "unknown", never to "expired".
func dockerFinishedStates(ctx context.Context, binary string, containers []DockerSandboxContainer) map[string]time.Time {
	finished := map[string]time.Time{}
	if len(containers) == 0 {
		return finished
	}
	names := make([]string, 0, len(containers))
	for _, c := range containers {
		names = append(names, c.Name)
	}
	args := append([]string{"inspect", "--format", "{{json .State}}"}, names...)
	out, err := exec.CommandContext(ctx, binary, args...).Output()
	if err != nil {
		return finished
	}
	lines := strings.Split(string(out), "\n")
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || i >= len(names) {
			continue
		}
		var state struct {
			FinishedAt string `json:"FinishedAt"`
		}
		if err := json.Unmarshal([]byte(line), &state); err != nil {
			continue
		}
		at, err := time.Parse(time.RFC3339, state.FinishedAt)
		if err != nil {
			continue
		}
		finished[names[i]] = at
	}
	return finished
}

// parseDockerTimestamp converts docker's Go-style "2006-01-02 15:04:05 -0700
// MST" into RFC3339, keeping the raw string when it does not parse.
func parseDockerTimestamp(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if at, err := time.Parse("2006-01-02 15:04:05 -0700 MST", raw); err == nil {
		return at.UTC().Format(time.RFC3339)
	}
	return raw
}

// RemoveDockerContainer runs a plain `docker rm` — without --force on
// purpose: if the container started between planning and execution, docker
// refuses and the running sandbox is safe. The planner only ever names
// exited temporality-sandbox-* containers.
func RemoveDockerContainer(ctx context.Context, binary, name string) error {
	if binary == "" {
		binary = "docker"
	}
	callCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	out, err := exec.CommandContext(callCtx, binary, "rm", name).CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker rm %s: %s", name, strings.TrimSpace(string(out)))
	}
	return nil
}

// PruneDockerBuildCache runs `docker builder prune --force --keep-duration`
// and returns the reclaimed bytes parsed from the "Total reclaimed space"
// tail. A generous timeout of its own: a build cache can hold tens of
// gigabytes and the prune walks and unlinks every stale object — far past any
// HTTP window, which is why callers run it in the background.
func PruneDockerBuildCache(ctx context.Context, binary string, keep time.Duration) (int64, error) {
	if binary == "" {
		binary = "docker"
	}
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(callCtx, binary, "builder", "prune", "--force", "--keep-duration", keep.String()).CombinedOutput()
	if err != nil {
		tail := string(out)
		if len(tail) > 400 {
			tail = tail[len(tail)-400:]
		}
		return 0, fmt.Errorf("docker builder prune: %w: %s", err, strings.TrimSpace(tail))
	}
	scanner := bufio.NewScanner(strings.NewReader(string(out)))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if reclaimed, found := strings.CutPrefix(line, "Total reclaimed space:"); found {
			return parseDockerSize([]byte(strings.TrimSpace(reclaimed))), nil
		}
	}
	return 0, nil
}
