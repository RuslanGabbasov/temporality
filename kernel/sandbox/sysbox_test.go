package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The sysbox contour of one container (docs/sysbox-sandbox.md §4): the outer
// container is a system container on sysbox-runc with root inside and engine
// storage bind-mounted from the sandbox's own tree. The resource limits stay
// exactly where they were — the outer container remains the single point where
// limits are enforced (§7).

func TestSysboxRunFlagsOwnTheInnerEngineContour(t *testing.T) {
	root := t.TempDir()
	runner := &Docker{Root: root, Image: "sandbox@sha256:abc", Memory: "1g", CPUs: "2", PIDs: 128, UID: 10001, GID: 10001, ScratchSize: "512m", TmpSize: "256m"}
	request := Request{Command: []string{"docker", "ps"}, RuntimeMode: RuntimeSysbox}
	oneShotName := "temporality-sandbox-test"
	oneShot := strings.Join(runner.arguments("/srv/work/repo", request, oneShotName, nil), " ")
	oneShotBase := filepath.Join(root, "scratch", ".oneshot", oneShotName)
	for _, required := range []string{
		"--runtime=" + SysboxRuntimeName,
		"--read-only",
		"--security-opt=no-new-privileges",
		"--pids-limit 128", "--memory 1g", "--memory-swap 1g", "--cpus 2", "--ulimit nofile=1024:1024",
		"--tmpfs /run:rw,exec,nosuid,size=64m",
		filepath.Join(oneShotBase, ".docker") + ":/var/lib/docker:rw",
		filepath.Join(oneShotBase, ".containerd") + ":/var/lib/containerd:rw",
	} {
		if !strings.Contains(oneShot, required) {
			t.Errorf("sysbox one-shot args missing %q: %s", required, oneShot)
		}
	}
	for _, forbidden := range []string{"--user", "--cap-drop=ALL", "--privileged"} {
		if strings.Contains(oneShot, forbidden) {
			t.Errorf("sysbox one-shot args must not carry %q: %s", forbidden, oneShot)
		}
	}

	// The keep-alive creation gets the same contour, with run-scoped engine
	// storage under the run's scratch tree (§5.2).
	request.ScratchKey = "proj/run-1"
	keepAlive := strings.Join(runner.keepAliveArgs("/srv/work/repo", request, oneShotName, nil), " ")
	scratch := runner.runScratchDir("proj/run-1")
	for _, required := range []string{
		"run -d --runtime=" + SysboxRuntimeName,
		"--security-opt=no-new-privileges",
		"--pids-limit 128",
		scratch + "/.docker:/var/lib/docker:rw",
		scratch + "/.containerd:/var/lib/containerd:rw",
	} {
		if !strings.Contains(keepAlive, required) {
			t.Errorf("sysbox keep-alive args missing %q: %s", required, keepAlive)
		}
	}
	for _, forbidden := range []string{"--user", "--cap-drop=ALL", "--privileged"} {
		if strings.Contains(keepAlive, forbidden) {
			t.Errorf("sysbox keep-alive args must not carry %q: %s", forbidden, keepAlive)
		}
	}
}

// Standard mode must stay byte-for-byte the classic contour (§12): the sysbox
// flags are invisible, the user and capability drop stay.
func TestStandardRunFlagsKeepTheClassicContour(t *testing.T) {
	runner := &Docker{Image: "sandbox@sha256:abc", Memory: "1g", CPUs: "2", PIDs: 128, UID: 10001, GID: 10001, ScratchSize: "512m", TmpSize: "256m"}
	args := strings.Join(runner.arguments("/srv/work/repo", Request{Command: []string{"ls"}}, "temporality-sandbox-test", nil), " ")
	for _, required := range []string{"--cap-drop=ALL", "--user 10001:10001", "--security-opt=no-new-privileges", "--read-only"} {
		if !strings.Contains(args, required) {
			t.Errorf("standard args missing %q: %s", required, args)
		}
	}
	for _, forbidden := range []string{"--runtime=", "/var/lib/docker", "/var/lib/containerd", "--tmpfs /run"} {
		if strings.Contains(args, forbidden) {
			t.Errorf("standard args must not carry %q: %s", forbidden, args)
		}
	}
}

