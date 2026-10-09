# 🌸 Bloom

**Realtime end-to-end messenger for desktop and web.**

Fast, private, and just a little bit lovely. A sakura-pink accent on a
near-black UI, realtime delivery over a protobuf WebSocket, and a
conversation model that says far more than plain text — voice, live polls,
stickers, location, contacts, GIFs and bots.

A Go gateway (`apps/server`, module `bloom/server`) serves a REST API, a
protobuf WebSocket endpoint, and attachment storage (S3-compatible), fanning
message delivery out over Redis pub/sub. A pnpm workspace hosts the
Electron/React client (`apps/client`), the shared generated protobuf code
(`packages/shared`, `@bloom/shared`), and a free-standing marketing page
(`landing/`).

## ✨ Feature set

**🚀 Server**
- 🔐 REST API: auth (email OTP + JWT access/refresh), users + profiles, direct
  chats, messages, presence, settings/privacy, sessions, attachments.
- ⚡ WebSocket gateway (`/v1/ws`): typed `ClientEnvelope`/`ServerEnvelope` oneofs,
  per-chat Redis fan-out, heartbeats, presence, typing, read/delivered
  receipts, sync-gap detection, reactions, and poll sync (`PollUpdated`).
- 💬 Rich message kinds over a single `MessageContent` oneof: text/media/photo,
  **voice**, **sticker**, **location**, **contact share**, and interactive
  **polls** (2–10 options, anonymous mode, per-user single vote,
  change-your-vote, creator-only close).
- 📊 Poll subsystem: `poll_votes` table (one vote per user enforced by PK), bulk
  per-observer `mine` projection on every read/send path, broadcast on vote.
- 🗂️ **Chat folders**: user-defined named folders that filter the chat list
  (unread-only and/or include/exclude specific chats, archived chats never
  shown). Filter lives as JSONB on the folder; membership is derived. Tab order
  via `position`; cross-device sync via the `FoldersUpdated` WS envelope
  (clients refetch `GET /v1/folders`). REST CRUD + reorder.
- 🤖 **Bots**: a bot is a `users` row with an `is_bot` marker and its own token,
  so it needs no separate identity type and every permission, push and sync path
  works unchanged. Slash commands dispatch to bots in the chat, delivered by
  outbound webhook or Redis-backed long-poll; dispatch runs on a bounded worker
  pool, never on the sender's request. Bots answer with inline keyboards, and a
  button tap is an authenticated `POST` back to the bot rather than a socket
  frame, because the server resolves which bot owns the button from the message.
  See **`BOTS_README.md`**.
- 📜 **Audit log**: every security-relevant mutation — membership, role changes,
  permission grants, invites, moderation, profile edits, push endpoints — writes
  one row through a closed set of typed actions, with a Prometheus counter per
  action. Writes never fail the mutation they describe. Readable via
  `GET /v1/admin/audit`, gated on an operator-supplied `BLOOM_AUDIT_ADMINS` list
  because the system has no instance-admin concept.
- 📎 Attachments: multipart upload → object storage (images + audio/WebM), sha256 + image
  dimensions, authed on-demand download gated to owner / conversation
  participants.
- 📈 Observability: Prometheus `/metrics`, `/healthz`, `/readyz`. Embedded SQL
  migrations (run automatically at boot).
- ✅ Tested state: unit + integration + e2e suites all green (run with `-race`).

**🖥️ Client**
- 🪟 Electron desktop app (electron-vite) + plain browser dev mode, React 19 +
  Tailwind v4, typed protobuf-es transport, dark theme.
- ⚡ Optimistic sends with an IndexedDB-backed outbox (`Dexie`) that replays
  pending messages on reconnect — every rich kind included.
- 📎 Paperclip attachment menu: media / file / **location** (GPS share +
  Open-in-Maps) / **contact** (share a Bloom user) / **poll composer**.
- 🎙️ Voice messages: press-and-hold microphone → `MediaRecorder` → upload →
  bubble with an amplitude waveform, tap-to-play, seek, and duration. The
  waveform is decoded once per clip and cached, and the bar's length tracks the
  clip's duration, so a long recording visibly reads as longer.
- 🪄 Sticker pack (bundled PNGs) + Unicode emoji picker with cursor insertion,
  and a **GIF tab** beside them when the server has a provider configured: type
  a term, results animate in a grid, tap to send. Preview fetches are deferred
  until a tile scrolls into view, so a search does not pull every thumbnail
  before you have chosen anything.
- 📊 Interactive poll bubbles with live results, per-observer highlights, and
  creator "close poll".
- 🗂️ Folder tab bar over the chat list: filter by a saved folder, manage folders
  (create/rename, unread-only toggle, pick chats, reorder, delete) from settings;
  live membership recomputed locally and refreshed on `FoldersUpdated`.
- 🔒 Electron permission handling: minimal grant set for mic/geolocation plus the
  packaged-app `NSMicrophoneUsageDescription` usage string.

## 📁 Repository layout

