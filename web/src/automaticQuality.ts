import { chooseAutoLevel, shouldUseOriginal, type ABRLevel } from "./abr";

const STARVED_BUFFER_SECONDS = 1;
const STARVATION_MILLISECONDS = 3_000;
const UPGRADE_PAUSE_MILLISECONDS = 30_000;

export interface AutomaticQualityInput {
  now: number;
  bufferSeconds: number;
  /** Combined estimate, and the part of it measured outside the stream. */
  bandwidth: number;
  independentBandwidth: number;
  sourceBitrate: number;
  levels: ABRLevel[];
  level: number;
  minimumLevel: number;
  originalAllowed: boolean;
}

export type AutomaticQualityDecision =
  | { type: "wait" }
  /** Continue with this level, switching to it if it is another one. */
  | { type: "level"; level: number; reason?: string }
  /** Open the source again, because the current one ran dry. */
  | { type: "reopen"; level: number; reason: string }
  | { type: "original"; reason: string };

const megabits = (bits: number) => Math.round(bits / 1_000_000);

/**
 * Chooses the quality while the viewer leaves it on automatic. Every switch
 * makes the server start another encoder, so it moves rarely and directly
 * instead of climbing one level at a time.
 */
export class AutomaticQuality {
  private starvedSince = 0;
  private upgradesPausedUntil = 0;
  private originalBlockedUntil = 0;
  private originalRequested = false;
  private requestedLevel = -1;
  private readonly failures = new Map<number, number>();

  /** Forgets what concerned the previous source, but not which levels fail. */
  sourceOpened(): void {
    this.starvedSince = 0;
    this.originalRequested = false;
    this.requestedLevel = -1;
  }

  /** Gives every level another chance, when the viewer asks for Auto again. */
  forgetFailures(): void {
    this.failures.clear();
    this.upgradesPausedUntil = 0;
  }

  blockOriginal(until: number): void {
    this.originalBlockedUntil = until;
  }

  bufferFailed(level: number, now: number): void {
    this.countFailure(level);
    this.starvedSince ||= now;
  }

  /** A pending seek has no buffer yet, which is not starvation. */
  seeking(): void {
    this.starvedSince = 0;
  }

  decide(input: AutomaticQualityInput): AutomaticQualityDecision {
    const { now, level, bufferSeconds } = input;
    if (bufferSeconds >= STARVED_BUFFER_SECONDS) this.starvedSince = 0;
    else this.starvedSince ||= now;
    const starved =
      this.starvedSince > 0 && now - this.starvedSince >= STARVATION_MILLISECONDS;

    if (this.requestedLevel >= 0 && this.requestedLevel !== level) {
      // The requested level has not reached the screen. Deciding again on every
      // tick could cancel its encoder before the first playable segment.
      return starved
        ? this.retreat(
            this.requestedLevel,
            Math.max(input.minimumLevel, level),
            now,
            "Automatic quality switch stalled; playback is reopening at the last playable resolution.",
          )
        : { type: "wait" };
    }
    if (starved && level > input.minimumLevel) {
      return this.retreat(
        level,
        level - 1,
        now,
        "Automatic quality stalled; playback is reopening one resolution lower.",
      );
    }
    if (bufferSeconds <= 0) return { type: "wait" };
    if (now < this.upgradesPausedUntil) return this.request(level);
    if (this.canUseOriginal(input)) {
      this.originalRequested = true;
      return {
        type: "original",
        reason: `Original selected because both the ${megabits(input.bandwidth)} Mbps stream estimate and ${megabits(input.independentBandwidth)} Mbps independent probe met the 1.5× source-bitrate margin with ${bufferSeconds.toFixed(1)} s buffered. Audio and video are reopening on one unified timeline.`,
      };
    }
    if (input.independentBandwidth <= 0) {
      return this.request(
        level,
        "Automatic quality is waiting for an independent network measurement.",
      );
    }
    const best = chooseAutoLevel(
      input.levels,
      level,
      input.bandwidth,
      bufferSeconds,
      this.failures,
    );
    if (best <= level) return this.request(level);
    return this.request(
      best,
      `Automatic direct upgrade to ${input.levels[best]!.height}p: the measured bandwidth supports its target bitrate with ${bufferSeconds.toFixed(1)} s buffered.`,
    );
  }

  private canUseOriginal(input: AutomaticQualityInput): boolean {
    return (
      input.originalAllowed &&
      !this.originalRequested &&
      shouldUseOriginal(
        input.bandwidth,
        input.sourceBitrate,
        input.bufferSeconds,
        this.originalBlockedUntil,
        input.now,
        input.independentBandwidth,
      )
    );
  }

  private request(level: number, reason?: string): AutomaticQualityDecision {
    this.requestedLevel = level;
    return { type: "level", level, reason };
  }

  private retreat(
    failed: number,
    level: number,
    now: number,
    reason: string,
  ): AutomaticQualityDecision {
    this.countFailure(failed);
    this.upgradesPausedUntil = now + UPGRADE_PAUSE_MILLISECONDS;
    this.starvedSince = 0;
    return { type: "reopen", level, reason };
  }

  private countFailure(level: number): void {
    this.failures.set(level, (this.failures.get(level) ?? 0) + 1);
  }
}
