import { useTranslation } from "react-i18next"
import { playback, playbackStore, useStore } from "../stores"
import { fmtDuration } from "./conversation/format"
import * as I from "./icons"
import { IconButton } from "./primitives"

/**
 * The media playback strip, rendered inside the open chat window (under the
 * conversation header). It appears whenever a voice message or round video is
 * on a playback surface and clears when playback stops, so it is both the
 * transport (volume, prev/next) and the way to cut a clip off without hunting
 * for the bubble that started it.
 */
export function NowPlayingBar() {
  const { t } = useTranslation()
  const st = useStore(playbackStore)
  if (!st.track) return null
  const muted = st.volume <= 0
  const single = st.playlist.length < 2
  return (
    <div className="animate-rise-in flex h-12 shrink-0 items-center gap-3 border-b border-border bg-elevated px-4">
      <div className="min-w-0 flex-1">
        <div className="truncate text-body font-medium leading-tight text-text">{st.track.title}</div>
        <div className="text-micro tabular-nums text-muted">
          {fmtDuration(st.elapsedMs)} / {fmtDuration(st.track.durationMs)}
        </div>
      </div>

      <IconButton
        size="sm"
        label={t("conv.previousTrack")}
        onClick={() => playback.skip(-1)}
        disabled={single}
      >
        <I.SkipBackIcon className="h-4 w-4" />
      </IconButton>

      <IconButton
        size="sm"
        label={st.playing ? t("conv.pauseTrack") : t("conv.playTrack")}
        onClick={() => playback.toggle()}
        variant="subtle"
      >
        {st.playing ? <I.PauseIcon className="h-4.5 w-4.5" /> : <I.PlayIcon className="h-4.5 w-4.5" />}
      </IconButton>

      <IconButton
        size="sm"
        label={t("conv.nextTrack")}
        onClick={() => playback.skip(1)}
        disabled={single}
      >
        <I.SkipForwardIcon className="h-4 w-4" />
      </IconButton>

      <div className="flex items-center gap-1.5">
        <IconButton
          size="sm"
          label={muted ? t("conv.unmute") : t("conv.mute")}
          onClick={() => playback.setVolume(muted ? 1 : 0)}
        >
          {muted ? <I.VolumeMuteIcon className="h-4 w-4" /> : <I.VolumeIcon className="h-4 w-4" />}
        </IconButton>
        <input
          type="range"
          min={0}
          max={1}
          step={0.05}
          value={st.volume}
          onChange={(e) => playback.setVolume(Number(e.target.value))}
          aria-label={t("conv.volume")}
          className="h-1 w-24"
          style={{ accentColor: "var(--color-accent)" }}
        />
      </div>

      <IconButton
        size="sm"
        variant="danger"
        label={t("conv.stopPlayback")}
        onClick={() => playback.stop()}
      >
        <I.CloseIcon className="h-4 w-4" />
      </IconButton>
    </div>
  )
}