import Hls, { type HlsListeners } from "hls.js";
import { AVSyncGuard, type AVSyncDivergence } from "./avSyncGuard";
import {
  hlsResponseStatus,
  isExpiredHLSWindow,
  shouldRetryHLSNetworkError,
} from "./hlsRetry";
import type { QualityLevel } from "./playerTypes";

const STARTUP_BUFFER_SECONDS = 8;
const STEADY_BUFFER_SECONDS = 300;
const MAX_MEDIA_RECOVERIES = 3;

export interface HlsEngineOptions {
  element: HTMLVideoElement;
  url: string;
  startLevel: number;
  /** Plays only the start level instead of letting the caller switch. */
  fixed: boolean;
  /** Audio travels inside the video segments, as in Original playback. */
  muxedAudio: boolean;
  /** The programme has sound, so a manifest without it is a failure. */
  expectsAudio: boolean;
}

/** What the engine reports. None of these is called after destroy(). */
export interface HlsEngineEvents {
  levels(levels: QualityLevel[]): void;
  levelSwitched(level: number): void;
  /** Programme time shown when the media element is at zero. */
  mediaZero(sourceSeconds: number): void;
  /** Something arrived that may complete a pending position. */
  progress(): void;
  buffered(): void;
  bufferTrouble(): void;
  retrying(): void;
  unauthorized(): void;
  /** The server cannot continue this window; open another one. */
  windowExpired(): void;
  /** Returns whether the source is being reopened because of it. */
  divergence(divergence: AVSyncDivergence): boolean;
  /** The browser cannot decode what it received. */
  undecodable(details: string): void;
  failed(details: string): void;
}

export interface HlsEngine {
  /** Continues with one level, keeping what is already buffered. */
  useLevel(level: number): void;
  useAudio(position: number): void;
  /** Lets the buffer grow once playback is safely under way. */
  extendBuffer(): void;
  bandwidthEstimate(): number;
  destroy(): void;
}

export function hlsSupported(): boolean {
  return Hls.isSupported();
}

