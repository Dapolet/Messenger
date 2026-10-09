/** @vitest-environment jsdom */
import { create } from "@bufbuild/protobuf"
import { UserSchema } from "@bloom/shared"
import { render, screen, fireEvent, waitFor, cleanup } from "@testing-library/react"
import { it, expect, vi, beforeEach, afterEach } from "vitest"
import "../i18n"
import { SettingsView } from "../ui/Settings"
import * as api from "../api"
import * as push from "../push"
import * as desktop from "../desktop"

vi.mock("../api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../api")>()),
  meFull: vi.fn(async () => ({ user: { id: "user", displayName: "Alice", username: "alice", bio: "Old bio" }, privacy: { last_seen: "everyone" } })),
  listSessions: vi.fn(async () => []),
  patchMe: vi.fn(async () => ({ user: { id: "user", displayName: "Alice", username: "alice", bio: "" }, privacy: { last_seen: "everyone" } })),
}))
vi.mock("../desktop", () => ({
  isDesktop: () => true,
  getLoginItem: vi.fn(async () => true),
  setLoginItem: vi.fn(async (value: boolean) => value),
}))
vi.mock("../push", () => ({
  pushSupported: () => true,
  pushEnabledByServer: vi.fn(async () => true),
  isPushActive: vi.fn(async () => true),
  enablePush: vi.fn(async () => ({ ok: true })),
  disablePush: vi.fn(async () => ({ ok: true })),
  unsubscribePushLocal: vi.fn(async () => {}),
}))
const user = create(UserSchema, { id: "user", displayName: "Alice", username: "alice", bio: "Old bio" })
beforeEach(() => vi.clearAllMocks())
afterEach(cleanup)

it("switch turns off after a successful push disable", async () => {
  render(<SettingsView user={user} onLogout={() => {}} />)
  fireEvent.click(screen.getAllByRole("button", { name: "Notifications" })[0]!)
  const toggle = screen.getByRole("switch", { name: "Push notifications" })
  await waitFor(() => expect(toggle.getAttribute("aria-checked")).toBe("true"))
  fireEvent.click(toggle)
  await waitFor(() => expect(push.disablePush).toHaveBeenCalled())
  await waitFor(() => expect(toggle.getAttribute("aria-checked")).toBe("false"))
})

it("launch at login switch reflects successful disable", async () => {
  render(<SettingsView user={user} onLogout={() => {}} />)
  fireEvent.click(screen.getAllByRole("button", { name: "Devices" })[0]!)
  const toggle = screen.getByRole("switch", { name: "Launch Bloom at login" })
  await waitFor(() => expect(toggle.getAttribute("aria-checked")).toBe("true"))
  fireEvent.click(toggle)
  await waitFor(() => expect(desktop.setLoginItem).toHaveBeenCalledWith(false))
  await waitFor(() => expect(toggle.getAttribute("aria-checked")).toBe("false"))
})

it("preserves the launch state and reports a rejected operation", async () => {
  vi.mocked(desktop.setLoginItem).mockRejectedValueOnce(new Error("unavailable"))
  render(<SettingsView user={user} onLogout={() => {}} />)
  fireEvent.click(screen.getAllByRole("button", { name: "Devices" })[0]!)
  const toggle = screen.getByRole("switch", { name: "Launch Bloom at login" })
  await waitFor(() => expect(toggle.getAttribute("aria-checked")).toBe("true"))
  fireEvent.click(toggle)
  expect(await screen.findByText("Could not change launch at login.")).toBeTruthy()
  expect(toggle.getAttribute("aria-checked")).toBe("true")
})

it("clearing a bio sends an explicit empty bio to the API", async () => {
  render(<SettingsView user={user} onLogout={() => {}} />)
  fireEvent.change(screen.getByLabelText("Bio"), { target: { value: "" } })
  fireEvent.click(screen.getByRole("button", { name: "Save profile" }))
  await waitFor(() => expect(api.patchMe).toHaveBeenCalled())
  expect(vi.mocked(api.patchMe).mock.calls.at(-1)?.[0]).toHaveProperty("bio", "")
})
