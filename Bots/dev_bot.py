#!/usr/bin/env python3
"""DevBot: answers every command with a dump of the update it received.

Where simple_echo_bot.py replies "echo: <text>", this one reports the plumbing:
which chat the command arrived in, who sent it, which message and sequence
number it has, and the ids needed to reply to it later. Point it at a chat you
already know is broken and the reply tells you what the server actually saw.

Every reply carries an inline keyboard: the words are the report, and the buttons
sit under them, so there is nothing to type and nothing to configure. Pressing one
posts its callback_data back here as a `callback` update and *edits the message
the button is on* to show the answer, so the whole path -- send, render, tap,
resolve, callback, edit -- can be walked with nothing but taps and the chat stays
one message deep instead of growing a reply per tap.

The tap is an authenticated POST the server resolves against the message, and the
answer comes back over the ordinary edit path. That is why the answer is not
immediate and not a new message: the callback is queued like any other update, and
when this process gets round to it the message it rewrites may already be on
screen. Every edit is to a message this bot sent; the server refuses any other
target, so a compromised bot token cannot rewrite a member's message with it.

Needs nothing but the bot's token. The update queue is keyed by bot rather than
by conversation, so this process hears every chat the bot has been added to and
each update names its own conversation, which is where the report is sent. There
is no conversation id to configure and no chat to list.
"""
import datetime
import os
import sys
import time
import uuid
from pathlib import Path
from typing import Any, Dict, List

import requests


def load_dotenv(path: Path) -> None:
    if not path.is_file():
        return
    for line in path.read_text().splitlines():
        line = line.strip()
        if not line or line.startswith("#") or "=" not in line:
            continue
        key, _, value = line.partition("=")
        key = key.strip()
        value = value.strip().strip("\"'")
        if value:
            os.environ.setdefault(key, value)


load_dotenv(Path(__file__).resolve().parent / ".env")

API_BASE = os.environ.get("BLOOM_API_BASE") or "http://localhost:8080/v1"
# Optional, and only to label the report before the first reply has told us.
# The bot cannot read its own identity out of a token, so this is a convenience
# rather than a requirement: the value is learned from the first send's response
# and reported from then on.
BOT_USER_ID = os.environ.get("BOT_USER_ID", "")

# The server rejects text over 4096 characters, so a long argument in the command
# cannot be echoed back whole without the report itself being refused.
MAX_ECHO = 512

# Fields the report renders explicitly. Anything else in the update is appended
# verbatim, so a field added to the server later shows up here without a change
# to this script.
KNOWN_FIELDS = {
    "update_id",
    "kind",
    "conversation_id",
    "message_id",
    "seq",
    "user_id",
    "username",
    "text",
    "callback_data",
    "sent_at",
}


def auth_headers() -> Dict[str, str]:
    token = os.environ.get("BOT_TOKEN", "")
    if not token:
        raise RuntimeError("BOT_TOKEN is not set (put it in test/.env or the environment)")
    return {"Authorization": f"Bearer {token}"}


def bot_send_message(conversation_id: str, text: str, client_message_id: str) -> Dict[str, Any]:
    r = requests.post(
        f"{API_BASE}/bots/me/messages",
        headers=auth_headers(),
        json={
            "conversation_id": conversation_id,
            "content": {"text": {"text": text}},
            "client_message_id": client_message_id,
        },
        timeout=10,
    )
    if r.status_code >= 400:
        raise RuntimeError(f"send failed {r.status_code}: {r.text}")
    return r.json()


def bot_send_keyboard(
    conversation_id: str,
    text: str,
    rows: List[List[Dict[str, str]]],
    client_message_id: str,
) -> Dict[str, Any]:
    """Send the inline-keyboard arm: a text bubble with a button grid under it.

    The content is one arm carrying both halves, so the label the bot wrote and
    the buttons the user sees are a single message rather than two the bot had
    to keep in order. The nested `inline_keyboard` key appearing twice is the
    shape: once as the MessageContent oneof arm, once as the field inside
    InlineKeyboardContent that holds the rows.

    The server is what enforces the bounds, not this script -- a bot is an
    untrusted client like any other -- so anything here that looks generous is
    checked again server-side and a violation comes back as a 400.
    """
    r = requests.post(
        f"{API_BASE}/bots/me/messages",
        headers=auth_headers(),
        json={
            "conversation_id": conversation_id,
            "content": {
                "inline_keyboard": {
                    "text": {"text": text},
                    "inline_keyboard": [{"buttons": row} for row in rows],
                }
            },
            "client_message_id": client_message_id,
        },
        timeout=10,
    )
    if r.status_code >= 400:
        raise RuntimeError(f"keyboard send failed {r.status_code}: {r.text}")
    return r.json()


