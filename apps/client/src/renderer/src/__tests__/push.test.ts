import { describe, expect, it } from "vitest"

import { decodeBase64Url } from "../push"

describe("decodeBase64Url", () => {
  it("decodes a padded base64 string", () => {
    expect(Array.from(decodeBase64Url("aGVsbG8="))).toEqual([...Buffer.from("hello")])
  })

  it("decodes the base64url alphabet (- and _)", () => {
    const bytes = decodeBase64Url("-_8=")
    expect(bytes).toBeInstanceOf(Uint8Array)
    expect(bytes[0]).toBe(0xfb)
    expect(bytes[1]).toBe(0xff)
  })

  it("handles input with no padding", () => {
    expect(Array.from(decodeBase64Url("aGk"))).toEqual([...Buffer.from("hi")])
  })

  it("returns an empty array for empty input", () => {
    expect(Array.from(decodeBase64Url(""))).toEqual([])
  })
})
