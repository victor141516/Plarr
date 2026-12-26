import { describe, expect, it } from "vitest";
import { createCueShifter } from "./subtitleTiming";

function trackWith(...starts: number[]): TextTrack {
  const cues = starts.map((startTime) => ({ startTime, endTime: startTime + 1 }));
  return { cues } as unknown as TextTrack;
}

describe("subtitle timing", () => {
  it("keeps cues on the programme clock across successive seek windows", () => {
    let mediaZero: number | undefined = 4_800;
    const shifter = createCueShifter(() => mediaZero);
    const track = trackWith(4_795, 4_805);

    shifter.align(track);
    expect([...track.cues!].map((cue) => cue.startTime)).toEqual([-5, 5]);

    shifter.align(track);
    expect(track.cues![1]!.startTime).toBe(5);

    mediaZero = 60;
    shifter.align(track);
    expect(track.cues![1]!.startTime).toBe(4_745);
    expect(track.cues![1]!.endTime).toBe(4_746);
  });

  it("waits until the window start is known", () => {
    const track = trackWith(10);
    createCueShifter(() => undefined).align(track);
    expect(track.cues![0]!.startTime).toBe(10);
  });
});
