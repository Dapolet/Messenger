import { protocol } from "electron"
import { readFile } from "node:fs/promises"
import { extname, resolve, sep } from "node:path"

const SCHEME = "app"
const HOST = "renderer"

const MIME: Record<string, string> = {
  ".html": "text/html; charset=utf-8",
  ".js": "text/javascript; charset=utf-8",
  ".mjs": "text/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".json": "application/json; charset=utf-8",
  ".map": "application/json; charset=utf-8",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".jpg": "image/jpeg",
  ".jpeg": "image/jpeg",
  ".gif": "image/gif",
  ".webp": "image/webp",
  ".ico": "image/x-icon",
  ".woff": "font/woff",
  ".woff2": "font/woff2",
  ".ttf": "font/ttf",
  ".wasm": "application/wasm",
  ".txt": "text/plain; charset=utf-8",
}

export function registerAppSchemePrivileges(): void {
  protocol.registerSchemesAsPrivileged([
    {
      scheme: SCHEME,
      privileges: {
        standard: true,
        secure: true,
        supportFetchAPI: true,
        corsEnabled: true,
      },
    },
  ])
}

export function appOrigin(): string {
  return `${SCHEME}://${HOST}`
}

function resolveFile(root: string, urlPath: string): string | null {
  let decoded: string
  try {
    decoded = decodeURIComponent(urlPath)
  } catch {
    return null
  }
  const rel = decoded === "/" || decoded === "" ? "index.html" : decoded.replace(/^\/+/, "")
  const full = resolve(root, rel)
  if (full !== root && !full.startsWith(root + sep)) return null
  return full
}

export function registerAppProtocol(root: string): void {
  protocol.handle(SCHEME, async (request) => {
    const url = new URL(request.url)
    const file = resolveFile(root, url.pathname)
    if (!file) return new Response("forbidden", { status: 403 })
    try {
      const body = await readFile(file)
      const type = MIME[extname(file).toLowerCase()] ?? "application/octet-stream"
      return new Response(body, { headers: { "content-type": type } })
    } catch {
      return new Response("not found", { status: 404 })
    }
  })
}

export { resolveFile }
