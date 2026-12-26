import { describe, expect, it } from "vitest";
import { clampVolume } from "./playerState";

describe("volume controls", () => {
  it("clamps slider values to the media element range", () => {
    expect(clampVolume(-1)).toBe(0);
    expect(clampVolume(0.42)).toBe(0.42);
    expect(clampVolume(2)).toBe(1);
  });
});
