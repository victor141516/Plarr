// @vitest-environment jsdom
import { effectScope, shallowRef } from "vue";
import { describe, expect, it, vi } from "vitest";
import { useMediaElementEvents } from "./useMediaElementEvents";

function player(pending?: number) {
  const element = document.createElement("video");
  const options = {
    playing: shallowRef(false),
    session: {
      mediaPaused: vi.fn(),
      mediaPlaying: vi.fn(),
      mediaReady: vi.fn(),
      mediaWaiting: vi.fn(),
      undecodable: vi.fn(),
      fail: vi.fn(),
    },
    timeline: {
      current: shallowRef(0),
      duration: shallowRef(120),
      pending: shallowRef(pending),
      followElement: vi.fn(),
      updateBuffered: vi.fn(),
    },
    room: { mediaReady: vi.fn(), mediaWaiting: vi.fn() },
    host: { send: vi.fn(), startHeartbeat: vi.fn(), stopHeartbeat: vi.fn() },
    onMetadata: vi.fn(),
    onVolumeChange: vi.fn(),
  };
  const scope = effectScope();
  scope.run(() => useMediaElementEvents(options).attach(element));
  const fire = (type: string) => element.dispatchEvent(new Event(type));
  return { ...options, element, fire, scope };
}

describe("useMediaElementEvents", () => {
  it("tells the host about playback but not about seeks the player makes itself", () => {
    const steady = player();
    steady.fire("play");
    steady.fire("seeking");
    expect(steady.playing.value).toBe(true);
    expect(steady.host.send.mock.calls).toEqual([["play"], ["seek"]]);

    const opening = player(45);
    opening.fire("seeking");
    expect(opening.host.send).not.toHaveBeenCalled();
  });

  it("ends at the full duration", () => {
    const { fire, host, timeline } = player();
    fire("ended");
    expect(timeline.current.value).toBe(120);
    expect(host.send).toHaveBeenCalledWith("ended");
    expect(host.stopHeartbeat).toHaveBeenCalled();
  });

  it.each([
    [3, "undecodable"],
    [4, "undecodable"],
    [2, "fail"],
  ] as const)("reports media error %i as %s", (code, expected) => {
    const { element, fire, session } = player();
    Object.defineProperty(element, "error", {
      value: { code, message: "Broken" },
    });
    fire("error");
    expect(session[expected]).toHaveBeenCalledOnce();
    expect(
      session[expected === "fail" ? "undecodable" : "fail"],
    ).not.toHaveBeenCalled();
  });

  it("stops listening with its component", () => {
    const { fire, host, scope } = player();
    scope.stop();
    fire("play");
    expect(host.send).not.toHaveBeenCalled();
  });
});