```
apps/server      Go gateway — REST + WebSocket + Redis pub/sub + object storage
apps/server/e2e  end-to-end WS tests (run against the live compose stack)
apps/client      Electron/Vite desktop client (React 19 + Tailwind v4)
packages/shared  bloom.v1 protobuf — Go (buf) + TS (protobuf-es v2) via @bloom/shared
infra/           PostgreSQL + Redis + object storage + Mailpit dev stack
landing/         free-standing marketing page (pure HTML/CSS + brand SVG, no build step)
docker-compose.yml  stub that includes infra/ so `docker compose` finds .env
apps/server/Dockerfile.dev  dev image for the API container (`dev` profile)
scripts/         launchd installer for the `dev:web` auto-start job
.github/workflows/  CI on every push, installers on a v* tag
```

## 🧰 Prerequisites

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

## 🚀 Launching the infrastructure

All development dependencies (database, cache, object storage, mail sink) run
as a single Docker Compose stack, defined in
[`infra/docker-compose.yml`](infra/docker-compose.yml). **Start it first — the
server, tests, and every workflow below assume it is up.**

```sh
docker compose up -d
```

The `docker-compose.yml` at the repo root is a one-line stub that `include:`s
the real file. It exists so this command works unchanged: Compose reads `.env`
relative to the directory holding the compose file, so invoking
`-f infra/docker-compose.yml` from the root would stop finding `.env` and would
quietly fall back to the built-in default credentials.

This starts four services:

| Service     | Port(s)               | Purpose                                | Healthcheck          |
| ----------- | --------------------- | -------------------------------------- | -------------------- |
| `postgres`  | `5432`                | Primary DB (`bloom` / `bloom:bloom`)    | `pg_isready`         |
| `redis`     | `6379`                | Pub/sub fan-out, presence, sessions    | `redis-cli ping`     |
| `objectstore` | `9000` API / `9001` UI| Object storage for attachments (rustfs, S3-compatible) | `/minio/health/live` |
| `mailpit`   | `1025` SMTP / `8025` UI | Dev SMTP sink for auth emails         | —                    |

A fifth service, `server`, is defined here but sits behind `profiles: ["dev"]` and
is therefore **not** started by any command above — see
[Running the dev stack on Docker launch](#running-the-dev-stack-on-docker-launch).

There is no init job. Object storage used to have one (`minio-init`) that set a
public-read policy on the bucket; it was removed when the bucket was made
private, and the server now creates the bucket itself at boot.

### What happens on first startup

1. `postgres` becomes healthy → the server later applies migrations
   automatically (`go run ./cmd/api` runs embedded migrations at boot).
2. `mailpit` captures every email the auth service sends (OTP codes).
3. The **server** creates the `bloom-media` bucket on boot if it is missing
   (`BucketExists` → `MakeBucket` in `internal/storage`), so there is no
   one-shot init container to wait on and nothing to re-run after a volume
   reset.

### Verify everything is up

```sh
docker compose ps                       # all healthy
curl -fsS http://localhost:9000/minio/health/live && echo " object storage ok"
redis-cli -u redis://localhost:6379/0 ping          # → PONG
docker exec bloom-postgres-1 pg_isready -U bloom -d bloom   # → accepting
curl -fsS http://localhost:8025       # Mailpit web UI (open in a browser)
```

The Mailpit inbox lives at **http://localhost:8025** — every auth email (OTP
“code” emails) lands there. The object storage console is at
**http://localhost:9001** (default login `minioadmin` / `minioadmin`).

### Compose configuration

Service credentials come from `.env` at the repo root, which Compose reads
because of the stub described above. Each one falls back to a local default when
unset (`bloom`/`bloom`, `minioadmin`/`minioadmin`). To override, edit `.env` — or
export the variable for a single run:

```sh
export MINIO_ROOT_PASSWORD='a-strong-password'
docker compose up -d
```

The names in `.env` are `POSTGRES_*` and `MINIO_ROOT_*`; the stack reads them
from there and the server reads its own copy as `BLOOM_DATABASE_URL` and
`BLOOM_S3_ACCESS_KEY`/`BLOOM_S3_SECRET_KEY`. **If you change one, change both** —
a mismatch shows up as a server that cannot authenticate to a database that is
running perfectly well.

> **Do not put `$` in a `.env` password.** Compose expands `$VAR` in values it
> reads, so `ab$cdEFgh12ij` is delivered to the container as `ab` — silently
> truncated. Compose does warn (`The "cdEFgh12ij" variable is not set`) and the
> stack still comes up, so the symptom is a container that rejects the real
> password: `Access Denied` from the media integration tests and the e2e suite.
>
> Measured on Compose v2, unquoted and double-quoted values are *both* mangled.
> Single quotes suppress interpolation but deliver a literal `$` as `$$`, so
> `MINIO_ROOT_PASSWORD` and `BLOOM_S3_SECRET_KEY` would then have to carry the
> same doubled form to match. Generate passwords from letters, digits and
> `!._-` and the problem cannot arise.

### 🧹 Stopping and resetting

```sh
docker compose stop        # keep containers + data
docker compose down        # stop and remove containers
docker compose down -v     # ALSO delete all named volumes (fresh slate)
```

> Data (Postgres/Redis/object-storage volumes) survives `down`; only `down -v` wipes it.
> `docker compose up -d` re-creates the bucket on its own if volumes were reset.

> **Note:** the `bloom-media` bucket is private. Attachments are read and written
> only through the server, which authorizes the caller and streams the object
> (`GET /v1/files/{id}`), so the bucket needs no public-read policy — an earlier
> `minio-init` job set one and was removed. The object storage console (below) is
> the way to inspect objects when debugging.
## ⚙️ Server configuration

