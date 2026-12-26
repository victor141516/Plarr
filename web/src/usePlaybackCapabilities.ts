import { computed, shallowRef, type Ref } from "vue";
import { hlsSupported } from "./hlsEngine";
import {
  isHDRVideo,
  resolveDeliveryColor,
  supportsHDRDelivery,
  supportsMP3InMP4,
  supportsMP3Playback,
  supportsSourceMSE,
  supportsSourceVideo,
  type ColorPreference,
} from "./mediaCapabilities";
import type { PlaybackMode, PlayerProbe, PlayerTrack } from "./playerTypes";

export type PlaybackCapabilities = ReturnType<typeof usePlaybackCapabilities>;

/**
 * Knows what this browser can do with this file. Support that a browser claims
 * can still fail when decoding, so each claim can be withdrawn for the rest of
 * the session.
 */
export function usePlaybackCapabilities(options: {
  probe: Readonly<Ref<PlayerProbe | null>>;
  selectedAudio: Readonly<Ref<PlayerTrack | undefined>>;
}) {
  const colorPreference = shallowRef<ColorPreference>("auto");
  const browser = shallowRef({
    video: false,
    mse: false,
    hdr: false,
    mp3: false,
    mp3InMP4: false,
    adaptive: false,
    nativeHLS: false,
    mp3File: false,
    audioTracks: false,
  });
  const mp3FallbackReason = shallowRef("");
  const originalRejected = shallowRef(false);

  function detect(element: HTMLVideoElement): void {
    const video = options.probe.value?.video;
    browser.value = {
      video: supportsSourceVideo(element, video),
      mse: supportsSourceMSE(video),
      hdr: supportsHDRDelivery(element),
      mp3: supportsMP3Playback(element),
      mp3InMP4: supportsMP3InMP4(element),
      adaptive: element.canPlayType('video/mp4; codecs="avc1.42E01E"') !== "",
      nativeHLS: element.canPlayType("application/vnd.apple.mpegurl") !== "",
      mp3File: element.canPlayType("audio/mpeg") !== "",
      audioTracks:
        (element as { audioTracks?: unknown }).audioTracks !== undefined,
    };
  }

  const audioCodec = computed(() =>
    options.selectedAudio.value?.codec_name?.toLowerCase(),
  );
  const mp3Rejected = computed(() => mp3FallbackReason.value !== "");
  const hdrSupported = computed(() => browser.value.hdr);
  const sourceHDR = computed(() => isHDRVideo(options.probe.value?.video));
  const deliveryColor = computed(() =>
    resolveDeliveryColor(
      colorPreference.value,
      sourceHDR.value,
      hdrSupported.value,
    ),
  );
  const canAdaptive = computed(() =>
    deliveryColor.value === "hdr" ? hdrSupported.value : browser.value.adaptive,
  );
  const canDirect = computed(() => {
    const codec = audioCodec.value;
    const audio =
      !codec ||
      ["aac", "opus", "vorbis"].includes(codec) ||
      (codec === "mp3" && !mp3Rejected.value && browser.value.mp3File);
    // Most browsers play the first audio track of a file and offer no other.
    const reachable =
      browser.value.audioTracks ||
      options.selectedAudio.value?.index === options.probe.value?.audio?.[0]?.index;
    return (
      !!options.probe.value?.directPlayCandidate &&
      audio &&
      reachable &&
      browser.value.video
    );
  });
  const canRemux = computed(
    () => !!options.probe.value?.remuxCandidate && browser.value.video,
  );
  const canOriginalHLS = computed(() => {
    const codec = options.probe.value?.video?.codec_name?.toLowerCase();
    // VP9 and AV1 files that play untouched stay direct. Otherwise the HLS
    // window reports where its keyframe is, which a progressive remux cannot.
    const packaged =
      codec === "h264" ||
      codec === "hevc" ||
      ((codec === "vp9" || codec === "av1") && !canDirect.value);
    return hlsSupported() && packaged && browser.value.mse && canRemux.value;
  });
  const originalMode = computed<PlaybackMode>(() => {
    if (canOriginalHLS.value) return "original-hls";
    return canDirect.value ? "original-direct" : "original-remux";
  });
  const originalUnavailableReason = computed(() => {
    if (sourceHDR.value && deliveryColor.value === "sdr") return "HDR is disabled";
    if (originalRejected.value || !(canDirect.value || canRemux.value))
      return "Unsupported by this browser";
    return "";
  });

  /** Whether MP3 reaches the browser as it is in a playback mode. */
  function copiesMP3(mode: PlaybackMode): boolean {
    if (mp3Rejected.value || mode === "native-hls") return false;
    if (mode === "original-direct") return audioCodec.value === "mp3";
    const present = !!options.probe.value?.audio?.some(
      (track) => track.codec_name?.toLowerCase() === "mp3",
    );
    return (
      present &&
      browser.value.mp3 &&
      (mode === "adaptive" || browser.value.mp3InMP4)
    );
  }

  /**
   * Gives up whatever most likely made a mode undecodable. Returns what will be
   * used instead, or nothing when no alternative is left.
   */
  function withdraw(mode: PlaybackMode, details: string): string | undefined {
    if (audioCodec.value === "mp3" && copiesMP3(mode)) {
      mp3FallbackReason.value = details;
      return "AAC compatibility audio";
    }
    if (mode.startsWith("original") && canAdaptive.value) {
      originalRejected.value = true;
      return "adaptive quality";
    }
    if (deliveryColor.value === "hdr" && browser.value.adaptive) {
      browser.value = { ...browser.value, hdr: false };
      return "SDR";
    }
  }

  return {
    canAdaptive,
    canOriginalHLS,
    colorPreference,
    copiesMP3,
    deliveryColor,
    detect,
    hdrSupported,
    hlsJs: hlsSupported(),
    mp3FallbackReason,
    nativeHLS: computed(() => browser.value.nativeHLS),
    originalAvailable: computed(() => originalUnavailableReason.value === ""),
    originalMode,
    originalUnavailableReason,
    sourceHDR,
    withdraw,
  };
}