def bot_edit_keyboard(
    conversation_id: str,
    message_id: str,
    text: str,
    rows: List[List[Dict[str, str]]],
) -> Dict[str, Any]:
    """Rewrite a message this bot already sent.

    PATCH rather than POST, and the target is in the path rather than in the
    body: an edit names the message it replaces. There is no client_message_id,
    because that key exists to make a *retried send* idempotent and an edit is
    already idempotent -- it names one message and sets its content to exactly
    what was asked for. Replaying it is free.

    The server scopes this to messages the bot itself sent, so this cannot be
    used to rewrite anyone else's words even if the caller asks it to.
    """
    r = requests.patch(
        f"{API_BASE}/bots/me/messages/{message_id}",
        headers=auth_headers(),
        json={
            "conversation_id": conversation_id,
            "content": {
                "inline_keyboard": {
                    "text": {"text": text},
                    "inline_keyboard": [{"buttons": row} for row in rows],
                }
            },
        },
        timeout=10,
    )
    if r.status_code >= 400:
        raise RuntimeError(f"keyboard edit failed {r.status_code}: {r.text}")
    return r.json()


def bot_get_updates(timeout: int = 25) -> List[Dict[str, Any]]:
    r = requests.get(
        f"{API_BASE}/bots/me/updates",
        headers=auth_headers(),
        params={"timeout": timeout},
        timeout=timeout + 5,
    )
    if r.status_code >= 400:
        raise RuntimeError(f"updates failed {r.status_code}: {r.text}")
    return r.json().get("updates", [])


def reply_key(u: Dict[str, Any]) -> str:
    """The client_message_id for the answer to one *command*.

    client_message_id is parsed as a UUID and is the idempotency key
    (sender_id, client_message_id), so it has to be stable across a redelivery of
    the same event or the bot answers one command twice. uuid5 derives it from
    the update id, which is itself stable.

    Every reply is one message, so there is exactly one key per update here. An
    earlier version sent two -- a report and then a keyboard -- which needed a
    purpose to keep them apart; that shape is gone, because it put a dedupe
    between the keyboard and appearing at all, and the failure was silent.

    This is not used for callbacks, which are edits rather than sends and so need
    no key at all. That removed a real hazard rather than tidying one away: a
    callback's update_id is "cb:<message_id>:<actor_id>" and names the button
    nowhere, so two *different* buttons on one message tapped by one user arrive
    as two updates sharing an id. Any key derived from the id alone collided, and
    the server deduped the second reply away -- the bot looked like it ignored a
    button. An edit has no dedupe key to collide, so the ambiguity simply does not
    reach it.
    """
    seed = f"devbot:{u.get('update_id') or u.get('message_id') or uuid.uuid4().hex}"
    return str(uuid.uuid5(uuid.NAMESPACE_OID, seed))


def clock(unix: Any) -> str:
    try:
        when = datetime.datetime.fromtimestamp(int(unix), datetime.timezone.utc)
    except (TypeError, ValueError, OSError):
        return "(unparseable)"
    return when.strftime("%Y-%m-%d %H:%M:%S UTC")


def bot_whoami() -> str:
    """The bot's own user id, read from the token.

    A token is opaque, so this is the only way to learn it before sending
    anything. Without the route the id would have to come back with the first
    reply, which is no use to a startup log line or a health check.
    """
    r = requests.get(f"{API_BASE}/bots/me", headers=auth_headers(), timeout=10)
    if r.status_code >= 400:
        raise RuntimeError(f"GET /bots/me failed {r.status_code}: {r.text}")
    return r.json().get("user_id", "")


