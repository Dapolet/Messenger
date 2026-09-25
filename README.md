# Morse

Realtime end-to-end messenger for desktop and web.

A Go gateway (`apps/server`, module `morse/server`) serves a REST API, a
protobuf WebSocket endpoint, and attachment storage (MinIO/S3), fanning message
delivery out over Redis pub/sub. A pnpm workspace hosts the Electron/React
client (`apps/client`) and the shared generated protobuf code
(`packages/shared`, `@morse/shared`).

## Feature set

**Server**
- REST API: auth (email OTP + JWT access/refresh), users + profiles, direct
  chats, messages, presence, settings/privacy, sessions, attachments.
- WebSocket gateway (`/v1/ws`): typed `ClientEnvelope`/`ServerEnvelope` oneofs,
  per-chat Redis fan-out, heartbeats, presence, typing, read/delivered
  receipts, sync-gap detection, reactions, and poll sync (`PollUpdated`).
- Rich message kinds over a single `MessageContent` oneof: text/media/photo,
  **voice**, **sticker**, **location**, **contact share**, and interactive
  **polls** (2–10 options, anonymous mode, per-user single vote,
  change-your-vote, creator-only close).
- Poll subsystem: `poll_votes` table (one vote per user enforced by PK), bulk
  per-observer `mine` projection on every read/send path, broadcast on vote.
- **Chat folders**: user-defined named folders that filter the chat list
  (unread-only and/or include/exclude specific chats, archived chats never
  shown). Filter lives as JSONB on the folder; membership is derived. Tab order
  via `position`; cross-device sync via the `FoldersUpdated` WS envelope
  (clients refetch `GET /v1/folders`). REST CRUD + reorder.
- Attachments: multipart upload → MinIO (images + audio/WebM), sha256 + image
  dimensions, authed on-demand download gated to owner / conversation
  participants.
- Observability: Prometheus `/metrics`, `/healthz`, `/readyz`. Embedded SQL
  migrations (run automatically at boot).
- Tested state: unit + integration + e2e suites all green (run with `-race`).

**Client**
- Electron desktop app (electron-vite) + plain browser dev mode, React 19 +
  Tailwind v4, typed protobuf-es transport, dark theme.
- Optimistic sends with an IndexedDB-backed outbox (`Dexie`) that replays
  pending messages on reconnect — every rich kind included.
- Paperclip attachment menu: media / file / **location** (GPS share +
  Open-in-Maps) / **contact** (share a Morse user) / **poll composer**.
- Voice messages: press-and-hold microphone → `MediaRecorder` → upload →
  bubble with tap-to-play, seek, and duration.
- Sticker pack (bundled PNGs) + Unicode emoji picker with cursor insertion.
- Interactive poll bubbles with live results, per-observer highlights, and
  creator "close poll".
- Folder tab bar over the chat list: filter by a saved folder, manage folders
  (create/rename, unread-only toggle, pick chats, reorder, delete) from settings;
  live membership recomputed locally and refreshed on `FoldersUpdated`.
- Electron permission handling: minimal grant set for mic/geolocation plus the
  packaged-app `NSMicrophoneUsageDescription` usage string.

## Repository layout

```
apps/server      Go gateway — REST + WebSocket + Redis pub/sub + MinIO
apps/server/e2e  end-to-end WS tests (run against the live compose stack)
apps/client      Electron/Vite desktop client (React 19 + Tailwind v4)
packages/shared  morse.v1 protobuf — Go (buf) + TS (protobuf-es v2) via @morse/shared
docker-compose.yml  PostgreSQL + Redis + MinIO + Mailpit dev stack
docs/            plan / progress session notes (gitignored)
```

## Prerequisites

| Tool     | Version        | Notes                                            |
| -------- | -------------- | ------------------------------------------------ |
| Docker   | 24+ w/ compose | `docker compose` plugin required                  |
| Go       | 1.27+          | `apps/server` (`go 1.27` in go.mod)               |
| Node.js  | 20+            | dev deps target Node 22 types                    |
| pnpm     | 12.5.1         | via `corepack enable` if missing (see below)      |

```sh
# pnpm version pin lives in package.json (packageManager field) — activate via:
corepack enable && corepack prepare pnpm@12.5.1 --activate
pnpm install    # approve electron/esbuild build scripts when prompted
```

---

## Launching the infrastructure

All development dependencies (database, cache, object storage, mail sink) run
as a single Docker Compose stack. **Start it first — the server, tests, and
every workflow below assume it is up.**

```sh
docker compose up -d
```

This starts five services (+ one init job):

| Service     | Port(s)               | Purpose                                | Healthcheck          |
| ----------- | --------------------- | -------------------------------------- | -------------------- |
| `postgres`  | `5432`                | Primary DB (`morse` / `morse:morse`)    | `pg_isready`         |
| `redis`     | `6379`                | Pub/sub fan-out, presence, sessions    | `redis-cli ping`     |
| `minio`     | `9000` API / `9001` UI| Object storage for attachments         | `/minio/health/live` |
| `minio-init`| — (one-shot)          | Creates the `morse-media` bucket        | —                    |
| `mailpit`   | `1025` SMTP / `8025` UI | Dev SMTP sink for auth emails         | —                    |