/** Plays one HLS source and turns hls.js events into playback events. */
export function openHlsEngine(
  options: HlsEngineOptions,
  events: HlsEngineEvents,
): HlsEngine {
  const bufferSeconds = options.muxedAudio
    ? STEADY_BUFFER_SECONDS
    : STARTUP_BUFFER_SECONDS;
  const hls = new Hls({
    enableWorker: true,
    lowLatencyMode: false,
    startLevel: options.startLevel,
    startPosition: 0,
    abrBandWidthFactor: 0.85,
    abrBandWidthUpFactor: 0.75,
    maxStarvationDelay: 4,
    maxLoadingDelay: 4,
    maxBufferLength: bufferSeconds,
    maxMaxBufferLength: bufferSeconds,
    maxBufferSize: 512 * 1024 * 1024,
    backBufferLength: 300,
    manifestLoadingTimeOut: 30000,
    manifestLoadingMaxRetry: 2,
    manifestLoadingRetryDelay: 750,
    manifestLoadingMaxRetryTimeout: 8000,
    levelLoadingTimeOut: 30000,
    levelLoadingMaxRetry: 2,
    levelLoadingRetryDelay: 750,
    levelLoadingMaxRetryTimeout: 8000,
    fragLoadingTimeOut: 60000,
    fragLoadingMaxRetry: 2,
    fragLoadingRetryDelay: 750,
    fragLoadingMaxRetryTimeout: 8000,
  });
  const syncGuard = new AVSyncGuard();
  let destroyed = false;
  let requestedLevel = -1; // only avoids asking hls.js twice for one level
  let networkRetries = 0;
  let mediaRecoveries = 0;
  let retryTimer: number | undefined;
  // Each of these replaces the source, so it must happen only once.
  let replaced = false;

  function on<E extends keyof HlsListeners>(
    event: E,
    listener: (data: Parameters<HlsListeners[E]>[1]) => void,
  ) {
    hls.on(event, ((_: E, data: Parameters<HlsListeners[E]>[1]) => {
      if (!destroyed) listener(data);
    }) as HlsListeners[E]);
  }

  /** Reports after hls.js has finished with the event that caused it. */
  function replace(report: () => void) {
    if (replaced) return;
    replaced = true;
    queueMicrotask(() => {
      if (!destroyed) report();
    });
  }

  function useLevel(level: number) {
    if (level === requestedLevel) return;
    requestedLevel = level;
    hls.autoLevelCapping = level;
    hls.nextAutoLevel = level;
    // nextLevel would flush the forward buffer, which can strand playback while
    // the server prepares the first segment of the new level.
    hls.loadLevel = level;
  }

  on(Hls.Events.MANIFEST_PARSED, (data) => {
    if (replaced) return;
    // hls.js drops audio codecs the browser lacks without any error, leaving
    // the video to play silently.
    if (options.expectsAudio && !options.muxedAudio && !data.audioTracks.length) {
      hls.stopLoad();
      replace(() =>
        events.undecodable(
          "No playable audio tracks remained after HLS manifest codec filtering.",
        ),
      );
      return;
    }
    if (!options.muxedAudio) {
      events.levels(
        hls.levels.map(({ height, bitrate }) => ({ height, bitrate })),
      );
      const level = Math.min(options.startLevel, hls.levels.length - 1);
      if (options.fixed) {
        hls.autoLevelCapping = level;
        hls.currentLevel = level;
      } else {
        useLevel(level);
      }
    }
    events.progress();
  });
  on(Hls.Events.INIT_PTS_FOUND, (data) => {
    if (data.id === "main") events.mediaZero(data.initPTS / data.timescale);
  });
  on(Hls.Events.FRAG_LOADED, () => {
    networkRetries = 0;
    events.progress();
  });
  on(Hls.Events.LEVEL_UPDATED, () => events.progress());
  on(Hls.Events.LEVEL_SWITCHED, (data) => {
    if (!options.muxedAudio) events.levelSwitched(data.level);
  });
  on(Hls.Events.FRAG_BUFFERED, (data) => {
    events.progress();
    events.buffered();
    if (options.muxedAudio || replaced) return;
    if (data.id !== "main" && data.id !== "audio") return;
    const divergence = syncGuard.observe({
      lane: data.id,
      sequence: Number(data.frag.sn),
      start: Number(data.frag.startPTS ?? data.frag.start),
      duration: Number(data.frag.duration),
    });
    if (divergence && events.divergence(divergence)) replaced = true;
  });
  on(Hls.Events.ERROR, (data) => {
    if (replaced) return;
    const status = hlsResponseStatus(data);
    if (status === 401 || status === 403) return events.unauthorized();
    // hls.js also reports an append that brought nothing new, which is normal
    // when the audio of a segment arrives before its video.
    if (data.details.includes("buffer") && data.details !== "bufferAppendNoProgress")
      events.bufferTrouble();
    if (data.type === Hls.ErrorTypes.NETWORK_ERROR && isExpiredHLSWindow(data))
      return replace(events.windowExpired);
    if (!data.fatal) return;

    const details = `${data.type} · ${data.details}${data.reason ? ` · ${data.reason}` : ""}`;
    if (
      data.type === Hls.ErrorTypes.NETWORK_ERROR &&
      shouldRetryHLSNetworkError(data, networkRetries)
    ) {
      networkRetries++;
      events.retrying();
      window.clearTimeout(retryTimer);
      retryTimer = window.setTimeout(
        () => hls.startLoad(),
        Math.min(8000, 500 * Math.pow(1.4, networkRetries)),
      );
    } else if (data.type === Hls.ErrorTypes.MEDIA_ERROR) {
      if (mediaRecoveries++ < MAX_MEDIA_RECOVERIES) hls.recoverMediaError();
      else replace(() => events.undecodable(`HLS ${details}`));
    } else {
      console.error("Fatal HLS playback error", details, data.error?.message || "");
      events.failed(`Fatal HLS error: ${details}`);
    }
  });

  hls.attachMedia(options.element);
  hls.loadSource(options.url);

  return {
    useLevel,
    useAudio: (position) => (hls.audioTrack = position),
    extendBuffer() {
      hls.config.maxBufferLength = STEADY_BUFFER_SECONDS;
      hls.config.maxMaxBufferLength = STEADY_BUFFER_SECONDS;
    },
    bandwidthEstimate: () => hls.bandwidthEstimate || 0,
    destroy() {
      destroyed = true;
      window.clearTimeout(retryTimer);
      hls.destroy();
    },
  };
}
