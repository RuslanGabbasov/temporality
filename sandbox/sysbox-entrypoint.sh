#!/bin/sh
# temporality-sysbox-init — the entrypoint of the sysbox sandbox image
# (docs/sysbox-sandbox.md §4.2). One mechanism, one fixed order:
#
#   1. prepare /run, /var/lib/docker and /var/lib/containerd;
#   2. start the inner Docker Engine (dockerd) in the background;
#   3. wait until the unix socket answers 'docker info' (60s budget);
#   4. exec the payload — the one-shot command, or 'sleep infinity' for a
#      keep-alive run container.
#
# This file mirrors the embedded Go constant sysboxEntrypointScript
# (kernel/sandbox/build.go); the image embeds the same script as base64 so a
# stdin-only build needs no build context. A sync test keeps all three copies
# identical.
set -eu

DATA_ROOT=/var/lib/docker
CONTAINERD_ROOT=/var/lib/containerd
SOCKET=/var/run/docker.sock
READY_BUDGET=60

# 1. The outer container runs with a read-only rootfs: only these mounts are
# writable. The daemon's socket and pid files live in /run (tmpfs), and both
# engine state trees live in storage owned by this sandbox (§5.2) — nested
# volumes, images and build cache die with the sandbox, never on the host.
mkdir -p /run /var/run "$DATA_ROOT" "$CONTAINERD_ROOT"

# 2. The engine: a plain unix socket, no TLS (§4.3), the graph under the
# bind-mounted data root. Its stdout/stderr stay attached so 'docker logs'
# carries the daemon's own diagnostics (§10).
dockerd --host="unix://$SOCKET" --data-root="$DATA_ROOT" &
daemon_pid=$!

# 3. Readiness gate: poll the engine itself (never the socket file alone — the
# file appears before the daemon can serve). A dead dockerd fails fast instead
# of waiting out the budget.
deadline=$(( $(date +%s) + READY_BUDGET ))
until docker info >/dev/null 2>&1; do
	if ! kill -0 "$daemon_pid" 2>/dev/null; then
		echo "temporality-sysbox-init: dockerd exited before the engine became ready" >&2
		echo "temporality-sysbox-init: the daemon output above carries the reason" >&2
		exit 1
	fi
	if [ "$(date +%s)" -ge "$deadline" ]; then
		echo "temporality-sysbox-init: inner Docker Engine failed to become ready within ${READY_BUDGET}s" >&2
		echo "temporality-sysbox-init: the daemon output above carries the reason" >&2
		exit 1
	fi
	sleep 1
done

# 4. Hand over: the payload becomes the main process and dies with the
# container. The default keeps a keep-alive container open when the caller
# passed no command.
[ "$#" -gt 0 ] || set -- sleep infinity
exec "$@"
