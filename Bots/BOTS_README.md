# Bloom Bots

Design and integration notes for the bot platform: how bots are created and
authenticated, how they receive work, and the five constraints any bot code has
to respect. Status and the step-by-step plan live in
`docs/CurrentPlan.md` §5; that document is the authority on sequencing, this one
on shape.

**Status: the server is built and tested; the client is not started.** The
content-type work bots depend on is done (inline keyboards, below), migration
`0022` is applied, and `internal/bots/`, its store, its routes and the
`main.go` wiring are in place — 11 unit tests in `internal/bots`, 13 integration
tests in `internal/integration/bots_test.go`, and the full server, integration
and e2e suites pass. `docs/CurrentPlan.md` §5 remains the authority on
sequencing.

---

## 1. What a bot is

A bot is a real `users` row, flagged `users.is_bot`, that can be added to a
conversation as a member and speak through the same `messages` pipeline as
anyone else. It is not a separate message system and it does not get a private
one: a bot's messages are ordinary rows in `messages`, with
`sender_id` pointing at the bot's user id.

The practical consequence is that everything already true of a user's messages
is true of a bot's — realtime delivery, search, read receipts, delete, edit,
reply, attachments — and none of it needs reimplementing. The cost is that
everything already true of a *member* is also true: the bot is subject to
`perms` like anyone else, and a bot in a channel is subject to the same
`kindMinRole` floor that stops members posting.

```
owner user ──owns──> bot (users.is_bot) ──member of──> conversation
                              │                            │
                              └── authenticates with ──┐   │
                                  a bot token          │   │
                                                        ▼   ▼
                                                    messages (sender_id = bot)
```

---

## 2. The five constraints

These are the parts most likely to be got wrong, and two of them fail silently
rather than loudly.

### 2.1 A bot must persist its own `client_message_id`

`messages.Service.Send` requires a `client_message_id`. The HTTP discussion
route invents one server-side rather than taking it from the client
(`httpserver/channels.go`) — a convenience for an authenticated user making one
request.

A bot must not do that. Webhook delivery is **at-least-once**: a bot that
answers, times out, and retries must not produce two messages. That is what
`(sender_id, client_message_id)` buys, enforced by the primary key of the
auxiliary `message_keys` table. Because the key is scoped per sender, a bot
cannot replay another's key across conversations either.

So a bot generating a message derives a stable key and keeps it, keyed by
whatever identifies the work — the webhook delivery id, the update offset. A
random uuid per attempt is not idempotency, it is the opposite.

Deriving it takes one step more than it looks. The key is parsed as a uuid
(`bots.Service.Send`), and `update_id` is **not** one: it is `msg:<message uuid>`
for a command and `cb:<message uuid>:<actor uuid>` for a tap
(`bots/command.go`). So `update_id` is the right thing to key on and the wrong
thing to send. Hash it — `uuid5(namespace, update_id)` — which stays
deterministic across the redelivery that `update_id` exists to make idempotent.

Two more shapes are easy to get wrong on the wire, and both answer 400 with a
message that does not name the field:

- `content` is protojson `MessageContent`, whose `text` arm wraps a
  `TextContent` message. `{"text":"hi"}` is not a `MessageContent`;
  `{"text":{"text":"hi"}}` is.
- The envelope is decoded with `DisallowUnknownFields`, so a misspelled
  `conversation_id` is a refusal rather than a silently empty send.

### 2.2 A bot in a channel needs an explicit `can_post` grant

`perms.kindMinRole` floors `CanPost` at `RoleAdmin` for channels
(`perms/perms.go`):

```go
var kindMinRole = map[string]map[Permission]Role{
	"channel": {CanPost: RoleAdmin},
}
```

A bot added to a channel is a `member` by default, so it gets nothing. The
override layer is written so that an explicit grant *re-enables* a
kind-withheld permission while a revoke still wins — deliberate, not
incidental. Registration must therefore write the
`conversation_member_permissions` row granting `can_post`, or the bot fails
silently in channels while working fine in direct and group chats. That
combination is the confusing one: the bot looks installed.

### 2.3 Authorize per send, never cache

The WS gateway authorizes delivery from the `chatIDs` snapshot taken at connect
time (`wsgateway/handlers.go`) and deliberately never refreshes it — a long-lived
socket would otherwise accumulate entitlements. The service re-checks live on
every send, for exactly that reason.

