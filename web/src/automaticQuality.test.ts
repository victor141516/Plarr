import { describe, expect, it } from "vitest";
import { AutomaticQuality, type AutomaticQualityInput } from "./automaticQuality";

const levels = [240, 480, 720, 1080].map((height, index) => ({
  height,
  bitrate: [350_000, 1_000_000, 2_500_000, 5_000_000][index]!,
}));

const comfortable: AutomaticQualityInput = {
  now: 1_000_000,
  bufferSeconds: 8,
  bandwidth: 20_000_000,
  independentBandwidth: 20_000_000,
  sourceBitrate: 60_000_000,
  levels,
  level: 0,
  minimumLevel: 0,
  originalAllowed: true,
};

describe("automatic quality", () => {
  it("jumps straight to the best affordable level and then leaves the switch alone", () => {
    const quality = new AutomaticQuality();
    expect(quality.decide(comfortable)).toMatchObject({ type: "level", level: 3 });
    expect(quality.decide({ ...comfortable, now: 1_000_750 })).toEqual({ type: "wait" });
    expect(quality.decide({ ...comfortable, level: 3 })).toMatchObject({ type: "level", level: 3 });
  });

  it("requests Original once per source when both measurements allow it", () => {
    const quality = new AutomaticQuality();
    const input = { ...comfortable, sourceBitrate: 4_000_000 };
    expect(quality.decide(input).type).toBe("original");
    expect(quality.decide(input).type).toBe("level");
    quality.sourceOpened();
    expect(quality.decide(input).type).toBe("original");
    quality.sourceOpened();
    quality.blockOriginal(input.now + 1);
    expect(quality.decide(input).type).toBe("level");
  });

  it("does not trust the stream's own throughput without an independent probe", () => {
    expect(new AutomaticQuality().decide({ ...comfortable, independentBandwidth: 0 })).toMatchObject({
      type: "level",
      level: 0,
    });
  });

  it("goes back to the playing level when a switch runs dry, and pauses upgrades", () => {
    const quality = new AutomaticQuality();
    quality.decide(comfortable);
    const dry = { ...comfortable, bufferSeconds: 0.2 };
    expect(quality.decide({ ...dry, now: 1_001_000 }).type).toBe("wait");
    expect(quality.decide({ ...dry, now: 1_004_000 })).toMatchObject({ type: "reopen", level: 0 });
    quality.sourceOpened();
    expect(quality.decide({ ...comfortable, now: 1_010_000 })).toMatchObject({ level: 0 });
    expect(quality.decide({ ...comfortable, now: 1_040_000 })).toMatchObject({ level: 3 });
  });

  it("lowers a level that cannot keep up, but never below the decodable floor", () => {
    const starve = (level: number, minimumLevel: number) => {
      const quality = new AutomaticQuality();
      const input = { ...comfortable, level, minimumLevel, bufferSeconds: 0 };
      quality.decide(input);
      return quality.decide({ ...input, now: input.now + 3_000 });
    };
    expect(starve(2, 1)).toMatchObject({ type: "reopen", level: 1 });
    expect(starve(1, 1)).toEqual({ type: "wait" });
  });

  it("does not count the empty buffer of a seek as starvation", () => {
    const quality = new AutomaticQuality();
    const input = { ...comfortable, level: 2, bufferSeconds: 0 };
    quality.decide(input);
    quality.seeking();
    expect(quality.decide({ ...input, now: input.now + 3_500 })).toEqual({ type: "wait" });
  });

  it("avoids a level that failed twice until Auto is chosen again", () => {
    const quality = new AutomaticQuality();
    quality.bufferFailed(3, 1);
    quality.bufferFailed(3, 2);
    expect(quality.decide(comfortable)).toMatchObject({ level: 2 });
    quality.sourceOpened();
    quality.forgetFailures();
    expect(quality.decide(comfortable)).toMatchObject({ level: 3 });
  });
});
