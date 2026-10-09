import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import { quickFilters, quickFiltersStore } from "../stores"
import { QUICK_FILTERS } from "../ui/helpers"

const KEY = "bloom.quickfilters"

/** Minimal localStorage stand-in; the node test env has none. */
function stubStorage(seed: Record<string, string> = {}): Map<string, string> {
  const store = new Map<string, string>(Object.entries(seed))
  vi.stubGlobal("localStorage", {
    getItem: (k: string) => store.get(k) ?? null,
    setItem: (k: string, v: string) => void store.set(k, v),
    removeItem: (k: string) => void store.delete(k),
    clear: () => store.clear(),
  })
  return store
}

function stored(store: Map<string, string>): any {
  const raw = store.get(KEY)
  return raw === undefined ? null : JSON.parse(raw)
}

describe("quick-filter chip visibility", () => {
  let store: Map<string, string>

  beforeEach(() => {
    store = stubStorage()
    quickFiltersStore.set({ hidden: [] })
  })

  afterEach(() => vi.unstubAllGlobals())

  it("starts with every chip visible", () => {
    expect(quickFiltersStore.get().hidden).toEqual([])
  })

  it("toggle hides and re-shows a chip and persists both ways", () => {
    quickFilters.toggle("private")
    expect(quickFiltersStore.get().hidden).toEqual(["private"])
    expect(stored(store).hidden).toEqual(["private"])

    quickFilters.toggle("private")
    expect(quickFiltersStore.get().hidden).toEqual([])
    expect(stored(store).hidden).toEqual([])
  })

  it("accumulates chips it does not know about", () => {
    for (const f of QUICK_FILTERS) quickFilters.toggle(f.key)
    expect(quickFiltersStore.get().hidden).toHaveLength(QUICK_FILTERS.length)
  })

  it("loads a persisted state and drops unknown entries", async () => {
    stubStorage({ [KEY]: JSON.stringify({ hidden: ["all", "nonsense"] }) })
    vi.resetModules()
    const mod = await import("../stores")
    expect(mod.quickFiltersStore.get().hidden).toEqual(["all"])
  })

  it("ignores a corrupt payload and stays fully visible", async () => {
    stubStorage({ [KEY]: "{not json" })
    vi.resetModules()
    const mod = await import("../stores")
    expect(mod.quickFiltersStore.get().hidden).toEqual([])
  })
})