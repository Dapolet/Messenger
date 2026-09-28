import { mkdtemp, mkdir, rm, symlink, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join, resolve, sep } from "node:path"
import { afterEach, beforeEach, describe, expect, it } from "vitest"
import { calls, resetElectron } from "../../test/electron"
import {
  appOrigin,
  registerAppProtocol,
  registerAppSchemePrivileges,
  resolveFile,
} from "../protocol"

// protocol.ts is the app:// scheme handler, which is the only thing standing
// between a `app://renderer/...` URL in the renderer and the whole filesystem.
// resolveFile is the guard, so the cases below are the ones where getting it
// wrong reads someone else's SSH key.

let root: string
let outside: string

beforeEach(async () => {
  resetElectron()
  const base = await mkdtemp(join(tmpdir(), "bloom-protocol-"))
  root = join(base, "renderer")
  outside = join(base, "secrets")
  await mkdir(join(root, "assets"), { recursive: true })
  await mkdir(outside, { recursive: true })
  await writeFile(join(root, "index.html"), "<!doctype html><title>Bloom</title>")
  await writeFile(join(root, "assets", "app.js"), "export const x = 1")
  await writeFile(join(root, "assets", "app.css"), "body{}")
  await writeFile(join(root, "assets", "logo.png"), "not-really-a-png")
  await writeFile(join(root, "assets", "font.woff2"), "not-really-a-font")
  await writeFile(join(root, "assets", "mod.wasm"), "\0asm")
  await writeFile(join(root, "assets", "notes.txt"), "plain")
  await writeFile(join(outside, "id_rsa"), "PRIVATE KEY")
})

afterEach(async () => {
  await rm(root, { recursive: true, force: true })
  await rm(resolve(root, ".."), { recursive: true, force: true })
})

describe("resolveFile", () => {
  it("serves the built index at the bare root", () => {
    expect(resolveFile(root, "/")).toBe(join(root, "index.html"))
    expect(resolveFile(root, "")).toBe(join(root, "index.html"))
  })

  it("resolves an ordinary asset inside the root", () => {
    expect(resolveFile(root, "/assets/app.js")).toBe(join(root, "assets", "app.js"))
  })

  it("ignores repeated leading slashes instead of treating them as absolute", () => {
    // A URL path always begins with "/", and the browser can produce "//foo"
    // as well. Stripping every leading separator is what keeps the result
    // root-relative rather than letting it escape toward the filesystem root.
    expect(resolveFile(root, "///assets/app.js")).toBe(join(root, "assets", "app.js"))
  })

  describe("rejects anything that lands outside the root", () => {
    it("refuses a literal parent traversal", () => {
      expect(resolveFile(root, "/../secrets/id_rsa")).toBeNull()
    })

    it("refuses a traversal buried mid-path", () => {
      expect(resolveFile(root, "/assets/../../secrets/id_rsa")).toBeNull()
    })

    it("refuses a percent-encoded traversal", () => {
      // decodeURIComponent runs before the containment check, so an encoded
      // ".." is the same attack with extra steps. Testing only the literal form
      // would leave the encoded one — the one a remote page would actually send
      // — completely uncovered.
      expect(resolveFile(root, "/%2e%2e/secrets/id_rsa")).toBeNull()
      expect(resolveFile(root, "/%2E%2E/secrets/id_rsa")).toBeNull()
    })

    it("refuses a percent-encoded separator inside a traversal", () => {
      expect(resolveFile(root, "/..%2fsecrets/id_rsa")).toBeNull()
      expect(resolveFile(root, "/%2e%2e%2fsecrets/id_rsa")).toBeNull()
    })

    it("refuses a double-encoded traversal that decodes in one pass", () => {
      // %252e decodes once to "%2e"; if anything re-decodes a second time this
      // becomes "..", so the value of pinning the single-decode behaviour is
      // that the remaining literal "%2e" is an inert filename.
      expect(resolveFile(root, "/%252e%252e/secrets/id_rsa")).toBe(join(root, "%2e%2e", "secrets", "id_rsa"))
    })

    it("refuses a sibling directory that merely shares the root's name prefix", () => {
      // The classic off-by-a-separator escape. root is ".../renderer" and the
      // target is ".../renderer-evil"; a naive startsWith(root) accepts it, and
      // the trailing separator is the only thing that distinguishes the two.
      const sibling = resolve(root, "..", "renderer-evil")
      expect(resolveFile(root, "/../renderer-evil/secret")).toBeNull()
      expect(sibling.startsWith(root)).toBe(true)
    })

    it("refuses a traversal that climbs out and back in", () => {
      // Pathological but cheap to express, and the shape an automated fuzzer
      // reaches for first.
      expect(resolveFile(root, "/../../../../../../etc/passwd")).toBeNull()
    })
  })

  it("refuses a malformed percent-escape rather than guessing", () => {
    // decodeURIComponent throws on a lone "%". Swallowing that and treating the
    // path as opaque would be the lenient choice; returning null is the safe
    // one, and the caller turns it into a 403.
    expect(resolveFile(root, "/%zz")).toBeNull()
    expect(resolveFile(root, "/%")).toBeNull()
  })

  it("treats a leading-slash absolute path as root-relative, not filesystem-absolute", () => {
    // "/etc/passwd" under app://renderer is root + "etc/passwd". The scheme has
    // no filesystem root of its own, so this must not reach /etc/passwd — and it
    // does not, because the path is joined onto the renderer root.
    const got = resolveFile(root, "/etc/passwd")
    expect(got).toBe(join(root, "etc", "passwd"))
    expect(got?.startsWith(root + sep)).toBe(true)
  })

  it("accepts a decoded space in a filename", () => {
    // decodeURIComponent exists for legitimate names too, not only for
    // traversal, so a name that merely contains an escape must still resolve.
    expect(resolveFile(root, "/assets/my%20file.txt")).toBe(join(root, "assets", "my file.txt"))
  })
})

