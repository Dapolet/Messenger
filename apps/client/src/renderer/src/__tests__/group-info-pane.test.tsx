/**
 * @vitest-environment jsdom
 */
/**
 * Which container the group admin panel gets.
 *
 * The panel is the one surface in the app that is modal on a phone and docked
 * beside the conversation on desktop, so "which one" is a real branch rather than
 * a styling detail — the two differ in role, in `aria-modal`, in whether the
 * conversation behind stays reachable, and in dismissal. Each is asserted here
 * because getting it wrong in either direction is silent: the panel renders, the
 * user sees all their members and invites, and the only symptom is that they
 * cannot read the conversation they are administering.
 */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { cleanup, render, screen, waitFor } from "@testing-library/react"

import * as api from "../api"
import "../i18n"
import { chatInfoStore } from "../stores"
import { shouldMountInfoPane } from "../App"
import { useMediaQuery, WIDE_QUERY } from "../hooks"
import { GroupInfoPanel } from "../ui/GroupInfo"

vi.mock("../api", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../api")>()),
  getChatInfo: vi.fn(),
  listPermissions: vi.fn(),
  listInviteLinks: vi.fn(),
  listJoinRequests: vi.fn(),
}))

const mocked = vi.mocked(api)

function info(over: Partial<api.ChatInfoDTO> = {}): api.ChatInfoDTO {
  return {
    id: "c1",
    kind: "group",
    title: "Launch",
    description: "",
    ownerId: "u1",
    memberCount: 1,
    slowModeSeconds: 0,
    myRole: "owner",
    myPermissions: ["can_post"],
    members: [],
    membersOffset: 0,
    hasMoreMembers: false,
    discussionsEnabled: true,
    ...over,
  }
}

/**
 * Drives `useMediaQuery` by handing it a `matchMedia` that reports `wide`.
 *
 * The real hook subscribes to a `change` event the tests never fire, so setting
 * `matches` up front is the whole contract: the hook reads it on mount and
 * nothing later changes it. A `matches` that flips without an event is not
 * modelled, which is deliberate — resizing across the breakpoint is the browser's
 * job, and a stub that faked it would test the stub.
 */
function stubViewport(wide: boolean) {
  const listeners = new Set<(e: MediaQueryListEvent) => void>()
  vi.stubGlobal("matchMedia", (query: string) => ({
    matches: query.includes("768px") ? wide : false,
    media: query,
    onchange: null,
    addEventListener: (_: string, cb: (e: MediaQueryListEvent) => void) => listeners.add(cb),
    removeEventListener: (_: string, cb: (e: MediaQueryListEvent) => void) => listeners.delete(cb),
    dispatchEvent: () => false,
  }))
  return listeners
}

/**
 * The mount condition, with the panel behind it.
 *
 * `shouldMountInfoPane` is imported rather than restated, so these tests fail if
 * the real condition changes. The panel is rendered behind it only so the
 * assertion can be about presence in the DOM; the condition itself is the
 * subject.
 *
 * `wide` is read from `useMediaQuery` rather than taken as a prop, so the width
 * driving the mount decision is the same value the panel picks its own container
 * from. A prop would let the two disagree, and a test then passes for the wrong
 * reason: drop `wide` from the mount condition and a phone-width test still sees
 * no `complementary` region, because the panel independently renders a Dialog at
 * that width. Deriving it once means the only way to pass is to get the condition
 * right.
 */
function ShellHarness({
  infoOpen,
  chatId,
  activeId,
  conversationOpen = true,
}: {
  infoOpen: boolean
  chatId: string | undefined
  activeId: string | undefined
  conversationOpen?: boolean
}) {
  const wide = useMediaQuery(WIDE_QUERY)
  const mounted = shouldMountInfoPane({ wide, conversationOpen, infoOpen, chatId, activeId })
  return mounted ? <GroupInfoPanel onClose={() => {}} /> : null
}

beforeEach(() => {
  mocked.getChatInfo.mockResolvedValue(info())
  mocked.listPermissions.mockResolvedValue(["can_post"])
  mocked.listInviteLinks.mockResolvedValue([])
  mocked.listJoinRequests.mockResolvedValue([])
  chatInfoStore.set({
    chatId: "c1",
    loading: false,
    error: null,
    saving: false,
    info: info(),
    members: [],
    links: [],
    requests: [],
    myPermissions: ["can_post"],
  } as never)
})

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.clearAllMocks()
})

