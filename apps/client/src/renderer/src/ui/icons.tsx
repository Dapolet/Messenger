/**
 * The app's icon set, backed by Phosphor.
 *
 * Every icon is exported under the same `FooIcon` name it always had, so the
 * 93 call sites across nine files read `import * as I from "./icons"` and are
 * untouched by the swap. That is deliberate: the point of this module is the
 * set, not the names.
 *
 * Three rules hold the set together:
 *
 * - One weight. Everything is `regular`, so a single edit here changes all 39
 *   icons at once and none can drift out of step. Media transport controls are
 *   the one exception -- `Play` and `Pause` are `fill`, because a solid triangle
 *   is what a transport control has always been. That is a hierarchy level of
 *   its own, not a mix.
 * - Decorative by default. Phosphor does not set `aria-hidden` itself, so this
 *   module does. An icon that carries meaning gets its accessible name on the
 *   surrounding control (`aria-label` on the button), which is where it belongs;
 *   a control that only shows the icon is the common case here, and 81 of 93
 *   usages pass nothing but a className.
 * - Sizing is the caller's job. The wrapper only supplies a 20px default for
 *   the dozen call sites that pass no className, matching the previous
 *   `w-5 h-5` fallback. Actual sizes in use are 12 / 14 / 16 / 18 / 20 / 44px.
 */
import type { Icon as PhosphorIcon, IconWeight } from "@phosphor-icons/react"
import {
  Archive,
  ArrowBendUpLeft,
  ArrowBendUpRight,
  ArrowClockwise,
  ArrowDown,
  ArrowLeft,
  ArrowUp,
  Bell,
  BellSlash,
  Bookmark,
  CaretLeft,
  CaretRight,
  ChartBar,
  ChatCircleDots,
  Check,
  Checks,
  Copy,
  DotsThree,
  File,
  Gear,
  Image,
  Laptop,
  Lock,
  List,
  MagnifyingGlass,
  MapPin,
  Microphone,
  Monitor,
  Moon,
  Paperclip,
  PaperPlaneRight,
  Pause,
  PencilSimple,
  Play,
  Plus,
  PushPin,
  Robot,
  SignOut,
  SkipBack,
  SkipForward,
  Smiley,
  SpeakerHigh,
  SpeakerSlash,
  Sticker,
  Sun,
  Trash,
  UserCircle,
  Users,
  VideoCamera,
  WifiSlash,
  X,
} from "@phosphor-icons/react"

type IconProps = { className?: string }

/** The one weight the whole set renders at. */
const WEIGHT: IconWeight = "regular"

function icon(Component: PhosphorIcon, weight: IconWeight = WEIGHT) {
  return function Icon({ className }: IconProps) {
    return (
      <Component
        className={className ?? "h-5 w-5"}
        weight={weight}
        aria-hidden="true"
      />
    )
  }
}

export const SearchIcon = icon(MagnifyingGlass)
export const SendIcon = icon(PaperPlaneRight)
export const PaperclipIcon = icon(Paperclip)
export const CheckIcon = icon(Check)
export const DoubleCheckIcon = icon(Checks)
export const ArrowUpIcon = icon(ArrowUp)
export const ArrowDownIcon = icon(ArrowDown)
export const ChevronLeftIcon = icon(CaretLeft)
export const ChevronRightIcon = icon(CaretRight)
export const MenuIcon = icon(List)
export const PinIcon = icon(PushPin)
export const BookmarkIcon = icon(Bookmark)
export const ArchiveIcon = icon(Archive)
export const BackIcon = icon(ArrowLeft)
export const CloseIcon = icon(X)
export const LogoutIcon = icon(SignOut)
export const WifiOffIcon = icon(WifiSlash)
export const DotsIcon = icon(DotsThree)
export const RetryIcon = icon(ArrowClockwise)
export const EditIcon = icon(PencilSimple)
export const TrashIcon = icon(Trash)
export const BellIcon = icon(Bell)
export const ChatIcon = icon(ChatCircleDots)
export const GearIcon = icon(Gear)
export const ReplyIcon = icon(ArrowBendUpLeft)
export const ForwardIcon = icon(ArrowBendUpRight)
export const ContactsIcon = icon(Users)
export const MicIcon = icon(Microphone)
export const VideoIcon = icon(VideoCamera)
export const MapPinIcon = icon(MapPin)
export const PollIcon = icon(ChartBar)
export const StickerIcon = icon(Sticker)
export const PersonIcon = icon(UserCircle)
export const ImageIcon = icon(Image)
export const FileIcon = icon(File)
export const DownloadIcon = icon(ArrowDown)
export const SmileIcon = icon(Smiley)
export const PlayIcon = icon(Play, "fill")
export const PauseIcon = icon(Pause, "fill")
export const SkipBackIcon = icon(SkipBack, "fill")
export const SkipForwardIcon = icon(SkipForward, "fill")
export const VolumeIcon = icon(SpeakerHigh)
export const VolumeMuteIcon = icon(SpeakerSlash)
export const CopyIcon = icon(Copy)
export const MonitorIcon = icon(Monitor)
export const SunIcon = icon(Sun)
export const MoonIcon = icon(Moon)
export const LockIcon = icon(Lock)
export const LaptopIcon = icon(Laptop)
export const BellOffIcon = icon(BellSlash)
export const PlusIcon = icon(Plus)
export const RobotIcon = icon(Robot)

/** Brand mark. Not a Phosphor icon and never will be -- the official asset is
 * shipped unmodified so it keeps its proportions and clear space.
 *
 * It is loaded through an `<img>` rather than inlined, which matters for this
 * asset specifically: it carries nine `<defs>` ids (`bgGrad`, `goo`, `petal`,
 * ...), and inlining the same SVG twice in one document would make the second
 * copy resolve every `url(#...)` and `href="#..."` against the first copy's
 * definitions. An `<img>` gives each instance its own document and sidesteps
 * that entirely. */
export const SakuraLogo = ({ className }: IconProps) => (
  <img
    src="/sakura-tree.svg"
    alt=""
    aria-hidden="true"
    className={className ?? "h-5 w-5"}
  />
)
