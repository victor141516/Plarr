import { describe, expect, it } from "vitest";
import { planSource, type SourceRequest } from "./sourcePlan";

const request: SourceRequest = {
  delivery: "adaptive",
  target: 4_805,
  generation: 7,
  mediaBase: "/api/v1/media/film",
  sessionId: "viewer",
  playbackToken: "",
  color: "hdr",
  audio: 3,
  copyMP3: false,
  original: "original-hls",
};

function parameters(url: string) {
  return Object.fromEntries(new URL(url, "http://plarr").searchParams);
}

describe("source plan", () => {
  it("opens adaptive playback shortly before the target with every choice", () => {
    const plan = planSource(request);
    expect(plan).toMatchObject({ mode: "adaptive", offset: 4_800, hls: true, seekable: false });
    expect(plan.url).toContain("/hls/master.m3u8?");
    expect(parameters(plan.url)).toEqual({
      session: "viewer", generation: "7", start: "4800.000", color: "hdr", audio: "3",
    });
  });

  it("opens Original exactly at the target", () => {
    const plan = planSource({ ...request, delivery: "original", copyMP3: true });
    expect(plan).toMatchObject({ mode: "original-hls", offset: 4_805, hls: true });
    expect(parameters(plan.url)).toMatchObject({ start: "4805.000", audioMode: "copy" });
  });

  it("serves a directly playable file whole", () => {
    const plan = planSource({ ...request, delivery: "original", original: "original-direct" });
    expect(plan).toMatchObject({ mode: "original-direct", offset: 0, hls: false, seekable: true });
    expect(parameters(plan.url)).toEqual({ session: "viewer" });
  });

  it("omits the start at the beginning and carries the playback grant", () => {
    const plan = planSource({ ...request, target: 3, playbackToken: "secret" });
    expect(plan.offset).toBe(0);
    expect(parameters(plan.url)).not.toHaveProperty("start");
    expect(parameters(plan.url)).toHaveProperty("playback_token", "secret");
  });
});
