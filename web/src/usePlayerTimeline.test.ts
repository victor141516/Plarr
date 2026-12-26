// @vitest-environment jsdom
import { shallowRef } from "vue";
import { describe, expect, it, vi } from "vitest";
import { usePlayerTimeline } from "./usePlayerTimeline";

function ranges(...values: Array<[number, number]>): TimeRanges {
  return {
    length: values.length,
    start: (index: number) => values[index]![0],
    end: (index: number) => values[index]![1],
  };
}

function player() {
  const element = document.createElement("video");
  const media = {
    buffered: ranges(),
    seekable: ranges(),
    readyState: 0,
  };
  for (const name of ["buffered", "seekable", "readyState"] as const)
    Object.defineProperty(element, name, { get: () => media[name] });
  const play = vi
    .spyOn(element, "play")
    .mockImplementation(() => Promise.resolve());
  const timeline = usePlayerTimeline({ video: shallowRef(element) });
  timeline.duration.value = 8_000;
  const open = (offset: number, target: number, resume = true) =>
    timeline.open({ offset, target, resume, seekable: false });
  return { element, media, open, play, timeline };
}

describe("reaching the requested position", () => {
  it("waits until playable media covers it", () => {
    const { element, media, open, play, timeline } = player();
    open(4_994, 5_000);
    media.seekable = ranges([0, 12]);
    expect(timeline.completePendingPosition()).toBe(false);
    expect(timeline.pending.value).toBe(5_000);

    media.buffered = ranges([0.4, 8.4]);
    expect(timeline.completePendingPosition()).toBe(true);
    expect(timeline.pending.value).toBeUndefined();
    expect(element.currentTime).toBeCloseTo(6.4);
    expect(timeline.current.value).toBeCloseTo(5_000);
    expect(play).toHaveBeenCalledOnce();
  });

  it("trusts the media timestamp over where the buffer begins", () => {
    const { element, media, open, timeline } = player();
    open(100, 100);
    timeline.setMediaZero(96); // the copied source begins at an earlier keyframe
    media.buffered = ranges([0, 10]);
    expect(timeline.completePendingPosition()).toBe(true);
    expect(element.currentTime).toBeCloseTo(4);
    expect(timeline.mediaZero.value).toBeCloseTo(96);
  });

  it("starts where the media begins when that is later than requested", () => {
    const { element, media, open, timeline } = player();
    open(100, 100);
    timeline.setMediaZero(100);
    media.buffered = ranges([1.5, 10]);
    expect(timeline.completePendingPosition()).toBe(true);
    expect(element.currentTime).toBeCloseTo(1.5);
    expect(timeline.current.value).toBeCloseTo(101.5);
  });

  it("stays paused when the viewer was paused", () => {
    const { media, open, play, timeline } = player();
    open(0, 5, false);
    media.buffered = ranges([0, 10]);
    expect(timeline.completePendingPosition()).toBe(true);
    expect(play).not.toHaveBeenCalled();
  });
});

describe("seeking inside the source", () => {
  it("only reaches what the window contains", () => {
    const { element, media, open, timeline } = player();
    open(100, 100);
    media.buffered = media.seekable = ranges([0, 30]);
    timeline.completePendingPosition();
    expect(timeline.seekWithinSource(120)).toBe(true);
    expect(element.currentTime).toBeCloseTo(20);
    expect(timeline.seekWithinSource(3_600)).toBe(false);
    expect(timeline.seekWithinSource(50)).toBe(false);
  });

  it("asks for another source while the first position is still pending", () => {
    const { media, open, timeline } = player();
    open(100, 110);
    media.seekable = ranges([0, 30]);
    expect(timeline.seekWithinSource(120)).toBe(false);
  });

  it("reaches everything in a seekable file", () => {
    const { element, media, timeline } = player();
    timeline.open({ offset: 0, target: 0, resume: false, seekable: true });
    expect(timeline.seekWithinSource(1_800)).toBe(true); // before metadata
    media.readyState = 1;
    timeline.completePendingPosition();
    expect(element.currentTime).toBe(1_800);
    expect(timeline.seekWithinSource(3_600)).toBe(true);
    expect(element.currentTime).toBe(3_600);
  });
});
