import { describe, expect, it, vi } from "vitest"
import { createDraftWriter } from "../ui/draftWriter"

/**
 * Serialised writes reach the save on a microtask, so a test that asserts
 * straight after scheduling or flushing is asserting too early.
 */
async function tick(): Promise<void> {
  await Promise.resolve()
  await Promise.resolve()
}

/** A save whose completion the test controls, so ordering is observable. */
function deferredSave() {
  const calls: { chatId: string; draft: string; settle: () => void }[] = []
  const save = (chatId: string, draft: string) => {
    let settle!: () => void
    const p = new Promise<void>((res) => {
      settle = res
    })
    calls.push({ chatId, draft, settle })
    return p
  }
  return { save, calls }
}

describe("draft writer", () => {
  it("coalesces a burst of keystrokes into one write", async () => {
    vi.useFakeTimers()
    const save = vi.fn()
    const w = createDraftWriter(save, 600)

    w.schedule("c1", "h")
    w.schedule("c1", "he")
    w.schedule("c1", "hello")
    expect(save).not.toHaveBeenCalled()

    await vi.advanceTimersByTimeAsync(600)
    expect(save).toHaveBeenCalledTimes(1)
    expect(save).toHaveBeenCalledWith("c1", "hello")
    vi.useRealTimers()
  })

  // The regression: send inside the debounce window. The pending write holds the
  // pre-send text, so if flush does not drop it, it lands after the clear and
  // the draft comes back.
  it("drops the pending keystroke write when a send clears the draft", async () => {
    vi.useFakeTimers()
    const save = vi.fn()
    const w = createDraftWriter(save, 600)

    w.schedule("c1", "/ping")
    w.flush("c1", "") // the send
    expect(w.pending()).toBe(false)

    // Well past the debounce the abandoned write would have fired at.
    await vi.advanceTimersByTimeAsync(5000)
    expect(save).toHaveBeenCalledTimes(1)
    expect(save).toHaveBeenCalledWith("c1", "")
    vi.useRealTimers()
  })

  it("re-arms after a flush, so the next keystroke is saved normally", async () => {
    vi.useFakeTimers()
    const save = vi.fn()
    const w = createDraftWriter(save, 600)

    w.schedule("c1", "/ping")
    w.flush("c1", "")
    w.schedule("c1", "next")
    expect(w.pending()).toBe(true)

    await vi.advanceTimersByTimeAsync(600)
    expect(save).toHaveBeenLastCalledWith("c1", "next")
    vi.useRealTimers()
  })

  it("cancel drops the pending write without writing anything", async () => {
    vi.useFakeTimers()
    const save = vi.fn()
    const w = createDraftWriter(save, 600)

    w.schedule("c1", "unsent")
    w.cancel()
    expect(w.pending()).toBe(false)

    vi.advanceTimersByTime(5000)
    expect(save).not.toHaveBeenCalled()
    vi.useRealTimers()
  })

  // Two saves in flight at once, the older one slow. Last write made must be
  // last write applied, or the server keeps the stale text.
  it("applies writes in the order they were made, not the order they finish", async () => {
    const { save, calls } = deferredSave()
    const w = createDraftWriter(save, 0)

    w.flush("c1", "typed")
    w.flush("c1", "") // the send, issued second
    await tick()
    expect(calls).toHaveLength(1) // the second waits on the first

    // The length assertions are what make the indexing below safe, but the
    // checker cannot see through them.
    calls[0]!.settle()
    await tick()
    expect(calls).toHaveLength(2)
    expect(calls[1]!.draft).toBe("")

    calls[1]!.settle()
  })

  it("keeps writing after a rejected save, since drafts are best-effort", async () => {
    const failing = vi.fn(() => Promise.reject(new Error("offline")))
    const w = createDraftWriter(failing, 0)

    w.flush("c1", "one")
    await tick()
    w.flush("c1", "two")
    await tick()

    expect(failing).toHaveBeenCalledTimes(2)
    expect(failing).toHaveBeenLastCalledWith("c1", "two")
  })

  it("keeps each write aimed at the chat it was made for", async () => {
    const save = vi.fn()
    const w = createDraftWriter(save, 0)

    w.flush("c1", "in the first chat")
    w.flush("c2", "in the second")
    await tick()

    expect(save).toHaveBeenNthCalledWith(1, "c1", "in the first chat")
    expect(save).toHaveBeenNthCalledWith(2, "c2", "in the second")
  })
})