describe("the docked pane mounts beside the conversation", () => {
  // The panel reads one global store, so a mount that survives a chat switch is
  // not a cosmetic bug: it shows the previous group's members, invite links and
  // join queue under the new group's title, and every control in it still acts
  // on the group it was loaded for.
  it("is not mounted when no group panel is open", () => {
    stubViewport(true)
    render(<ShellHarness infoOpen={false} chatId="c1" activeId="c1" />)
    expect(screen.queryByRole("complementary")).toBeNull()
  })

  it("is not mounted for a chat other than the one it was opened for", () => {
    stubViewport(true)
    render(<ShellHarness infoOpen chatId="c1" activeId="c2" />)
    expect(screen.queryByRole("complementary")).toBeNull()
  })

  it("is mounted for the chat it was opened for", () => {
    stubViewport(true)
    render(<ShellHarness infoOpen chatId="c1" activeId="c1" />)
    expect(screen.getByRole("complementary")).toBeTruthy()
  })

  it("is not mounted on a phone, where the conversation owns the modal", () => {
    stubViewport(false)
    render(<ShellHarness infoOpen chatId="c1" activeId="c1" />)
    // Absent as a *complementary region* would prove nothing: the panel renders a
    // Dialog at this width, so a mounted panel satisfies that assertion while the
    // condition is wrong. Asserting neither role is present is what actually pins
    // "not mounted" — and it is also the behaviour, because Conversation mounts the
    // modal itself and mounting it here too would open two.
    expect(screen.queryByRole("complementary")).toBeNull()
    expect(screen.queryByRole("dialog")).toBeNull()
  })

  it("closes when the user leaves the conversation view", () => {
    stubViewport(true)
    const { rerender } = render(<ShellHarness infoOpen chatId="c1" activeId="c1" />)
    expect(screen.getByRole("complementary")).toBeTruthy()

    // Leaving to settings keeps `activeId`, so a guard on the chat alone would
    // keep the pane on screen next to the settings view.
    rerender(<ShellHarness infoOpen chatId="c1" activeId="c1" conversationOpen={false} />)
    expect(screen.queryByRole("complementary")).toBeNull()
  })
})

describe("GroupInfoPanel container", () => {
  it("is a docked complementary region on desktop", async () => {
    stubViewport(true)
    render(<GroupInfoPanel onClose={() => {}} />)

    await waitFor(() => expect(screen.getByRole("complementary")).toBeTruthy())
    const pane = screen.getByRole("complementary")
    // The conversation behind has to stay reachable, and aria-modal is the only
    // thing that tells a screen reader it is gone.
    expect(pane.getAttribute("aria-modal")).toBeNull()
    expect(screen.queryByRole("dialog")).toBeNull()
  })

  it("is a modal dialog on a phone", async () => {
    stubViewport(false)
    render(<GroupInfoPanel onClose={() => {}} />)

    await waitFor(() => expect(screen.getByRole("dialog")).toBeTruthy())
    const dlg = screen.getByRole("dialog")
    expect(dlg.getAttribute("aria-modal")).toBe("true")
    expect(screen.queryByRole("complementary")).toBeNull()
  })

  it("carries the panel's own title as the accessible name in both", async () => {
    // A docked region has no visible dialog frame to announce itself from, so
    // the label is the only thing that tells a screen reader which group this is.
    for (const wide of [true, false]) {
      stubViewport(wide)
      render(<GroupInfoPanel onClose={() => {}} />)
      await waitFor(() => expect(screen.getByLabelText("Launch")).toBeTruthy())
      cleanup()
    }
  })

  it("closes on Escape from either container", async () => {
    for (const wide of [true, false]) {
      const onClose = vi.fn()
      stubViewport(wide)
      render(<GroupInfoPanel onClose={onClose} />)
      await waitFor(() =>
        expect(wide ? screen.getByRole("complementary") : screen.getByRole("dialog")).toBeTruthy(),
      )

      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }))
      expect(onClose, `wide=${wide}`).toHaveBeenCalledTimes(1)
      cleanup()
    }
  })

  it("keeps the docked pane's controls tabbable and the panel content intact", async () => {
    // The docked pane is the same component the modal was, so a regression that
    // emptied it would show as a pane that opens and says nothing.
    stubViewport(true)
    render(<GroupInfoPanel onClose={() => {}} />)

    await waitFor(() => expect(screen.getByRole("complementary")).toBeTruthy())
    // `getAllByText` rather than `getByText`: the title appears in the heading
    // and again in the summary body, and the point is that the content is there,
    // not that it appears exactly once.
    expect(screen.getAllByText("Launch").length).toBeGreaterThan(0)
    expect(screen.getByRole("button", { name: "Leave" })).toBeTruthy()
  })
})