import { computed, onScopeDispose, ref, shallowRef, type Ref } from "vue";
import { effectiveAdaptiveBandwidth, minimumAutoLevel } from "./abr";
import { AutomaticQuality } from "./automaticQuality";
import { AVSyncRecoveryLimiter, type AVSyncDivergence } from "./avSyncGuard";
import { openHlsEngine, type HlsEngine } from "./hlsEngine";
import { chooseInitialPlayback } from "./initialPlayback";
import type { PlaybackMode, PlayerProbe, QualityLevel } from "./playerTypes";
import type { PlarrEventType } from "./protocol";
import type { QualitySelection } from "./qualitySelection";
import {
  deliveryOf,
  planSource,
  type Delivery,
  type SourcePlan,
} from "./sourcePlan";
import type { PlaybackCapabilities } from "./usePlaybackCapabilities";
import { usePlaybackStartupWatchdog } from "./usePlaybackStartupWatchdog";
import type { PlayerTimeline } from "./usePlayerTimeline";

const ORIGINAL_STALL_MILLISECONDS = 1_500;
const ORIGINAL_BLOCK_MILLISECONDS = 30_000;

export type PlaybackSession = ReturnType<typeof usePlaybackSession>;

export interface PlaybackSessionOptions {
  source: {
    mediaBase: string;
    sessionId: string;
    playbackToken: string;
    originalRequested: boolean;
  };
  video: Readonly<Ref<HTMLVideoElement | null>>;
  probe: Readonly<Ref<PlayerProbe | null>>;
  /** Renditions the server is configured with, before hls.js lists them. */
  configuredLevels: Readonly<Ref<QualityLevel[]>>;
  audio: Readonly<Ref<number | undefined>>;
  loading: Ref<boolean>;
  timeline: PlayerTimeline;
  capabilities: PlaybackCapabilities;
  /** Bandwidth measured outside the stream, or 0 when it is out of date. */
  independentBandwidth: () => number;
  /** Tells the server whether this player still needs its encoders. */
  lease: { cancelActiveJobs: () => void; resumeActiveJobs: () => void };
  emit: (type: PlarrEventType, payload?: Record<string, unknown>) => void;
  onAuthorizationExpired: () => void;
}

/**
 * Owns what is playing: the open source, the chosen quality and every reason
 * to open another one. Nothing else loads media.
 */