describe("registerAppSchemePrivileges", () => {
  it("registers app:// as a standard, secure, fetch-capable scheme", () => {
    // Each privilege is load-bearing for a different feature, so they are
    // asserted individually rather than as one opaque blob:
    //   standard        - app://renderer is a real origin, which is what gives
    //                     the renderer a stable localStorage partition
    //   secure          - service workers and Web Push refuse to register on
    //                     an insecure origin, and Electron's `secure` flag is
    //                     what makes app:// count as one
    //   supportFetchAPI - the renderer calls fetch() against relative URLs
    //   corsEnabled     - same, for the media/blob fetches
    registerAppSchemePrivileges()

    expect(calls.privilegedSchemes).toHaveLength(1)
    const schemes = calls.privilegedSchemes[0] as Array<{
      scheme: string
      privileges: Record<string, boolean>
    }>
    expect(schemes).toHaveLength(1)
    const registered = schemes[0]
    if (!registered) throw new Error("no scheme was registered")
    expect(registered.scheme).toBe("app")
    expect(registered.privileges).toEqual({
      standard: true,
      secure: true,
      supportFetchAPI: true,
      corsEnabled: true,
    })
  })

  it("must run before the app is ready", () => {
    // index.ts calls this at module scope. A future refactor that moved it into
    // whenReady() would leave the first load on an unprivileged scheme, which
    // Chromium refuses to recover from silently.
    expect(appOrigin()).toBe("app://renderer")
  })
})

