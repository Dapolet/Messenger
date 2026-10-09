#!/bin/bash
#
# Starts `pnpm dev:web` once Docker is up. Installed as a LaunchAgent by
# scripts/install-dev-autostart.sh; not meant to be run by hand, though it can be
# while debugging.
#
# Why this exists and why it is not a container: the API is containerised so a
# `restart: unless-stopped` policy can bring it back when the Docker daemon
# starts, but `dev:web` has to stay on the host — Vite is what serves the browser
# tab, and its config deliberately binds 127.0.0.1 so the renderer is never
# advertised on the LAN (apps/client/vite.config.ts). A host process gets no
# restart policy, so launchd is what owns its lifecycle.
#
# Docker Desktop exposes no post-start hook, which is why this polls instead of
# being triggered by an event. Waiting is strictly better than starting blind:
# without it, Vite comes up against an API that has not finished connecting to
# Postgres, and the first page load fails on a WebSocket that is not listening yet.

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

VITE_PORT="${BLOOM_DEV_WEB_PORT:-5173}"

log() { printf '%s dev-web-autostart: %s\n' "$(date '+%Y-%m-%dT%H:%M:%S')" "$*"; }

# Clear a previous instance of *this* dev server off the port.
#
# Why this is needed: the job is started as `exec pnpm dev:web`, which makes pnpm
# — not Vite — the process launchd owns, and pnpm does not forward the signal it
# receives on bootout to the Vite process it spawned. So `launchctl bootout`
# leaves Vite orphaned but still holding the port, and the next start then finds
# 5173 taken. Vite's answer to that is not an error: it says "Port 5173 is in
# use, trying another one..." and serves on 5174, leaving the browser pointed at
# a stale server and every "why is my change not showing up" question downstream.
#
# The kill is scoped to a Vite whose command line names this checkout. A listener
# on the port that is *not* ours is somebody else's server and is left alone —
# only the operator can decide that.
release_port() {
	local pids
	pids="$(lsof -nP -iTCP:"$VITE_PORT" -sTCP:LISTEN -t 2>/dev/null || true)"
	[[ -z "$pids" ]] && return 0

	local pid cmd
	for pid in $pids; do
		cmd="$(ps -o command= -p "$pid" 2>/dev/null || true)"
		if [[ "$cmd" == *vite* && "$cmd" == *"$REPO_ROOT"* ]]; then
			log "stopping a previous dev server for this checkout (pid $pid)"
			kill "$pid" 2>/dev/null || true
			for _ in 1 2 3 4 5 6 7 8 9 10; do
				kill -0 "$pid" 2>/dev/null || break
				sleep 0.5
			done
			kill -9 "$pid" 2>/dev/null || true
		else
			log "WARNING: port ${VITE_PORT} is held by another process (pid ${pid}: ${cmd})"
			log "WARNING: Vite will fall back to another port; browser and logs will disagree."
		fi
	done
}

# How long to wait before giving up. Generous, because Docker Desktop can take a
# while on a cold login, but finite: an agent that polls forever looks like a
# hung launchd job rather than a dev container that never started.
WAIT_SECONDS="${BLOOM_DEV_WEB_WAIT_SECONDS:-300}"
API_URL="${BLOOM_DEV_WEB_API_URL:-http://127.0.0.1:8080/readyz}"

log "waiting for the Docker engine (up to ${WAIT_SECONDS}s)"
# Distinguish "the engine is still starting" from "docker is not on PATH". Both
# present identically through the loop below, and the second one is not a timing
# problem at all — waiting out the full timeout for a binary that does not exist
# hides the real cause behind a plausible-looking story about Docker being slow.
if ! command -v docker >/dev/null 2>&1; then
	log "docker is not on PATH ($PATH)."
	log "launchd starts jobs with its own minimal PATH; re-run scripts/install-dev-autostart.sh"
	log "from a shell where docker resolves to relaunch with the right one."
	exit 1
fi

deadline=$((SECONDS + WAIT_SECONDS))
until docker info >/dev/null 2>&1; do
	if (( SECONDS >= deadline )); then
		log "Docker engine never became ready; giving up. Start Docker and run 'pnpm dev:web' by hand."
		exit 1
	fi
	sleep 2
done
log "Docker engine is up"

# The API is only useful once it can reach Postgres and Redis, and /readyz is the
# endpoint that actually proves both. Skipped entirely if BLOOM_DEV_WEB_WAIT_API
# is set to 0, for the case where the API is deliberately not containerised.
if [[ "${BLOOM_DEV_WEB_WAIT_API:-1}" != "0" ]]; then
	log "waiting for the API at ${API_URL}"
	until curl -fsS -o /dev/null "$API_URL" 2>/dev/null; do
		if (( SECONDS >= deadline )); then
			log "API never became ready at ${API_URL}; starting Vite anyway."
			break
		fi
		sleep 2
	done
	log "API is ready"
fi

# exec, so what launchd owns is as close to the dev server as pnpm allows: on
# bootout the job ends at pnpm rather than leaving a wrapper shell alive. That is
# not the whole story — pnpm does not forward the signal to Vite — which is what
# release_port() above exists to clean up.
log "starting pnpm dev:web"
release_port
exec pnpm dev:web