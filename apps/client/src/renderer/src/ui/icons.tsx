import type { JSX, ReactNode } from "react"

type IconProps = { className?: string }

function base(className?: string): string {
  return className ?? "w-5 h-5"
}

function Svg({
  className,
  children,
}: {
  className?: string
  children: ReactNode
}) {
  return (
    <svg
      className={base(className)}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth={2}
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      {children}
    </svg>
  )
}

export const SearchIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <>
      <circle cx="11" cy="11" r="7" />
      <path d="m21 21-4.3-4.3" />
    </>
  </Svg>
)

export const SendIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <>
      <path d="M22 2 11 13" />
      <path d="M22 2 15 22l-4-9-9-4Z" />
    </>
  </Svg>
)

export const PaperclipIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <>
      <path d="m21.44 11.05-9.19 9.19a6 6 0 0 1-8.49-8.49l8.57-8.57A4 4 0 1 1 18 8.84l-8.59 8.57a2 2 0 0 1-2.83-2.83l8.49-8.48" />
    </>
  </Svg>
)

export const CheckIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <path d="M20 6 9 17l-5-5" />
  </Svg>
)

export const DoubleCheckIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <>
      <path d="m2 13 4 4L15 8" />
      <path d="m10 13 4 4L22 7" />
    </>
  </Svg>
)

export const ChevronLeftIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <path d="m15 18-6-6 6-6" />
  </Svg>
)

export const ChevronRightIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <path d="m9 18 6-6-6-6" />
  </Svg>
)

export const MenuIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <>
      <path d="M4 6h16" />
      <path d="M4 12h16" />
      <path d="M4 18h16" />
    </>
  </Svg>
)

export const PinIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <>
      <path d="M12 17v5" />
      <path d="M8 3h8v6a4 4 0 0 0 2 3.5V14H6v-1.5A4 4 0 0 0 8 9V3Z" />
    </>
  </Svg>
)

export const BookmarkIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <path d="M6 4a2 2 0 0 1 2-2h8a2 2 0 0 1 2 2v18l-6-4-6 4V4Z" />
  </Svg>
)

export const ArchiveIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <>
      <rect x="3" y="4" width="18" height="4" rx="1" />
      <path d="M5 8v10a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8" />
      <path d="M10 12h4" />
    </>
  </Svg>
)

export const BackIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <path d="M19 12H5" />
    <path d="m12 19-7-7 7-7" />
  </Svg>
)

export const CloseIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <path d="M18 6 6 18" />
    <path d="m6 6 12 12" />
  </Svg>
)

export const LogoutIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <>
      <path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4" />
      <path d="m16 17 5-5-5-5" />
      <path d="M21 12H9" />
    </>
  </Svg>
)

export const WifiOffIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <>
      <path d="M2 8.8a16 16 0 0 1 5-3.2" />
      <path d="M5.5 12.4A11 11 0 0 1 12 10" />
      <path d="M12 17h.01" />
      <path d="M2 2l20 20" />
      <path d="M8.5 16a5 5 0 0 1 3.5-1.5" />
    </>
  </Svg>
)

export const DotsIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <>
      <circle cx="12" cy="12" r="1" fill="currentColor" />
      <circle cx="19" cy="12" r="1" fill="currentColor" />
      <circle cx="5" cy="12" r="1" fill="currentColor" />
    </>
  </Svg>
)

export const RetryIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <>
      <path d="M3 12a9 9 0 1 0 9-9 9.75 9.75 0 0 0-6.74 2.74L3 8" />
      <path d="M3 3v5h5" />
    </>
  </Svg>
)

export const EditIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <>
      <path d="M17 3a2.8 2.8 0 0 1 4 4L7.5 20.5 2 22l1.5-5.5Z" />
      <path d="m15 5 4 4" />
    </>
  </Svg>
)

export const TrashIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <>
      <path d="M3 6h18" />
      <path d="M19 6v14a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V6" />
      <path d="M8 6V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2" />
      <path d="M10 11v6" />
      <path d="M14 11v6" />
    </>
  </Svg>
)

export const BellIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <>
      <path d="M6 8a6 6 0 0 1 12 0c0 7 3 9 3 9H3s3-2 3-9" />
      <path d="M10.3 21a1.94 1.94 0 0 0 3.4 0" />
    </>
  </Svg>
)

export const ChatIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <>
      <path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2Z" />
      <path d="M8 9h8" />
      <path d="M8 13h5" />
    </>
  </Svg>
)

export const GearIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <>
      <circle cx="12" cy="12" r="3" />
      <path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 1 1-4 0v-.09a1.65 1.65 0 0 0-1-1.51 1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82V9a1.65 1.65 0 0 0-1.51-1H3a2 2 0 1 1 0-4h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 1 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 1 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1Z" />
    </>
  </Svg>
)

export const ReplyIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <polyline points="9 17 4 12 9 7" />
    <path d="M20 18v-2a4 4 0 0 0-4-4H4" />
  </Svg>
)

