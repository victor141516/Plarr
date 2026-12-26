// @vitest-environment jsdom
import { effectScope, shallowRef } from "vue";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PlayerProbe, PlayerTrack } from "./playerTypes";
import { usePlaybackCapabilities } from "./usePlaybackCapabilities";
import { usePlaybackSession } from "./usePlaybackSession";
import { usePlayerTimeline } from "./usePlayerTimeline";

interface FakeHls {
  url: string;
  audioTrack: number;
  loadLevel: number;
  destroyed: boolean;
  stopLoad: ReturnType<typeof vi.fn>;
  recoverMediaError: ReturnType<typeof vi.fn>;
  trigger(event: string, data?: unknown): void;
}
const instances = vi.hoisted(() => [] as FakeHls[]);

vi.mock("hls.js", () => ({
  default: class {
    static Events = {
      MANIFEST_PARSED: "manifest",
      INIT_PTS_FOUND: "initPTS",
      FRAG_LOADED: "loaded",
      FRAG_BUFFERED: "buffered",
      LEVEL_UPDATED: "updated",
      LEVEL_SWITCHED: "switched",
      ERROR: "error",
    };
    static ErrorTypes = { NETWORK_ERROR: "network", MEDIA_ERROR: "media" };
    static isSupported = () => true;
    url = "";
    config = {};
    levels = [
      { height: 360, bitrate: 1_200_000 },
      { height: 720, bitrate: 3_300_000 },
    ];
    audioTrack = -1;
    destroyed = false;
    bandwidthEstimate = 3_800_000;
    loadLevel = 0;
    listeners = new Map<string, (event: string, data: unknown) => void>();
    stopLoad = vi.fn();
    recoverMediaError = vi.fn();
    constructor() {
      instances.push(this as unknown as FakeHls);
    }
    on(event: string, listener: (event: string, data: unknown) => void) {
      this.listeners.set(event, listener);
    }
    trigger(event: string, data: unknown = {}) {
      this.listeners.get(event)?.(event, data);
    }
    attachMedia() {}
    loadSource(url: string) {
      this.url = url;
    }
    destroy() {
      this.destroyed = true;
    }
  },
}));

const track = (codec: string): PlayerTrack => ({
  index: 1,
  codec_name: codec,
  codec_type: "audio",
  channels: 2,
});

function player({ codec = "aac", originalRequested = false } = {}) {
  const element = document.createElement("video");
  vi.spyOn(element, "canPlayType").mockReturnValue("probably");
  vi.spyOn(element, "pause").mockImplementation(() => undefined);
  vi.spyOn(element, "load").mockImplementation(() => undefined);
  const probe = shallowRef<PlayerProbe | null>({
    durationSeconds: 8_000,
    remuxCandidate: true,
    video: { index: 0, codec_type: "video", codec_name: "h264", height: 720 },
    audio: codec ? [track(codec)] : [],
  } as PlayerProbe);
  const audio = shallowRef<number | undefined>(codec ? 1 : undefined);
  const video = shallowRef(element);
  const loading = shallowRef(false);
  const lease = { cancelActiveJobs: vi.fn(), resumeActiveJobs: vi.fn() };
  const emit = vi.fn();
  const scope = effectScope();
  const { session, timeline } = scope.run(() => {
    const timeline = usePlayerTimeline({ video });
    timeline.duration.value = 8_000;
    const capabilities = usePlaybackCapabilities({
      probe,
      selectedAudio: shallowRef(codec ? track(codec) : undefined),
    });
    capabilities.detect(element);
    const session = usePlaybackSession({
      source: {
        mediaBase: "/api/v1/media/test",
        sessionId: "test",
        playbackToken: "",
        originalRequested,
      },
      video,
      probe,
      configuredLevels: shallowRef([
        { height: 360, bitrate: 900_000 },
        { height: 720, bitrate: 2_700_000 },
      ]),
      audio,
      loading,
      timeline,
      capabilities,
      independentBandwidth: () => 3_800_000,
      lease,
      emit,
      onAuthorizationExpired: vi.fn(),
    });
    return { session, timeline };
  })!;
  return { audio, element, emit, lease, loading, scope, session, timeline };
}

