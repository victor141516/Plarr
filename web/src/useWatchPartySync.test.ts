// @vitest-environment jsdom
import { effectScope, shallowRef } from "vue";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PartyState } from "./useWatchParty";
import { useWatchPartySync } from "./useWatchPartySync";

const room = vi.hoisted(() => ({
  onState: (_state: unknown) => undefined as void,
  command: vi.fn(),
}));
vi.mock("./useWatchParty", () => ({
  useWatchParty: (
    _room: string,
    _token: string,
    onState: (state: unknown) => void,
  ) => {
    room.onState = onState;
    return { connect: () => Promise.resolve(), command: room.command };
  },
}));

function state(overrides: Partial<PartyState> = {}): PartyState {
  return {
    type: "state",
    position: 100,
    playing: true,
    intent: true,
    rate: 1,
    participants: 2,
    buffering: 0,
    revision: 1,
    serverTime: 0,
    ...overrides,
  };
}

async function viewer(position = 100) {
  const element = document.createElement("video");
  let paused = true;
  Object.defineProperty(element, "paused", { get: () => paused });
  const play = vi.spyOn(element, "play").mockImplementation(() => {
    paused = false;
    return Promise.resolve();
  });
  const pause = vi
    .spyOn(element, "pause")
    .mockImplementation(() => void (paused = true));
  const local = {
    video: shallowRef(element),
    loading: shallowRef(false),
    current: shallowRef(position),
    absoluteTime: () => local.current.value,
    seek: vi.fn(),
    setRate: vi.fn(),
  };
  const scope = effectScope();
  const sync = scope.run(() => useWatchPartySync("room", "", local))!;
  room.onState(state());
  expect(await sync.join()).toBe(100);
  return { ...local, pause, play, scope, sync };
}

const sent = () => room.command.mock.calls.map(([event]) => event.type);

beforeEach(() => {
  vi.useFakeTimers();
  room.command.mockClear();
});
afterEach(() => void vi.useRealTimers());

describe("following a room", () => {
  it("plays and pauses with everybody else", async () => {
    const { pause, play } = await viewer();
    room.onState(state({ revision: 2 }));
    expect(play).toHaveBeenCalledOnce();
    room.onState(state({ revision: 3, playing: false }));
    expect(pause).toHaveBeenCalledOnce();
  });

  it("holds once when slightly ahead and seeks when far away", async () => {
    const { current, pause, play, seek } = await viewer();
    room.onState(state());
    current.value = 100.5;
    room.onState(state());
    room.onState(state());
    expect(pause).toHaveBeenCalledOnce();
    expect(play).toHaveBeenCalledOnce();
    vi.advanceTimersByTime(500);
    expect(play).toHaveBeenCalledTimes(2);

    current.value = 110;
    room.onState(state());
    expect(seek).toHaveBeenCalledWith(100);
  });

  it("only follows an explicit seek while its own source is loading", async () => {
    const { loading, play, seek } = await viewer();
    loading.value = true;
    room.onState(state({ position: 200, revision: 2 }));
    expect(seek).not.toHaveBeenCalled();
    room.onState(state({ position: 300, revision: 3, action: "seek" }));
    room.onState(state({ position: 300, revision: 3, action: "seek" }));
    expect(seek).toHaveBeenCalledOnce();
    expect(play).not.toHaveBeenCalled();
  });

  it("asks for a click when the browser refuses to play", async () => {
    const { play, sync } = await viewer();
    play.mockImplementationOnce(() =>
      Promise.reject(new DOMException("interrupted", "AbortError")),
    );
    room.onState(state());
    await vi.advanceTimersByTimeAsync(0);
    expect(sync.needsGesture.value).toBe(false);
    play.mockImplementationOnce(() =>
      Promise.reject(new DOMException("click first", "NotAllowedError")),
    );
    room.onState(state());
    await vi.advanceTimersByTimeAsync(0);
    expect(sync.needsGesture.value).toBe(true);
    expect(sent()).toContain("buffering");
    sync.toggle();
    await vi.advanceTimersByTimeAsync(0);
    expect(sync.needsGesture.value).toBe(false);
    expect(sent().at(-1)).toBe("ready");
  });

  it("does not make the room wait for a momentary stall", async () => {
    const { sync } = await viewer();
    sync.mediaWaiting();
    vi.advanceTimersByTime(300);
    sync.mediaReady();
    vi.advanceTimersByTime(1_000);
    expect(sent()).not.toContain("buffering");
    sync.mediaWaiting();
    vi.advanceTimersByTime(500);
    expect(sent()).toContain("buffering");
  });

  it("stops reporting when the player closes", async () => {
    const { scope } = await viewer();
    scope.stop();
    room.command.mockClear();
    vi.advanceTimersByTime(5_000);
    expect(room.command).not.toHaveBeenCalled();
  });
});
