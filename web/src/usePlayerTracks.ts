import {
  computed,
  onBeforeUnmount,
  ref,
  watch,
  type Ref,
  type ShallowRef,
} from "vue";
import { chooseTrack, type PlarrEventType } from "./protocol";
import type { PlayerProbe, PlayerTrack } from "./playerTypes";
import { playbackURL } from "./playbackURL";
import { createCueShifter } from "./subtitleTiming";

interface PlayerTracksOptions {
  probe: ShallowRef<PlayerProbe | null>;
  video: Ref<HTMLVideoElement | null>;
  base: string;
  playbackToken?: string;
  params: URLSearchParams;
  /** Programme time shown when the media element is at zero. */
  mediaZero: Readonly<Ref<number | undefined>>;
  emit: (type: PlarrEventType, payload?: Record<string, unknown>) => void;
}

export function usePlayerTracks(options: PlayerTracksOptions) {
  const audio = ref<number>();
  const subtitle = ref<number>();
  const subtitlesEnabled = ref(false);
  let subtitleTimer: number | undefined;
  const cueShifter = createCueShifter(() => options.mediaZero.value);
  watch(options.mediaZero, () => {
    for (const node of options.video.value?.querySelectorAll("track") ?? []) {
      cueShifter.align(node.track);
    }
  });

  const audioTracks = computed<PlayerTrack[]>(
    () =>
      options.probe.value?.audio?.map((track: PlayerTrack) => ({
        ...track,
        language: track.tags?.language || "und",
        name:
          track.tags?.title ||
          track.tags?.language?.toUpperCase() ||
          `Audio ${track.index}`,
      })) || [],
  );
  const subtitleTracks = computed<PlayerTrack[]>(
    () =>
      options.probe.value?.subtitles?.map((track: PlayerTrack) => ({
        ...track,
        language: track.tags?.language || "und",
        name:
          track.tags?.title ||
          track.tags?.language?.toUpperCase() ||
          `Subtitle ${track.index}`,
      })) || [],
  );
  const selectedAudioTrack = computed(
    () =>
      audioTracks.value.find((track) => track.index === audio.value) ||
      audioTracks.value[0],
  );

  /** Place of the selected stream among the audio streams. */
  const selectedPosition = computed(() =>
    Math.max(
      0,
      audioTracks.value.findIndex((track) => track.index === audio.value),
    ),
  );

  function initialize() {
    audio.value = chooseTrack(
      audioTracks.value,
      options.params.get("audio") || undefined,
      options.params.get("audioTitle") || undefined,
    )?.index;
    subtitle.value = chooseTrack(
      subtitleTracks.value,
      options.params.get("subtitles") || undefined,
      options.params.get("subtitleTitle") || undefined,
    )?.index;
    subtitlesEnabled.value = options.params.get("subtitlesEnabled") === "true";
  }

  function applyNativeTracks() {
    const list = (
      options.video.value as
        | (HTMLVideoElement & { audioTracks?: ArrayLike<{ enabled: boolean }> })
        | null
    )?.audioTracks;
    if (!list) return;
    for (let position = 0; position < list.length; position++) {
      list[position]!.enabled = position === selectedPosition.value;
    }
  }

  function applySubtitle() {
    const element = options.video.value;
    if (!element) return;
    for (const old of [...element.querySelectorAll("track")]) old.remove();
    if (subtitle.value === undefined) return;
    const node = document.createElement("track");
    const selected = subtitleTracks.value.find(
      (track) => track.index === subtitle.value,
    );
    node.kind = "subtitles";
    node.label = selected?.name || "Subtitles";
    node.srclang = selected?.language || "und";
    node.src = playbackURL(
      `${options.base}/subtitles/${subtitle.value}.vtt`,
      options.playbackToken,
    );
    node.default = subtitlesEnabled.value;
    node.addEventListener("load", () => cueShifter.align(node.track));
    element.appendChild(node);
    if (subtitleTimer) window.clearTimeout(subtitleTimer);
    subtitleTimer = window.setTimeout(() => {
      subtitleTimer = undefined;
      for (const track of [...element.textTracks]) {
        track.mode = subtitlesEnabled.value ? "showing" : "disabled";
      }
    }, 300);
  }

  /** Records the choice. Whoever plays the media has to apply it. */
  function selectAudio(index: number) {
    audio.value = index;
    const track = audioTracks.value.find((item) => item.index === index);
    options.emit("audio-track-changed", {
      audioLanguage: track?.language,
      audioTitle: track?.name,
    });
  }

  function selectSubtitle(index?: number) {
    subtitle.value = index;
    subtitlesEnabled.value = index !== undefined;
    applySubtitle();
    const track = subtitleTracks.value.find((item) => item.index === index);
    options.emit(
      index === undefined ? "subtitles-disabled" : "subtitle-track-changed",
      {
        subtitleLanguage: track?.language,
        subtitleTitle: track?.name,
        subtitlesEnabled: subtitlesEnabled.value,
      },
    );
  }

  onBeforeUnmount(() => {
    if (subtitleTimer) window.clearTimeout(subtitleTimer);
  });

  return {
    applyNativeTracks,
    applySubtitle,
    audio,
    audioTracks,
    initialize,
    selectedAudioTrack,
    selectedPosition,
    selectAudio,
    selectSubtitle,
    subtitle,
    subtitleTracks,
    subtitlesEnabled,
  };
}