A bot is the same hazard with a much longer fuse. A webhook worker holds a token
for days. It must not hold membership in memory, or a bot removed from a chat on
Tuesday keeps posting there until the process restarts. Go through
`messages.Service.Send` and let the live check happen.

### 2.4 Bot attachments must be owned by the bot

`attachmentFile` resolves every attachment through
`files.Resolve(ctx, ownerID, fileID)`, which is `files.OwnedFile` plus a refusal
to resolve thumbnails as message media (`files/service.go`). So a bot cannot
re-attach a photo another user uploaded, and cannot reference its own
thumbnails. That is the same guarantee every other sender has, and it is
enforced by ownership rather than by policy.

If a bot needs to reuse an existing image, copy-on-forward is the intended
path. Do not add a bypass.

### 2.5 Fan-out is not a delivery receipt

`handleSend` discards the Redis publish error (`_ =`,
`wsgateway/handlers.go`). A successful send means the row is committed and the
publish was attempted.

So a delivery guarantee has to be modelled on `push.Service.NotifyChatMessage`,
which is explicit about what it promises, and not on the WS echo. A bot that
replies "on every message" is at-least-once at best; anything stricter needs a
receipt it can actually observe.

---

## 3. Breaking the dependency cycle

`messages` must not import `bots`, and `bots` needs `messages.Service.Send` to
reply. `messages.Service` therefore gains a post-construction setter:

```go
func (s *Service) SetBotDispatcher(d BotDispatcher)
```

This mirrors the two cycle breakers already in the codebase — `chats.SetRevoker`
and the `messages.MediaResolver` interface — and is wired in `cmd/api/main.go`
next to `chatsSvc.SetRevoker(gateway)`.

On a text send, every bot member of the chat receives the message if it begins
with `/`.

---

## 4. Authentication

A bot authenticates with a token, not a session. Tokens use the dual scheme
already used for refresh tokens (`auth/tokens.go`, `0001_init.sql`):

- `token_lookup` — `sha256(token)`, unique, indexed. The fast deterministic
  digest that finds the row.
- `token_hash` — an argon2id verifier with a per-token salt. The slow check that
  actually proves the token.

The reason for both is that a bare digest is not a verifier: sha256 of a
high-entropy token is fine as a *lookup key* and wrong as a *credential*,
because it is fast enough to brute-force anything weaker. The refresh-token
implementation is the house pattern and is copied rather than reinvented.

`RotateToken` returns a new token and invalidates the old one.

---

## 5. Receiving work: webhook or long-poll

Both are supported, and they are the same `Dispatch` call reached two ways.

**Webhook.** The bot registers a URL with `PUT /v1/bots/{id}/webhook`, which
returns a 256-bit path secret exactly once, as the token is. The update is then
POSTed to the bot's own URL. The bot chooses that URL, which makes Bloom a
client on the bot's terms, and an unvalidated client is an SSRF primitive — so
the URL is checked in two places and the second one is the one that counts:

- **At configuration time** (`validateWebhookURL`), for an error the bot author
  can read: https only, no credentials in the URL, and a host that resolves
  public.
- **At dial time** (`webhookTransport.DialContext`), for enforcement. Validating
  a URL and then handing the host string to a transport that resolves it *again*
  is a check of a different lookup than the one the connection uses, so a name
  whose first answer is public and whose second is `169.254.169.254` passes
  validation and reaches the metadata service. The dialer resolves once, checks
  that answer, and dials that address. The URL keeps its hostname, so TLS still
  sends the original server name and still validates the certificate — only the
  route to the socket is pinned.

Two more defaults that are load-bearing, both because they move the connection
somewhere no address check can see:

- **Redirects are refused**, not followed. A redirect target is a second URL
  that nobody validated, and a public host answering 302 to an internal one is
  the cheapest way around a URL check.
- **`Proxy` is `nil`,** not `ProxyFromEnvironment`. A proxy would route the
  connection through a host the dialer never approved. A deployment that needs
  an egress proxy has to say so in the transport, where the tradeoff is visible,
  rather than inherit it from an environment variable.

`isPublicIP` is a written-out list rather than a derivation, because the whole
failure mode is a range nobody thought to enumerate: loopback, RFC1918,
link-local, CGNAT, `0.0.0.0/8`, `192.0.0.0/24`, the `198.18/15` benchmark block,
`240.0.0.0/4` through broadcast, unique-local v6, multicast, and the v4-mapped
form of each.

