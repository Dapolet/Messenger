// @vitest-environment jsdom
/**
 * The inline keyboard's rendering and tap contract, exercised through `Bubble`
 * rather than the keyboard component directly.
 *
 * Going through the shell is the point: the bug this guards against is an arm
 * that decodes fine but is never dispatched to, which a test of the keyboard
 * alone would pass straight through. Rendering the real bubble also pins the
 * thing that is easy to get wrong -- that the bot's text and its buttons render
 * together, since a keyboard is a text message with buttons attached and a
 * branch that returned the grid alone would look like a rendering success.
 */
import * as React from "react"
import { afterEach, describe, expect, it, vi } from "vitest"
import { create } from "@bufbuild/protobuf"
import {
  InlineKeyboardContentSchema,
  KeyboardButtonSchema,
  KeyboardRowSchema,
  MessageSchema,
  UserSchema,
  type Message as MessageShape,
} from "@bloom/shared"
import { cleanup, render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import type { ViewMessage } from "../../stores"
import { Bubble } from "./Bubbles"

afterEach(cleanup)

const ME = create(UserSchema, { id: "u1", username: "ada", displayName: "Ada", isSelf: true })

function keyboardMsg(
  text: string,
  rows: { text: string; callbackData: string }[][],
  senderId = "bot-1",
): MessageShape {
  return create(MessageSchema, {
    id: "m1",
    conversationId: "chat-a",
    senderId,
    clientMessageId: "c1",
    seq: 4n,
    kind: 1,
    content: {
      type: {
        case: "inlineKeyboard",
        value: create(InlineKeyboardContentSchema, {
          text: { text },
          inlineKeyboard: rows.map((buttons) =>
            create(KeyboardRowSchema, {
              buttons: buttons.map((b) => create(KeyboardButtonSchema, b)),
            }),
          ),
        }),
      },
    },
    createdAt: BigInt(Date.UTC(2026, 0, 1)),
  })
}

/** Bubble takes the full handler set; only the keyboard one is under test. */
function renderBubble(msg: MessageShape, press: (data: string) => Promise<void>) {
  const view: ViewMessage = { msg, order: 1 }
  return render(
    <Bubble
      view={view}
      user={ME}
      chatId="chat-a"
      peerName="My Bot"
      items={[view]}
      itemEls={{ current: new Map() }}
      highlighted={false}
      groupStart
      showPeerAvatar={false}
      onRetry={() => {}}
      onReply={() => {}}
      onEdit={() => {}}
      onDelete={() => {}}
      onCopy={() => {}}
      onJumpTo={() => {}}
      onReact={() => {}}
      onForward={() => {}}
      onTogglePin={() => {}}
      onOpenPhoto={() => {}}
      onOpenProfile={() => {}}
      onVotePoll={() => {}}
      onClosePoll={() => {}}
      onPressButton={async (_view, data) => press(data)}
    />,
  )
}

describe("inline keyboards in the bubble", () => {
  it("renders the bot's text and its buttons together", async () => {
    renderBubble(
      keyboardMsg("Pick a lane", [
        [{ text: "Left", callbackData: "go:left" }],
        [{ text: "Right", callbackData: "go:right" }],
      ]),
      async () => {},
    )

    expect((await screen.findByText("Pick a lane")).textContent).toBe("Pick a lane")
    expect((await screen.findByRole("button", { name: "Left" })).textContent).toBe("Left")
    expect((await screen.findByRole("button", { name: "Right" })).textContent).toBe("Right")
  })

  it("sends the tapped button's callback data and nothing else", async () => {
    // The payload must be the button's own data, not a row or index: the bot
    // parses this string and nothing in Bloom interprets it.
    const seen: string[] = []
    renderBubble(
      keyboardMsg("Choose", [
        [
          { text: "Yes", callbackData: "vote:yes" },
          { text: "No", callbackData: "vote:no" },
        ],
      ]),
      async (data) => {
        seen.push(data)
      },
    )

    await userEvent.click(await screen.findByRole("button", { name: "No" }))

    await waitFor(() => expect(seen).toEqual(["vote:no"]))
  })

  it("shows the failure on the button and re-enables it, since a tap is not idempotent", async () => {
    // Re-enabling matters: a server that refuses a tap (the user left the chat,
    // the message was deleted) is not a reason to leave the keyboard dead for
    // the rest of the session.
    let attempts = 0
    renderBubble(
      keyboardMsg("Choose", [[{ text: "Yes", callbackData: "vote:yes" }]]),
      async () => {
        attempts += 1
        if (attempts === 1) throw new Error("boom")
      },
    )

    const button = await screen.findByRole("button", { name: "Yes" })
    await userEvent.click(button)

    // The raw failure is not shown: wire errors are protocol, not prose. One
    // honest line is what the user gets.
    expect((await screen.findByRole("alert")).textContent).toBeTruthy()
    expect(screen.queryByText("boom")).toBeNull()
    await waitFor(() => expect((button as HTMLButtonElement).disabled).toBe(false))

    await userEvent.click(button)
    await waitFor(() => expect(attempts).toBe(2))
  })

  it("renders the text alone when a bot sends a keyboard with no rows", async () => {
    // Legal server-side. A blank gap in the bubble would be the alternative.
    renderBubble(keyboardMsg("No buttons after all", []), async () => {})

    expect((await screen.findByText("No buttons after all")).textContent).toBe("No buttons after all")
  })

  it("offers no buttons on a deleted message", async () => {
    // A deleted message keeps its content for the tombstone, so the keyboard
    // would still decode. Rendering live buttons on it would let a user tap a
    // bot through a message that no longer exists.
    const msg = keyboardMsg("Gone", [[{ text: "Yes", callbackData: "vote:yes" }]])
    msg.deletedAt = BigInt(Date.UTC(2026, 0, 2))
    renderBubble(msg, async () => {})

    await waitFor(() => expect(screen.queryByRole("button", { name: "Yes" })).toBeNull())
  })

  it("does not double-fire when one button is tapped twice quickly", async () => {
    // Two taps would deliver the callback twice, and for a bot that increments a
    // counter that is a real effect. The tap is held on the whole keyboard rather
    // than on one button, so a tap on a *different* button mid-flight is refused
    // too -- two concurrent callbacks would be the same double-count with more
    // steps.
    let calls = 0
    let release: (() => void) | undefined
    renderBubble(
      keyboardMsg("Choose", [
        [
          { text: "Yes", callbackData: "vote:yes" },
          { text: "No", callbackData: "vote:no" },
        ],
      ]),
      async (data) => {
        calls += 1
        if (data !== "vote:no") {
          await new Promise<void>((r) => {
            release = r
          })
        }
      },
    )

    const yes = await screen.findByRole("button", { name: "Yes" })
    const no = screen.getByRole("button", { name: "No" })
    await userEvent.click(yes)
    await waitFor(() => expect(calls).toBe(1))

    // Both buttons are held while the first is in flight, and a second press on
    // the same one is refused rather than queued.
    await userEvent.click(yes)
    await userEvent.click(no)
    expect(calls).toBe(1)

    release?.()
    await waitFor(() => expect((yes as HTMLButtonElement).disabled).toBe(false))
    expect((no as HTMLButtonElement).disabled).toBe(false)
  })
})