The server reads **`BLOOM_*` environment variables**; every key defaults to the
local compose stack, so `go run ./cmd/api` works with zero configuration once
the infrastructure is up. A key that is *set* but unparseable (a misspelt
boolean, a duration like `15 minutes`, a malformed CIDR) fails the boot and names
itself, rather than quietly reverting to a default.

### 🛡️ Behind a reverse proxy

Set `BLOOM_TRUSTED_PROXIES` to the addresses of the hops in front of the server:

```sh
BLOOM_TRUSTED_PROXIES=10.0.0.1,172.16.0.0/12
```

`X-Forwarded-For` is only read when the request arrives from one of those
peers, and it supplies the client address that the auth rate limiters key on.
The default is empty, i.e. the header is ignored and the connection's own
address is used — a caller cannot choose its own rate-limit identity, and a
shared bucket is the safe direction to fail in. Behind a load balancer without
this set, every client shares one bucket, so the OTP ceilings become global.

The same list gates `X-Forwarded-Proto`, which decides the `Secure` cookie flag
and whether HSTS is armed. So this variable is not only about rate limits: an
empty list in a TLS-terminating deployment means the refresh cookie is issued
without `Secure` and HSTS is never sent.

**TLS is the proxy's job, and in production it is not optional.** The server
listens plain HTTP and assumes the hop in front terminates TLS. Both the access
token (an `Authorization` header) and the refresh token (a cookie) cross that
hop on every request, so a single https→http downgrade exposes them.

The server sends `Strict-Transport-Security: max-age=31536000` automatically, but
only when it believes the response was secure — either a direct TLS connection,
or `X-Forwarded-Proto: https` **from a peer in `BLOOM_TRUSTED_PROXIES`**. It is
deliberately withheld on a plaintext response: a browser cannot bypass HSTS once
it has seen it, so emitting it in development would make the local origin
unreachable rather than merely unprotected. `preload` is not sent, because it is
not undoable.

Because the header arms itself, the ordering matters — put the proxy in front
before pointing any real client at the server, or the first plaintext request
will not be pinned. That includes listing the proxy above: trusting no peers is
the fail-closed default and reads a genuine TLS-terminating deployment as
plaintext, which costs the `Secure` flag and this header.

### ⏱️ Ceilings, and what they do not cover

Two per-user ceilings are on by default, and both are enforced in Redis, so a
horizontally scaled deployment shares one budget:

```sh
BLOOM_SEND_LIMIT=60     # messages per user per window
BLOOM_SEND_WINDOW=1m
BLOOM_UPLOAD_LIMIT=20   # upload starts per user per window
BLOOM_UPLOAD_WINDOW=1m
```

Setting a limit to `0` disables that ceiling, and nothing else does. Exceeding one
answers `429` with a `Retry-After` header; over the websocket the same condition
is `ERROR_CODE_RATE_LIMITED`. Both count against the user rather than the IP, so
a shared NAT is not a shared budget.

**Both limiters fail open.** If Redis is unreachable the request proceeds rather
than failing, and the reason is logged. The alternative is worse: a Redis blip
would then read as "this user is sending too fast" and lock real people out of
the app until Redis came back. An unavailable limiter is a degradation, not a
verdict. The cost is that a Redis outage also removes the ceiling, which is why
the auth limiters on the login and OTP paths stay closed.

The send ceiling charges the *attempt*, before the permission check and before
the transaction, and counts every send in a burst whether or not those sends
would have been accepted. An authorized user and an unauthorized one are capped
identically — the ceiling is on throughput, not on outcome. Two consequences
worth knowing:

- A retry of an already-delivered `client_message_id` does not create a second
  message, but once the budget is spent that retry is refused like any other
  send. Idempotency is preserved; availability is not, and the trade is
  deliberate — checking the store on every throttled request would put a database
  query back on the path the limiter exists to keep clear.
- The message is not the only thing counted: forwarding is charged too, since it
  creates a row and a realtime fan-out.

Upload throttling covers the *start* of an upload, not each part of a chunked one.
A single chunked upload is one request against the ceiling no matter how many
parts it has; limiting per part would meter the network rather than the intent.
The charge lands before any multipart upload is created at the store, so a
refused session cannot leave a dangling upload behind.

Refusals are counted in `bloom_throttled_total`, labelled by operation —
`rl:send:user` and `rl:upload:user`, the limiters' own key namespaces rather
than anything user- or route-supplied, so the label set cannot grow without
bound. Both paths increment it, so a non-zero counter means the ceiling is
actually firing on sends and on uploads alike.

### 🔒 At-rest encryption for attachments

Attachment bytes live in object storage, not in Postgres. `BLOOM_S3_SSE` asks
the object store to encrypt them with a key it holds:

```sh
BLOOM_S3_SSE=s3    # SSE-S3, AES-256, store-managed key
BLOOM_S3_SSE=kms   # SSE-KMS with a customer-managed key
BLOOM_S3_SSE_KMS_KEY_ID=arn:aws:kms:eu-west-1:111122223333:key/00000000-...
```

