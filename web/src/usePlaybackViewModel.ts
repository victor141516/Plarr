import { computed, type ComputedRef, type Ref } from "vue";
import { originalQualityDescription } from "./originalQuality";
import { buildPlaybackDiagnostics, diagnosticsText } from "./playbackDiagnostics";
import { playerEpisodeCode, playerTitle } from "./playerPresentation";
import type {
  PlaybackTranscodeDiagnostics,
  PlayerProbe,
  PlayerTrack,
} from "./playerTypes";
import type { PlaybackCapabilities } from "./usePlaybackCapabilities";
import type { PlaybackSession } from "./usePlaybackSession";

/** Texts that describe the current playback to the viewer. */
export function usePlaybackViewModel(options: {
  probe: Readonly<Ref<PlayerProbe | null>>;
  audio: Readonly<Ref<number | undefined>>;
  selectedAudio: ComputedRef<PlayerTrack | undefined>;
  params: URLSearchParams;
  mediaPath: string;
  session: PlaybackSession;
  capabilities: PlaybackCapabilities;
  bufferedSeconds: Readonly<Ref<number>>;
  transcode: Readonly<Ref<PlaybackTranscodeDiagnostics | null>>;
  transcodeError: Readonly<Ref<string>>;
}) {
  const { capabilities, probe, session } = options;
  const originalDescription = computed(() =>
    originalQualityDescription(
      probe.value,
      options.audio.value,
      capabilities.originalMode.value === "original-direct",
      capabilities.originalMode.value === "original-hls",
    ),
  );
  const displayTitle = computed(() =>
    playerTitle(
      options.params,
      probe.value?.format?.tags?.title,
      options.mediaPath,
    ),
  );
  const episodeCode = playerEpisodeCode(options.params);
  const diagnosticSections = computed(() =>
    buildPlaybackDiagnostics({
      probe: probe.value,
      selectedAudio: options.selectedAudio.value,
      mode: session.mode.value,
      automatic: session.automatic.value,
      quality: session.quality.value,
      activeLevel: session.availableLevels.value[session.activeLevelIndex.value],
      bandwidthEstimate: session.bandwidthEstimate.value,
      bufferSeconds: options.bufferedSeconds.value,
      decision: session.decision.value,
      deliveryColor: capabilities.deliveryColor.value,
      sourceHDR: capabilities.sourceHDR.value,
      transcodeDiagnostics: options.transcode.value,
      transcodeDiagnosticsError: options.transcodeError.value,
      playbackIssue: session.issue.value,
      reactiveAVSyncReconciliations: session.syncRecoveries.value,
      mp3CopyRequested: capabilities.copiesMP3(session.mode.value),
      mp3FallbackUsed: capabilities.mp3FallbackReason.value !== "",
      mp3FallbackReason: capabilities.mp3FallbackReason.value,
    }),
  );
  const diagnosticCopyText = computed(() =>
    diagnosticsText(diagnosticSections.value),
  );

  return {
    diagnosticCopyText,
    diagnosticSections,
    displayTitle,
    episodeCode,
    originalDescription,
  };
}
