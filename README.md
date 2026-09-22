# Morse

Realtime messaging for the desktop and web. A Go gateway (`apps/server`, module
`morse/server` v1.27) serves a REST surface, a protobuf WebSocket endpoint, and
a Redis pub/sub fan-out loop; a pnpm workspace hosts the TypeScript client
(`apps/client`, Electron) and the shared generated protobuf TS
(`packages/shared`, `@morse/shared`).

## What works today

- **Server** (`apps/server/go`): REST (chi) + `/v1/ws` WebSocket gateway with
  Redis pub/sub fan-out, protobuf envelopes, JWT auth, presence/typing,
  sync-gap detection, Prometheus + health/ready checkers. `go build ./...` and
  `go vet ./...` are green.
- **Shared** (`packages/shared`): generated `morse.v1` protobuf for Go + TS.
- **Client scaffold** (`apps/client`): Electron Vite renderer + preload layout,
  wire transport (`morse.ts`) against the shared protobuf. The renderer
  typecheck is the **one red seam** — the transport was recently rewritten
  against the real vase surface; run `pnpm --filter @morse/client typecheck`
  to confirm.

## Quickstart

Requirements: Go 1.27+, PostgreSQL, Redis, Node 20+, pnpm 9+.

```sh
pnpm install          # approve electron/esbuild builds when prompted
pnpm dev:server       # Postgres + Redis via ./docker-compose.yml first
pnpm dev:desktop      # Electron client (renderer typecheck must pass)
pnpm build            # shared, then client
```

Config is `MOSSE_*`-env-driven (see `apps/server/README.md` for the full
table); defaults target the local compose stack.

## Realtime wire

Client connects to `ws://localhost:8080/v1/ws?token=<accessToken>`; frames are
`morse.v1.ClientEnvelope` / `ServerEnvelope` protobuf oneofs (protobuf-es v2 in
TS). Heartbeat/hello/pong carry the presence lease + server clock; sync
queries close missed-message gaps; typing/presence/read-receipt fan out to
every entitled socket via Redis.

## Layout

```
apps/server   Go gateway (REST + WebSocket + Redis pub/sub)
apps/client   Electron desktop client (electron-vite)
packages/shared  morse.v1 protobuf — Go (buf) + TS (protobuf-es v2)
docs/         PLAN.md / PLANV2.md / PROGRESS.md (session notes)
```

## Status

Tracked in `docs/PROGRESS.md` — completed items, open seams, and the exact
next command to unblock each.