An unrecognised mode fails the boot, because an encryption setting that silently
does nothing is worse than one that is absent — it looks configured. `kms` with
no key id is rejected when storage opens rather than at startup, since an absent
key id is not on its own a malformed value.

The default is unset, which is deliberate: encryption is a per-deployment choice,
not something a fresh checkout should turn on by accident.

For SSE-S3 the *store* needs a master key of its own, or it refuses every
encrypted write. `infra/docker-compose.yml` sets `RUSTFS_SSE_S3_MASTER_KEY` so
`s3` works locally; against a real deployment the store's own KMS configuration
supplies the equivalent. The key there is a fixed literal on purpose — a changing
one makes every object written under the old key unreadable, including across a
recreate. Nothing encrypted with it is secret.

Two limits are worth being clear about. Both supported modes are *server-managed*,
so no key material ever enters the server process — nothing to provision, rotate
or accidentally log, but also no client-held key to verify against. And neither
mode covers message bodies, which are stored as plaintext JSON in Postgres. This
protects a stolen disk or a copied bucket; it does nothing for a database dump,
which is the more likely way attachments are exposed. SSE-C is deliberately not
supported: it would put the key in the same backups as the metadata it protects.

| Env var                    | Default                                          | Purpose                        |
| -------------------------- | ------------------------------------------------ | ------------------------------ |
| `BLOOM_HTTP_ADDR`          | `0.0.0.0:8080`                                   | listen address                 |
| `BLOOM_PUBLIC_URL`         | `http://localhost:8080`                          | public base URL                |
| `BLOOM_APP_ENV`            | `development`                                    | environment label              |
| `BLOOM_LOG_LEVEL`          | `info`                                           | `debug`/`info`/`warn`/`error`  |
| `BLOOM_DATABASE_URL`       | `postgres://bloom:bloom@localhost:5432/bloom?...`| Postgres DSN                    |
| `BLOOM_REDIS_URL`          | `redis://localhost:6379/0`                       | Redis URL                      |
| `BLOOM_TRUSTED_PROXIES`    | *(empty)*                                        | comma-separated IPs/CIDRs whose `X-Forwarded-For`/`-Proto` are believed; empty ignores both |
| `BLOOM_JWT_SECRET`         | dev secret (min 16 bytes)                        | signs access/refresh JWTs      |
| `BLOOM_OTP_HMAC_SECRET`    | dev secret (min 16 bytes)                        | fingerprints OTP codes         |
| `BLOOM_ACCESS_TOKEN_TTL`   | `15m`                                            | access-token lifetime          |
| `BLOOM_REFRESH_TOKEN_TTL`  | `8760h`                                          | refresh-token lifetime         |
| `BLOOM_OTP_DEV_PRINT`      | `true`                                           | print OTP codes to the server log in dev |
| `BLOOM_MAX_UPLOAD_BYTES`   | `26214400` (25 MiB)                              | max attachment size            |
| `BLOOM_S3_ENDPOINT`        | `localhost:9000`                                 | S3 endpoint                     |
| `BLOOM_S3_ACCESS_KEY`      | `minioadmin`                                     | S3 access key                  |
| `BLOOM_S3_SECRET_KEY`      | `minioadmin`                                     | S3 secret key                  |
| `BLOOM_S3_BUCKET`          | `bloom-media`                                    | attachments bucket             |
| `BLOOM_S3_REGION`          | `us-east-1`                                      | S3 region                      |
| `BLOOM_S3_USE_SSL`         | `false`                                          | TLS for S3 endpoint            |
| `BLOOM_S3_SSE`             | *(empty)*                                        | at-rest encryption for attachments: `s3`, `kms`, or empty for none |
| `BLOOM_S3_SSE_KMS_KEY_ID`  | *(empty)*                                        | customer-managed key id; required when the mode is `kms` |
| `BLOOM_SEND_LIMIT`         | `60`                                             | messages per user per window; `0` disables |
| `BLOOM_SEND_WINDOW`        | `1m`                                             | send-ceiling window             |
| `BLOOM_UPLOAD_LIMIT`       | `20`                                             | uploads per user per window; `0` disables |
| `BLOOM_UPLOAD_WINDOW`      | `1m`                                             | upload-ceiling window           |
| `BLOOM_SMTP_HOST`          | `localhost` (`:1025`)                            | SMTP for auth emails           |
| `BLOOM_SMTP_PORT`          | `1025`                                           | SMTP port (Mailpit)            |
| `BLOOM_SMTP_FROM`          | `Bloom <noreply@bloom.local>`                    | sender address                 |
| `BLOOM_SMTP_ENABLE`        | `true`                                           | send mail (else dev print)     |
| `BLOOM_AUDIT_ADMINS`       | *(empty)*                                        | comma-separated user ids allowed to read the audit log; empty means nobody |
| `BLOOM_GIF_PROVIDER`      | *(empty)*                                        | `tenor`, `giphy`, or empty to disable the GIF tab entirely |
| `BLOOM_GIF_API_KEY`       | *(empty)*                                        | provider API key; required when a provider is set |

### 🔍 Reading the security log

Moderation-relevant events — group creation, membership and role changes,
ownership transfers, message deletion, profile and username edits, push
endpoint changes, logins, refresh-token reuse and code-verification failures —
are recorded in `audit_log` with a `target_kind` / `target_id` subject, so a
question like "everything that has happened to this chat" is an indexed query
rather than a scan of untyped JSON.

