/**
 * Draft persistence: debounced while typing, immediate on send, ordered on the
 * wire.
 *
 * This exists as its own module because the rules that keep a draft from
 * outliving the message that replaced it are easy to state and easy to break,
 * and neither is visible in a component. The bug it was written for: a debounce
 * timer armed by the last keystroke fired *after* the send that cleared the
 * draft, so it wrote the pre-send text back and the draft reappeared in a chat
 * the message had just been sent to. Whether that happened depended on the send
 * landing inside the debounce window, which is why it read as intermittent.
 */

/** Writes one draft. Returning a promise is what puts writes in order. */
export type DraftSave = (chatId: string, draft: string) => Promise<unknown> | void

export interface DraftWriter {
  /** Record a keystroke. The write lands after the debounce. */
  schedule(chatId: string, draft: string): void
  /**
   * Write now, discarding anything pending. This is the send path: the clear has
   * to beat the timer, not race it.
   */
  flush(chatId: string, draft: string): void
  /** Drop a pending write without writing it. */
  cancel(): void
  /** Whether a debounced write is waiting to fire. */
  pending(): boolean
}

export function createDraftWriter(save: DraftSave, debounceMs = 600): DraftWriter {
  let timer: ReturnType<typeof setTimeout> | undefined
  // Writes are chained rather than fired loose. Two saves can be in flight at
  // once — the last keystroke's write, and the send's clear — and a server that
  // applies them in arrival order will keep whichever lands last, which is not
  // necessarily the one made last. Chaining makes "the newest edit wins" true on
  // the server as well as in the composer.
  let queue: Promise<unknown> = Promise.resolve()

  const write = (chatId: string, draft: string): void => {
    queue = queue.then(() => save(chatId, draft)).catch(() => {})
  }

  const clearTimer = (): void => {
    if (timer !== undefined) {
      clearTimeout(timer)
      timer = undefined
    }
  }

  return {
    schedule(chatId, draft) {
      clearTimer()
      timer = setTimeout(() => {
        timer = undefined
        write(chatId, draft)
      }, debounceMs)
    },
    flush(chatId, draft) {
      clearTimer()
      write(chatId, draft)
    },
    cancel() {
      clearTimer()
    },
    pending() {
      return timer !== undefined
    },
  }
}
