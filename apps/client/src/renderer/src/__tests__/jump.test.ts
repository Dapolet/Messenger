import { describe, expect, it } from "vitest"
import { jump, jumpStore } from "../stores"

/**
 * The one-shot jump used by search results in both the global palette and the
 * in-chat panel. The two properties that matter are that a request survives
 * being made before its conversation mounts, and that it is consumed exactly
 * once so a re-render cannot yank the view a second time.
 */
describe("jump store", () => {
  it("starts with no pending request", () => {
    expect(jumpStore.get()).toEqual({ chatId: "", seq: 0n, token: 0 })
  })

  it("records the target chat and seq for a conversation opened afterwards", () => {
    jump.request("chat-a", 42n)

    expect(jumpStore.get()).toMatchObject({ chatId: "chat-a", seq: 42n })
    expect(jumpStore.get().token).toBeGreaterThan(0)
  })

  it("bumps the token on every request so repeat clicks still act", () => {
    jump.request("chat-a", 1n)
    const first = jumpStore.get().token
    jump.request("chat-a", 1n)

    // Same chat, same seq, but a second deliberate click must scroll again.
    expect(jumpStore.get().token).toBeGreaterThan(first)
  })

  it("clears the request so it is not replayed on the next render", () => {
    jump.request("chat-a", 42n)
    jump.clear()

    expect(jumpStore.get().token).toBe(0)
  })

  it("does not reset the token when nothing is pending", () => {
    const before = jumpStore.get().token
    jump.clear()
    jump.clear()

    // Clearing a no-op must not change the token, or a stale render could look
    // like a fresh request to a conversation that is already mounted.
    expect(jumpStore.get().token).toBe(before)
  })

  it("replaces a pending request for a different chat", () => {
    jump.request("chat-a", 42n)
    jump.request("chat-b", 7n)

    // The user clicked a second hit before the first conversation opened; only
    // the newest intent should survive.
    expect(jumpStore.get()).toMatchObject({ chatId: "chat-b", seq: 7n })
  })
})