export const ForwardIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <path d="M4 12h13M13 6l6 6-6 6" />
  </Svg>
)

export const ContactsIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <path d="M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2" />
    <circle cx="9" cy="7" r="4" />
    <path d="M22 21v-2a4 4 0 0 0-3-3.87" />
    <path d="M16 3.13a4 4 0 0 1 0 7.75" />
  </Svg>
)

export const MicIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <path d="M12 2a3 3 0 0 0-3 3v7a3 3 0 0 0 6 0V5a3 3 0 0 0-3-3Z" />
    <path d="M19 10v2a7 7 0 0 1-14 0v-2" />
    <line x1="12" y1="19" x2="12" y2="22" />
  </Svg>
)

export const VideoIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <rect x="2" y="6" width="13" height="12" rx="2.5" />
    <path d="m15 10.5 6-3.2v9.4l-6-3.2z" />
  </Svg>
)

export const MapPinIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <path d="M20 10c0 6-8 12-8 12s-8-6-8-12a8 8 0 0 1 16 0Z" />
    <circle cx="12" cy="10" r="3" />
  </Svg>
)

export const PollIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <line x1="18" y1="20" x2="18" y2="10" />
    <line x1="12" y1="20" x2="12" y2="4" />
    <line x1="6" y1="20" x2="6" y2="14" />
  </Svg>
)

export const StickerIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <path d="M15 3H6a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h6.5" />
    <path d="M15 3a3 3 0 0 1 3 3v6" />
    <path d="M21 12v6a3 3 0 0 1-3 3h-1" />
    <path d="M9 9h.01" />
    <path d="M13 9h.01" />
  </Svg>
)

export const PersonIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <circle cx="12" cy="8" r="4" />
    <path d="M5.5 21a6.5 6.5 0 0 1 13 0" />
  </Svg>
)

export const ImageIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <rect x="3" y="3" width="18" height="18" rx="2" />
    <circle cx="9" cy="9" r="2" />
    <path d="m21 15-3.5-3.5a2 2 0 0 0-2.8 0L6 20" />
  </Svg>
)

export const FileIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8Z" />
    <path d="M14 2v6h6" />
  </Svg>
)

export const DownloadIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <path d="M12 3v12" />
    <path d="m7 10 5 5 5-5" />
    <path d="M5 21h14" />
  </Svg>
)

export const SmileIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <circle cx="12" cy="12" r="10" />
    <path d="M8 14a4 4 0 0 0 8 0" />
    <line x1="9" y1="9" x2="9.01" y2="9" />
    <line x1="15" y1="9" x2="15.01" y2="9" />
  </Svg>
)

export const PlayIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <polygon points="6 3 20 12 6 21 6 3" fill="currentColor" stroke="none" />
  </Svg>
)

export const PauseIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <rect x="6" y="4" width="4" height="16" rx="1" fill="currentColor" stroke="none" />
    <rect x="14" y="4" width="4" height="16" rx="1" fill="currentColor" stroke="none" />
  </Svg>
)

export const CopyIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <rect x="9" y="9" width="13" height="13" rx="2" />
    <path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1" />
  </Svg>
)

export const SakuraBonsaiLogo = ({ className }: IconProps) => (
  <img
    src="/sakura-bonsai.svg"
    alt=""
    aria-hidden="true"
    className={base(className)}
  />
)

export const MonitorIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <>
      <rect x="3" y="4" width="18" height="13" rx="2" />
      <path d="M8 21h8" />
      <path d="M12 17v4" />
    </>
  </Svg>
)

export const SunIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <>
      <circle cx="12" cy="12" r="4" />
      <path d="M12 2v2" />
      <path d="M12 20v2" />
      <path d="m4.93 4.93 1.41 1.41" />
      <path d="m17.66 17.66 1.41 1.41" />
      <path d="M2 12h2" />
      <path d="M20 12h2" />
      <path d="m6.34 17.66-1.41 1.41" />
      <path d="m19.07 4.93-1.41 1.41" />
    </>
  </Svg>
)

export const MoonIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <path d="M12 3a6 6 0 0 0 9 9 9 9 0 1 1-9-9Z" />
  </Svg>
)

export const BellOffIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <>
      <path d="M18.5 12.5a6.5 6.5 0 0 0 .5-2.5 7 7 0 0 0-5.5-6.8V2.5a1.5 1.5 0 0 0-3 0v.7" />
      <path d="M6.3 8A6.6 6.6 0 0 0 6 10c0 7-3 9-3 9h13" />
      <path d="M10.3 21a1.94 1.94 0 0 0 3.4 0" />
      <path d="m2 2 20 20" />
    </>
  </Svg>
)

export const PlusIcon = ({ className }: IconProps) => (
  <Svg className={className}>
    <path d="M12 5v14M5 12h14" />
  </Svg>
)