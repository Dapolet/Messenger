import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import {
  DEFAULT_WALLPAPER_URL,
  MAX_WALLPAPER_BYTES,
  wallpaper,
  wallpaperStore,
  wallpaperStyle,
} from "../stores"
import i18n, { LOCALES } from "../i18n"
import { resources } from "../i18n/resources"

const KEY = "bloom.wallpaper"

/** A tiny inline image, the only shape setCustom accepts. */
const PNG = "data:image/png;base64,iVBORw0KGgo="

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

describe("wallpaper store persistence", () => {
  let store: Map<string, string>

  beforeEach(() => {
    store = stubStorage()
    wallpaperStore.set({ kind: "pattern" })
  })

  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it("defaults to the bundled pattern and writes nothing until a choice is made", () => {
    expect(wallpaperStore.get().kind).toBe("pattern")
    expect(stored(store)).toBeNull()
  })

  it("round-trips every gallery kind through localStorage", () => {
    for (const kind of ["black", "snow", "sakura"] as const) {
      wallpaper.setKind(kind)
      expect(wallpaperStore.get().kind).toBe(kind)
      expect(stored(store)).toEqual({ kind })
    }
  })

  it("stores an uploaded image as a data URL and selects it", () => {
    wallpaper.setCustom(PNG)
    expect(wallpaperStore.get()).toEqual({ kind: "custom", custom: PNG })
    expect(stored(store)).toEqual({ kind: "custom", custom: PNG })
  })

  it("ignores non-image payloads so a bad file cannot poison the setting", () => {
    wallpaper.setCustom("https://evil.example/x.png")
    wallpaper.setCustom("javascript:alert(1)")
    expect(wallpaperStore.get()).toEqual({ kind: "pattern" })
    expect(stored(store)).toBeNull()
  })

  it("clearCustom drops the data URL and returns to the default", () => {
    wallpaper.setCustom(PNG)
    wallpaper.clearCustom()
    expect(wallpaperStore.get()).toEqual({ kind: "pattern" })
    expect(stored(store)).toEqual({ kind: "pattern" })
  })

  it("setKind('custom') is a no-op until an image exists, then keeps it", () => {
    wallpaper.setKind("custom")
    expect(wallpaperStore.get().kind).toBe("pattern")

    wallpaper.setCustom(PNG)
    wallpaper.setKind("black")
    // Switching away must not throw away the upload: the Custom swatch can then
    // switch straight back to it.
    expect(wallpaperStore.get()).toEqual({ kind: "black", custom: PNG })
    wallpaper.setKind("custom")
    expect(wallpaperStore.get()).toEqual({ kind: "custom", custom: PNG })
  })

  it("reloads a persisted custom wallpaper", async () => {
    wallpaper.setCustom(PNG)
    vi.resetModules()
    const mod = await import("../stores")
    expect(mod.wallpaperStore.get()).toEqual({ kind: "custom", custom: PNG })
  })

  it("falls back to the default for a corrupted payload or a missing image", async () => {
    for (const bad of ["{not json", JSON.stringify({ kind: "nope" }), JSON.stringify({ kind: "custom" })]) {
      const scoped = stubStorage({ [KEY]: bad })
      vi.resetModules()
      const mod = await import("../stores")
      expect(mod.wallpaperStore.get().kind, bad).toBe("pattern")
      expect(scoped.size).toBeGreaterThan(0)
    }
  })
})

describe("wallpaperStyle", () => {
  it("paints the bundled pattern for the default kind", () => {
    expect(wallpaperStyle({ kind: "pattern" })).toEqual({
      backgroundImage: `url("${DEFAULT_WALLPAPER_URL}")`,
    })
  })

  it("paints solid black with no image", () => {
    expect(wallpaperStyle({ kind: "black" })).toEqual({ backgroundColor: "#000000" })
  })

  it("asks for a snow overlay and paints nothing itself", () => {
    expect(wallpaperStyle({ kind: "snow" })).toEqual({ effect: "snow" })
    expect(wallpaperStyle({ kind: "sakura" })).toEqual({ effect: "sakura" })
  })

  it("inlines a custom image and falls back to the pattern when it is gone", () => {
    expect(wallpaperStyle({ kind: "custom", custom: PNG })).toEqual({
      backgroundImage: `url("${PNG}")`,
    })
    expect(wallpaperStyle({ kind: "custom" })).toEqual({
      backgroundImage: `url("${DEFAULT_WALLPAPER_URL}")`,
    })
  })
})

describe("wallpaper guards", () => {
  it("caps uploads at 2.5 MB so the data URL cannot blow the storage quota", () => {
    expect(MAX_WALLPAPER_BYTES).toBe(2_500_000)
  })
})

describe("wallpaper i18n", () => {
  const WALLET_KEYS = [
    "settings.wallpaper",
    "settings.wallpaperDefault",
    "settings.wallpaperBlack",
    "settings.wallpaperSnow",
    "settings.wallpaperSakura",
    "settings.wallpaperCustom",
    "settings.wallpaperUpload",
    "settings.wallpaperTooLarge",
  ]
  const CHAT_KEYS = [
    "chats.savedMessages",
    "chats.savedHint",
    "chats.filterAll",
    "chats.filterUnread",
    "chats.filterPinned",
    "chats.filterPrivate",
    "chats.filterGroups",
    "chats.filterChannels",
    "chats.filterEmpty",
  ]
  const FOLDER_KEYS = [
    "folders.sidebarChips",
    "folders.sidebarChipsHint",
  ]

  const lookup = (locale: string, path: string): string | undefined =>
    path
      .split(".")
      .reduce<any>((acc, k) => (acc == null ? undefined : acc[k]), resources[locale as keyof typeof resources])

  it("translates every wallpaper and quick-filter key in every locale", () => {
    for (const { code } of LOCALES) {
      for (const key of [...WALLET_KEYS, ...CHAT_KEYS, ...FOLDER_KEYS]) {
        expect(lookup(code, key), `${key} missing in ${code}`).toBeTruthy()
      }
    }
  })

  it("resolves the new keys through i18n at runtime", async () => {
    await i18n.changeLanguage("en")
    expect(i18n.t("chats.savedMessages")).toBe("Saved Messages")
    expect(i18n.t("settings.wallpaperSnow")).toBe("Snow")

    await i18n.changeLanguage("ru")
    expect(i18n.t("chats.savedMessages")).toBe("Сохранённые сообщения")
    expect(i18n.t("settings.wallpaperSnow")).toBe("Снег")

    await i18n.changeLanguage("en")
  })
})
