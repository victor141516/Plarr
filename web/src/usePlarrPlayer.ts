import {
  computed,
  nextTick,
  onBeforeUnmount,
  onMounted,
  ref,
  shallowRef,
  watch,
  type CSSProperties,
} from "vue";
import type { ColorPreference } from "./mediaCapabilities";
import { playbackURL } from "./playbackURL";
import {
  errorMessage,
  isAbortError,
  loadPlayerBootstrap,
} from "./playerBootstrap";
import { parsePlayerLocation } from "./playerLocation";
import type { PlayerProbe, QualityLevel } from "./playerTypes";
import { playbackNeedsPreviewPriority } from "./previewPlaybackPriority";
import type { QualitySelection } from "./qualitySelection";
import { useCastPlayback } from "./useCastPlayback";
import { useHostBridge } from "./useHostBridge";
import { useMediaElementEvents } from "./useMediaElementEvents";
import { useNetworkProbe } from "./useNetworkProbe";
import { usePlaybackCapabilities } from "./usePlaybackCapabilities";
import { usePlaybackLease } from "./usePlaybackLease";
import { usePlaybackSession } from "./usePlaybackSession";
import { usePlaybackViewModel } from "./usePlaybackViewModel";
import { usePlayerInteractions } from "./usePlayerInteractions";
import { usePlayerTimeline } from "./usePlayerTimeline";
import { usePlayerTracks } from "./usePlayerTracks";
import { useTelevisionRemote } from "./useTelevisionRemote";
import { useTimelinePreview } from "./useTimelinePreview";
import { useTranscodeDiagnostics } from "./useTranscodeDiagnostics";
import {
  useVideoAdjustments,
  videoGammaFilterId,
} from "./useVideoAdjustments";
import { useVideoFraming } from "./useVideoFraming";
import { useWatchPartySync } from "./useWatchPartySync";

const QUALITY_TICK_MILLISECONDS = 750;

/**
 * Builds the player out of its parts and offers App.vue one surface. The parts
 * own their state; here they are only connected, and viewer actions are sent to
 * whichever device is playing.
 */