const latest = () => instances.at(-1)!;
const opened = () => {
  const url = new URL(latest().url, "http://plarr.test");
  return { path: url.pathname, query: Object.fromEntries(url.searchParams) };
};
/** Lets reports that wait for hls.js to finish its own event arrive. */
const settle = () => vi.advanceTimersByTimeAsync(0);

beforeEach(() => {
  instances.length = 0;
  vi.useFakeTimers();
  vi.stubGlobal("MediaSource", { isTypeSupported: () => true });
  vi.spyOn(console, "error").mockImplementation(() => undefined);
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("audio the browser discards", () => {
  it("asks for AAC once and then gives up", async () => {
    const { session, timeline } = player({ codec: "mp3" });
    session.start(45, true);
    expect(opened().query.audioMode).toBe("copy");

    latest().trigger("manifest", { audioTracks: [] });
    latest().trigger("manifest", { audioTracks: [] });
    await settle();
    expect(instances).toHaveLength(2);
    expect(instances[0]!.stopLoad).toHaveBeenCalledOnce();
    expect(opened().query.audioMode).toBeUndefined();
    expect(timeline.pending.value).toBe(45);
    expect(timeline.resumeWhenReady.value).toBe(true);

    latest().trigger("manifest", { audioTracks: [] });
    await settle();
    expect(instances).toHaveLength(2);
    expect(session.fatal.value).toBe("Playback failed.");
    expect(session.issue.value).toContain("No playable audio tracks");
  });

  it("accepts a source without audio", async () => {
    const { session } = player({ codec: "" });
    session.start(0, true);
    latest().trigger("manifest", { audioTracks: [] });
    await settle();
    expect(session.fatal.value).toBe("");
    expect(session.availableLevels.value.map((level) => level.height)).toEqual([
      360, 720,
    ]);
  });

  it("accepts Original, whose audio travels with the video", async () => {
    const { session } = player({ originalRequested: true });
    session.start(0, true);
    expect(session.mode.value).toBe("original-hls");
    latest().trigger("manifest", { audioTracks: [] });
    await settle();
    expect(instances).toHaveLength(1);
    expect(session.fatal.value).toBe("");
  });
});

describe("capabilities", () => {
  it("plays a file directly only when the chosen audio is reachable", () => {
    const element = document.createElement("video");
    vi.spyOn(element, "canPlayType").mockReturnValue("probably");
    Object.defineProperty(element, "audioTracks", { value: undefined });
    const tracks = [track("aac"), { ...track("aac"), index: 2 }];
    const selectedAudio = shallowRef<PlayerTrack>(tracks[0]!);
    const capabilities = usePlaybackCapabilities({
      probe: shallowRef({
        directPlayCandidate: true,
        remuxCandidate: true,
        video: { index: 0, codec_type: "video", codec_name: "vp8" },
        audio: tracks,
      } as unknown as PlayerProbe),
      selectedAudio,
    });
    capabilities.detect(element);
    expect(capabilities.originalMode.value).toBe("original-direct");
    selectedAudio.value = tracks[1]!;
    expect(capabilities.originalMode.value).toBe("original-remux");
  });
});

describe("opening another source", () => {
  it("goes to the latest position when seeks follow each other", () => {
    const { session, timeline } = player();
    session.start(0, true);
    session.seek(3_600);
    session.seek(5_000);
    expect(instances.map((instance) => instance.destroyed)).toEqual([
      true,
      true,
      false,
    ]);
    expect(timeline.pending.value).toBe(5_000);
    expect(timeline.current.value).toBe(5_000);
    expect(timeline.resumeWhenReady.value).toBe(true);
  });

  it("keeps the chosen audio and quality", () => {
    const { audio, session, timeline } = player();
    session.start(0, true);
    latest().trigger("manifest", { audioTracks: [{}, {}] });
    session.choose({ kind: "level", index: 1 }, "");
    session.applyChoices();
    audio.value = 4;
    expect(session.switchAudio(1)).toBe(true); // nothing to switch yet
    expect(opened().query.audio).toBe("4");
    timeline.pending.value = undefined;
    expect(session.switchAudio(1)).toBe(true);
    expect(latest().audioTrack).toBe(1);
    session.seek(3_600);
    expect(opened().query.audio).toBe("4");
    expect(session.quality.value).toBe("720p");
  });

  it("ignores whatever a replaced source still reports", async () => {
    const { session } = player();
    session.start(0, true);
    session.seek(3_600);
    instances[0]!.trigger("switched", { level: 1 });
    instances[0]!.trigger("error", {
      type: "other",
      details: "late",
      fatal: true,
    });
    await settle();
    expect(session.activeLevelIndex.value).toBe(-1);
    expect(session.fatal.value).toBe("");
  });

  it("reopens an expired window where the viewer is", async () => {
    const { session, timeline } = player();
    session.start(0, true);
    session.seek(3_600);
    const expired = {
      type: "network",
      details: "fragLoadError",
      fatal: false,
      response: { code: 409 },
    };
    latest().trigger("error", expired);
    latest().trigger("error", expired);
    await settle();
    expect(instances).toHaveLength(3);
    expect(timeline.pending.value).toBe(3_600);
    expect(session.fatal.value).toBe("");
  });
});

describe("sources that do not play", () => {
  it("replaces an Original the browser cannot decode with adaptive quality", async () => {
    const { session } = player({ originalRequested: true });
    session.start(120, true);
    for (let attempt = 0; attempt < 4; attempt++)
      latest().trigger("error", {
        type: "media",
        details: "bufferAppendError",
        fatal: true,
      });
    await settle();
    expect(instances[0]!.recoverMediaError).toHaveBeenCalledTimes(3);
    expect(session.mode.value).toBe("adaptive");
    expect(session.quality.value).toBe("Auto");
    expect(session.fatal.value).toBe("");
  });

  it("tries a source that never starts once more before failing", async () => {
    const { emit, lease, loading, session } = player();
    session.start(120, true);
    await vi.advanceTimersByTimeAsync(15_000);
    expect(instances).toHaveLength(2);
    expect(session.fatal.value).toBe("");
    await vi.advanceTimersByTimeAsync(15_000);
    expect(instances).toHaveLength(2);
    expect(latest().destroyed).toBe(true);
    expect(session.fatal.value).toBe("Playback could not start.");
    expect(loading.value).toBe(false);
    expect(lease.cancelActiveJobs).toHaveBeenCalledOnce();
    expect(emit).toHaveBeenCalledWith("playback-error", expect.anything());
  });

  it("still times out when media trickles in without becoming playable", async () => {
    const { element, session, timeline } = player();
    session.start(0, true);
    timeline.pending.value = undefined;
    Object.defineProperty(element, "readyState", { value: 2 });
    session.mediaWaiting();
    for (let second = 0; second < 15; second++) {
      session.mediaReady();
      await vi.advanceTimersByTimeAsync(1_000);
    }
    expect(instances).toHaveLength(2);
  });

  it("upgrades only when the connection carries the peaks of a level", () => {
    const { element, session, timeline } = player();
    session.start(0, true);
    latest().trigger("manifest", { audioTracks: [{}] });
    latest().trigger("switched", { level: 0 });
    timeline.pending.value = undefined;
    Object.defineProperty(element, "buffered", {
      value: { length: 1, start: () => 0, end: () => 8 },
    });
    session.tick(true); // 82% of 3.8 Mbps is below the 3.3 Mbps peak
    expect(latest().loadLevel).toBe(0);
    expect(session.availableLevels.value[1]!.bitrate).toBe(2_700_000);
  });

  it("closes the source with its component", () => {
    const { scope, session } = player();
    session.start(0, true);
    scope.stop();
    expect(latest().destroyed).toBe(true);
  });
});