// docker exec must reach the inner engine's socket: in sysbox mode the CLI
// runs as root (§4.3), while standard execs keep restating the sandbox user.
func TestSysboxExecRunsAsRoot(t *testing.T) {
	runner := &Docker{UID: 10001, GID: 10001}
	rc := &runContainer{name: "temporality-sandbox-test"}
	sysbox := strings.Join(runner.execArgs(rc, Request{Command: []string{"docker", "info"}, RuntimeMode: RuntimeSysbox}), " ")
	if strings.Contains(sysbox, "--user") {
		t.Fatalf("sysbox exec must run as root: %s", sysbox)
	}
	if !strings.Contains(sysbox, "--workdir /workspace") || !strings.Contains(sysbox, "temporality-sandbox-test") {
		t.Fatalf("exec must keep workdir and target: %s", sysbox)
	}
	standard := strings.Join(runner.execArgs(rc, Request{Command: []string{"ls"}}), " ")
	if !strings.Contains(standard, "--user 10001:10001") {
		t.Fatalf("standard exec must restate the user: %s", standard)
	}
}

// A mode switch retires the reused container (§3.2, recreation): the
// fingerprint is part of the run identity, "" and "standard" are one contour.
func TestContainerFingerprintTracksRuntimeMode(t *testing.T) {
	runner := &Docker{Image: "sandbox@sha256:abc", UID: 10001, GID: 10001}
	standard := runner.containerFingerprint("/w", Request{})
	sysbox := runner.containerFingerprint("/w", Request{RuntimeMode: RuntimeSysbox})
	if standard == sysbox {
		t.Fatal("switching the runtime mode must retire the reused container")
	}
	if explicit := runner.containerFingerprint("/w", Request{RuntimeMode: RuntimeStandard}); explicit != standard {
		t.Fatalf("empty mode and explicit standard are one contour: %q vs %q", explicit, standard)
	}
}

// Fail closed before any container work (§4): the host socket is forbidden in
// sysbox mode (§4.3), and an unknown mode is a refusal, never a downgrade.
func TestExecuteFailClosedRuntimeChecks(t *testing.T) {
	runner, logPath := writeReuseRunner(t, "case \"$1\" in\nrun) echo cid;;\nesac\nexit 0\n")
	workspace := filepath.Join(runner.Root, "repo")

	request := reuseRequest(workspace, "", "docker", "ps")
	request.RuntimeMode = RuntimeSysbox
	request.DockerSocket = true
	if _, err := runner.Execute(context.Background(), request); !errors.Is(err, ErrHostSocketForbidden) {
		t.Fatalf("sysbox + host socket must return ErrHostSocketForbidden, got %v", err)
	}

	if _, err := runner.Execute(context.Background(), Request{Workspace: workspace, Command: []string{"ls"}, RuntimeMode: "kvm"}); err == nil {
		t.Fatal("an unknown runtime mode must refuse")
	}

	log := sysboxLog(t, logPath)
	if strings.Contains(log, "run ") || strings.Contains(log, "exec ") {
		t.Fatalf("fail-closed checks must precede any container work:\n%s", log)
	}
}