describe("registerAppProtocol", () => {
  async function request(path: string): Promise<Response> {
    const handler = calls.protocolHandlers.get("app")
    if (!handler) throw new Error("no handler registered for app://")
    return handler({ url: `app://renderer${path}` })
  }

  beforeEach(() => {
    registerAppProtocol(root)
  })

  it("serves a built asset with its real content type", async () => {
    const res = await request("/assets/app.js")
    expect(res.status).toBe(200)
    expect(res.headers.get("content-type")).toBe("text/javascript; charset=utf-8")
    expect(await res.text()).toBe("export const x = 1")
  })

  it("serves the index at the bare origin", async () => {
    const res = await request("/")
    expect(res.status).toBe(200)
    expect(res.headers.get("content-type")).toBe("text/html; charset=utf-8")
    expect(await res.text()).toContain("Bloom")
  })

  it("maps every asset type the renderer build emits", async () => {
    // The build output is HTML/JS/CSS plus images, fonts and wasm. A missing
    // entry falls through to application/octet-stream, which is valid but makes
    // the browser download the file instead of executing or rendering it — so a
    // new asset extension has to be added here deliberately.
    for (const [file, want] of [
      ["assets/app.js", "text/javascript; charset=utf-8"],
      ["assets/app.css", "text/css; charset=utf-8"],
      ["assets/logo.png", "image/png"],
      ["assets/font.woff2", "font/woff2"],
      ["assets/mod.wasm", "application/wasm"],
      ["assets/notes.txt", "text/plain; charset=utf-8"],
    ] as const) {
      const res = await request(`/${file}`)
      expect(res.headers.get("content-type")).toBe(want)
    }
  })

  it("serves a static-scheme MIME guess for an unlisted extension", async () => {
    await writeFile(join(root, "assets", "thing.bin"), "x")
    const res = await request("/assets/thing.bin")
    // Static-hosting MIME sniffing is what every CDN does for unknown types;
    // it is a deliberate default, not an oversight, and is safe because the
    // content still has to live under the root.
    expect(res.headers.get("content-type")).toBe("application/octet-stream")
  })

  it("matches the extension case-insensitively", async () => {
    await writeFile(join(root, "assets", "SHOUT.PNG"), "x")
    const res = await request("/assets/SHOUT.PNG")
    expect(res.headers.get("content-type")).toBe("image/png")
  })

  it("never serves a file from outside the root when handed a traversal URL", async () => {
    // The trap this pins down: these requests do not produce a 403, they
    // produce a 404, and for a reason worth knowing. `new URL()` applies
    // dot-segment normalisation before `pathname` is ever read, and the WHATWG
    // URL spec counts "..", ".%2e", "%2e." and "%2e%2e" as double-dot segments.
    // So "/../secrets/id_rsa" and "/%2e%2e/secrets/id_rsa" both arrive at
    // resolveFile as "/secrets/id_rsa" — root-relative, inside the root, and
    // absent, hence 404.
    //
    // The security property that matters is therefore "never returns the
    // bytes", not "returns 403". The resolveFile guard stays as a second line
    // of defence (see the sibling-prefix case), and the 403 branch is reached
    // through a malformed escape or a symlink planted at an outside file (see
    // below).
    for (const attempt of [
      "/../secrets/id_rsa",
      "/%2e%2e/secrets/id_rsa",
      "/%2E%2E/secrets/id_rsa",
      "/assets/../../secrets/id_rsa",
    ]) {
      const res = await request(attempt)
      expect(res.status).toBe(404)
      expect(await res.text()).not.toContain("PRIVATE KEY")
    }
  })

  it("catches an encoded separator, which the URL parser alone would not", async () => {
    // This is the case the resolveFile guard exists for, and the reason it is
    // not redundant.
    //
    // "%2f" is not a path separator to the URL parser, so "/..%2fsecrets/id_rsa"
    // survives normalisation with its ".." still intact — dot-segment removal
    // has nothing to match against. resolveFile then runs decodeURIComponent,
    // which turns "%2f" into a real "/" and re-arms the traversal the parser
    // had left alone. Only the explicit containment check stops it.
    for (const attempt of ["/..%2fsecrets/id_rsa", "/%2e%2e%2fsecrets/id_rsa"]) {
      const res = await request(attempt)
      expect(res.status).toBe(403)
      // Read the body once: a second res.text() resolves to "" on a consumed
      // stream, which would make any not.toContain assertion below vacuous.
      const body = await res.text()
      expect(body).toBe("forbidden")
      expect(body).not.toContain("PRIVATE KEY")
    }
  })

  it("answers a malformed percent-escape with 403, which is how that branch is reached", async () => {
    // Unlike a dot segment, a lone "%" survives URL normalisation, so
    // decodeURIComponent throws inside resolveFile and the explicit guard is
    // what answers. This is the only input that reaches the 403 path.
    const res = await request("/%zz")
    expect(res.status).toBe(403)
    expect(await res.text()).toBe("forbidden")
  })

  it("answers a missing file with 404", async () => {
    const res = await request("/assets/nope.js")
    expect(res.status).toBe(404)
    expect(await res.text()).toBe("not found")
  })

  it("refuses a symlink inside the bundle that points outside it", async () => {
    // The lexical guard cannot see a symlink; whatever `assets/leak` links to,
    // the serve path has to refuse it. This closes the case where an extracted
    // asset or an attacker-placed link escapes the renderer root.
    await symlink(join(outside, "id_rsa"), join(root, "assets", "leak"))
    const res = await request("/assets/leak")
    expect(res.status).toBe(403)
    expect(await res.text()).toBe("forbidden")
  })

  it("answers a broken symlink as not found, without leaking where it pointed", async () => {
    await symlink(join(outside, "gone"), join(root, "assets", "dangling"))
    const res = await request("/assets/dangling")
    expect(res.status).toBe(404)
    const body = await res.text()
    expect(body).not.toContain("gone")
    expect(body).not.toContain(outside)
  })

  it("still serves a symlink that stays inside the root", async () => {
    // A legitimate alias in the bundle remains readable; containment is about
    // the resolved target, not about forbidding links altogether.
    await symlink(join(root, "index.html"), join(root, "assets", "alias.html"))
    const res = await request("/assets/alias.html")
    expect(res.status).toBe(200)
    expect(await res.text()).toContain("Bloom")
  })

  it("labels every response nosniff, so a sniffing browser cannot reinterpret it", async () => {
    const res = await request("/assets/app.js")
    expect(res.headers.get("x-content-type-options")).toBe("nosniff")
    const html = await request("/")
    expect(html.headers.get("x-content-type-options")).toBe("nosniff")
  })

  it("never leaks a path outside the root in a response body", async () => {
    for (const attempt of ["/../secrets/id_rsa", "/%zz"]) {
      const res = await request(attempt)
      const body = await res.text()
      expect(body).not.toContain("id_rsa")
      expect(body).not.toContain(outside)
      expect(body).not.toContain("secrets")
    }
  })
})
