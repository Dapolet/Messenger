/**
 * The primitive layer.
 *
 * Nothing outside `ui/primitives/` should be assembling a dialog scrim, an
 * icon-only button, a labelled input or a popover out of raw utility classes.
 * The copies of those patterns that predate this directory are the reason the
 * app had seven dialogs with no focus trap and fifteen close buttons at three
 * different sizes.
 *
 * All styling resolves through the tokens in `style.css`; no component here
 * contains a colour literal.
 */
export { Dialog, Scrim } from "./Dialog"
export { Sheet } from "./Sheet"
export { Button } from "./Button"
export { IconButton } from "./IconButton"
export { TextField, TextArea } from "./TextField"
export { Segmented } from "./Segmented"
export { Switch } from "./Switch"
export type { SegmentedOption } from "./Segmented"
export { Menu } from "./Menu"
export { Popover } from "./Popover"
export { useFocusTrap, useEscape, useDismissOnOutside, focusableWithin } from "./focus"