// sysboxLog tolerates a log the fake docker never wrote: fail-closed checks
// must reach no docker call at all, and the missing file is exactly that
// verdict.
func sysboxLog(t *testing.T, logPath string) string {
	t.Helper()
	raw, err := os.ReadFile(logPath)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// A sysbox run on a host without the sysbox-runc runtime is a controlled error
// with the reason — and NO fallback to standard, no container at all (§4.1).
func TestExecuteSysboxWithoutHostRuntimeFailsWithoutFallback(t *testing.T) {
	runner, logPath := writeReuseRunner(t, "case \"$1\" in\ninfo) echo '{\"runc\":{}}';;\nesac\nexit 0\n")
	request := reuseRequest(filepath.Join(runner.Root, "repo"), "proj/run-1", "printf", "ok")
	request.RuntimeMode = RuntimeSysbox
	if _, err := runner.Execute(context.Background(), request); err == nil {
		t.Fatal("a missing sysbox-runc must refuse the run")
	} else if !strings.Contains(err.Error(), SysboxRuntimeName) {
		t.Fatalf("the refusal must name the missing runtime, got: %v", err)
	}
	log := sysboxLog(t, logPath)
	if strings.Contains(log, "run ") || strings.Contains(log, "exec ") {
		t.Fatalf("no container may be created when the mode cannot be served:\n%s", log)
	}
}

// §8.1.8: the agent must not get a system container whose inner engine is
// still booting — createRunContainer polls `docker exec <name> docker info`
// until the engine answers before the command runs.
func TestSysboxKeepAliveWaitsForInnerEngine(t *testing.T) {
	runner, logPath := writeReuseRunner(t, "case \"$1\" in\n"+
		"info) echo '{\"runc\":{},\"sysbox-runc\":{}}';;\n"+
		"run)\n"+
		"  if [ ! -d \"$SANDBOX_TEST_ROOT/scratch/proj/run-1/.docker\" ] || [ ! -d \"$SANDBOX_TEST_ROOT/scratch/proj/run-1/.containerd\" ]; then\n"+
		"    echo 'engine storage missing' >&2; exit 125\n"+
		"  fi\n"+
		"  echo cid;;\n"+
		"exec)\n"+
		"  if [ \"$3\" = \"docker\" ] && [ \"$4\" = \"info\" ]; then\n"+
		"    n=$(cat \"$SANDBOX_TEST_COUNT\" 2>/dev/null || echo 0)\n"+
		"    n=$((n+1)); echo \"$n\" > \"$SANDBOX_TEST_COUNT\"\n"+
		"    if [ \"$n\" -lt 3 ]; then exit 1; fi\n"+
		"    exit 0\n"+
		"  fi\n"+
		"  echo exec-output;;\n"+
		"rm) exit 0;;\n"+
		"esac\nexit 0\n")
	t.Setenv("SANDBOX_TEST_COUNT", filepath.Join(t.TempDir(), "probes"))
	t.Setenv("SANDBOX_TEST_ROOT", runner.Root)
	request := reuseRequest(filepath.Join(runner.Root, "repo"), "proj/run-1", "docker", "compose", "up", "-d")
	request.RuntimeMode = RuntimeSysbox
	result, err := runner.Execute(context.Background(), request)
	if err != nil {
		t.Fatalf("the gate must wait and then succeed: %v", err)
	}
	if !strings.Contains(result.Output, "exec-output") {
		t.Fatalf("the command must run only after the engine is ready: %#v", result)
	}
	probes, err := os.ReadFile(os.Getenv("SANDBOX_TEST_COUNT"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(probes)) != "3" {
		t.Fatalf("readiness probes = %s, want 3 (two refused polls, then ready)", probes)
	}
	log := reuseLog(t, logPath)
	if got := countLogLines(log, "exec "); got != 4 {
		t.Fatalf("exec calls = %d, want 4 (3 readiness polls + the command)\n%s", got, log)
	}
}

// A half-booted system container never serves the agent: on readiness timeout
// it is removed and the failure carries the daemon's log tail (§9.1).
func TestSysboxInnerEngineTimeoutRemovesContainer(t *testing.T) {
	runner, logPath := writeReuseRunner(t, "case \"$1\" in\n"+
		"info) echo '{\"runc\":{},\"sysbox-runc\":{}}';;\n"+
		"run) echo cid;;\n"+
		"exec) exit 1;;\n"+
		"logs) echo 'dockerd: failed to load containerd: address already in use';;\n"+
		"rm) exit 0;;\n"+
		"esac\nexit 0\n")
	t.Setenv("KERNEL_SANDBOX_SYSBOX_READY_TIMEOUT", "1s")
	request := reuseRequest(filepath.Join(runner.Root, "repo"), "proj/run-1", "printf", "ok")
	request.RuntimeMode = RuntimeSysbox
	_, err := runner.Execute(context.Background(), request)
	if err == nil || !strings.Contains(err.Error(), "inner Docker Engine failed to become ready") {
		t.Fatalf("expected the readiness failure, got %v", err)
	}
	if !strings.Contains(err.Error(), "address already in use") {
		t.Fatalf("the daemon log tail must ride the error: %v", err)
	}
	log := reuseLog(t, logPath)
	names := runContainerNames(log)
	if len(names) != 1 || !strings.Contains(log, "rm --force "+names[0]) {
		t.Fatalf("the half-booted container must be removed:\n%s", log)
	}
	if len(runner.runs) != 0 {
		t.Fatalf("a failed boot must leave no registry entry: %v", runner.runs)
	}
}

// §5.2: a one-shot sysbox run gets throwaway engine storage under the sandbox
// root, removed with the run — nested volumes and build cache never outlive it.
func TestExecuteOneShotSysboxRemovesEngineScratch(t *testing.T) {
	runner, _ := writeReuseRunner(t, "case \"$1\" in\n"+
		"info) echo '{\"runc\":{},\"sysbox-runc\":{}}';;\n"+
		"run)\n"+
		"  name=''; prev=''\n"+
		"  for a in \"$@\"; do\n"+
		"    if [ \"$prev\" = \"--name\" ]; then name=\"$a\"; fi\n"+
		"    prev=\"$a\"\n"+
		"  done\n"+
		"  if [ -d \"$SANDBOX_TEST_ROOT/scratch/.oneshot/$name/.docker\" ] && [ -d \"$SANDBOX_TEST_ROOT/scratch/.oneshot/$name/.containerd\" ]; then\n"+
		"    touch \"$SANDBOX_TEST_ROOT/engine-dirs-ready\"\n"+
		"    exit 0\n"+
		"  fi\n"+
		"  echo 'engine storage missing' >&2; exit 125;;\n"+
		"rm) exit 0;;\n"+
		"esac\nexit 0\n")
	t.Setenv("SANDBOX_TEST_ROOT", runner.Root)
	request := reuseRequest(filepath.Join(runner.Root, "repo"), "", "printf", "ok")
	request.RuntimeMode = RuntimeSysbox
	result, err := runner.Execute(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if result.ExitCode != 0 {
		t.Fatalf("the run must find its engine storage pre-created: %#v", result)
	}
	if _, err := os.Stat(filepath.Join(runner.Root, "engine-dirs-ready")); err != nil {
		t.Fatalf("the engine dirs must pre-exist at run time: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(runner.Root, "scratch", ".oneshot"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("one-shot engine storage must die with the run, left: %v", entries)
	}
}

// The idle reaper must not count the inner engine's own processes as work —
// otherwise every sysbox container looks busy forever and never reaps (§8).
func TestKeepAliveProcessesTreatSysboxEngineAsIdle(t *testing.T) {
	idle := "PID USER TIME COMMAND\n" +
		"1 root 0:00 /sbin/docker-init -- /usr/local/bin/temporality-sysbox-init sleep infinity\n" +
		"7 root 0:02 /usr/bin/dockerd --host=unix:///var/run/docker.sock --data-root=/var/lib/docker\n" +
		"12 root 0:01 /usr/bin/containerd\n" +
		"14 root 0:00 containerd-shim-runc-v2 -namespace moby -id deadbeef\n" +
		"18 root 0:00 pause\n" +
		"20 root 0:00 /usr/local/bin/temporality-sysbox-init sleep infinity\n" +
		"21 root 0:00 sleep infinity\n"
	if !keepAliveProcessesOnly(idle) {
		t.Fatal("the engine stack beside the sleeper is still idle")
	}
	busy := "PID USER TIME COMMAND\n" +
		"7 root 0:02 /usr/bin/dockerd --host=unix:///var/run/docker.sock\n" +
		"21 root 0:00 sleep infinity\n" +
		"30 root 0:05 go build ./...\n"
	if keepAliveProcessesOnly(busy) {
		t.Fatal("a real command beyond the engine stack is work")
	}
	// A command whose ARGV merely mentions the engine stays work.
	mention := "PID USER TIME COMMAND\n" +
		"30 root 0:05 bash -lc dockerd --validate\n"
	if keepAliveProcessesOnly(mention) {
		t.Fatal("a shell that merely mentions dockerd is work")
	}
}
