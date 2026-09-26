import { useMemo } from "react"
import type { CSSProperties } from "react"
import type { FallingEffect } from "../stores"

/** Particles per layer. Enough to read as weather without flooding the DOM. */
const PARTICLE_COUNT = 40

/**
 * Deterministic pseudo-random in [0, 1). Every particle is derived from its
 * index, so the layout is stable across re-renders and identical on every
 * mount — no flicker, and nothing for a test to flake on.
 */
function rand(seed: number): number {
  const x = Math.sin(seed * 12.9898 + 78.233) * 43758.5453
  return x - Math.floor(x)
}

/**
 * FallingEffect renders the animated snow / sakura overlay drawn on top of the
 * chat wallpaper. Purely decorative: the layer is aria-hidden, ignores pointer
 * events, and stops animating under prefers-reduced-motion (see style.css).
 */
export function FallingEffect({ kind }: { kind: FallingEffect }) {
  const particles = useMemo(
    () =>
      Array.from({ length: PARTICLE_COUNT }, (_, i) => {
        // Snow drifts slowly; petals are lighter and vary more.
        const duration = kind === "sakura" ? 14 + rand(i) * 12 : 18 + rand(i + 100) * 16
        return {
          // Negative delays start particles mid-flight instead of all at once.
          delay: -rand(i + 200) * duration,
          dur: `${duration.toFixed(2)}s`,
          x: `${(rand(i + 300) * 100).toFixed(2)}vw`,
          size: `${(kind === "sakura" ? 6 + rand(i + 400) * 8 : 3 + rand(i + 400) * 5).toFixed(2)}px`,
          sway: `${(10 + rand(i + 500) * 26).toFixed(2)}px`,
        }
      }),
    [kind],
  )

  return (
    <div className="fx-layer" aria-hidden="true">
      {particles.map((p, i) => (
        <span
          key={i}
          className={kind === "sakura" ? "fx-particle fx-sway fx-petal" : "fx-particle fx-flake"}
          style={
            {
              "--x": p.x,
              "--delay": p.delay,
              "--dur": p.dur,
              "--size": p.size,
              "--sway": p.sway,
            } as CSSProperties
          }
        />
      ))}
    </div>
  )
}
