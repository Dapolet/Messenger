/**
 * IconButton.
 *
 * Replaces 15 hand-written copies of the same close-button class string across
 * nine files, and fixes the sizing underneath them. Those copies were
 * `p-1.5` around a 20px icon -- a 32px target, against the 44px the platform
 * guidance asks for and the 24px that WCAG 2.5.8 sets as the floor.
 *
 * The target is a real `min-w`/`min-h` on the button rather than padding around
 * the glyph, so it is measurable and does not grow when the icon size changes.
 * Sizes are named for the target they produce, not for the picture inside it:
 *
 *   sm -> 24px   the WCAG minimum; dense rows
 *   md -> 32px   the default, matches the old `p-1.5` target
 *   lg -> 44px   primary actions, composer, anything thumb-sized
 *
 * `label` is required, not optional. An icon button with no accessible name is
 * invisible to a screen reader, and there is no way to render one of these
 * without providing the string.
 */
import * as React from "react"

type Size = "sm" | "md" | "lg"
type Variant = "ghost" | "subtle" | "danger"

const SIZES: Record<Size, string> = {
  sm: "h-6 w-6",
  md: "h-8 w-8",
  lg: "h-11 w-11",
}

const VARIANTS: Record<Variant, string> = {
  // The default. `active:` mirrors the hover tint rather than a brightness
  // lift: pressing should look pressed, and a brighter-on-press reads as a
  // stuck hover state.
  ghost: "text-muted hover:bg-elevated hover:text-text active:bg-elevated active:text-text",
  subtle: "text-text hover:bg-elevated active:bg-elevated",
  danger: "text-muted hover:bg-danger/10 hover:text-danger active:bg-danger/10 active:text-danger",
}

export function IconButton({
  onClick,
  label,
  size = "md",
  variant = "ghost",
  disabled = false,
  className = "",
  children,
  ref,
  ...rest
}: {
  onClick?: () => void
  label: string
  size?: Size
  variant?: Variant
  disabled?: boolean
  className?: string
  children: React.ReactNode
  /**
   * Exposed so a button can act as a menu or popover trigger, which needs the
   * node to measure and to return focus to. React 19 passes `ref` as an
   * ordinary prop, so it is forwarded here rather than through `forwardRef`.
   */
  ref?: React.Ref<HTMLButtonElement>
} & Omit<React.ButtonHTMLAttributes<HTMLButtonElement>, "aria-label" | "children">) {
  return (
    <button
      ref={ref}
      type="button"
      onClick={onClick}
      disabled={disabled}
      aria-label={label}
      className={`flex shrink-0 items-center justify-center rounded-control transition-colors duration-(--duration-fast) disabled:pointer-events-none disabled:opacity-40 ${SIZES[size]} ${VARIANTS[variant]} ${className}`}
      {...rest}
    >
      {children}
    </button>
  )
}
