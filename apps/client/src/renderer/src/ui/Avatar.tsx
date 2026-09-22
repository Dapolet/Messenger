import { initials } from "./helpers"

const PALETTE = [
  "bg-amber-600",
  "bg-teal-600",
  "bg-indigo-600",
  "bg-rose-600",
  "bg-emerald-600",
  "bg-sky-600",
  "bg-fuchsia-600",
  "bg-orange-600",
]

function hue(name: string): string {
  let h = 0
  for (const ch of name) h = (h * 31 + ch.charCodeAt(0)) >>> 0
  return PALETTE[h % PALETTE.length] ?? "bg-amber-600"
}

export function Avatar({
  name,
  online,
  size = "md",
  src,
}: {
  name: string
  online?: boolean
  size?: "sm" | "md" | "lg"
  src?: string
}) {
  const sizeCls =
    size === "sm"
      ? "w-8 h-8 text-xs"
      : size === "lg"
        ? "w-16 h-16 text-xl"
        : "w-11 h-11 text-sm"
  return (
    <div className="relative shrink-0">
      {src ? (
        <div className={`${sizeCls} overflow-hidden rounded-full`}>
          <img src={src} alt={name} className="h-full w-full object-cover" />
        </div>
      ) : (
        <div
          className={`flex ${sizeCls} items-center justify-center rounded-full font-semibold text-white select-none ${hue(name)}`}
        >
          {initials(name)}
        </div>
      )}
      {online !== undefined && (
        <span
          className={`absolute bottom-0 right-0 block h-3 w-3 rounded-full ring-2 ring-bg ${
            online ? "bg-emerald-500" : "bg-muted"
          }`}
          aria-label={online ? "online" : "offline"}
        />
      )}
    </div>
  )
}