**The public ingress route is still an open question.** `POST
/v1/bots/{id}/webhook/{secret}` is registered in the router's public group and
authenticates the path secret, but its purpose is not settled: delivery already
happens outbound to the bot's configured URL, so nothing needs to *call* this
path. It is implemented as a secret-gated acknowledgement endpoint that drains
and discards its body. If the intent was a callback *into* Bloom, it needs a
defined payload and a decision about what it may do — left as-is it is a route
that authenticates carefully and then does nothing, which is the shape of a
thing nobody has specified yet.

**Long-poll.** `GET /v1/bots/{id}/updates` holds the request open and returns
queued updates. Backed by a Redis list `bots:updates:{botUserID}`, depth-capped
and drop-oldest, with a counted metric when it overflows — the same trade
`push.Service` makes at its 5000-recipient fan-out cap.

**Identity in the path.** `{id}` is redundant with the token, which resolves to
exactly one bot, and `requireThisBot` exists only to stop a valid token for bot A
from naming bot B in the path. `me` is the alias for "the bot this token belongs
to", so a caller holding a token and nothing else can still send and poll. It is
a self-reference, not an exemption: `me` resolves to the token's own bot, and
`POST /v1/bots/me/messages` with bot A's token posts as bot A. Any other id is
still 403. User ids are UUIDs, so `me` can never collide with a real one.

Drop-oldest is a real loss of updates, deliberately preferred to unbounded
memory growth. The counter is what makes it observable, so it has to be wired.

---

## 6. Routes

There are three authentication schemes here, and the test that guards the
surface keeps them as three separate lists (`authedRoutes`, `botTokenRoutes`,
`publicRoutes`) for exactly that reason — collapsing them loses the fact that a
bot token is not a session.

