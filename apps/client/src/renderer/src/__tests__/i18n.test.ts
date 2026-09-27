import { afterEach, describe, expect, it, vi } from "vitest"

import i18n, { LOCALES } from "../i18n"
import { resources } from "../i18n/resources"

function flatten(obj: unknown, prefix = ""): string[] {
  const out: string[] = []
  if (obj && typeof obj === "object") {
    for (const [k, v] of Object.entries(obj as Record<string, unknown>)) {
      const path = prefix ? `${prefix}.${k}` : k
      if (typeof v === "string") out.push(path)
      else out.push(...flatten(v, path))
    }
  }
  return out
}

const SUFFIX = /_(zero|one|two|few|many|other)$/

function split(keys: string[]): { plain: string[]; pluralBase: string[] } {
  const plain: string[] = []
  const pluralBase = new Set<string>()
  for (const k of keys) {
    const m = k.match(SUFFIX)
    if (m) pluralBase.add(k.slice(0, -m[0].length))
    else plain.push(k)
  }
  return { plain: plain.sort(), pluralBase: [...pluralBase].sort() }
}

function localeKeys(code: string): { plain: string[]; pluralBase: string[] } {
  return split(flatten(resources[code as keyof typeof resources]))
}

describe("i18n resources", () => {
  it("every locale offers the same plain (non-plural) keys as English", () => {
    const en = localeKeys("en")
    expect(en.plain.length).toBeGreaterThan(0)
    for (const { code } of LOCALES) {
      const loc = localeKeys(code)
      const missing = en.plain.filter((k) => !loc.plain.includes(k))
      const extra = loc.plain.filter((k) => !en.plain.includes(k))
      expect(missing, `missing plain keys in ${code}`).toEqual([])
      expect(extra, `unknown plain keys in ${code}`).toEqual([])
    }
  })

  it("every locale defines the same plural key groups as English", () => {
    const en = localeKeys("en")
    for (const { code } of LOCALES) {
      expect(localeKeys(code).pluralBase, `plural groups in ${code}`).toEqual(en.pluralBase)
    }
  })

  it("renders Russian chat counts with correct one/few/many forms", async () => {
    await i18n.changeLanguage("ru")
    expect(i18n.t("folders.chatCount", { count: 1 })).toBe("1 чат")
    expect(i18n.t("folders.chatCount", { count: 2 })).toBe("2 чата")
    expect(i18n.t("folders.chatCount", { count: 5 })).toBe("5 чатов")
    expect(i18n.t("folders.chatCount", { count: 21 })).toBe("21 чат")
    expect(i18n.t("conv.voteCount", { count: 1 })).toBe("1 голос")
    expect(i18n.t("conv.voteCount", { count: 3 })).toBe("3 голоса")
    expect(i18n.t("conv.voteCount", { count: 7 })).toBe("7 голосов")
  })

  it("renders English chat/vote counts with correct one/other forms", async () => {
    await i18n.changeLanguage("en")
    expect(i18n.t("folders.chatCount", { count: 1 })).toBe("1 chat")
    expect(i18n.t("folders.chatCount", { count: 2 })).toBe("2 chats")
    expect(i18n.t("conv.voteCount", { count: 1 })).toBe("1 vote")
    expect(i18n.t("conv.voteCount", { count: 4 })).toBe("4 votes")
  })

  it("exposes Russian in the locale picker as an LTR locale", () => {
    const ru = LOCALES.find((l) => l.code === "ru")
    expect(ru).toBeDefined()
    expect(ru!.label).toBe("Русский")
    expect(ru!.dir).toBe("ltr")
  })
})

describe("locale persistence", () => {
  afterEach(() => {
    vi.unstubAllGlobals()
    vi.resetModules()
  })

  function stubStorage(seed: Record<string, string> = {}): Map<string, string> {
    const store = new Map<string, string>(Object.entries(seed))
    vi.stubGlobal("localStorage", {
      getItem: (k: string) => store.get(k) ?? null,
      setItem: (k: string, v: string) => void store.set(k, v),
      removeItem: (k: string) => void store.delete(k),
    })
    return store
  }

  it("carries a pre-rename language choice across the rename", async () => {
    // The regression the rename would otherwise ship: an existing install has
    // its language under the old key, and reading only the new one silently
    // drops the user back to the browser default.
    const store = stubStorage({ "morse.locale": "ru" })

    vi.resetModules()
    const mod = await import("../i18n")

    expect(mod.default.language).toBe("ru")
    // And it is moved forward, so the fallback is only paid once.
    expect(store.get("bloom.locale")).toBe("ru")
  })

  it("prefers the current key over the pre-rename one", async () => {
    stubStorage({ "bloom.locale": "en", "morse.locale": "ru" })

    vi.resetModules()
    const mod = await import("../i18n")

    expect(mod.default.language).toBe("en")
  })

  it("ignores a stored locale the build no longer ships", async () => {
    stubStorage({ "morse.locale": "xx" })

    vi.resetModules()
    const mod = await import("../i18n")

    expect(LOCALES.some((l) => l.code === mod.default.language)).toBe(true)
    expect(mod.default.language).not.toBe("xx")
  })
})
