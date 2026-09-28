/**
 * Switch, an on/off toggle.
 *
 * Three hand-rolled `role="switch"` rows existed (push, launch-at-login,
 * discussions) and every one of them was unnamed: the button read "switch" to a
 * screen reader with no indication of what it controlled, because the visible
 * caption sat outside the button and was never associated with it.
 *
 * This primitive makes the switch's own accessible name a required prop -- the
 * same rule IconButton applies to its label -- and gives the three copies one
 * shared chrome to stay in sync.
 */
import * as React from "react"

export function Switch({
  checked,
  onChecked,
  ariaLabel,
  disabled = false,
  className = "",
}: {
  checked: boolean
  onChecked: () => void
  /** Names the switch, e.g. "Enable push notifications". */
  ariaLabel: string
  disabled?: boolean
  className?: string
}) {
  return (
    <button
      type="button"
      role="switch"
      aria-checked={checked}
      aria-label={ariaLabel}
      disabled={disabled}
      onClick={onChecked}
      className={`relative h-6 w-11 shrink-0 rounded-full transition-colors duration-(--duration-fast) disabled:opacity-50 ${
        checked ? "bg-accent" : "bg-elevated"
      } ${className}`}
    >
      <span
        className={`absolute top-0.5 h-5 w-5 rounded-full bg-text shadow-sm transition-transform duration-(--duration-fast) ${
          checked ? "translate-x-[22px]" : "translate-x-0"
        }`}
      />
    </button>
  )
}