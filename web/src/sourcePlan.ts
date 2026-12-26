import { playbackURL } from "./playbackURL";
import { playbackWindowStart } from "./playbackWindow";
import type { PlaybackMode } from "./playerTypes";

/** How a source reaches the player, before deciding the exact container. */
export type Delivery = "adaptive" | "native-hls" | "original";

export function deliveryOf(mode: PlaybackMode): Delivery {
  if (mode === "adaptive" || mode === "native-hls") return mode;
  return "original";
}

export interface SourceRequest {
  delivery: Delivery;
  target: number;
  generation: number;
  mediaBase: string;
  sessionId: string;
  playbackToken: string;
  color: "hdr" | "sdr";
  audio?: number;
  copyMP3: boolean;
  /** Container for Original, best first. */
  original: "original-hls" | "original-direct" | "original-remux";
}

/** Everything that differs between the ways of opening a source. */
export interface SourcePlan {
  mode: PlaybackMode;
  url: string;
  /** Programme time where the source begins. */
  offset: number;
  /** Whether hls.js plays it, or the media element by itself. */
  hls: boolean;
  /** Whether the whole programme is available, so seeks never reopen it. */
  seekable: boolean;
}

/** Decides what to load to play a programme from one position. */
export function planSource(request: SourceRequest): SourcePlan {
  const mode =
    request.delivery === "original" ? request.original : request.delivery;
  const adaptive = request.delivery !== "original";
  const offset =
    mode === "original-direct"
      ? 0
      : adaptive
        ? playbackWindowStart(request.target)
        : request.target;

  const query = new URLSearchParams({ session: request.sessionId });
  if (mode !== "original-direct") {
    if (mode !== "original-remux")
      query.set("generation", String(request.generation));
    if (offset > 0) query.set("start", offset.toFixed(3));
    if (adaptive) query.set("color", request.color);
    if (request.audio !== undefined) query.set("audio", String(request.audio));
    if (request.copyMP3) query.set("audioMode", "copy");
  }
  const path = {
    adaptive: "hls/master.m3u8",
    "native-hls": "hls/master.m3u8",
    "original-hls": "hls/original/master.m3u8",
    "original-remux": "remux.mp4",
    "original-direct": "original",
  }[mode];
  return {
    mode,
    url: playbackURL(
      `${request.mediaBase}/${path}?${query}`,
      request.playbackToken,
    ),
    offset,
    hls: mode === "adaptive" || mode === "original-hls",
    seekable: mode === "original-direct",
  };
}