```sh
curl -H "Authorization: Bearer $TOKEN" \
  'http://localhost:8080/v1/admin/audit?target_kind=chat&action=chat.members.perms&limit=50'
```

Filters: `actor_id`, `action`, `target_kind`, `target_id`, `since`
(RFC3339), and `limit` (capped server-side). Page with the `next_before_ts` /
`next_before_id` from the previous response, sent back together as
`before_ts` / `before_id`; a cursor missing either half is a 400 rather than an
empty page.

Access is the `BLOOM_AUDIT_ADMINS` allowlist and nothing else — the log
describes every account's history, so there is no chat permission to hang it
off. **An empty allowlist authorizes nobody**, which is the default; that is the
direction to fail in, since a misconfigured reader costs a phone call and a
misconfigured *writer* costs the evidence. A malformed entry in the list fails
the boot and names itself, so a typo cannot quietly leave the log unreadable.

An audit write never fails the mutation it describes — a full disk takes chat
down otherwise. Dropped writes are counted in
`bloom_audit_write_failures_total` and logged at `warn`, so the gap is visible
without being fatal.

## ▶️ Run the server

```sh
pnpm dev:server     # equivalent to: cd apps/server && go run ./cmd/api
```

The API listens on `http://localhost:8080`. Boot health:

```sh
curl -fsS http://localhost:8080/healthz          # → HTTP 200
curl -fsS http://localhost:8080/readyz           # → HTTP 200 when PG+Redis reachable
```

Migrations apply automatically at startup (see `apps/server/internal/store/migrations/`).