| Method | Path | Auth |
| --- | --- | --- |
| POST | `/v1/bots` | user |
| GET | `/v1/bots` | user (own bots) |
| GET | `/v1/bots/{id}` | owner |
| DELETE | `/v1/bots/{id}` | owner |
| POST | `/v1/bots/{id}/token` | owner |
| PUT | `/v1/bots/{id}/webhook` | owner (set or clear) |
| POST | `/v1/chats/{id}/bots` | user + `can_manage_members` |
| DELETE | `/v1/chats/{id}/bots/{botId}` | user + `can_manage_members` |
| POST | `/v1/bots/{id}/messages` | bot token |
| PATCH | `/v1/bots/{id}/messages/{messageId}` | bot token (own message only) |
| GET | `/v1/bots/{id}/updates` | bot token (long-poll) |
| POST | `/v1/bots/me/messages` | bot token (the token's own bot) |
| PATCH | `/v1/bots/me/messages/{messageId}` | bot token (the token's own bot) |
| GET | `/v1/bots/me/updates` | bot token (long-poll, own bot) |
| POST | `/v1/chats/{id}/messages/{messageId}/callback` | user (the tap) |
| POST | `/v1/bots/{id}/webhook/{secret}` | **public**, secret-gated |

Three of these deserve a note, because each is a place where the obvious
implementation is wrong:

- **The token routes check that the path bot is the token's bot.** Without it, a
  valid token for bot A posts as bot B by naming B in the path, and every
  "acts as its own identity" claim below becomes false.
- **The callback route is authenticated as a *user*, not a bot.** The tap comes
  from a person, and the bot is resolved from the message carrying the button
  rather than named by the caller, so the endpoint cannot be used to steer a tap
  at a bot that did not post it.
- **The long-poll clamps to 45s, below the server's 60s `WriteTimeout`.** A poll
  that holds for exactly as long as the write timeout is cut off mid-response
  with no body, which a bot cannot tell from a crashed connection.
- **The edit route is own-message only, and does not reuse the session edit.**
  `messages.Service.Edit` authorizes with `CanEdit`, which *is* `CanDelete` — so
  handing it to a bot would mean any bot granted `can_delete_others` could rewrite
  other members' messages, a moderation capability no bot has today and one that
  arrives implicitly, via a permission meant for human moderators. The route
  calls `EditOwn` instead, which compares the stored `sender_id` to the bot's own
  and grants nothing else. The rule is in `messages`, not the handler, so no
  caller can reach the wide path through this one.

### Placing a bot needs authority over the conversation, not just over the bot

`POST /v1/chats/{id}/bots` requires both that the caller owns the bot and that
they can manage that conversation's members, checked through the same `perms`
model every human membership change uses. Bot ownership is not a conversation
permission: without the second check, anyone who has ever registered a bot could
add it to a stranger's private channel, or remove a stranger's bot from one.

A direct conversation is the deliberate exception, where membership alone is
enough. It has exactly two participants and no third party to protect, and
`can_manage_members` does not exist there — requiring it would make bots
impossible in a 1:1 while leaving every participant-managed conversation
guarded. The non-member case still fails, which is the half that matters.

The refusal is `403`, not `401`: a correctly authenticated user hitting a
permission wall must not be told their session is bad.

### A message from a bot is not dispatched at all

`DispatchCommand` returns early when the sender is in the conversation's bot
list, which is free — the query is already made, and the sender being in it *is*
what "the sender is a bot here" means.

Skipping only the sender would stop a bot hearing itself, but not two bots
talking to each other, and that is the loop that actually runs away: a bot
replies with a leading slash, it is relayed to a peer, the peer replies, and the
pair generate traffic until a queue overflows. Commands are addressed by people;
a bot's own output is not a request however it happens to be spelled.

### Dispatch is queued, not awaited

`DispatchCommand` and the callback fan-out hand off to a fixed pool (8 workers,
queue 64) and return. A webhook delivery is worth up to 5s, so doing it inline
would make a user's send wait on a bot's server, and would abandon the delivery
the moment the client disconnected, since the request context is cancelled then.
Workers run with `context.WithoutCancel`.

The pool is fixed rather than unbounded because the alternative is a goroutine
per bot per message, which a user who can send fast enough can drive faster than
a slow bot releases. A full queue drops the command and counts it in
`bloom_bot_commands_dropped_total` — the same at-least-once tradeoff the per-bot
update queue already makes. `Stop()` drains, so a command accepted just before
shutdown is still told.

---

## 7. Inline keyboards

The one part of this that is already built, because bots need it and nothing
else did.

`InlineKeyboardContent` is arm 10 of the `MessageContent` oneof:

```protobuf
message InlineKeyboardContent {
  TextContent text = 1;
  repeated KeyboardRow inline_keyboard = 2;
}
message KeyboardRow { repeated KeyboardButton buttons = 1; }
message KeyboardButton {
  string text = 1;
  string callback_data = 2;
}
```

Text and keyboard share one arm deliberately: this is a text bubble with buttons
underneath, not a new kind of message. A bot replying "Pick one" with a row of
options should render as a sentence with a row of buttons, and the text should
still be searchable, selectable and quotable as text.

### No new `MessageKind`

Inline keyboards are stored with row kind `text`. Adding a kind would mean every
client that had not yet shipped the update renders a bot reply as unknown
content — and the sender's text would be lost to every search index and excerpt
built on the kind. The cost of the compromise is that you cannot filter for
"message that had buttons" in search; the benefit is that no deployed client
breaks. Worth it.

### Server-side limits

A bot is a third party whose output reaches every member of a chat, and its
author chose neither the sizes nor the payload. The limits are enforced in
`messages/service.go` (`sanitizeInlineKeyboard`), not in the bot SDK, because a
modified client must not be able to bypass them:

| Limit | Value |
| --- | --- |
| Rows | 1 – 10 |
| Buttons per row | 4 |
| Button label | 64 characters, counted in runes, trimmed |
| `callback_data` | 64 bytes, required and non-empty |

The label bound is counted in **runes**, not bytes, because the limit is about
how much a human reads on a phone; counting bytes would make it 21 characters
for a label in a non-Latin script. Surrounding whitespace is stripped so a bot
cannot pad two visually identical labels apart. `callback_data` is required:
a button with none presses and does nothing, which is worse than no button.

The text inside an inline keyboard is held to the same entity and length ceilings
as a plain text message, so a keyboard is not a way around them.

### Answering a tap in place

A callback update carries the `message_id` of the message the buttons are on, and
`PATCH /v1/bots/{id}/messages/{messageId}` rewrites it. `dev_bot.py` answers
every tap this way rather than posting again, and that is the shape worth
copying.

Appending would technically work and would be worse. Each answer pushes the
question further up the chat, so by the third tap the bot is answering something
the reader can no longer see, and the thread reads as the bot talking to itself.
Editing keeps the exchange one message deep and leaves the buttons in place, so
the next tap edits the same bubble again.

Note what the edit path does **not** need: a `client_message_id`. That key exists
to make a retried *send* idempotent. An edit names one message and sets its
content to exactly what was asked for, so replaying it is free — which also
retires the collision described below.

`resolveContentForRow` accepts the keyboard arm on a row stored as kind `text`,
in both directions: keyboard onto keyboard, and keyboard back to plain text.
The second direction is how a bot retires a menu once it has served its purpose,
and refusing it would leave a stale question attached to a message the bot could
no longer change. Media rows still reject a keyboard — the file-access check that
authorised a photo must not be swap-able for a button press.

### Exercising a keyboard without writing a bot

`Bots/dev_bot.py` puts a keyboard under **every** reply: the words are the
update report and the grid sits beneath them, so there is no command to type and
nothing to configure. Tapping a button edits that same message, so the whole path
— send, render, tap, resolve, callback, edit — is walkable with nothing but taps.
`Bots/simple_echo_bot.py` is the smaller counterpart: it replies
`echo: <text>` and has no keyboard.

The `update_id` trap is worth knowing about even though the edit path sidesteps
it. A callback's `update_id` is `cb:<message_id>:<actor_id>` and **does not name
the button**, so two different buttons on one message tapped by one person arrive
as two updates with the same id. As a *send*, deriving `client_message_id` from
the id alone gives both replies the same key and the server dedupes the second
into nothing — the bot looks like it ignored a button. `reply_key` mixed
`callback_data` into the seed for that reason.

This was found the hard way, twice in one sitting. The first version answered
`/buttons` with a report *and then* a keyboard, sharing one `reply_key` — so the
keyboard was deduped into the report, and it failed silently, returning the
report as though the send had worked. Both are now one message: the arm holds
text and rows together, which is the shape it was designed for, and it removes
the dedupe from the picture rather than working around it.

The second problem was the same one seen from the other end. Once callbacks
became edits there is no key to collide at all, so `reply_key` no longer has to
compensate for a shared `update_id` and `callback_data` is out of its seed. The
underlying ambiguity is still there — the same button tapped twice by the same
user is indistinguishable from a redelivery — but for an edit it is harmless,
because both produce the same final content. It would only matter to a bot that
appends a new message per tap and counts them, which is the arrangement this
replaced.

Also note that in a callback update `text` is the **tapper's username**, not the
button label — `HandleCallback` sets both from the actor — so a bot learns only
the payload it sent, never what the button said.

---

## 8. Client work

Done. Three pieces, and two things that turned out to matter more than either.

**The renderer.** `KeyboardBubble` in `ui/conversation/Bubbles.tsx`, reached from
`BubbleContent`'s new `inlineKeyboard` arm. A keyboard is a text message with
buttons attached, so that arm is the only one in the file that renders two
things: the bot's words, then the grid. The rows are passed through rather than
flattened, because the row grouping is the bot's own layout decision and the
bubble is the only thing that knows the available width.

**The tap.** A button press is an HTTP POST, not a socket frame, even though
almost everything else in the composer is a frame. The server has to resolve
which bot owns the button from the message, and it has to answer before the tap
can be told apart from a spoofed one — so `api.sendMessageCallback` and its
202. The bot's reply then arrives as an ordinary message over the existing WS
path, with no special casing, which is the property the whole design was aiming
at and the reason there is no callback event in the protocol.

**Bot management** in `ui/BotsManager.tsx`, reached from a new settings
category: create, rotate, delete, webhook, and the invite into a conversation.
Two decisions in it:

- The token and the webhook secret are shown **once**, behind a reveal that
  says so and offers to copy before it can be closed. This is not a UI
  preference: the server holds a sha256 of each and has no endpoint that can
  return either again, so a dismissed reveal is a credential that has to be
  rotated, and rotating breaks whatever was using the old one. The reveal is
  modal for the same reason — navigating away mid-copy would lose it.
- The chat picker **does not pre-filter by permission**. Who may place a bot is
  membership in a direct chat and `can_manage_members` in a group or channel —
  three branches, decided server-side. A client copy of that rule would be a
  second implementation that silently drifts from the one that matters, so the
  attempt is offered and the refusal reported. The cost is one round trip on the
  chats the user was never allowed to touch.

**Sending.** `socket.sendInlineKeyboard` in `bloom.ts` with the `realtime.ts`
wrapper beside it, so a client can post a keyboard too. The grid rides in the
same content oneof as the text, so it is one frame and one authorization rather
than a message plus a follow-up.

### 8.1 Two bugs the client work found

**`msgText` did not know about the `inlineKeyboard` arm.** It handled `text` and
`media` and returned `""` for everything else, so every bot reply summarised as
an empty string: no reply quote, no search hit, and a blank bubble through the
`RichText` fallthrough. This was true from the moment the arm was added to the
proto and nobody had a bot to send one — the content shape existed with no
client that could receive it. The fix is three lines; the reason it survived
server work is that the server's own tests are about the bytes, not the summary.

**A tap could not fail visibly.** The first version of `KeyboardBubble` caught
the error and rendered `e.message`, which for this API is a wire token —
`HTTP 500`, `forbidden`. A protocol string under a button is worse than no
message, so the two cases a user can act on (the message is gone; you are no
longer in the chat) got their own sentences and everything else collapsed to one
honest line.

---

## 9. Schema

Migration `0022_bots.sql`, applied:

```sql
alter table users add column is_bot boolean not null default false;

create table bots (
  user_id             uuid primary key references users(id) on delete cascade,
  owner_user_id       uuid not null references users(id) on delete cascade,
  token_lookup        text not null unique,
  token_hash          text not null,
  webhook_url         text,
  webhook_secret_hash bytea,
  created_at          timestamptz not null default now()
);
```

`user_id` is both the primary key and the `users` row, so a bot cannot exist
without a user identity and cannot outlive it.

The cascade runs **downwards from `users`**, which is the direction that matters:
`bots.user_id references users(id) on delete cascade` means deleting a *user*
takes the bot with it, not the other way round. So `DeleteBot` deletes the
`users` row. Deleting the `bots` row instead would leave a `users` row still
flagged `is_bot`, still holding every conversation membership it joined, still
matching every `is_bot` query, and with no owner left to revoke any of it — a
phantom that keeps being dispatched to. `BotMembersInChat` joins `bots` rather
than only reading `users.is_bot` as a second line of defence, so a membership
that somehow outlives its `bots` row is not dispatched to either.

**But `messages.sender_id` is `ON DELETE NO ACTION`**, deliberately: cascading
a human's entire message history away with their account is not a decision a
schema should make silently. The consequence is that the `users` row cannot be
deleted while any message points at it, so deleting a bot that had ever replied
failed the foreign key and surfaced as a 500. It worked for a freshly registered
bot and failed for every bot that had spoken, which is the worst shape a bug can
have — it looks fine until the bot has been used.

`DeleteBot` therefore removes the bot's own messages in the same transaction
before deleting the `users` row. Three details are load-bearing:

- **Only what the bot sent.** Everyone else's history in those chats is
  untouched; the point is to delete a bot, not to empty a conversation.
- **The soft references go too.** `message_pins`, `message_reactions`,
  `poll_votes` and `message_keys` reference `message_id` as a bare uuid with no
  foreign key at all, so nothing cleans them up automatically. A surviving pin row
  keeps a pin pointing at a message that is not there. `message_views` does hold
  a real foreign key and cascades, so it is left alone.
- **One statement, not five.** There is no index on `messages(sender_id)`, so
  each separate statement would scan the table again. The deletes are
  data-modifying CTEs over a shared `mine` selection, which every arm sees at the
  same snapshot, so they agree on the message set and scan once.

### The `can_post` guards

Two triggers, and the second one has three arms because a grant can be undone
three ways:

1. `bot_membership_requires_can_post` — a **deferred** constraint trigger on
   `conversation_members`, so a bot can be inserted and granted in either order
   inside one transaction and only the *commit* is judged.
2. `refuse_can_post_revoke_from_bot` — on `conversation_member_permissions`,
   refusing, while the bot is a member:
   - removing `can_post` from `grant_perms`
   - **adding** `can_post` to `revoke_perms` (revoke wins in `Effective`, so this
     silences the bot while every check that the grant exists still passes — the
     back door the trigger exists to close, reached without touching the grant)
   - deleting the override row at all, which drops the grant back to the role
     default, and no role default includes `can_post` in a channel

   Removal is the supported way to take the grant away, and it still works:
   `RemoveBotFromChat` deletes the membership first, so the delete arm never
   trips. All six cases are verified against PostgreSQL.