export function usePlaybackSession(options: PlaybackSessionOptions) {
  const { capabilities, loading, timeline, video } = options;
  const mode = shallowRef<PlaybackMode>("adaptive");
  const selection = shallowRef<QualitySelection>({ kind: "auto" });
  /** Quality shown to the viewer and reported to the host. */
  const quality = ref("Auto");
  const availableLevels = ref<QualityLevel[]>([]);
  const activeLevelIndex = ref(-1);
  const bandwidthEstimate = ref(0);
  const fatal = ref("");
  const issue = shallowRef("");
  const decision = ref(
    "Automatic playback starts at the safest rendition while throughput is measured.",
  );
  const syncRecoveries = ref(0);

  const automatic = computed(() => selection.value.kind === "auto");
  const automaticQuality = new AutomaticQuality();
  const syncRecoveryLimiter = new AVSyncRecoveryLimiter();
  let engine: HlsEngine | undefined;
  let generation = 0;
  let stallTimer: number | undefined;
  let retriedStartup = false;

  const watchdog = usePlaybackStartupWatchdog({
    loading,
    hasPlayableBuffer: () =>
      timeline.pending.value === undefined &&
      ((video.value?.readyState ?? 0) >= 3 || timeline.bufferAhead() > 0.25),
    onTimeout: recoverStartup,
  });

  function closeSource(): void {
    watchdog.clear();
    clearStall();
    engine?.destroy();
    engine = undefined;
  }

  function resetElement(element: HTMLVideoElement): void {
    element.pause();
    element.removeAttribute("src");
    element.load();
  }

  /** Whether playback should continue once another source is ready. */
  function wantsPlayback(): boolean {
    return !(video.value?.paused ?? true) || timeline.resumeWhenReady.value;
  }

  function open(
    delivery: Delivery,
    target: number,
    resume: boolean,
    startLevel = 0,
  ): boolean {
    if (delivery === "original" && !capabilities.originalAvailable.value) {
      const reason = capabilities.originalUnavailableReason.value;
      fail(reason, `Original quality is unavailable: ${reason}`);
      return false;
    }
    const element = video.value;
    if (!element) return false;
    options.lease.resumeActiveJobs();
    closeSource();
    resetElement(element);
    const original = capabilities.originalMode.value;
    const plan = planSource({
      ...options.source,
      delivery,
      target,
      generation: ++generation,
      color: capabilities.deliveryColor.value,
      audio: options.audio.value,
      copyMP3: capabilities.copiesMP3(
        delivery === "original" ? original : delivery,
      ),
      original,
    });
    mode.value = plan.mode;
    activeLevelIndex.value = -1;
    fatal.value = "";
    loading.value = true;
    automaticQuality.sourceOpened();
    timeline.open({ ...plan, target, resume });
    if (plan.hls) {
      engine = openEngine(element, plan, startLevel);
    } else {
      element.src = plan.url;
      element.load();
    }
    watchdog.arm();
    return true;
  }

  function openAdaptive(target: number, resume: boolean, startLevel = 0): void {
    if (selection.value.kind === "level") {
      open("adaptive", target, resume, selection.value.index);
      return;
    }
    const floor = minimumAutoLevel(
      options.configuredLevels.value,
      capabilities.deliveryColor.value,
    );
    open("adaptive", target, resume, Math.max(floor, startLevel));
  }

  function openOriginal(target: number, resume: boolean): boolean {
    if (!open("original", target, resume)) return false;
    quality.value = automatic.value ? "Auto · Original" : "Original";
    return true;
  }

  /** Opens the same kind of source again, by default where it was. */
  function reopen(
    target = timeline.pending.value ?? timeline.current.value,
    resume = wantsPlayback(),
  ): void {
    const delivery = deliveryOf(mode.value);
    if (delivery === "original") openOriginal(target, resume);
    else if (delivery === "adaptive") openAdaptive(target, resume);
    else open(delivery, target, resume);
  }

  function openEngine(
    element: HTMLVideoElement,
    plan: SourcePlan,
    startLevel: number,
  ): HlsEngine {
    const muxedAudio = plan.mode === "original-hls";
    return openHlsEngine(
      {
        element,
        url: plan.url,
        startLevel,
        fixed: selection.value.kind === "level",
        muxedAudio,
        expectsAudio: !!options.probe.value?.audio?.length,
      },
      {
        levels: listLevels,
        levelSwitched,
        mediaZero: timeline.setMediaZero,
        progress: reachPendingPosition,
        buffered() {
          if (timeline.pending.value === undefined && timeline.bufferAhead() > 0.25)
            watchdog.clear();
        },
        bufferTrouble() {
          if (activeLevelIndex.value >= 0 && timeline.bufferAhead() < 1)
            automaticQuality.bufferFailed(activeLevelIndex.value, Date.now());
        },
        retrying: () => (loading.value = true),
        unauthorized: options.onAuthorizationExpired,
        windowExpired() {
          loading.value = true;
          decision.value =
            "The previous HLS generation window ended; playback is reopening at the current position with a fresh media timeline.";
          reopen();
        },
        divergence: recoverSync,
        undecodable,
        failed: (details) => fail("Playback failed.", details),
      },
    );
  }

  function listLevels(levels: QualityLevel[]): void {
    availableLevels.value = levels.map((level) => ({
      height: level.height,
      bitrate:
        options.configuredLevels.value.find(
          (configured) => configured.height === level.height,
        )?.bitrate || level.bitrate,
    }));
  }

  function levelSwitched(level: number): void {
    activeLevelIndex.value = level;
    if (!automatic.value) return;
    quality.value = `Auto · ${availableLevels.value[level]?.height}p`;
    options.emit("automatic-rendition-changed", { quality: quality.value });
  }

  function reachPendingPosition(): void {
    if (timeline.completePendingPosition()) loading.value = false;
  }

  function recoverSync(divergence: AVSyncDivergence): boolean {
    if (!syncRecoveryLimiter.request()) {
      decision.value =
        "A repeated adaptive audio/video recovery was suppressed to keep playback on the current media timeline.";
      return false;
    }
    syncRecoveries.value++;
    decision.value = `Adaptive audio/video divergence detected (${divergence.sequenceDelta} fragments · ${divergence.ptsDelta.toFixed(3)} s). Both tracks are reopening at the current position on a fresh generation.`;
    const diverged = engine;
    queueMicrotask(() => {
      if (engine === diverged) reopen();
    });
    return true;
  }

  /** Continues with something this browser can decode, if there is anything. */
  function undecodable(details: string): void {
    const alternative = capabilities.withdraw(mode.value, details);
    if (alternative === undefined) {
      fail("Playback failed.", details);
      return;
    }
    decision.value = `This browser could not decode the stream (${details}); continuing with ${alternative}.`;
    if (
      deliveryOf(mode.value) === "original" &&
      !capabilities.originalAvailable.value
    ) {
      choose({ kind: "auto" });
      openAdaptive(timeline.pending.value ?? timeline.current.value, wantsPlayback());
    } else {
      reopen();
    }
  }

  /** A source that never starts gets one more chance before giving up. */
  function recoverStartup(): void {
    if (retriedStartup) {
      fail(
        "Playback could not start.",
        `Startup timed out twice after 15 seconds without a playable buffer · ${quality.value} · ${mode.value}`,
      );
      return;
    }
    retriedStartup = true;
    decision.value =
      "Playback did not start in time; the source is being opened again.";
    if (automatic.value && deliveryOf(mode.value) === "original") leaveOriginal();
    else reopen();
  }

  function fail(message: string, details: string): void {
    closeSource();
    loading.value = false;
    fatal.value = message;
    issue.value = details;
    options.lease.cancelActiveJobs();
    options.emit("playback-error", { message, details });
  }

  function start(position: number, resume: boolean): void {
    const initial = chooseInitialPlayback({
      originalRequested: options.source.originalRequested,
      originalSupported: capabilities.originalAvailable.value,
      adaptiveCodecSupported: capabilities.canAdaptive.value,
      hlsJsSupported: capabilities.hlsJs,
      nativeHlsSupported: capabilities.nativeHLS.value,
    });
    if (!initial) throw new Error("This browser cannot play this media.");
    if (initial === "original") {
      selection.value = { kind: "original" };
      openOriginal(position, resume);
    } else if (initial === "hls-js") {
      openAdaptive(position, resume);
    } else {
      open("native-hls", position, resume);
    }
  }

  function seek(position: number): void {
    const target = timeline.clamp(position);
    if (timeline.seekWithinSource(target)) {
      timeline.current.value = target;
      return;
    }
    const resume = wantsPlayback();
    timeline.current.value = target;
    reopen(target, resume);
  }

  /** Records a choice without loading anything. */
  function choose(chosen: QualitySelection): void {
    selection.value = chosen;
    switch (chosen.kind) {
      case "auto":
        automaticQuality.forgetFailures();
        quality.value = "Auto";
        break;
      case "original":
        quality.value = "Original";
        break;
      case "level":
        quality.value = `${availableLevels.value[chosen.index]?.height}p`;
    }
  }

  /** Applies the choice made in the menus, wherever it changes the source. */
  function applyChoices(): boolean {
    const position = timeline.pending.value ?? timeline.current.value;
    const resume = wantsPlayback();
    if (selection.value.kind === "original") {
      if (capabilities.originalAvailable.value)
        return openOriginal(position, resume);
      choose({ kind: "auto" }); // the source is HDR and the viewer wants SDR
    }
    if (capabilities.hlsJs) openAdaptive(position, resume);
    else open("native-hls", position, resume);
    return true;
  }

  /** Applies an audio change. Returns false when the element has to do it. */
  function switchAudio(position: number): boolean {
    if (mode.value === "original-direct") return false;
    if (mode.value === "adaptive" && timeline.pending.value === undefined)
      engine?.useAudio(position);
    else reopen();
    return true;
  }

  function leaveOriginal(): void {
    automaticQuality.blockOriginal(Date.now() + ORIGINAL_BLOCK_MILLISECONDS);
    quality.value = "Auto";
    openAdaptive(
      timeline.pending.value ?? timeline.current.value,
      wantsPlayback(),
    );
    options.emit("automatic-rendition-changed", { quality: "Auto" });
  }

  function clearStall(): void {
    window.clearTimeout(stallTimer);
    stallTimer = undefined;
  }

  /** The element ran out of media. */
  function mediaWaiting(): void {
    loading.value = true;
    watchdog.arm();
    if (
      !automatic.value ||
      deliveryOf(mode.value) !== "original" ||
      stallTimer !== undefined
    )
      return;
    stallTimer = window.setTimeout(() => {
      stallTimer = undefined;
      if (
        timeline.pending.value !== undefined ||
        video.value?.paused ||
        timeline.bufferAhead() >= 1
      )
        return;
      decision.value =
        "Original playback stalled with less than 1 second buffered; adaptive transcoding was restored and Original is blocked for 30 seconds.";
      leaveOriginal();
    }, ORIGINAL_STALL_MILLISECONDS);
  }

  /** The element has enough media to continue. */
  function mediaReady(): void {
    reachPendingPosition();
    if (timeline.pending.value !== undefined) return;
    watchdog.clear();
    if ((video.value?.readyState ?? 0) >= 3) loading.value = false;
  }

  function mediaPlaying(): void {
    clearStall();
    retriedStartup = false;
    mediaReady();
  }

  /** Refreshes the buffer readings and lets automatic quality act on them. */
  function tick(mayChangeQuality: boolean): void {
    timeline.updateBuffered();
    const independentBandwidth = options.independentBandwidth();
    const bandwidth = effectiveAdaptiveBandwidth(
      engine?.bandwidthEstimate() ?? 0,
      independentBandwidth,
    );
    if (bandwidth > 0) bandwidthEstimate.value = bandwidth;
    if (!mayChangeQuality || !engine || !automatic.value) return;
    if (mode.value !== "adaptive" || activeLevelIndex.value < 0) return;
    if (timeline.pending.value !== undefined) {
      automaticQuality.seeking();
      return;
    }
    const bufferSeconds = timeline.bufferedSeconds.value;
    if (bandwidth > 0 && bufferSeconds >= 4) engine.extendBuffer();
    const next = automaticQuality.decide({
      now: Date.now(),
      bufferSeconds,
      bandwidth: bandwidthEstimate.value,
      independentBandwidth,
      sourceBitrate: Number(options.probe.value?.format?.bit_rate) || 0,
      levels: availableLevels.value,
      level: activeLevelIndex.value,
      minimumLevel: minimumAutoLevel(
        availableLevels.value,
        capabilities.deliveryColor.value,
      ),
      originalAllowed:
        capabilities.originalAvailable.value && capabilities.canOriginalHLS.value,
    });
    if ("reason" in next && next.reason) decision.value = next.reason;
    switch (next.type) {
      case "level":
        engine.useLevel(next.level);
        break;
      case "reopen":
        openAdaptive(timeline.current.value, wantsPlayback(), next.level);
        break;
      case "original":
        if (openOriginal(timeline.current.value, wantsPlayback()))
          options.emit("automatic-rendition-changed", { quality: quality.value });
    }
  }

  /** Releases the element while another device plays. */
  function suspend(): void {
    closeSource();
    if (video.value) resetElement(video.value);
  }

  /** Comes back from another device, paused where that one left off. */
  function resumeAt(position: number): void {
    if (selection.value.kind === "original") openOriginal(position, false);
    else openAdaptive(position, false);
  }

  onScopeDispose(closeSource);

  return {
    activeLevelIndex,
    applyChoices,
    automatic,
    availableLevels,
    bandwidthEstimate,
    choose,
    decision,
    fail,
    fatal,
    issue,
    mediaPaused: watchdog.clear,
    mediaPlaying,
    mediaReady,
    mediaWaiting,
    mode,
    quality,
    resumeAt,
    seek,
    selection,
    start,
    suspend,
    switchAudio,
    syncRecoveries,
    tick,
    undecodable,
  };
}
