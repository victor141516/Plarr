import { onScopeDispose, shallowRef, type Ref } from "vue";
import { useWatchParty, type PartyState } from "./useWatchParty";
import { roomCorrection, watchPartyToggleAction } from "./watchPartyClock";

const BUFFERING_REPORT_DELAY_MILLISECONDS = 500;
const POSITION_REPORT_MILLISECONDS = 1_000;

/** The local player, as far as a watch party needs to control it. */
export interface RoomPlayer {
  video: Readonly<Ref<HTMLVideoElement | null>>;
  loading: Readonly<Ref<boolean>>;
  current: Readonly<Ref<number>>;
  absoluteTime(): number;
  seek(position: number): void;
  setRate(rate: number): void;
}

export type WatchPartySync = ReturnType<typeof useWatchPartySync>;

/**
 * Keeps the local player on the timeline that everybody in a room shares.
 * Without a room it does nothing, so callers need not ask whether there is one.
 */
export function useWatchPartySync(
  roomId: string,
  playbackToken: string,
  player: RoomPlayer,
) {
  const active = roomId !== "";
  const needsGesture = shallowRef(false);
  let joined = false;
  let state: PartyState | undefined;
  let holdTimer: number | undefined;
  let bufferingTimer: number | undefined;
  let reportTimer: number | undefined;

  const party = useWatchParty(roomId, playbackToken, follow);

  function send(event: Parameters<typeof party.command>[0]): void {
    if (active) party.command(event);
  }

  function clearHold(): void {
    window.clearTimeout(holdTimer);
    holdTimer = undefined;
  }

  /** Plays, or asks the viewer to click when the browser requires it. */
  function play(element: HTMLVideoElement): void {
    element.play()?.catch((error: unknown) => {
      // Pausing or reopening also interrupts play(), which needs no click.
      if ((error as DOMException)?.name !== "NotAllowedError") return;
      needsGesture.value = true;
      send({ type: "buffering" });
    });
  }

  // The room position has already been projected through an RTT-calibrated
  // server clock. Keep every browser on that timeline after joins and pauses.
  function follow(next: PartyState): void {
    const forcedSeek =
      next.action === "seek" && next.revision !== state?.revision;
    state = next;
    const element = player.video.value;
    if (!joined || !element) return;
    if (Math.abs(element.playbackRate - next.rate) > 0.01) player.setRate(next.rate);
    if (!player.loading.value) correct(element, next);
    else if (forcedSeek && Math.abs(player.current.value - next.position) > 0.15)
      player.seek(next.position);

    if (!next.playing) {
      clearHold();
      if (!element.paused) element.pause();
    } else if (
      element.paused &&
      !player.loading.value &&
      !needsGesture.value &&
      holdTimer === undefined
    ) {
      play(element);
    }
  }

  function correct(element: HTMLVideoElement, room: PartyState): void {
    const correction = roomCorrection(
      player.absoluteTime(),
      room.position,
      room.playing,
    );
    if (correction.type === "seek") {
      clearHold();
      player.seek(correction.position);
    } else if (
      correction.type === "hold" &&
      !element.paused &&
      holdTimer === undefined
    ) {
      element.pause();
      holdTimer = window.setTimeout(() => {
        holdTimer = undefined;
        if (state?.playing && !needsGesture.value && !player.loading.value)
          play(element);
      }, correction.milliseconds);
    }
  }

  /** Joins the room and returns the position to start from. */
  async function join(): Promise<number> {
    await party.connect();
    joined = true;
    reportTimer = window.setInterval(() => {
      if (!player.loading.value && player.video.value?.readyState)
        send({ type: "report", position: player.absoluteTime() });
    }, POSITION_REPORT_MILLISECONDS);
    return state?.position ?? 0;
  }

  function mediaWaiting(): void {
    if (!active || bufferingTimer !== undefined) return;
    bufferingTimer = window.setTimeout(() => {
      bufferingTimer = undefined;
      send({ type: "buffering" });
    }, BUFFERING_REPORT_DELAY_MILLISECONDS);
  }

  function mediaReady(): void {
    window.clearTimeout(bufferingTimer);
    bufferingTimer = undefined;
    if (!needsGesture.value) send({ type: "ready" });
  }

  function toggle(): void {
    const element = player.video.value;
    const action = watchPartyToggleAction(
      element?.paused ?? true,
      state?.intent ?? true,
      state?.playing ?? false,
    );
    if (action === "unlock" && element) {
      element
        .play()
        .then(() => {
          needsGesture.value = false;
          if (!state?.playing) element.pause();
          mediaReady();
        })
        .catch(() => undefined);
    } else if (action === "pause") {
      send({
        type: "pause",
        position: player.absoluteTime(),
        clientTime: performance.now(),
      });
    } else {
      send({ type: "play" });
    }
  }

  onScopeDispose(() => {
    clearHold();
    window.clearTimeout(bufferingTimer);
    window.clearInterval(reportTimer);
  });

  return {
    active,
    join,
    mediaReady,
    mediaWaiting,
    /** A room that waits for somebody must not lose this viewer's source. */
    mayChangeQuality: (playing: boolean) =>
      !active || (playing && party.buffering.value === 0),
    needsGesture,
    party,
    send,
    toggle,
  };
}