def describe(u: Dict[str, Any], my_user_id: str = "") -> str:
    text = u.get("text") or ""
    shown = text if len(text) <= MAX_ECHO else text[:MAX_ECHO] + f"... (+{len(text) - MAX_ECHO} chars)"
    who = u.get("username") or "(no username)"
    lines = [
        "DevBot",
        "",
        f"conversation_id : {u.get('conversation_id') or '(none)'}",
        f"message_id      : {u.get('message_id') or '(none)'}",
        f"update_id       : {u.get('update_id') or '(none)'}",
        f"kind            : {u.get('kind') or '(none)'}",
        f"seq             : {u.get('seq')}",
        f"user_id         : {u.get('user_id') or '(none)'}",
        f"username        : {who}",
        f"sent_at         : {u.get('sent_at')} ({clock(u.get('sent_at'))})",
        f"text            : {shown}",
    ]
    if u.get("callback_data"):
        lines.append(f"callback_data   : {u['callback_data']}")
    if my_user_id:
        # Filled in from the first reply onwards, and from the very first report
        # if BOT_USER_ID is set in the environment. A token is opaque, so this is
        # the only way a token-only bot can name itself.
        lines.append(f"my user_id      : {my_user_id}")

    extra = {k: v for k, v in u.items() if k not in KNOWN_FIELDS}
    if extra:
        lines.append("")
        lines.append("fields this script does not know about:")
        lines.extend(f"  {k} = {v!r}" for k, v in sorted(extra.items()))
    return "\n".join(lines)


BUTTON_ROWS: List[List[Dict[str, str]]] = [
    [
        {"text": "Ping", "callback_data": "devbot:ping"},
        {"text": "Pong", "callback_data": "devbot:pong"},
    ],
    [
        {"text": "Count", "callback_data": "devbot:count"},
        {"text": "Limits", "callback_data": "devbot:limits"},
    ],
]

# Counted per process, and labelled as such when it is reported: a dev pointing
# this at a bug wants to know how many taps the server has handed over, and a
# number that silently resets on restart answers a different question.
BUTTON_TAPS = 0

# Short, because it rides under *every* reply. The long explanation of how the
# tap path works belongs in BOTS_README.md, not in a footer a dev reads a hundred
# times while chasing something else.
BUTTON_FOOTER = "\n".join(
    [
        "Buttons above: a tap is an authenticated POST to",
        "/v1/chats/{id}/messages/{messageId}/callback, and the server resolves",
        "which bot owns the button from the message. Tapping rewrites this very",
        "message rather than adding one. Sent as kind=text, so a client predating",
        "the arm still renders these words.",
    ]
)


def send_reply(cid: str, text: str, u: Dict[str, Any]) -> Dict[str, Any]:
    """Send one message: the words, with the button grid underneath.

    Every command reply carries the keyboard rather than a special command
    producing one. The arm holds text and rows in a single message, so this is
    one send and one client_message_id -- which is the property that keeps a reply
    from being deduped into an earlier one -- and a tap on any reply leads to that
    same message being edited, so the path can be walked without retyping anything.

    The report is the message rather than something sent next to it, for the same
    reason: two sends for one update means two keys for one event, and the second
    one silently returns the first.
    """
    sent = bot_send_keyboard(
        cid,
        f"{text}\n\n{BUTTON_FOOTER}",
        BUTTON_ROWS,
        reply_key(u),
    )
    print(
        f"replied to {cid[:8]} update={u.get('update_id')} as message "
        f"{sent.get('id')} (seq {sent.get('seq')}) with {len(BUTTON_ROWS)} button rows",
        file=sys.stderr,
    )
    return sent


