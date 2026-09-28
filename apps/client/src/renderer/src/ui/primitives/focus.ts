/**
 * Focus management shared by Dialog and Menu.
 *
 * Every modal in the app used to close on a scrim mousedown and nothing else:
 * no Escape, no focus trap, and no attempt to put focus back where it came
 * from. A keyboard user who opened a dialog with Enter landed in the page
 * behind it and tabbed through the entire chat list to escape. These two
 * helpers are what the Dialog primitive uses to fix that, and they are exported
 * because Menu needs the same behaviour in a smaller box.
 */
import * as React from "react"

/**
 * Everything that can hold focus, in DOM order.
 *
 * `[tabindex]:not([tabindex="-1"])` covers the custom `role="button"` rows the
 * chat list uses; the record button is deliberately excluded by its own
 * `tabindex="-1"`, and it should stay that way.
 */
const FOCUSABLE = [
  "a[href]",
  "button:not([disabled])",
  "input:not([disabled]):not([type='hidden'])",
  "select:not([disabled])",
  "textarea:not([disabled])",
  "summary",
  "[role='button']:not([aria-disabled='true'])",
  "[tabindex]:not([tabindex='-1'])",
].join(",")

/**
 * Subset of the above that is actually reachable.
 *
 * The exclusion is by attribute, not by layout. An earlier version filtered on
 * `offsetParent !== null`, which reads as "is it visible" but is a layout
 * measurement: it returns null in jsdom, so every element was filtered out and
 * focus never moved at all. Attribute-based checks mean the same answer in the
 * browser and under test, and `aria-hidden` is the thing that actually makes an
 * element unreachable from a screen reader anyway.
 */
export function focusableWithin(root: HTMLElement | null): HTMLElement[] {
  if (!root) return []
  return Array.from(root.querySelectorAll<HTMLElement>(FOCUSABLE)).filter(
    (el) => !el.closest("[hidden]") && el.getAttribute("aria-hidden") !== "true",
  )
}

/**
 * Keeps Tab inside `root` until cleanup.
 *
 * `document.activeElement` is captured on mount so cleanup can restore it. That
 * restore is the half that is easy to forget: a dialog that steals focus and
 * never gives it back leaves the next Tab press starting from the top of the
 * document, which reads to a screen reader as the page having reloaded.
 */
export function useFocusTrap(root: React.RefObject<HTMLElement | null>, active: boolean) {
  const restoreTo = React.useRef<HTMLElement | null>(null)

  React.useEffect(() => {
    if (!active) return
    const node = root.current
    if (!node) return

    restoreTo.current = document.activeElement as HTMLElement | null

    // Prefer the first real control; fall back to the container itself so the
    // dialog at least holds focus rather than leaving it on the page behind.
    const first = focusableWithin(node)[0]
    ;(first ?? node).focus()

    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== "Tab") return
      const items = focusableWithin(node)
      // Nothing focusable inside: swallow the key so focus cannot escape.
      if (items.length === 0) {
        e.preventDefault()
        return
      }
      const firstItem = items[0]
      const lastItem = items[items.length - 1]
      if (!firstItem || !lastItem) return

      const activeEl = document.activeElement
      if (e.shiftKey && (activeEl === firstItem || activeEl === node)) {
        e.preventDefault()
        lastItem.focus()
      } else if (!e.shiftKey && activeEl === lastItem) {
        e.preventDefault()
        firstItem.focus()
      }
    }

    node.addEventListener("keydown", onKeyDown)
    return () => {
      node.removeEventListener("keydown", onKeyDown)
      restoreTo.current?.focus()
    }
  }, [active, root])
}

/** Closes on Escape, scoped to `active` so stacked overlays behave. */
export function useEscape(active: boolean, onEscape: () => void) {
  React.useEffect(() => {
    if (!active) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.stopPropagation()
        onEscape()
      }
    }
    window.addEventListener("keydown", onKeyDown)
    return () => window.removeEventListener("keydown", onKeyDown)
  }, [active, onEscape])
}

/** Closes on a pointer press outside `root`. */
export function useDismissOnOutside(
  root: React.RefObject<HTMLElement | null>,
  active: boolean,
  onDismiss: () => void,
) {
  React.useEffect(() => {
    if (!active) return
    const onMouseDown = (e: MouseEvent) => {
      const node = root.current
      if (node && e.target instanceof Node && !node.contains(e.target)) onDismiss()
    }
    // `mousedown` rather than `click` so the press that opens a menu cannot also
    // close it in the same gesture.
    document.addEventListener("mousedown", onMouseDown)
    return () => document.removeEventListener("mousedown", onMouseDown)
  }, [root, active, onDismiss])
}