### What happens on first startup

1. `postgres` becomes healthy → the server later applies migrations
   automatically (`go run ./cmd/api` runs embedded migrations at boot).
2. `minio-init` waits for MinIO, then creates the `morse-media` bucket
   (`mc mb --ignore-existing`) — you do **not** need to create it by hand.
3. `mailpit` captures every email the auth service sends (OTP codes).

### Verify everything is up

```sh
docker compose ps                       # all healthy
curl -fsS http://localhost:9000/minio/health/live && echo " minio ok"
redis-cli -u redis://localhost:6379/0 ping          # → PONG
docker exec morse-postgres-1 pg_isready -U morse -d morse   # → accepting
curl -fsS http://localhost:8025       # Mailpit web UI (open in a browser)
```

The Mailpit inbox lives at **http://localhost:8025** — every auth email (OTP
“code” emails) lands there. The MinIO console is at **http://localhost:9001**
(default login `minioadmin` / `minioadmin`).

### Compose configuration

All service credentials are variable-overridable — see the defaults in
`docker-compose.yml` (e.g. `POSTGRES_USER`, `MINIO_ROOT_PASSWORD`,
`MOSSE_S3_BUCKET` etc. come from `$VAR` with a local default — the file is
fully commented). To override, export the variable before `docker compose`:

```sh
export MINIO_ROOT_PASSWORD='a-strong-password'
docker compose up -d
```

### Stopping and resetting

```sh
docker compose stop        # keep containers + data
docker compose down        # stop and remove containers
docker compose down -v     # ALSO delete all named volumes (fresh slate)
```

> Data (Postgres/Redis/MinIO volumes) survives `down`; only `down -v` wipes it.
> `docker compose up -d` re-creates the bucket on its own if volumes were reset.

> **Note:** the `minio-init` job currently sets `morse-media` to anonymous
> *read/download* (`mc anonymous set download`) — a leftover convenience for
> direct object URLs. Application downloads are still auth-gated through the
> server proxy (`GET /v1/files/{id}`). To enforce private bucket ACLs, delete
> that `anonymous set` line from `docker-compose.yml` and `docker compose up -d`
> again (server-side authorization does not depend on it).

## Server configuration

The server reads **`MOSSE_*` environment variables**; every key defaults to the
local compose stack, so `go run ./cmd/api` works with zero configuration once
the infrastructure is up.

| Env var                    | Default                                          | Purpose                        |
| -------------------------- | ------------------------------------------------ | ------------------------------ |
| `MOSSE_HTTP_ADDR`          | `:8080`                                          | listen address                 |
| `MOSSE_PUBLIC_URL`         | `http://localhost:8080`                          | public base URL                |
| `MOSSE_APP_ENV`            | `development`                                    | environment label              |
| `MOSSE_LOG_LEVEL`          | `info`                                           | `debug`/`info`/`warn`/`error`  |
| `MOSSE_DATABASE_URL`       | `postgres://morse:morse@localhost:5432/morse?...`| Postgres DSN                    |
| `MOSSE_REDIS_URL`          | `redis://localhost:6379/0`                       | Redis URL                      |
| `MOSSE_JWT_SECRET`         | dev secret (min 16 bytes)                        | signs access/refresh JWTs      |
| `MOSSE_OTP_HMAC_SECRET`    | dev secret (min 16 bytes)                        | fingerprints OTP codes         |
| `MOSSE_ACCESS_TOKEN_TTL`   | `15m`                                            | access-token lifetime          |
| `MOSSE_REFRESH_TOKEN_TTL`  | `8760h`                                          | refresh-token lifetime         |
| `MOSSE_OTP_DEV_PRINT`      | `true`                                           | print OTP codes to the server log in dev |
| `MOSSE_MAX_UPLOAD_BYTES`   | `26214400` (25 MiB)                              | max attachment size            |
| `MOSSE_S3_ENDPOINT`        | `localhost:9000`                                 | MinIO/S3 endpoint              |
| `MOSSE_S3_ACCESS_KEY`      | `minioadmin`                                     | S3 access key                  |
| `MOSSE_S3_SECRET_KEY`      | `minioadmin`                                     | S3 secret key                  |
| `MOSSE_S3_BUCKET`          | `morse-media`                                    | attachments bucket             |
| `MOSSE_S3_REGION`          | `us-east-1`                                      | S3 region                      |
| `MOSSE_S3_USE_SSL`         | `false`                                          | TLS for S3 endpoint            |
| `MOSSE_SMTP_HOST`          | `localhost` (`:1025`)                            | SMTP for auth emails           |
| `MOSSE_SMTP_PORT`          | `1025`                                           | SMTP port (Mailpit)            |
| `MOSSE_SMTP_FROM`          | `Morse <noreply@morse.local>`                    | sender address                 |
| `MOSSE_SMTP_ENABLE`        | `true`                                           | send mail (else dev print)     |

