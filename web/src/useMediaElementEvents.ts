import { onScopeDispose, type Ref } from "vue";
import type { PlarrEventType } from "./protocol";
import type { PlaybackSession } from "./usePlaybackSession";
import type { PlayerTimeline } from "./usePlayerTimeline";

export interface MediaElementEventsOptions {
  playing: Ref<boolean>;
  session: Pick<
    PlaybackSession,
    | "mediaPaused"
    | "mediaPlaying"
    | "mediaReady"
    | "mediaWaiting"
    | "undecodable"
    | "fail"
  >;
  timeline: Pick<
    PlayerTimeline,
    "current" | "duration" | "followElement" | "pending" | "updateBuffered"
  >;
  room: { mediaReady: () => void; mediaWaiting: () => void };
  host: {
    send: (type: PlarrEventType, payload?: Record<string, unknown>) => void;
    startHeartbeat: () => void;
    stopHeartbeat: () => void;
  };
  onMetadata: () => void;
  onVolumeChange: () => void;
}

const MEDIA_ERR_DECODE = 3;
const MEDIA_ERR_SRC_NOT_SUPPORTED = 4;

/** Passes what the media element does on to whoever has to react to it. */
export function useMediaElementEvents(options: MediaElementEventsOptions) {
  const { host, playing, room, session, timeline } = options;
  let controller: AbortController | undefined;

  function attach(element: HTMLVideoElement) {
    controller?.abort();
    controller = new AbortController();
    const { signal } = controller;
    const listen = (type: string, listener: () => void) =>
      element.addEventListener(type, listener, { signal });

    listen("play", () => {
      playing.value = true;
      host.send("play");
      host.startHeartbeat();
    });
    listen("pause", () => {
      session.mediaPaused();
      playing.value = false;
      host.send("pause");
      host.stopHeartbeat();
    });
    listen("playing", () => {
      room.mediaReady();
      session.mediaPlaying();
    });
    listen("waiting", () => {
      room.mediaWaiting();
      session.mediaWaiting();
    });
    listen("canplay", () => {
      room.mediaReady();
      session.mediaReady();
    });
    listen("loadedmetadata", () => {
      options.onMetadata();
      session.mediaReady();
    });
    listen("progress", () => {
      session.mediaReady();
      timeline.updateBuffered();
    });
    listen("timeupdate", () => {
      timeline.followElement();
      timeline.updateBuffered();
    });
    listen("seeking", () => {
      if (timeline.pending.value === undefined) host.send("seek");
    });
    listen("durationchange", () => {
      if (!timeline.duration.value && Number.isFinite(element.duration))
        timeline.duration.value = element.duration;
    });
    listen("volumechange", options.onVolumeChange);
    listen("ended", () => {
      session.mediaPaused();
      timeline.current.value = timeline.duration.value;
      host.send("ended");
      host.stopHeartbeat();
    });
    listen("error", () => {
      const error = element.error;
      if (!error) return;
      const details = error.message || `Media error code ${error.code}`;
      if (
        error.code === MEDIA_ERR_DECODE ||
        error.code === MEDIA_ERR_SRC_NOT_SUPPORTED
      )
        session.undecodable(details);
      else session.fail("Playback failed.", `Media element error: ${details}`);
    });
  }

  onScopeDispose(() => controller?.abort());

  return { attach };
}
