import { beforeEach, expect, it, vi } from "vitest"

beforeEach(() => vi.resetModules())

it("queues cold-start links until readiness and resumes queueing after reload", async () => {
  const queue = await import("../deep-link-queue")
  const link = { url: "bloom://join/token", joinToken: "token" }
  expect(queue.queueDeepLink(link)).toBe(true)
  expect(queue.takePendingDeepLinks()).toEqual([link])
  expect(queue.takePendingDeepLinks()).toEqual([])
  expect(queue.queueDeepLink(link)).toBe(false)
  queue.resetDeepLinkDelivery()
  expect(queue.queueDeepLink(link)).toBe(true)
  expect(queue.takePendingDeepLinks()).toEqual([link])
})

it("bounds links queued before readiness", async () => {
  const queue = await import("../deep-link-queue")
  for (let i = 0; i < 40; i++) queue.queueDeepLink({ url: `bloom://chat/${i}`, chatId: String(i) })
  const links = queue.takePendingDeepLinks()
  expect(links).toHaveLength(32)
  expect(links[0]?.chatId).toBe("8")
})