## Run the server

```sh
pnpm dev:server     # equivalent to: cd apps/server && go run ./cmd/api
```

The API listens on `http://localhost:8080`. Boot health:

```sh
curl -fsS http://localhost:8080/healthz          # → HTTP 200
curl -fsS http://localhost:8080/readyz           # → HTTP 200 when PG+Redis reachable
```

Migrations apply automatically at startup (see `apps/server/internal/store/migrations/`).

## Run the client

In a second terminal (server must be up):

```sh
pnpm dev:web        # browser client → http://localhost:5173
pnpm dev:desktop    # Electron desktop app (electron-vite)
```

Sign up with any email address (e.g. `you@example.com`): the code appears in
the **server log** (`auth: otp code code=…`) or the **Mailpit inbox** at
`http://localhost:8025`. Use two accounts in two windows to watch realtime
messages, typing, presence, attachments, reactions, and polls.

The packaged desktop build needs electron-builder ≥ 26 under pnpm 12 (see the
packaging note in `docs/PROGRESS.md`).

## Testing

Tests reuse the same compose infrastructure; integration skips when PG/Redis
are down, the e2e suite **requires** the full stack (MinIO included).

```sh
pnpm lint                         # client typecheck + `go vet ./...`

# Server unit suites (no infra required)
cd apps/server && go test ./...

# Integration suite (Postgres + Redis; attachments need MinIO)
cd apps/server && go test -tags integration -count=1 ./internal/integration/...
cd apps/server && go test -race -tags integration ./internal/integration/...

# End-to-end suite (full stack: Postgres + Redis + MinIO + Mailpit)
pnpm test:e2e                     # = go test -tags e2e -count=1 ./e2e/...
cd apps/server && go test -race -tags e2e ./e2e/...

# Client tests + build
pnpm test:client                  # vitest (helpers + offline outbox + morse wire transport)
pnpm --filter @morse/client build
```

The e2e suite covers the rich kinds end to end: poll vote/move/withdraw with
live `PollUpdated` broadcasts and close guards, and voice/sticker send-ack plus
auth-gated file downloads (`apps/server/e2e/rich_test.go`).

## API & realtime wire

**REST** (`Content-Type: application/json`, auth via `Authorization: Bearer <accessToken>`):

```
POST  /v1/auth/request-code          {destination, kind}            → sends OTP
POST  /v1/auth/verify-code           {destination, kind, code, device} → {access_token, refresh_token, user}
POST  /v1/auth/refresh               {refresh_token}                → rotates tokens
GET   /v1/auth/sessions              → session list
POST  /v1/auth/sessions/{id}/revoke
GET   /v1/me          PATCH /v1/me   profile + privacy settings
GET   /v1/users/search?q=…           GET /v1/users/{id}
POST  /v1/chats/direct               {user_id}                      → 1:1 chat
GET   /v1/chats                      GET /v1/chats/{id}/messages?before_seq&limit
GET   /v1/chats/{id}/difference?after_seq
POST  /v1/chats/{id}/pin|archive|mute
GET   /v1/folders                     → {folders:[…]} (tab order, resolved chat_ids)
POST  /v1/folders                     {name, filter}                 → created folder
PATCH /v1/folders/{id}                {name?, filter?}               → partial update
PUT   /v1/folders/order               {folder_ids}                   → reorder tabs
DELETE /v1/folders/{id}               → 204
POST  /v1/files                      multipart (file + kind: file|photo|audio|video)
GET   /v1/files/{id}                 authed download stream (owner/participant)
GET   /healthz  /readyz  /metrics
```

**WebSocket**: connect to `ws://localhost:8080/v1/ws?token=<accessToken>`.
Frames are binary `morse.v1.ClientEnvelope` / `ServerEnvelope` protobuf
oneofs (request ids correlate acks). `hello` → `syncQuery` → `syncGap` fills
missed messages; `heartbeat` keeps the presence lease; `sendMessage`
(fan-out via Redis pub/sub), `editMessage`/`deleteMessage`, read/delivered
receipts, typing, presence, reactions (`messageReacted`), polls
(`voteMessage`, `closePoll`, `pollUpdated`), folders
(`foldersUpdated` — payload-less; clients refetch `GET /v1/folders`), and
`error` frames complete the surface.

Rich content travels inside `MessageContent` as a oneof: `voice` (file +
duration), `sticker` (image file + emoji), `location` (coords + label),
`contact` (user id), and `poll` (question + 2–10 options, anonymous flag).
Polls are counted server-side in a `poll_votes` table; `pollUpdated`
broadcasts always carry correct per-observer `mine` in `poll` payloads.

## Docs

- `docs/PLAN.md`, `docs/PLANV2.md` — architecture and phase plans.
- `docs/PROGRESS.md` — verified session log, open seams, next commands.