export function usePlarrPlayer() {
  const { base, mediaId, mediaPath, params, parentOrigin, hasPrevious, hasNext } =
    parsePlayerLocation(location.hash);
  const playbackToken = params.get("playbackToken") || "";

  const video = ref<HTMLVideoElement | null>(null);
  const probe = shallowRef<PlayerProbe | null>(null);
  const configuredLevels = ref<QualityLevel[]>([]);
  const loading = ref(true);
  const playing = ref(false);
  const volume = ref(1);
  const muted = ref(false);
  const controls = ref(true);
  const menu = ref("");
  const diagnosticsOpen = ref(false);
  const diagnosticsCopied = ref(false);
  const trustedParent = shallowRef(false);

  const timeline = usePlayerTimeline({ video });
  const { current, duration } = timeline;
  const host = useHostBridge({
    video,
    current,
    duration,
    trusted: trustedParent,
    parentOrigin,
    mediaPath,
  });
  const lease = usePlaybackLease({
    sessionId: host.sessionId,
    active: computed(() => loading.value || playing.value),
    playbackToken,
    onAuthorizationExpired,
  });
  const tracks = usePlayerTracks({
    probe,
    video,
    base,
    playbackToken,
    params,
    mediaZero: timeline.mediaZero,
    emit: host.send,
  });
  const capabilities = usePlaybackCapabilities({
    probe,
    selectedAudio: tracks.selectedAudioTrack,
  });
  const network = useNetworkProbe(
    playbackURL(`${base}/bandwidth-probe`, playbackToken),
    tick,
  );
  const session = usePlaybackSession({
    source: {
      mediaBase: base,
      sessionId: host.sessionId,
      playbackToken,
      originalRequested: params.get("quality") === "original",
    },
    video,
    probe,
    configuredLevels,
    audio: tracks.audio,
    loading,
    timeline,
    capabilities,
    independentBandwidth: network.recent,
    lease,
    emit: host.send,
    onAuthorizationExpired,
  });
  const preview = useTimelinePreview({
    base,
    playbackToken,
    onAuthorizationExpired,
  });
  const transcode = useTranscodeDiagnostics({
    sessionId: host.sessionId,
    active: computed(() => diagnosticsOpen.value || loading.value),
    playbackToken,
    onAuthorizationExpired,
  });
  const view = usePlaybackViewModel({
    probe,
    audio: tracks.audio,
    selectedAudio: tracks.selectedAudioTrack,
    params,
    mediaPath,
    session,
    capabilities,
    bufferedSeconds: timeline.bufferedSeconds,
    transcode: transcode.diagnostics,
    transcodeError: transcode.error,
  });
  const interactions = usePlayerInteractions({
    video,
    current,
    playing,
    controls,
    diagnosticsOpen,
    diagnosticsCopied,
    menu,
    volume,
    muted,
    diagnosticCopyText: view.diagnosticCopyText,
    togglePlayback: toggle,
    seek,
    onBoostStart: () => room.send({ type: "boost-start" }),
    onBoostEnd: () => room.send({ type: "boost-end" }),
  });
  const room = useWatchPartySync(params.get("room") || "", playbackToken, {
    video,
    loading,
    current,
    absoluteTime: timeline.absoluteTime,
    seek: session.seek,
    setRate: interactions.setPlaybackRate,
  });
  const cast = useCastPlayback({
    mediaBase: base,
    sessionId: host.sessionId,
    playbackToken,
    title: view.displayTitle,
    episodeCode: view.episodeCode,
    duration,
    current,
    playing,
    loading,
    volume,
    muted,
    playbackRate: interactions.playbackRate,
    subtitleTracks: tracks.subtitleTracks,
    audio: tracks.audio,
    subtitle: tracks.subtitle,
    deliveryColor: capabilities.deliveryColor,
    pauseLocal() {
      host.stopHeartbeat();
      session.suspend();
      playing.value = false;
    },
    restoreLocal: session.resumeAt,
    emit: host.send,
    error(message) {
      session.report(
        `Google Cast: ${message}`,
        `Google Cast could not continue: ${message}`,
      );
    },
  });
  const { attach: attachMediaEvents } = useMediaElementEvents({
    playing,
    session,
    timeline,
    room,
    host,
    onMetadata() {
      // Any other source carries only the selected track.
      if (session.mode.value === "original-direct") tracks.applyNativeTracks();
    },
    onVolumeChange: interactions.syncVolumeFromElement,
  });
  const framing = useVideoFraming({
    mediaId: params.get("contentId") || mediaId,
    sourceAspect: computed(() => {
      const width = Number(probe.value?.video?.width) || 16;
      const height = Number(probe.value?.video?.height) || 9;
      return width / Math.max(1, height);
    }),
  });
  const adjustments = useVideoAdjustments();
  const videoContentStyle = computed<CSSProperties>(() => ({
    ...framing.videoStyle.value,
    ...adjustments.style.value,
  }));
  useTelevisionRemote({
    enabled: params.get("tv") === "1",
    video,
    menu,
    diagnosticsOpen,
    close: host.close,
    toggle,
  });

  watch(
    [timeline.bufferedSeconds, playing, loading],
    ([buffered, isPlaying, isLoading]) => {
      if (playbackNeedsPreviewPriority(buffered, isPlaying, isLoading))
        preview.pausePreload();
      else preview.resumePreload();
    },
    { immediate: true },
  );
  watch(session.fatal, (message) => {
    if (message) preview.stopPreload();
  });

  let authorizationExpired = false;
  function onAuthorizationExpired(): void {
    // Several requests fail at once, but a seek may also try again later.
    if (authorizationExpired && session.fatal.value) return;
    if (!authorizationExpired) {
      authorizationExpired = true;
      network.stop();
      host.send("authorization-expired", {
        quality: session.quality.value,
        colorPreference: capabilities.colorPreference.value,
        playbackRate: video.value?.playbackRate || 1,
      });
    }
    session.fail(
      "Playback authorization expired.",
      "The playback grant is no longer valid.",
    );
  }

  function tick(): void {
    session.tick(room.mayChangeQuality(playing.value));
  }

  // Viewer actions. While casting, the receiver plays and the local session
  // only remembers the choices for when playback comes back.

  function seek(position: number): void {
    const target = timeline.clamp(position);
    if (cast.connected.value) {
      cast.seek(target);
      return;
    }
    session.seek(target);
    room.send({ type: "seek", position: target });
  }

  function previewSeekEvent(event: Event): void {
    timeline.scrubbing.value = true;
    current.value = inputNumber(event);
  }

  function commitSeekEvent(event: Event): void {
    timeline.scrubbing.value = false;
    seek(inputNumber(event));
  }

  function toggle(): void {
    const element = video.value;
    if (room.active) room.toggle();
    else if (cast.connected.value) cast.toggle();
    else if (!element) return;
    else if (timeline.pending.value !== undefined)
      timeline.resumeWhenReady.value = true; // the button offers to play
    else if (element.paused) element.play()?.catch(() => undefined);
    else element.pause();
  }

  function changeVolume(event: Event): void {
    if (cast.connected.value)
      cast.setVolume(Math.max(0, Math.min(1, inputNumber(event))));
    else interactions.changeVolume(event);
  }

  function toggleMute(): void {
    if (cast.connected.value) cast.setMuted(!muted.value);
    else interactions.toggleMute();
  }

  function setPlaybackRate(rate: number): void {
    if (cast.connected.value) {
      cast.setPlaybackRate(rate);
      return;
    }
    interactions.setPlaybackRate(rate);
    room.send({ type: "rate", rate });
  }

  function selectAudio(index: number): void {
    tracks.selectAudio(index);
    if (cast.connected.value) cast.reload();
    else if (!session.switchAudio(tracks.selectedPosition.value))
      tracks.applyNativeTracks();
    menu.value = "";
  }

  function selectSubtitle(index?: number): void {
    tracks.selectSubtitle(index);
    if (cast.connected.value) cast.updateSubtitles();
    menu.value = "";
  }

  function selectQuality(selection: QualitySelection): void {
    session.choose(
      selection,
      selection.kind === "auto"
        ? "Automatic playback restarted at the safest rendition while throughput is measured."
        : "This quality was selected manually; the bandwidth estimate is informational only.",
    );
    if (applyChoices())
      host.send("manual-quality-changed", { quality: session.quality.value });
  }

  function selectColorMode(value: ColorPreference): void {
    if (value === "hdr" && !capabilities.hdrSupported.value) return;
    const previous = capabilities.deliveryColor.value;
    capabilities.colorPreference.value = value;
    if (capabilities.deliveryColor.value === previous) return;
    session.reviseChoice();
    applyChoices();
  }

  function applyChoices(): boolean {
    if (!cast.connected.value) return session.applyChoices();
    const selection = session.selection.value;
    cast.selectQuality(
      selection.kind === "level"
        ? `${session.availableLevels.value[selection.index]?.height}p`
        : selection.kind,
    );
    return true;
  }

  const setup = new AbortController();
  async function init(): Promise<void> {
    if (!mediaId) {
      session.fail("No media path was supplied.", "The player URL has no media id.");
      return;
    }
    try {
      network.start();
      const { config, probe: result } = await loadPlayerBootstrap(
        base,
        setup.signal,
        playbackToken,
        ({ allowedParentOrigins = [] }) => {
          trustedParent.value =
            !!parentOrigin && allowedParentOrigins.includes(parentOrigin);
        },
        onAuthorizationExpired,
      );
      if (setup.signal.aborted) return;
      if (parentOrigin && !trustedParent.value)
        console.warn("Ignoring an untrusted parent origin");
      probe.value = result;
      configuredLevels.value = (config.renditions || []).map((rendition) => ({
        height: Number(rendition.height) || 0,
        bitrate: Number(rendition.videoBitrate) || 0,
      }));
      duration.value = Number(result.durationSeconds) || 0;
      preview.initialize(
        Number(result.videoDurationSeconds) || duration.value,
        host.sessionId,
      );
      tracks.initialize();
      await nextTick();
      const element = video.value!;
      capabilities.detect(element);
      attachMediaEvents(element);
      const position = room.active
        ? await room.join()
        : Math.max(0, Number(params.get("start")) || 0);
      if (setup.signal.aborted) return;
      element.volume = volume.value;
      element.muted = muted.value;
      // A room decides when everybody starts.
      session.start(position, !room.active);
      tracks.applySubtitle();
      host.send("ready");
      host.send("opened");
    } catch (error: unknown) {
      if (setup.signal.aborted || isAbortError(error)) return;
      network.stop();
      const message = errorMessage(error, "Unable to open media");
      session.fail(message, `Player initialization failed: ${message}`);
    }
  }

  let qualityTimer: number | undefined;
  onMounted(() => {
    void init();
    qualityTimer = window.setInterval(tick, QUALITY_TICK_MILLISECONDS);
  });
  onBeforeUnmount(() => {
    setup.abort();
    window.clearInterval(qualityTimer);
  });

  return {
    video,
    loading,
    fatal: session.fatal,
    controls,
    close: host.close,
    displayTitle: view.displayTitle,
    episodeCode: view.episodeCode,
    playing,
    toggle,
    diagnosticsOpen,
    diagnosticSections: view.diagnosticSections,
    diagnosticsCopied,
    closeDiagnostics: interactions.closeDiagnostics,
    copyDiagnostics: interactions.copyDiagnostics,
    menu,
    current,
    duration,
    bufferedSeconds: timeline.bufferedSeconds,
    bufferedRangeStyles: timeline.bufferedRangeStyles,
    playedPercent: timeline.playedPercent,
    muted,
    volume,
    audioTracks: tracks.audioTracks,
    audio: tracks.audio,
    subtitleTracks: tracks.subtitleTracks,
    subtitle: tracks.subtitle,
    quality: session.quality,
    qualitySelection: session.selection,
    originalDescription: view.originalDescription,
    originalAvailable: capabilities.originalAvailable,
    originalUnavailableReason: capabilities.originalUnavailableReason,
    availableLevels: session.availableLevels,
    sourceHDR: capabilities.sourceHDR,
    deliveryColor: capabilities.deliveryColor,
    colorPreference: capabilities.colorPreference,
    hdrDeliverySupported: capabilities.hdrSupported,
    previewSeekEvent,
    commitSeekEvent,
    emit: host.send,
    toggleMute,
    changeVolume,
    selectAudio,
    selectSubtitle,
    selectQuality,
    selectColorMode,
    toggleDiagnostics: interactions.toggleDiagnostics,
    pip: interactions.pip,
    fullscreen: interactions.fullscreen,
    reveal: interactions.reveal,
    beginSurfacePress: interactions.beginSurfacePress,
    cancelSurfacePress: interactions.cancelSurfacePress,
    endSurfacePress: interactions.endSurfacePress,
    surfaceClick: interactions.surfaceClick,
    playbackRate: interactions.playbackRate,
    mobileSeekDirection: interactions.mobileSeekDirection,
    mobileSeekSeconds: interactions.mobileSeekSeconds,
    setPlaybackRate,
    seekRelative: (offset: number) => seek(current.value + offset),
    videoFrameCrop: framing.crop,
    videoFrameStyle: framing.frameStyle,
    videoContentStyle,
    adjustVideoFrame: framing.adjust,
    resetVideoFrame: framing.reset,
    videoAdjustments: adjustments.values,
    videoAppearanceAdjusted: adjustments.adjusted,
    gammaExponent: adjustments.gammaExponent,
    videoGammaFilterId,
    setVideoAdjustment: adjustments.set,
    resetVideoAdjustments: adjustments.reset,
    timelinePreviewURL: preview.imageURL,
    previewTimeline: preview.request,
    clearTimelinePreview: preview.clear,
    hasPrevious,
    hasNext,
    castAvailable: cast.available,
    castConnected: cast.connected,
    castDeviceName: cast.deviceName,
    requestCast: cast.request,
    watchParty: room.party,
    watchPartyActive: room.active,
    roomNeedsGesture: room.needsGesture,
  };
}

function inputNumber(event: Event): number {
  return Number((event.target as HTMLInputElement).value);
}
