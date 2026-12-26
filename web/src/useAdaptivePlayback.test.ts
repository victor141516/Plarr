// @vitest-environment jsdom
import { cleanup, render } from "@testing-library/vue";
import { defineComponent, shallowRef } from "vue";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useAdaptivePlayback } from "./useAdaptivePlayback";

vi.mock("hls.js", () => {
  class Hls {
    static Events = {
      MANIFEST_PARSED: "manifestParsed", FRAG_LOADED: "fragLoaded",
      FRAG_BUFFERED: "fragBuffered", LEVEL_UPDATED: "levelUpdated",
      LEVEL_SWITCHED: "levelSwitched", ERROR: "error",
    };
    static ErrorTypes = { NETWORK_ERROR: "networkError", MEDIA_ERROR: "mediaError" };
    levels = [{ height: 360, bitrate: 1_000_000 }];
    audioTracks: Array<{ name: string; lang: string }> = [];
    audioTrack = -1;
    handlers = new Map<string, (...args: any[]) => void>();
    on(event: string, handler: (...args: any[]) => void) { this.handlers.set(event, handler); }
    trigger(event: string, data: unknown) { this.handlers.get(event)?.(event, data); }
    attachMedia() {}
    loadSource() {}
    stopLoad = vi.fn();
    destroy() {}
  }
  return { default: Hls };
});

function mountPlayback(audioCodec: string | undefined, recovered = true) {
  let playback!: ReturnType<typeof useAdaptivePlayback>;
  const onCodecFailure = vi.fn(() => recovered);
  const failPlayback = vi.fn();
  const completePendingPosition = vi.fn();
  const options: Parameters<typeof useAdaptivePlayback>[0] = {
    video: shallowRef(document.createElement("video")), loading: shallowRef(false),
    fatal: shallowRef(""),
    probe: shallowRef({ durationSeconds: 120, audio: audioCodec ? [{
      index: 1, codec_name: audioCodec, codec_type: "audio", channels: 2,
    }] : [] }),
    configuredLevels: shallowRef([{ height: 360, bitrate: 1_000_000 }]),
    availableLevels: shallowRef([]), diagnosticMode: shallowRef("adaptive"),
    activeLevelIndex: shallowRef(-1), bandwidthEstimate: shallowRef(0),
    recentBandwidthProbe: () => 0, bufferedSeconds: shallowRef(0),
    diagnosticsDecision: shallowRef(""), quality: shallowRef("360p"),
    manualLevel: shallowRef(0), current: shallowRef(45),
    timeline: { offset: 0, mediaOrigin: undefined, pendingAbsolute: undefined, resumeAfterLoad: true },
    params: new URLSearchParams(), base: "/api/v1/media/test", sessionId: "test",
    emit: vi.fn(), setMode: vi.fn(), resetElement: vi.fn(), setMediaZero: vi.fn(), completePendingPosition,
    bufferAhead: () => 0, updatePlaybackSignals: vi.fn(), getDeliveryColor: () => "sdr",
    canUseOriginal: () => false, nextGeneration: () => 1, onAutomaticOriginal: vi.fn(),
    onAVSyncReconciliation: () => false, armStartupWatchdog: vi.fn(),
    clearStartupWatchdog: vi.fn(), failPlayback, onPlaybackLoad: vi.fn(),
    recoverExpiredWindow: vi.fn(), shouldResumePlayback: () => true,
    preferMP3Copy: () => audioCodec === "mp3", onCodecFailure,
  };
  render(defineComponent({ setup() { playback = useAdaptivePlayback(options); return () => null; } }));
  playback.setAutomatic(false);
  playback.loadAdaptiveAt(45, true);
  const hls = playback.getHls()!;
  const parsed = (tracks = hls.audioTracks) => hls.trigger("manifestParsed" as never, { audioTracks: tracks } as never);
  return { playback, hls, parsed, options, onCodecFailure, failPlayback, completePendingPosition };
}

describe("adaptive audio availability", () => {
  afterEach(cleanup);

  it("recovers MP3 tracks silently discarded by the HLS codec filter before starting video-only playback", () => {
    const fixture = mountPlayback("mp3");
    fixture.parsed();
    expect(fixture.onCodecFailure).toHaveBeenCalledWith(expect.stringContaining("No playable audio tracks"));
    expect(fixture.failPlayback).not.toHaveBeenCalled();
    expect(fixture.completePendingPosition).not.toHaveBeenCalled();
    expect(fixture.options.timeline.pendingAbsolute).toBe(45);
    expect(fixture.options.timeline.resumeAfterLoad).toBe(true);
    expect(fixture.options.manualLevel.value).toBe(0);
    fixture.parsed();
    expect(fixture.onCodecFailure).toHaveBeenCalledOnce();
  });

  it.each(["mp3", "aac"])("keeps a playable %s alternate track without requesting fallback", (codec) => {
    const fixture = mountPlayback(codec);
    fixture.hls.audioTracks.push({ name: "Audio 1", lang: "und" } as never);
    fixture.parsed();
    expect(fixture.onCodecFailure).not.toHaveBeenCalled();
    expect(fixture.failPlayback).not.toHaveBeenCalled();
    expect(fixture.completePendingPosition).toHaveBeenCalled();
  });

  it("allows content with no source audio", () => {
    const fixture = mountPlayback(undefined);
    fixture.parsed();
    expect(fixture.onCodecFailure).not.toHaveBeenCalled();
    expect(fixture.failPlayback).not.toHaveBeenCalled();
  });

  it("uses manifest tracks before HLS has selected the active audio group", () => {
    const fixture = mountPlayback("aac");
    expect(fixture.hls.audioTracks).toHaveLength(0);
    fixture.parsed([{ name: "Audio 1", lang: "und" } as never]);
    expect(fixture.onCodecFailure).not.toHaveBeenCalled();
    expect(fixture.failPlayback).not.toHaveBeenCalled();
  });

  it("allows original HLS audio carried in the video segments", () => {
    const fixture = mountPlayback("aac");
    fixture.playback.loadOriginalHls(fixture.options.video.value!, "/original.m3u8");
    fixture.playback.getHls()!.trigger("manifestParsed" as never, {} as never);
    expect(fixture.onCodecFailure).not.toHaveBeenCalled();
    expect(fixture.failPlayback).not.toHaveBeenCalled();
  });

  it("reports missing audio when no compatibility retry is available", () => {
    const fixture = mountPlayback("aac", false);
    fixture.parsed();
    expect(fixture.failPlayback).toHaveBeenCalledWith("Audio playback failed.", expect.stringContaining("No playable audio tracks"));
    expect(fixture.hls.stopLoad).toHaveBeenCalledOnce();
  });
});
