/**
 * Subtitle files are timed against the whole programme, while the media element
 * restarts its clock at every seek window. Cues are moved to that clock, and
 * moved again whenever a new window changes what zero means.
 */
export function createCueShifter(mediaZero: () => number | undefined) {
  const applied = new WeakMap<TextTrack, number>();

  function align(track: TextTrack): void {
    const target = mediaZero();
    // Cues are only exposed while the track is not disabled.
    if (target === undefined || !track.cues?.length) return;
    const delta = (applied.get(track) ?? 0) - target;
    if (delta === 0) return;
    for (const cue of [...track.cues]) {
      cue.startTime += delta;
      cue.endTime += delta;
    }
    applied.set(track, target);
  }

  return { align };
}
