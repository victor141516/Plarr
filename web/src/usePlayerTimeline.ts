import { computed, ref, shallowRef, type Ref } from "vue";
import {
  absoluteTimeForMedia,
  bufferedRangesForTimeline,
  mediaTimeForAbsolute,
  type MediaRange,
} from "./mediaTimeline";

export type PlayerTimeline = ReturnType<typeof usePlayerTimeline>;

/** Tolerance for positions at the edge of a buffered range. */
const RANGE_TOLERANCE_SECONDS = 0.15;

/**
 * Relates the clock of the media element, which restarts with every source, to
 * the position in the programme, and holds the position a new source must reach.
 */
export function usePlayerTimeline(options: {
  video: Readonly<Ref<HTMLVideoElement | null>>;
}) {
  const current = ref(0);
  const duration = ref(0);
  const bufferedSeconds = ref(0);
  const bufferedRanges = ref<MediaRange[]>([]);
  const scrubbing = shallowRef(false);

  /** Programme time where the source was asked to begin. */
  const offset = shallowRef(0);
  /** Element time that corresponds to the offset, once the media reveals it. */
  const mediaOrigin = shallowRef<number>();
  const seekable = shallowRef(false);
  /** Position the source has to reach before it counts as playing. */
  const pending = shallowRef<number>();
  const resumeWhenReady = shallowRef(false);

  const playedPercent = computed(() =>
    duration.value > 0
      ? Math.max(0, Math.min(100, (current.value / duration.value) * 100))
      : 0,
  );
  const bufferedRangeStyles = computed(() =>
    bufferedRanges.value.map((range) => ({
      left: `${(range.start / duration.value) * 100}%`,
      width: `${((range.end - range.start) / duration.value) * 100}%`,
    })),
  );
  /**
   * Programme time shown when the media element is at zero. Subtitles and other
   * absolute cues need it.
   */
  const mediaZero = computed(() =>
    mediaOrigin.value === undefined
      ? undefined
      : offset.value - mediaOrigin.value,
  );

  /** Starts over for a new source that must reach the target. */
  function open(source: {
    offset: number;
    seekable: boolean;
    target: number;
    resume: boolean;
  }): void {
    offset.value = source.offset;
    seekable.value = source.seekable;
    mediaOrigin.value = source.seekable ? 0 : undefined;
    pending.value = source.target;
    resumeWhenReady.value = source.resume;
  }

  // A copied source starts at the keyframe before the requested time. Only the
  // media itself knows where that is, so prefer its timestamp over assuming
  // that the first buffered frame is the requested position.
  function setMediaZero(sourceSeconds: number): void {
    mediaOrigin.value = offset.value - sourceSeconds;
  }

  function toAbsolute(mediaSeconds: number): number {
    return absoluteTimeForMedia(mediaSeconds, offset.value, mediaOrigin.value ?? 0);
  }

  function absoluteTime(): number {
    return toAbsolute(options.video.value?.currentTime ?? 0);
  }

  /** Moves the element to the pending position as soon as it can play there. */
  function completePendingPosition(): boolean {
    const element = options.video.value;
    if (!element || pending.value === undefined) return false;
    let local: number;
    if (seekable.value) {
      if (element.readyState < 1) return false;
      local = pending.value;
    } else {
      if (!element.buffered.length) return false;
      const first = element.buffered.start(0);
      mediaOrigin.value ??= first;
      local = mediaTimeForAbsolute(pending.value, offset.value, mediaOrigin.value);
      if (!contains(element.buffered, local)) {
        // Sources load in order, so media that begins after the requested time
        // will never cover it. Start where it does begin instead of waiting.
        if (first <= local) return false;
        local = first;
      }
    }
    element.currentTime = local;
    current.value = toAbsolute(local);
    pending.value = undefined;
    if (resumeWhenReady.value) {
      resumeWhenReady.value = false;
      // Browsers may forbid playback that the viewer did not start, and a new
      // source interrupts the previous attempt. The controls show both.
      element.play()?.catch(() => undefined);
    }
    return true;
  }

  /** Seeks inside the open source. Returns false when it has to be reopened. */
  function seekWithinSource(target: number): boolean {
    const element = options.video.value;
    if (!element) return false;
    if (pending.value !== undefined) {
      if (!seekable.value) return false;
      pending.value = target;
      return true;
    }
    const local = mediaTimeForAbsolute(target, offset.value, mediaOrigin.value ?? 0);
    const reachable =
      seekable.value ||
      (target >= offset.value &&
        (contains(element.seekable, local) || contains(element.buffered, local)));
    if (reachable) element.currentTime = local;
    return reachable;
  }

  function clamp(position: number): number {
    return Math.max(0, Math.min(duration.value || position, position));
  }

  function bufferAhead(): number {
    const element = options.video.value;
    if (!element) return 0;
    const index = indexOfRange(element.buffered, element.currentTime);
    return index < 0
      ? 0
      : Math.max(0, element.buffered.end(index) - element.currentTime);
  }

  function updateBuffered(): void {
    const element = options.video.value;
    bufferedSeconds.value = bufferAhead();
    if (!element || !duration.value) {
      bufferedRanges.value = [];
      return;
    }
    bufferedRanges.value = bufferedRangesForTimeline(
      Array.from({ length: element.buffered.length }, (_, index) => ({
        start: element.buffered.start(index),
        end: element.buffered.end(index),
      })),
      duration.value,
      offset.value,
      mediaOrigin.value ?? 0,
    );
  }

  /** Follows the element, unless a seek or the viewer's hand is ahead of it. */
  function followElement(): void {
    if (scrubbing.value || pending.value !== undefined) return;
    current.value = Math.min(duration.value || Infinity, absoluteTime());
  }

  return {
    absoluteTime,
    bufferAhead,
    bufferedRangeStyles,
    bufferedSeconds,
    clamp,
    completePendingPosition,
    current,
    duration,
    followElement,
    mediaZero,
    open,
    pending,
    playedPercent,
    resumeWhenReady,
    scrubbing,
    seekWithinSource,
    setMediaZero,
    updateBuffered,
  };
}

function indexOfRange(ranges: TimeRanges, value: number): number {
  for (let index = 0; index < ranges.length; index++) {
    if (
      value >= ranges.start(index) - RANGE_TOLERANCE_SECONDS &&
      value <= ranges.end(index) + RANGE_TOLERANCE_SECONDS
    ) {
      return index;
    }
  }
  return -1;
}

function contains(ranges: TimeRanges, value: number): boolean {
  return indexOfRange(ranges, value) >= 0;
}
