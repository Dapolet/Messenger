/**
 * Button, for everything that carries a text label.
 *
 * Four variants and three sizes, so a button stops being an ad-hoc pile of
 * Tailwind classes that has to be re-derived at each call site. The app had
 * primary (`bg-accent ... hover:brightness-110`), secondary-by-default, and
 * danger shapes scattered across a dozen files with no shared definition.
 *
 * Note the `active:` on the primary variant. It dims to `brightness-95` rather
 * than repeating the hover value: a control that gets *brighter* under the
 * finger and then stays that way after release looks broken.
 */
import * as React from "react"

type Size = "sm" | "md" | "lg"
type Variant = "primary" | "secondary" | "ghost" | "danger" | "dangerSolid"

const SIZES: Record<Size, string> = {
  // 32px, 36px and 44px tall respectively.
  sm: "h-8 gap-1.5 rounded-control px-3 text-meta",
  md: "h-9 gap-2 rounded-control px-4 text-body",
  lg: "h-11 gap-2 rounded-control px-5 text-body",
}

const VARIANTS: Record<Variant, string> = {
  primary:
    "bg-accent font-semibold text-accent-ink hover:brightness-110 active:brightness-95",
  secondary:
    "border border-border-strong font-medium text-text hover:bg-elevated active:bg-elevated",
  ghost:
    "font-medium text-muted hover:bg-elevated hover:text-text active:bg-elevated active:text-text",
  danger:
    "font-medium text-danger hover:bg-danger/10 active:bg-danger/10",
  // A filled destructive call to action -- "delete", "leave", "revoke". The
  // ink is the themed `danger-ink` role, never a literal white: white passes on
  // the light fill but composites to ~2.9:1 against the bright pink of the
  // dark theme. That is exactly what the two `danger` fill+ink roles are for.
  dangerSolid:
    "bg-danger font-semibold text-danger-ink hover:brightness-110 active:brightness-95",
}

export function Button({
  onClick,
  variant = "secondary",
  size = "md",
  type = "button",
  disabled = false,
  className = "",
  children,
  ref,
  ...rest
}: {
  onClick?: () => void
  variant?: Variant
  size?: Size
  type?: "button" | "submit"
  disabled?: boolean
  className?: string
  children: React.ReactNode
  /** Forwarded so the node can be measured or focused by a parent. */
  ref?: React.Ref<HTMLButtonElement>
} & Omit<React.ButtonHTMLAttributes<HTMLButtonElement>, "children" | "type">) {
  return (
    <button
      ref={ref}
      type={type}
      onClick={onClick}
      disabled={disabled}
      className={`flex items-center justify-center whitespace-nowrap transition-colors duration-(--duration-fast) disabled:pointer-events-none disabled:opacity-40 ${SIZES[size]} ${VARIANTS[variant]} ${className}`}
      {...rest}
    >
      {children}
    </button>
  )
}
