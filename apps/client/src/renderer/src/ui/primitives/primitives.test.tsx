// @vitest-environment jsdom
/**
 * The primitives' keyboard and focus contracts.
 *
 * These are the behaviours the pre-existing copies of this markup did not have
 * at all: no focus trap, no Escape, no focus restore. Each one below is a
 * regression that the primitive now prevents.
 *
 * Note that nothing here asserts on className. The global focus ring is a CSS
 * rule in style.css and is verified by building, not by a DOM test.
 */
import * as React from "react"
import { afterEach, describe, expect, it, vi } from "vitest"
import { cleanup, fireEvent, render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { Dialog } from "./Dialog"
import { Sheet } from "./Sheet"
import { Menu } from "./Menu"
import { Popover } from "./Popover"
import { IconButton } from "./IconButton"
import { Button } from "./Button"
import { Segmented } from "./Segmented"
import { Switch } from "./Switch"
import { TextArea, TextField } from "./TextField"

afterEach(cleanup)

describe("Dialog", () => {
  it("moves focus into the dialog on open", () => {
    render(
      <Dialog onClose={() => {}} label="Test">
        <button type="button">inside</button>
      </Dialog>,
    )
    expect(document.activeElement?.textContent).toBe("inside")
  })

  it("traps Tab at the last control and wraps to the first", () => {
    render(
      <Dialog onClose={() => {}} label="Test">
        <button type="button">one</button>
        <button type="button">two</button>
      </Dialog>,
    )
    const [one, two] = screen.getAllByRole("button")
    two?.focus()
    expect(document.activeElement).toBe(two)

    // Tab from the last item should wrap to the first rather than escaping.
    fireEvent.keyDown(two as HTMLElement, { key: "Tab" })
    expect(document.activeElement).toBe(one)
  })

  it("traps Shift+Tab at the first control and wraps to the last", () => {
    render(
      <Dialog onClose={() => {}} label="Test">
        <button type="button">one</button>
        <button type="button">two</button>
      </Dialog>,
    )
    const [one, two] = screen.getAllByRole("button")
    one?.focus()
    fireEvent.keyDown(one as HTMLElement, { key: "Tab", shiftKey: true })
    expect(document.activeElement).toBe(two)
  })

  it("closes on Escape", () => {
    const onClose = vi.fn()
    render(
      <Dialog onClose={onClose} label="Test">
        <button type="button">inside</button>
      </Dialog>,
    )
    fireEvent.keyDown(window, { key: "Escape" })
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it("restores focus to the opener on close", () => {
    function Harness() {
      const [open, setOpen] = React.useState(false)
      return (
        <>
          <button type="button" onClick={() => setOpen(true)}>
            open
          </button>
          {open && (
            <Dialog onClose={() => setOpen(false)} label="Test">
              <button type="button">inside</button>
            </Dialog>
          )}
        </>
      )
    }
    render(<Harness />)
    const opener = screen.getByRole("button", { name: "open" })
    opener.focus()
    fireEvent.click(opener)
    expect(document.activeElement?.textContent).toBe("inside")

    fireEvent.keyDown(window, { key: "Escape" })
    expect(document.activeElement).toBe(opener)
  })

  it("exposes a modal dialog with its label", () => {
    render(
      <Dialog onClose={() => {}} label="Group info">
        <button type="button">inside</button>
      </Dialog>,
    )
    const dlg = screen.getByRole("dialog")
    expect(dlg.getAttribute("aria-modal")).toBe("true")
    expect(dlg.getAttribute("aria-label")).toBe("Group info")
  })
})

describe("Sheet", () => {
  // The distinction from Dialog is the whole point of the primitive, so these
  // assert the *negative* space as carefully as the positive: a pane that is
  // merely a Dialog without a scrim would still trap Tab and dismiss on outside
  // click, and would still look like it belonged beside the conversation.
  it("is a complementary region, not a modal dialog", () => {
    render(
      <Sheet onClose={() => {}} label="Group info">
        <button type="button">inside</button>
      </Sheet>,
    )
    const pane = screen.getByRole("complementary", { name: "Group info" })
    // aria-modal is the single attribute that would tell a screen reader the
    // conversation behind is gone, so its absence is asserted directly rather
    // than left to the role query.
    expect(pane.getAttribute("aria-modal")).toBeNull()
    expect(screen.queryByRole("dialog")).toBeNull()
  })

  it("moves focus into the pane on open", () => {
    render(
      <Sheet onClose={() => {}} label="Group info">
        <button type="button">inside</button>
      </Sheet>,
    )
    expect(document.activeElement?.textContent).toBe("inside")
  })

  it("traps Tab within the pane", () => {
    render(
      <Sheet onClose={() => {}} label="Group info">
        <button type="button">one</button>
        <button type="button">two</button>
      </Sheet>,
    )
    const [one, two] = screen.getAllByRole("button")
    two?.focus()
    fireEvent.keyDown(two as HTMLElement, { key: "Tab" })
    expect(document.activeElement).toBe(one)
  })

  it("closes on Escape", () => {
    const onClose = vi.fn()
    render(
      <Sheet onClose={onClose} label="Group info">
        <button type="button">inside</button>
      </Sheet>,
    )
    fireEvent.keyDown(window, { key: "Escape" })
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it("restores focus to the opener on close", () => {
    function Harness() {
      const [open, setOpen] = React.useState(false)
      return (
        <>
          <button type="button" onClick={() => setOpen(true)}>
            open
          </button>
          {open && (
            <Sheet onClose={() => setOpen(false)} label="Group info">
              <button type="button">inside</button>
            </Sheet>
          )}
        </>
      )
    }
    render(<Harness />)
    const opener = screen.getByRole("button", { name: "open" })
    opener.focus()
    fireEvent.click(opener)
    expect(document.activeElement?.textContent).toBe("inside")

    fireEvent.keyDown(window, { key: "Escape" })
    expect(document.activeElement).toBe(opener)
  })

  it("closes on a press outside the pane", () => {
    const onClose = vi.fn()
    render(
      <>
        <button type="button">conversation</button>
        <Sheet onClose={onClose} label="Group info">
          <button type="button">inside</button>
        </Sheet>
      </>,
    )
    fireEvent.mouseDown(screen.getByRole("button", { name: "conversation" }))
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it("does not close on a drag that starts inside the pane", () => {
    // Selecting text inside the pane and letting go over the conversation is one
    // gesture, and the press that starts it is the only press. Dismissal is
    // keyed on mousedown rather than click, so the release outside changes
    // nothing -- which is the point of using mousedown for the outside check and
    // not click, in reverse: it would take a *second* press to dismiss.
    const onClose = vi.fn()
    render(
      <>
        <button type="button">conversation</button>
        <Sheet onClose={onClose} label="Group info">
          <button type="button">inside</button>
        </Sheet>
      </>,
    )
    const inside = screen.getByRole("button", { name: "inside" })
    fireEvent.mouseDown(inside)
    fireEvent.mouseUp(screen.getByRole("button", { name: "conversation" }))
    expect(onClose).not.toHaveBeenCalled()
  })

  it("still closes on the next press outside after a drag", () => {
    // The other half of the same contract: the drag must not disable dismissal.
    // A stale "already dismissed" flag would leave the pane stuck open.
    const onClose = vi.fn()
    render(
      <>
        <button type="button">conversation</button>
        <Sheet onClose={onClose} label="Group info">
          <button type="button">inside</button>
        </Sheet>
      </>,
    )
    fireEvent.mouseDown(screen.getByRole("button", { name: "inside" }))
    fireEvent.mouseUp(screen.getByRole("button", { name: "conversation" }))
    fireEvent.mouseDown(screen.getByRole("button", { name: "conversation" }))
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it("leaves the conversation reachable by pointer", () => {
    // Not an assertion about anything jsdom can measure -- a click through is
    // never simulated by the test environment. It records the intent: the pane
    // sets no scrim and nothing stops the click, so a press beside it lands on
    // the conversation rather than being swallowed.
    const { container } = render(
      <Sheet onClose={() => {}} label="Group info">
        <button type="button">inside</button>
      </Sheet>,
    )
    expect(container.querySelector(".fixed")).toBeNull()
  })
})

describe("IconButton", () => {
  it("requires and applies an accessible name", () => {
    render(
      <IconButton label="Close dialog" onClick={() => {}}>
        <svg data-testid="glyph" />
      </IconButton>,
    )
    expect(screen.getByRole("button", { name: "Close dialog" })).toBeTruthy()
  })

  it("actually renders the icon child", () => {
    // Regression: `children` was destructured but dropped, leaving an empty
    // <button>. Asserting on the accessible name did not catch it, because the
    // name comes from aria-label and does not depend on the child rendering.
    render(
      <IconButton label="Close" onClick={() => {}}>
        <svg data-testid="glyph" />
      </IconButton>,
    )
    expect(screen.getByTestId("glyph")).toBeTruthy()
  })

  it("is not focusable when disabled", () => {
    render(
      <IconButton label="Close" disabled>
        <svg />
      </IconButton>,
    )
    expect((screen.getByRole("button") as HTMLButtonElement).disabled).toBe(true)
  })
})

describe("Button", () => {
  it("renders its text child", () => {
    render(<Button onClick={() => {}}>Send message</Button>)
    expect(screen.getByRole("button", { name: "Send message" })).toBeTruthy()
  })

  it("calls onClick and honours type=submit", () => {
    const onClick = vi.fn()
    const { rerender } = render(
      <Button type="button" onClick={onClick}>
        One
      </Button>,
    )
    fireEvent.click(screen.getByRole("button"))
    expect(onClick).toHaveBeenCalledTimes(1)

    rerender(
      <Button type="submit" onClick={onClick}>
        One
      </Button>,
    )
    expect(screen.getByRole("button").getAttribute("type")).toBe("submit")
  })
})

describe("Segmented", () => {
  it("is a radiogroup with exactly one checked option and one tab stop", () => {
    render(
      <Segmented
        label="Appearance"
        value="light"
        onChange={() => {}}
        options={[
          { value: "system", label: "System" },
          { value: "light", label: "Light" },
          { value: "dark", label: "Dark" },
        ]}
      />,
    )
    const group = screen.getByRole("radiogroup", { name: "Appearance" })
    expect(group).toBeTruthy()

    const radios = screen.getAllByRole("radio")
    expect(radios).toHaveLength(3)
    // The old markup used aria-pressed on independent buttons; a radiogroup has
    // exactly one checked.
    expect(radios.filter((r) => r.getAttribute("aria-checked") === "true")).toHaveLength(1)
    // Only the checked option is tabbable, so Tab leaves the group.
    expect(radios.filter((r) => r.getAttribute("tabindex") === "0")).toHaveLength(1)
  })

  it("moves selection with arrow keys and wraps", () => {
    const seen: string[] = []
    function Harness() {
      const [v, setV] = React.useState("a")
      return (
        <Segmented
          label="Choice"
          value={v}
          onChange={(x) => {
            seen.push(x)
            setV(x)
          }}
          options={[
            { value: "a", label: "A" },
            { value: "b", label: "B" },
          ]}
        />
      )
    }
    render(<Harness />)
    const group = screen.getByRole("radiogroup")
    fireEvent.keyDown(group, { key: "ArrowRight" })
    expect(seen).toEqual(["b"])
    fireEvent.keyDown(group, { key: "ArrowRight" })
    expect(seen).toEqual(["b", "a"])
    fireEvent.keyDown(group, { key: "ArrowLeft" })
    expect(seen).toEqual(["b", "a", "b"])
  })
})

describe("TextField", () => {
  it("associates the label with the input and describes the hint", () => {
    render(
      <TextField
        label="Display name"
        hint="Shown to everyone"
        value="ada"
        onChange={() => {}}
      />,
    )
    const input = screen.getByLabelText("Display name") as HTMLInputElement
    expect(input.value).toBe("ada")
    expect(input.getAttribute("aria-describedby")).toBeTruthy()
  })

  it("marks the field invalid and prefers the error over the hint", () => {
    render(
      <TextField
        label="Username"
        hint="Letters only"
        error="Taken"
        value="ada"
        onChange={() => {}}
      />,
    )
    const input = screen.getByLabelText("Username")
    expect(input.getAttribute("aria-invalid")).toBe("true")
    const described = input.getAttribute("aria-describedby")
    expect(described).toBeTruthy()
    // The described element should be the error, not the stale hint.
    expect(document.getElementById(described as string)?.textContent).toBe("Taken")
  })
})

describe("TextArea", () => {
  it("associates the label with the field and reports edits", () => {
    const onChange = vi.fn()
    render(<TextArea label="Bio" value="" onChange={onChange} />)
    const field = screen.getByLabelText("Bio")
    expect(field.tagName).toBe("TEXTAREA")
    fireEvent.change(field, { target: { value: "new bio" } })
    expect(onChange).toHaveBeenCalledWith("new bio")
  })
})

describe("Switch", () => {
  it("is a switch with its checked state in aria-checked", () => {
    render(<Switch checked={false} onChecked={() => {}} ariaLabel="Push notifications" />)
    const control = screen.getByRole("switch", { name: "Push notifications" })
    expect(control.getAttribute("aria-checked")).toBe("false")
  })

  it("reports state changes through onChecked", () => {
    const onChecked = vi.fn()
    render(<Switch checked={false} onChecked={onChecked} ariaLabel="Push notifications" />)
    fireEvent.click(screen.getByRole("switch", { name: "Push notifications" }))
    expect(onChecked).toHaveBeenCalledTimes(1)
  })

  it("is not toggled when disabled", () => {
    const onChecked = vi.fn()
    render(<Switch checked onChecked={onChecked} ariaLabel="Push" disabled />)
    const control = screen.getByRole("switch", { name: "Push" })
    expect((control as HTMLButtonElement).disabled).toBe(true)
    fireEvent.click(control)
    expect(onChecked).not.toHaveBeenCalled()
  })
})

describe("Menu", () => {
  it("opens on click, exposes menu semantics, and closes on Escape", () => {
    render(
      <Menu trigger={(p) => <button type="button" {...p}>menu</button>}>
        <button type="button" role="menuitem">
          one
        </button>
      </Menu>,
    )
    const trigger = screen.getByRole("button", { name: "menu" })
    expect(trigger.getAttribute("aria-expanded")).toBe("false")
    expect(trigger.getAttribute("aria-haspopup")).toBe("menu")

    fireEvent.click(trigger)
    expect(screen.getByRole("menu")).toBeTruthy()
    expect(trigger.getAttribute("aria-expanded")).toBe("true")
    // Focus should have moved into the list.
    expect(document.activeElement?.textContent).toBe("one")

    fireEvent.keyDown(window, { key: "Escape" })
    expect(screen.queryByRole("menu")).toBeNull()
  })

  it("moves between items with arrow keys", () => {
    render(
      <Menu trigger={(p) => <button type="button" {...p}>menu</button>}>
        <button type="button">one</button>
        <button type="button">two</button>
        <button type="button">three</button>
      </Menu>,
    )
    fireEvent.click(screen.getByRole("button", { name: "menu" }))
    const items = Array.from(document.querySelectorAll<HTMLElement>('[role="menu"] button'))
    expect(items).toHaveLength(3)

    const menu = screen.getByRole("menu")
    fireEvent.keyDown(menu, { key: "ArrowDown" })
    expect(document.activeElement?.textContent).toBe("two")
    fireEvent.keyDown(menu, { key: "End" })
    expect(document.activeElement?.textContent).toBe("three")
    fireEvent.keyDown(menu, { key: "Home" })
    expect(document.activeElement?.textContent).toBe("one")
  })

  it("closes itself when an item is chosen", () => {
    // Regression risk: a menu item that opens a dialog would otherwise leave
    // the menu mounted underneath it.
    const onPick = vi.fn()
    render(
      <Menu trigger={(p) => <button type="button" {...p}>menu</button>}>
        <Menu.Item onClick={onPick}>Share</Menu.Item>
      </Menu>,
    )
    fireEvent.click(screen.getByRole("button", { name: "menu" }))
    fireEvent.click(screen.getByRole("menuitem", { name: "Share" }))
    expect(onPick).toHaveBeenCalledTimes(1)
    expect(screen.queryByRole("menu")).toBeNull()
  })

  it("runs an item's action on a real pointer press", async () => {
    // This is the gesture that broke the "New group" item, and `fireEvent.click`
    // above cannot catch it: it dispatches a lone `click` with no preceding
    // `mousedown`, so it never exercises the outside-press listener. The panel
    // used to be treated as outside the trigger, so the press dismissed the menu
    // on `mousedown`, which unmounted the item before its `click` could bubble
    // to the React root -- and `onClick` never ran. Only a press that carries
    // the full mousedown/mouseup/click sequence reproduces that.
    const user = userEvent.setup()
    const onPick = vi.fn()
    render(
      <Menu trigger={(p) => <button type="button" {...p}>menu</button>}>
        <Menu.Item onClick={onPick}>Share</Menu.Item>
      </Menu>,
    )
    await user.click(screen.getByRole("button", { name: "menu" }))
    await user.click(screen.getByRole("menuitem", { name: "Share" }))
    expect(onPick).toHaveBeenCalledTimes(1)
    expect(screen.queryByRole("menu")).toBeNull()
  })

  it("runs an item's action that opens a dialog, and leaves no menu behind", async () => {
    // The exact reported failure: the "New group" item mounts a dialog.
    const user = userEvent.setup()
    function Harness() {
      const [open, setOpen] = React.useState(false)
      return (
        <>
          {open && <div role="dialog">new group form</div>}
          <Menu trigger={(p) => <button type="button" {...p}>menu</button>}>
            <Menu.Item onClick={() => setOpen(true)}>New group</Menu.Item>
          </Menu>
        </>
      )
    }
    render(<Harness />)
    await user.click(screen.getByRole("button", { name: "menu" }))
    await user.click(screen.getByRole("menuitem", { name: "New group" }))
    expect(screen.getByRole("dialog")).toBeTruthy()
    // The menu must be gone, or it renders over the dialog's scrim.
    expect(screen.queryByRole("menu")).toBeNull()
  })

  it("still dismisses on a press outside the menu", async () => {
    const user = userEvent.setup()
    render(
      <>
        <button type="button">elsewhere</button>
        <Menu trigger={(p) => <button type="button" {...p}>menu</button>}>
          <Menu.Item onClick={() => {}}>Share</Menu.Item>
        </Menu>
      </>,
    )
    await user.click(screen.getByRole("button", { name: "menu" }))
    expect(screen.getByRole("menu")).toBeTruthy()
    await user.click(screen.getByRole("button", { name: "elsewhere" }))
    expect(screen.queryByRole("menu")).toBeNull()
  })
})

describe("IconButton ref forwarding", () => {
  it("hands the trigger node to the parent so a menu can own it", () => {
    let node: HTMLButtonElement | null = null
    render(
      <IconButton
        label="Attach"
        ref={(el) => {
          node = el
        }}
      >
        <svg />
      </IconButton>,
    )
    expect(node).toBeInstanceOf(HTMLButtonElement)
  })
})

describe("Popover", () => {
  it("exposes dialog semantics without menu semantics", () => {
    // The emoji picker holds a tablist and a grid; role=menu would be wrong.
    render(
      <Popover
        open
        onOpenChange={() => {}}
        label="Emoji"
        trigger={(p) => <button type="button" {...p}>emoji</button>}
      >
        <div role="tablist">
          <button role="tab" aria-selected>
            emoji
          </button>
        </div>
      </Popover>,
    )
    expect(screen.getByRole("dialog", { name: "Emoji" })).toBeTruthy()
    expect(screen.queryByRole("menu")).toBeNull()
    expect(screen.getByRole("tab")).toBeTruthy()
  })

  it("toggles from the trigger and closes on Escape", () => {
    const changes: boolean[] = []
    function Harness() {
      const [open, setOpen] = React.useState(false)
      return (
        <Popover
          open={open}
          onOpenChange={(v) => {
            changes.push(v)
            setOpen(v)
          }}
          label="Emoji"
          trigger={(p) => <button type="button" {...p}>emoji</button>}
        >
          <button>inner</button>
        </Popover>
      )
    }
    render(<Harness />)
    fireEvent.click(screen.getByRole("button", { name: "emoji" }))
    expect(changes).toEqual([true])
    expect(screen.getByRole("dialog", { name: "Emoji" })).toBeTruthy()

    fireEvent.keyDown(window, { key: "Escape" })
    expect(screen.queryByRole("dialog")).toBeNull()
  })

  it("stays open when something inside the panel is pressed", async () => {
    // Same defect as Menu: the panel is a sibling of the trigger, so scoping the
    // outside-press listener to the trigger made every press inside the panel --
    // picking an emoji, switching a tab -- dismiss the popover on `mousedown`.
    const user = userEvent.setup()
    function Harness() {
      const [open, setOpen] = React.useState(false)
      return (
        <Popover
          open={open}
          onOpenChange={setOpen}
          label="Emoji"
          trigger={(p) => <button type="button" {...p}>emoji</button>}
        >
          <button>inner</button>
        </Popover>
      )
    }
    render(<Harness />)
    await user.click(screen.getByRole("button", { name: "emoji" }))
    expect(screen.getByRole("dialog", { name: "Emoji" })).toBeTruthy()

    await user.click(screen.getByRole("button", { name: "inner" }))
    expect(screen.getByRole("dialog", { name: "Emoji" })).toBeTruthy()
  })

  it("still dismisses on a press outside", async () => {
    const user = userEvent.setup()
    function Harness() {
      const [open, setOpen] = React.useState(false)
      return (
        <>
          <button type="button">elsewhere</button>
          <Popover
            open={open}
            onOpenChange={setOpen}
            label="Emoji"
            trigger={(p) => <button type="button" {...p}>emoji</button>}
          >
            <button>inner</button>
          </Popover>
        </>
      )
    }
    render(<Harness />)
    await user.click(screen.getByRole("button", { name: "emoji" }))
    expect(screen.getByRole("dialog", { name: "Emoji" })).toBeTruthy()
    await user.click(screen.getByRole("button", { name: "elsewhere" }))
    expect(screen.queryByRole("dialog")).toBeNull()
  })
})