There is also a container for this, which restarts itself when Docker starts — see
[Running the dev stack on Docker launch](#running-the-dev-stack-on-docker-launch).
Either way the API is on `http://localhost:8080`.

## 🖥️ Run the client

In a second terminal (server must be up):

```sh
pnpm dev:web        # browser client → http://localhost:5173
pnpm dev:desktop    # Electron desktop app (electron-vite)
```

`dev:web` stays a host process and can be started for you at login, also covered
in [Running the dev stack on Docker launch](#running-the-dev-stack-on-docker-launch).

Sign up with any email address (e.g. `you@example.com`): the code appears in
the **server log** (`auth: otp code code=…`) or the **Mailpit inbox** at
`http://localhost:8025`. Use two accounts in two windows to watch realtime
messages, typing, presence, attachments, reactions, and polls.

The packaged desktop build is unsigned: Gatekeeper blocks the first launch
until it is cleared, and no CI secret is required to produce a release.

Packaging needs **electron-builder ≥ 26**: v24 cannot collect the production
dependencies out of pnpm's isolated `node_modules` layout and fails with an
`ENOENT` on `electron-updater`'s siblings. (v24 also pulled in `app-builder-bin`
4.0.0, whose Go runtime panics on arm64 macOS, and the usual 4.2.x override for
that ships its binaries without the executable bit. v26 dropped the package
entirely, so `pnpm-workspace.yaml` no longer needs the override.)

## 🔁 Running the dev stack on Docker launch

Both dev servers can come up by themselves when Docker Desktop starts: the API as
a container the Docker daemon owns, the web dev server as a launchd job. Neither
is required — the manual commands above always work — so this is purely about not
having to open two terminals every morning.

| Piece              | How it runs                          | Recovers from       |
| ------------------ | ------------------------------------ | ------------------- |
| API (`dev:server`) | container `bloom-server-1`, `restart: unless-stopped` | crash, Docker restart |
| Web (`dev:web`)    | LaunchAgent `com.bloom.devweb`        | login only (see below) |

### 🐳 The API as a container

```sh
docker compose up -d                       # infrastructure, unchanged
docker compose --profile dev up -d --build # …and the API
```

The API lives in `infra/docker-compose.yml` behind `profiles: ["dev"]`, so plain
`docker compose up -d` still means the four infrastructure services and nothing
else. `restart: unless-stopped` is what makes it come back on its own: the Docker
daemon starts every container carrying that policy when it boots, and Docker
Desktop starting at login (Settings → General) is the trigger.

Watch and restart it like any other service:

```sh
docker compose logs -f server              # includes `auth: otp code code=…`
docker compose --profile dev restart server # after editing Go code
docker compose --profile dev stop server   # stays down across Docker restarts
```

Notes worth knowing before you rely on it:

- **It crash-loops until the infrastructure is up.** On a Docker restart the API
  comes back before Postgres and Redis, because `depends_on` only orders a
  `compose up` and the daemon knows nothing about it. It retries on its own
  (`unless-stopped` backs off up to a minute) and settles as soon as you run
  `docker compose up -d`. If you would rather it never look broken, add
  `restart: unless-stopped` to the four infrastructure services too.
- **The image runs `go run`, not a compiled binary**, so it is a development
  image, not a deployment one. Editing Go code needs a `restart`; there is no
  file watcher.
- **Paths in this file are written `../`-relative.** Compose resolves a relative
  path in an `include:`d file against *that file's* directory, not the project
  directory the root stub pins, so `env_file: .env` here would look for
  `infra/.env` and silently fall back to built-in defaults.
- The container reaches the infrastructure by service name
  (`postgres`/`redis`/`objectstore`/`mailpit`), so it must share the compose
  project — which is why it is in this file rather than a second one. It publishes
  `8080` on **loopback only**, and does not rewrite `BLOOM_PUBLIC_URL`: that value
  is what the browser and outbound mail see, and the port is published.

### 🕒 The web dev server as a launchd job

`dev:web` stays on the host. It has to: Vite is what serves the browser tab, and
its config deliberately binds `127.0.0.1` so the renderer is never advertised on
the LAN. A host process gets no restart policy, hence launchd.

```sh
scripts/install-dev-autostart.sh              # install, or reinstall after edits
scripts/install-dev-autostart.sh --uninstall  # remove
```

The job starts at login and polls until `docker info` succeeds, then until
`/readyz` answers, then runs `pnpm dev:web`. Docker Desktop exposes no post-start
hook, which is why it polls; waiting is better than starting blind, because
otherwise the first page load hits a WebSocket the API has not opened yet.

```sh
tail -f /tmp/bloom-dev-web.log               # stdout; .err.log for stderr
launchctl print gui/$(id -u)/com.bloom.devweb   # status
launchctl kickstart -k gui/$(id -u)/com.bloom.devweb   # restart it by hand
launchctl bootout gui/$(id -u)/com.bloom.devweb        # stop it until next login
```

Three things that are deliberate and will otherwise look like bugs:

- **No `KeepAlive`.** If launchd respawned a Vite you stopped, the replacement
  would fail on the occupied port and respawn again. A dev server you stopped
  stays stopped; use `kickstart` to bring it back.
- **`PATH` is baked into the plist** at install time, because launchd jobs start
  with `/usr/bin:/bin:/usr/sbin:/sbin` — no Homebrew `docker`, no nvm `pnpm`.
  After switching node versions or changing `PATH`, re-run the installer.
- **The job clears port 5173 before starting**, but only for a Vite whose command
  line names this checkout. `pnpm` does not forward the signal launchd sends on
  bootout to Vite, so a stopped job can leave an orphan holding the port; Vite's
  answer to that is not an error but `Port 5173 is in use, trying another one...`,
  which serves on 5174 and leaves the browser talking to a stale server. A
  listener that is *not* this checkout's is never killed — you get a warning and
  Vite's own port fallback.

## 🧪 Testing

Tests reuse the same compose infrastructure. A build-tagged run with the
infrastructure down **fails** rather than skipping, because a suite that tested
nothing and exited 0 is indistinguishable from a green one; set
`BLOOM_SKIP_WITHOUT_INFRA=1` to get the old skip-if-down behaviour back.

The e2e suite needs Postgres, Redis and object storage. It does **not** need Mailpit: the
harness reads OTP codes straight from the server log, and `BLOOM_SMTP_ENABLE=false`
makes the mail send a no-op anyway.

```sh
pnpm lint                         # client typecheck + `go vet ./...`

# Server unit suites (no infra required)
cd apps/server && go test ./...

# Integration suite (Postgres + Redis; attachments need object storage)
cd apps/server && go test -tags integration -count=1 ./internal/integration/...
cd apps/server && go test -race -tags integration ./internal/integration/...

# End-to-end suite (Postgres + Redis + object storage)
pnpm test:e2e                     # = go test -tags e2e -count=1 ./e2e/...
cd apps/server && go test -race -tags e2e ./e2e/...

# Client tests + build
pnpm test:client                  # vitest (helpers + offline outbox + bloom wire transport)
pnpm --filter @bloom/client build
```

The e2e suite covers the rich kinds end to end: poll vote/move/withdraw with
live `PollUpdated` broadcasts and close guards, and voice/sticker send-ack plus
auth-gated file downloads (`apps/server/e2e/rich_test.go`).

The integration suite also carries the checks that cannot be made against a
fake, because the thing being tested *is* the real dependency:

- **SSE** (`sse_probe_test.go`) writes through `internal/storage` and reads the
  metadata back with an independent client, asserting the store recorded
  `AES256` for `s3` and nothing for the default. The unit tests can only assert
  on the headers the SDK assembles, which proves nothing about the far end — and
  this suite is what caught rustfs refusing every encrypted write without
  `RUSTFS_SSE_S3_MASTER_KEY`. Multipart is covered too, in two parts, because a
  one-part upload cannot distinguish the two ways of declaring SSE.
- **Throttles** (`throttle_test.go`) cover per-user scoping, `Retry-After`,
  idempotent retry, the `bloom_throttled_total` accounting, and that both
  limiters **fail open** when Redis is unreachable. That last one is a
  deliberate trade rather than an oversight, so it is pinned by a test: a
  limiter outage must degrade the ceiling, not refuse to send.

## 🤖 CI/CD

Two workflows, no secrets required for either (release creation uses the
repository's own `GITHUB_TOKEN`).

**`.github/workflows/ci.yml`** — every PR and every push to `main`:

| Job              | Runner           | What it proves                                                     |
| ---------------- | ---------------- | ------------------------------------------------------------------ |
| `client`         | ubuntu           | typecheck, `vitest`, the electron-vite build, the web build          |
| `server`         | ubuntu           | `go vet` + `go test -race` (needs no infrastructure)                 |
| `package-smoke`  | ubuntu           | `electron-builder --dir` — packaging config, without an installer    |
| `server-integration` | ubuntu       | `-tags integration` and `-tags e2e` against compose, `-race`        |

`server-integration` is the only slow job: it starts `postgres`, `redis` and
`objectstore` from `infra/docker-compose.yml` and is skipped on pull
requests, where a superseded commit has no use for those minutes. It runs on
`main`, on tags, and on demand via *Actions → CI → Run workflow*. Its
infrastructure comes up with `docker compose up -d --wait` and comes down with
`down -v`, so a run never inherits the previous one's volumes. Every job
cancels its predecessor on a PR and is left alone on `main`.

The equivalent of each job runs locally as `pnpm lint`, `pnpm test:client`,
`pnpm test:server`, `pnpm test:integration`, `pnpm test:e2e`,
`pnpm --filter @bloom/client build` and
`pnpm --filter @bloom/client desktop:package`.

**`.github/workflows/release.yml`** — pushing a `v*` tag builds the desktop
app for three targets and attaches them to one GitHub Release:

| Runner            | Artifact                          | Update metadata    |
| ----------------- | --------------------------------- | ------------------ |
| `macos-26`        | `Bloom-<v>-universal.dmg` + `.zip`| `latest-mac.yml`   |
| `windows-latest`  | `Bloom-<v>-Setup.exe`             | `latest.yml`       |
| `ubuntu-latest`   | `Bloom-<v>.AppImage`              | `latest-linux.yml` |

macOS ships **one universal binary** rather than separate arm64 and x64 builds.
The reason is in the updater: `Provider.getChannelFilePrefix` appends an arch
suffix on Linux but not on darwin, so every Mac reads the same flat
`latest-mac.yml`. Two architectures building that file separately would
overwrite each other's metadata and hand one architecture the other's build.

Those `latest-*.yml` names assume a **stable** tag. electron-builder names updater
metadata after the release channel, so `v0.1.0` writes `latest-mac.yml` while a
prerelease tag writes its channel instead: `v0.1.0-rc.1` produces `rc-mac.yml`,
`rc.yml` and `rc-linux.yml`. That is the same rule the client follows — a build
on `0.1.0-rc.1` requests the `rc` channel — so prerelease tags publish metadata
that stable-channel clients deliberately do not read. The publish job derives
the channel from the tag and fails if the metadata for it is absent.

The Windows installer is named `Bloom-<v>-Setup.exe` rather than
electron-builder's default `Bloom Setup <v>.exe` because GitHub rewrites spaces
in asset filenames to dots on upload. The `latest.yml` written at build time
keeps the original name, so a spaced asset uploads fine and then 404s on every
subsequent update check. The publish job rejects any asset name containing
whitespace so that failure cannot reach a release.

The tag is the source of truth for the version: the workflow stamps it into
`apps/client/package.json` for the build, so bump the file when you want a
different version and push a matching tag. Each leg builds on its own native
host, and the filename sets do not collide. Blockmaps are uploaded too, so
updates are differential rather than a fresh ~170 MB download every time. The
job refuses to publish if any of the three `latest*.yml` files is missing,
because a release whose metadata is absent installs fine and then never learns
that a newer version exists.

### 🏷️ Cutting a release

```sh
pnpm --filter @bloom/client build     # so a broken tree is caught locally first
git tag v0.1.0
git push origin v0.1.0                # CI builds, then publishes the release
```

Installers and the update feed are unsigned, so a user's first launch needs the
quarantine flag dropped once:

```sh
xattr -dr com.apple.quarantine /Applications/Bloom.app
```

Auto-update defaults to this repository's
`releases/latest/download` feed (see `build.publish` in
`apps/client/package.json` and `apps/client/src/main/updater.ts`); set
`BLOOM_UPDATE_URL` to point a build somewhere else, or to an empty value to
switch updating off entirely.

Switching on signing later is a secrets change, not a workflow change: add
`CSC_LINK` and `CSC_KEY_PASSWORD` to the repository and the two macOS legs
start signing. Apple notarization additionally needs `APPLE_ID`,
`APPLE_APP_SPECIFIC_PASSWORD` and `APPLE_TEAM_ID` wired into
`electron-builder`'s `notarize` options.

## 🔌 API & realtime wire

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
PATCH /v1/files/{id}/thumbnail       links a thumbnail (GIF poster, video still) to a file
POST  /v1/files/upload              {name, kind, content_type, size} → chunked: upload_id
PUT   /v1/files/upload/{id}/parts/{n}     one part; 5 MiB+ except the last
POST  /v1/files/upload/{id}/complete      {parts:[{part_number, etag}]} → file
DELETE /v1/files/upload/{id}         abort; discards parts already stored
GET   /v1/search/messages?q=…&kind=…&before_ts=&before_id=&limit=
                                    global message search. kind is optional and
                                    defaults to no filter; when given it is one of
                                    text|media|file|voice|video|sticker|gif|
                                    location|contact|poll, and anything else is 400
GET   /v1/chats/{id}/search?q=…       the same, scoped to one chat
GET   /v1/admin/audit?action=&actor=&target_kind=&target_id=&since=&limit=
                                    paginated audit log; requires BLOOM_AUDIT_ADMINS
POST  /v1/bots                       {username?, display_name?}       → 201, token returned once
GET   /v1/bots                       → bots you own
GET   /v1/bots/{id}                  bot detail (owner)
DELETE /v1/bots/{id}                 → 204; also deletes the bot's user row
POST  /v1/bots/{id}/token            → rotate; the new token is returned once
PUT   /v1/bots/{id}/webhook          {url}                           → sets, or clears when ""
POST  /v1/chats/{id}/bots            {bot_user_id}                   → needs can_manage_members
DELETE /v1/chats/{id}/bots/{botId}
POST  /v1/chats/{id}/messages/{messageId}/callback
                                    {callback_data} → the button tap; a member's POST, not a frame
GET   /healthz  /readyz  /metrics
```

**Bot token routes** — a bearer token that is not a session, so they are a
separate group and `requireAuth` would reject one as a malformed session. The
token is the bot's own credential; `/me` is spelled as an `:me` route param
rather than a literal path segment so the owner check still runs.

```
GET   /v1/bots/{id:me}               whoami, for a bot holding nothing but its token
                                    (every /messages and /updates route below also
                                    accepts {id:me})
POST  /v1/bots/{id}/messages         bot token; {conversation_id, client_message_id,
                                    content} → sends as the bot. The bot must
                                    persist its own client_message_id: the key is
                                    (sender_id, client_message_id), so at-least-once
                                    webhook delivery without a stable key duplicates
                                    the message.
PATCH /v1/bots/{id}/messages/{messageId}
                                    {conversation_id, content} → rewrites a
                                    message the bot itself sent. Own-message only
                                    and deliberately so: the session-authenticated
                                    edit path uses CanEdit, which is CanDelete, so
                                    sharing it would hand any bot holding
                                    can_delete_others the ability to rewrite other
                                    people's messages. This is what lets an inline
                                    keyboard answer a tap in place instead of
                                    appending a reply. No client_message_id —
                                    an edit is idempotent because it names one
                                    message and sets its content. Fans out as
                                    message_updated.
GET   /v1/bots/{id}/updates?timeout= long-poll, Redis-backed; bot token
POST  /v1/bots/{id}/webhook/{secret} public, gated on the path secret; drains the body
```

A bot is a `users` row with an `is_bot` marker, not a separate identity, so
every existing `sender_id` path, permission and push fan-out works unchanged.
Tokens are stored as a sha256 lookup key plus an argon2id verifier, the same
scheme as `auth_sessions`; the plaintext is returned once and never stored.
Full shape, the five constraints and the open webhook-ingress question are in
**`BOTS_README.md`**.

**WebSocket**: connect to `ws://localhost:8080/v1/ws?token=<accessToken>`.
Frames are binary `bloom.v1.ClientEnvelope` / `ServerEnvelope` protobuf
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

`gif` (arm 9) is a `File` with no poster
field — the still frame rides on `File.thumbnail_file_id` via the same
`LinkThumbnail` call video posters use, because `files.Resolve` refuses to
resolve a thumbnail as message media. `inlineKeyboard` (arm 10) carries its own
`TextContent` *plus* `repeated KeyboardRow`, so a bot reply renders as its words
with a grid underneath rather than replacing the text; it is stored as kind
`text`, so it needs no `MessageKind` and breaks no existing client. Both are
validated server-side (10 rows, 4 buttons per row, 64-char labels and callback
data) so a modified client cannot bypass the limits, and migration `0021` teaches
the `file_accessible` function both JSON shapes.

`GET /v1/gifs?q=<term>` searches the configured provider (Tenor or Giphy) and
normalizes both into `{id, preview_url, media_url, width, height}`. The API key
never leaves the server. Two properties are load-bearing:

- **Unconfigured is 404, and "no matches" is 200 with an empty array.** The
  picker decides whether to show its GIF tab from that status, so collapsing the
  two would either hide a working tab or show one that cannot search. Only a 404
  hides the tab — a provider outage surfaces as an error, because hiding the tab
  for the rest of the session would misreport a temporary failure as a missing
  configuration.
- **Every provider URL is vetted before it is returned** (HTTPS only, no
  credentials, and the resolved address re-checked against private ranges).
  Provider responses are third-party input; `internal/safehttp` is the shared
  guard, also used by bot webhooks.

The client then fetches the chosen `media_url` into a blob and uploads it through
the ordinary attachment path. That is not incidental: the renderer CSP is
`img-src 'self' blob: data:`, so a provider URL cannot be hot-linked into an
`<img>` at all. The bytes are uploaded untouched — `preparePhoto` skips
recompression for anything outside JPEG/PNG/WebP, because a recompressed "GIF"
uploads cleanly and then plays as a still frame.

## 📚 Docs

`BOTS_README.md` — the bot platform: shape, the five constraints, auth, and
the inline-keyboard content type. It is tracked in git, so it is the one
document to keep in step with the code.

This used to defer to a `docs/` directory as well, but it is gitignored:
those were scratch notes, absent from a fresh clone, and free to drift from the
code without anyone noticing. Anything worth knowing at runtime belongs in this
README, so it does. The OTP flow is currently the real gap — the two endpoints
are listed under [API & realtime wire](#api--realtime-wire) and the dev-log
shortcut is under [Testing](#testing), but the step-by-step flow and its failure
modes are not written down anywhere tracked.