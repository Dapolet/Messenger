#!/usr/bin/env bash
# Regenerates the packaged app icons from build/icon.svg.
#
# The source of truth is build/icon.svg, a full-bleed copy of the in-app logo
# with its rounded corners squared off. The corners are removed on purpose: macOS
# applies its own squircle mask, while Windows and Linux apply none at all, so a
# pre-rounded source would ship transparent corners on two of the three targets.
#
# Requires macOS (`sips` and `iconutil`). The .ico is assembled by a small
# Python snippet because neither tool writes the Windows container, and an .ico
# may embed PNG data directly, which is what keeps it at a few tens of KB
# instead of the size of its pixels.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
build="$here/build"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

master="$work/bloom-1024.png"

# Rasterize once at the largest size any target needs, then resample. Every size
# is the same artwork at a different resolution rather than an independent
# render, so the iconset cannot drift between platforms.
sips -s format png -z 1024 1024 "$build/icon.svg" --out "$master" >/dev/null

iconset="$work/bloom.iconset"
mkdir -p "$iconset"
# The filenames are part of iconutil's contract, and each maps to one logical
# size at 1x or 2x.
for name in icon_16x16 icon_16x16@2x icon_32x32 icon_32x32@2x \
           icon_128x128 icon_128x128@2x icon_256x256 icon_256x256@2x \
           icon_512x512 icon_512x512@2x; do
  case "$name" in
    icon_16x16) s=16 ;;          icon_16x16@2x) s=32 ;;
    icon_32x32) s=32 ;;          icon_32x32@2x) s=64 ;;
    icon_128x128) s=128 ;;       icon_128x128@2x) s=256 ;;
    icon_256x256) s=256 ;;       icon_256x256@2x) s=512 ;;
    icon_512x512) s=512 ;;       icon_512x512@2x) s=1024 ;;
  esac
  sips -z "$s" "$s" "$master" --out "$iconset/$name.png" >/dev/null
done
iconutil -c icns "$iconset" -o "$build/icon.icns"

sips -s format png -z 512 512 "$master" --out "$build/icon.png" >/dev/null

# Resample each Windows size from the 1024px master rather than stepping down
# from 256, so the small entries are not compounds of an already-resampled image.
for s in 16 24 32 48 64 128 256; do
  sips -s format png -z "$s" "$s" "$master" --out "$work/icon-$s.png" >/dev/null
done

python3 - "$work" "$build/icon.ico" <<'PY'
import pathlib, struct, sys

work = pathlib.Path(sys.argv[1])
out = pathlib.Path(sys.argv[2])

# Windows picks the entry nearest the size it is drawing at, so a single 256px
# entry means the 16px taskbar and the 32px title bar are both downscaled from
# it and look soft. Ship the ladder of sizes Explorer and the shell actually ask
# for. 256 is encoded as a 0 width byte.
sizes = [16, 24, 32, 48, 64, 128, 256]
images = [(s, (work / f"icon-{s}.png").read_bytes()) for s in sizes]

header = struct.pack('<HHH', 0, 1, len(images))
offset = 6 + 16 * len(images)
entries, blobs = b"", b""
for size, png in images:
    entries += struct.pack('<BBBBHHII', size % 256, size % 256, 0, 0, 1, 32, len(png), offset)
    offset += len(png)
    blobs += png

out.write_bytes(header + entries + blobs)
PY

echo "icons written to $build:"
ls -1 "$build" | sed 's/^/  /'