def answer_callback(u: Dict[str, Any]) -> None:
    """Answer a button tap by rewriting the message the buttons are on.

    The tap arrives on the same long-poll as a command, with kind="callback" and
    the payload in callback_data. Note that `text` here is the *tapper's*
    username, not the button label -- the server sets both from the actor, so a
    bot cannot learn what the button said, only what it sent.

    This edits rather than replies, which is the reason the update carries a
    message_id: the buttons are attached to one message, and the answer belongs
    on that message. Appending instead would push each answer further down the
    chat, so the third tap would be answering a question the reader cannot see
    any more, and the thread would read as a bot talking to itself.

    Keeping the grid on the edited message is what lets the walk continue: a tap
    on any answer is another callback on the same message_id, so the next tap
    rewrites the same bubble rather than starting a new one.
    """
    global BUTTON_TAPS
    cid = u.get("conversation_id")
    if not cid:
        print("callback without a conversation_id, nothing to answer in", file=sys.stderr)
        return
    # The message carrying the buttons, which is also the message to rewrite.
    # Without it there is nothing to edit and nothing safe to guess.
    target = u.get("message_id")
    if not target:
        print("callback without a message_id, nothing to edit", file=sys.stderr)
        return

    BUTTON_TAPS += 1
    data = u.get("callback_data") or "(empty)"
    who = u.get("username") or u.get("user_id") or "(unknown)"

    if data == "devbot:count":
        body = "\n".join(
            [
                f"tap #{BUTTON_TAPS}, callback_data {data!r}",
                "",
                "Counted per process, so a restart resets it. That is deliberate:",
                "this answers how many taps *this* long-lived process has seen,",
                "not how many the server has ever dispatched.",
            ]
        )
    elif data == "devbot:limits":
        body = "\n".join(
            [
                f"tap #{BUTTON_TAPS}: the bounds, as the server enforces them",
                "",
                "  rows              1-10",
                "  buttons per row   max 4",
                "  label             max 64 runes, trimmed",
                "  callback_data     required, max 64 bytes",
                "",
                "Enforced in messages/service.go, not in this script: the client",
                "posting the keyboard is a bot, and 'my bot is well behaved' is not",
                "a check. An empty label or payload is a 400 rather than a",
                "silently dead button.",
            ]
        )
    else:
        body = "\n".join(
            [
                f"{data}",
                "",
                f"tap #{BUTTON_TAPS} from {who}",
                "",
                "The payload came back exactly as sent. Note what did not: the",
                "button's label. `text` in this update is your username, because",
                "HandleCallback fills both from the actor.",
            ]
        )

    edited = bot_edit_keyboard(cid, target, f"{body}\n\n{BUTTON_FOOTER}", BUTTON_ROWS)
    print(
        f"edited message {target[:8]} in {cid[:8]} update={u.get('update_id')} "
        f"(seq {edited.get('seq')}) in place, no new message",
        file=sys.stderr,
    )


def report(u: Dict[str, Any]) -> None:
    """Answer one update in the chat it came from."""
    global BOT_USER_ID
    cid = u.get("conversation_id")
    if not cid:
        # Nothing to answer in: the report needs a conversation to be posted to.
        # Dropping it is right — there is no chat to post it to, and guessing one
        # would post a stranger's plumbing into someone else's chat.
        print("update without a conversation_id, nothing to answer in", file=sys.stderr)
        return

    kind = u.get("kind")
    if kind == "callback":
        answer_callback(u)
        return

    # Every reply carries the buttons, so there is no command to type and no
    # branch here to fall through: a report and a keyboard are the same message.
    sent = send_reply(cid, describe(u, BOT_USER_ID), u)

    # The response is the created message, so its sender is this bot.
    learned = sent.get("sender_id") or ""
    if learned and learned != BOT_USER_ID:
        BOT_USER_ID = learned
        print(f"my user_id is {BOT_USER_ID}", file=sys.stderr)


def main() -> None:
    global BOT_USER_ID
    if not os.environ.get("BOT_TOKEN"):
        print("BOT_TOKEN is not set. Add it to test/.env, or export it.", file=sys.stderr)
        sys.exit(1)

    # Ask the server who we are before the first long poll, so the very first
    # report already carries our own id.
    try:
        learned = bot_whoami()
        if learned:
            BOT_USER_ID = learned
    except Exception as e:
        # Not fatal. The id is a convenience in the report, and every reply's
        # response carries it anyway, so a server without the route still works.
        print(f"could not read my own identity ({e}); continuing without it", file=sys.stderr)

    me = f" as {BOT_USER_ID}" if BOT_USER_ID else ""
    print(f"DevBot{me} listening on {API_BASE}/bots/me/updates", file=sys.stderr)
    print("every reply carries buttons; tap one to walk the callback path", file=sys.stderr)

    last_print = time.time()
    while True:
        try:
            updates = bot_get_updates(timeout=25)
            if not updates:
                if time.time() - last_print > 60:
                    print("long-poll expired, no updates", file=sys.stderr)
                    last_print = time.time()
                continue
            for u in updates:
                print(f"raw update: {u}", file=sys.stderr)
                try:
                    report(u)
                except Exception as e:  # one bad update must not end the loop
                    print(f"report error: {e}", file=sys.stderr)
        except requests.RequestException as e:
            print(f"request error: {e}", file=sys.stderr)
            time.sleep(2)
        except Exception as e:
            print(f"loop error: {e}", file=sys.stderr)
            time.sleep(2)


if __name__ == "__main__":
    main()
