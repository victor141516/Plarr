# A/V Synchronization Validation and Reconciliation Plan

> Status: the test matrix and the exact common origin for adaptive audio and
> video are implemented. The publication barrier and the per-session timeline
> plan described below are not: the matrix passes without them, and they
> predate transcodes shared between viewers.

## Purpose

This work must make Plarr's audio/video synchronization deterministic across
direct playback, remuxing, adaptive transcoding, seeks, track changes, quality
changes, HDR mode changes, and runtime hardware fallbacks.

The implementation must follow a red-green workflow:

1. Extend the test system without changing playback behavior.
2. Reproduce the currently observed failure with a general synthetic case.
3. Preserve the failing report as the baseline.
4. Implement timeline reconciliation only after the failure is reproducible.
5. Run the focused failing case, the complete new matrix, and every existing
   Go and web test.
6. Fix any additional general defects exposed by the new matrix.

The production movie that exposed the problem is a diagnostic reference, not a
test fixture. No test may depend on its title, path, bytes, or metadata.

## Existing coverage

`scripts/verify_playback.py` already creates eight-second flash/tone fixtures,
serves them through a real Plarr instance, records the resulting HLS output,
and measures A/V offset and drift. It currently covers stream copy,
compatibility audio transcoding, audio/video transcoding, HDR-to-SDR,
HDR preservation, zero-time starts, and one non-keyframe seek.

The existing suite remains useful, but it has important blind spots:

- It uses one output rendition (`720p`).
- Its source GOP is regular and close to the audio segment cadence.
- It does not exercise VFR input or deliberately irregular keyframe spacing.
- It does not switch quality, color mode, or audio track during playback.
- Its HLS consumer is FFmpeg rather than hls.js in a browser.
- Its synthetic timeline begins near zero.
- It does not exercise real hardware failure followed by a software fallback.
- Eight seconds are sufficient for startup alignment but not for slow drift.

The existing Go tests that inspect generated FFmpeg arguments and the web tests
that exercise simulated PTS observations remain fast contract tests. They do
not replace the integration matrix below.

## Test architecture

The expanded suite will have four layers. A failure report must identify the
fixture, delivery path, rendition, color mode, audio track, start time,
transition, selected hardware strategy, measured offsets, playlist windows,
and the first PTS of every participating stream.

### 1. Fast contracts

These tests run with `go test ./...` and `npm --prefix web test -- --run`.
They must cover:

- Timeline-plan construction from an absolute requested timestamp.
- Common preroll selection for audio and video.
- PTS-delta calculation with sub-frame precision.
- Audio correction direction: trim when audio leads and silence when it lags.
- Segment selection by media time rather than equal sequence numbers.
- Generation invalidation after seek, quality, color, or track changes.
- No stale generation may overwrite the active timeline plan.
- Recovery limits and diagnostic counters remain scoped to one playback.
- Reconciled playlists retain correct discontinuity and timestamp metadata.

### 2. FFmpeg integration and content measurement

Short synthetic media is sent through a running Plarr. The output is inspected
with FFprobe and decoded for content-based synchronization measurement.

Video contains a short white flash and audio contains a short tone at the same
known media times. The verifier measures the observed event timestamps rather
than trusting playlist sequence numbers. Unless a codec has a documented and
separately asserted priming allowance, acceptance is:

- At least three measurable markers per case.
- Absolute A/V offset below 80 ms at startup.
- Offset spread below 45 ms for short fixtures.
- No missing or duplicated marker around the requested start.
- Monotonic audio and video PTS.
- A non-empty intersection between the first playable audio and video ranges.
- The output contains the expected video and audio streams.
- HDR preservation retains Main10 and PQ/HLG metadata.
- HDR-to-SDR output no longer advertises an HDR transfer function.
- Diagnostics report the strategy that actually produced the output.

Most fixtures remain 8-12 seconds long. A separate low-complexity drift
fixture runs for 60 seconds and uses frequent markers. This keeps resource use
small while testing more than startup synchronization.

### 3. Browser/hls.js integration

A real Chromium instance loads Plarr's player and hls.js against the synthetic
fixtures. This layer exists because FFmpeg can successfully consume HLS
structures that Media Source Extensions or hls.js cannot turn into a playable
buffer.

The browser harness must record:

- Master and media playlist requests.
- Fragment request order for the main and audio lanes.
- hls.js manifest, fragment, buffer, error, and level-switch events.
- `video.readyState`, `currentTime`, buffered audio/video observations exposed
  by hls.js, stalls, and startup-watchdog state.
- The active generation and selected rendition before and after transitions.

Browser acceptance is:

- A playable A/V buffer is produced before the startup deadline.
- `currentTime` advances from the requested absolute position.
- No `Playback Unavailable` terminal state is reached.
- No fatal hls.js error occurs.
- A deliberate manual transition may visibly reload, but must resume within
  the startup deadline.
- Automatic rendition changes must not cause a terminal state or lose the
  absolute programme position.

Where Chromium permits `captureStream()` reliably, the browser output will be
recorded and passed through the same flash/tone analyzer. If that API is not
stable in the test environment, content synchronization remains verified by
the FFmpeg layer while Chromium verifies actual startup, buffering, and
transition behavior.

### 4. Physical hardware matrix

Hardware tests are opt-in, serialized, and use the same short fixtures. They
must run on every available deployment class:

- NVIDIA decode/scale/encode and NVIDIA HDR-to-SDR when supported.
- AMD/Intel VAAPI decode/scale/encode and the supported tone-mapping path.
- Forced CPU processing.
- Deliberate failure of the preferred hardware strategy followed by the real
  runtime fallback.

The test must assert the selected strategy from Plarr diagnostics. Merely
finding an encoder or filter in `ffmpeg -encoders` or `ffmpeg -filters` is not
evidence that the hardware path ran.

No hardware case may transcode more than ten seconds except the dedicated
low-resolution CPU drift case. Only one hardware integration case runs at a
time.

## Synthetic fixture catalog

Fixtures are generated during the suite and are never committed as large media
files. A deterministic seed and the complete FFmpeg command are written into
the report.

### F1: Regular SDR baseline

- AVC/H.264, 8-bit SDR, constant 24 fps.
- Regular two-second GOP.
- AAC stereo at 48 kHz.
- MP4 container.
- Synchronized flash/tone markers.

This validates direct copy, the simplest remux, and the baseline adaptive path.

### F2: Compatibility-audio baseline

- AVC/H.264, 8-bit SDR, constant 25 fps.
- Regular GOP.
- AC3 or E-AC3 audio, plus AAC as a second selectable track.
- Matroska container.

This validates copied video with encoded audio and real audio-track changes.

### F3: Irregular-GOP HDR high-timestamp source

- HEVC Main10 PQ HDR.
- Constant 24000/1001 fps.
- Deliberately irregular keyframe intervals whose boundaries do not share the
  regular two-second AAC segment grid.
- E-AC3 audio at 48 kHz.
- Matroska container.
- A non-zero absolute media epoch, created without encoding a movie-length
  fixture.
- Synchronized markers before and after non-keyframe start positions.

This is the expected pre-fix failure. It represents the general combination
that exposed the current defect: independently produced audio and video HLS,
source-keyframe video fragments of unequal duration, regular audio fragments,
an HDR-preserving adaptive rendition, and a non-zero resume point. It is not a
fixture for any particular movie.

The primary red test starts this fixture at a high, non-keyframe timestamp in
manual `1080p` HDR mode using hls.js. On the current implementation, fragments
are expected to arrive while hls.js fails to build a playable common A/V
buffer, eventually reaching the startup watchdog. The corresponding playlist
and fragment inspection is expected to show that equal media-sequence numbers
do not describe equal time ranges.

### F4: Variable-frame-rate SDR source

- AVC/H.264 SDR with alternating frame cadence.
- Irregular GOP independent of cadence changes.
- AAC at 44.1 kHz to exercise non-48-kHz input.
- Matroska container.

This validates that reconciliation uses timestamps rather than frame counts or
an assumed constant frame duration.

### F5: Software/fallback source

- A source codec selected to avoid the preferred hardware decoder on the test
  host, such as VP9 or AV1 where available.
- Opus or another browser-incompatible source audio codec.
- SDR, regular markers, and a short duration.

This validates software decode/encode and mixed hardware/software paths. The
fixture generator may skip an unavailable codec, but the CPU path itself may
not be skipped.

### F6: Multi-track offset source

- One video stream with irregular keyframes.
- At least two audio tracks with different codec compatibility.
- One track begins slightly before the video epoch.
- One track begins slightly after it and therefore requires silence padding.
- Language and title metadata identify tracks deterministically.

This validates both correction directions and repeated audio-track switching.

### F7: Long low-complexity drift source

- 60 seconds, low resolution, highly compressible video.
- Constant markers throughout the file.
- An audio sample rate that does not divide evenly into the video cadence.
- CPU execution to make the result independent of available hardware.

This validates that a correct startup does not accumulate drift.

## Delivery matrix

The suite avoids an unbounded Cartesian product while ensuring every important
pair of dimensions occurs at least once. The generated report contains the
expanded cases so omissions are visible.

### Startup paths

Each relevant fixture is exercised through:

- Original byte download, with byte identity asserted.
- Original direct playback where the browser supports the source.
- Original buffered HLS with video and audio copied.
- Original video with compatibility audio transcoding.
- Adaptive video and adaptive audio.
- HDR preserved.
- HDR tone-mapped to SDR.
- Forced CPU and the available physical hardware backend.

### Renditions

Configured adaptive levels are covered across the suite:

- `240p`
- `360p`
- `480p`
- `720p`
- `1080p`
- `2160p` on a capable hardware host

Every level receives a startup and timestamp smoke test. The heavier codec and
transition combinations use representative low, middle, high, and original
levels rather than repeating an identical codec matrix six times.

### Start positions

- Beginning of media.
- Exact keyframe.
- Non-keyframe position.
- Position immediately before and after an irregular GOP boundary.
- High absolute timestamp with a short underlying fixture.
- A repeated start after the source has remained paused and its previous
  playback lease has expired.

### Transition scenarios

Transitions reuse one browser session where possible:

1. `240p -> 480p -> 720p -> 1080p -> Original`.
2. `Original -> 1080p -> 480p -> Original`.
3. Automatic low rendition -> automatic high rendition -> Original -> adaptive
   fallback after a simulated stall.
4. HDR preservation -> SDR tone mapping -> HDR preservation.
5. Audio track 0 -> track 1 -> track 0.
6. Quality change immediately followed by an audio-track change.
7. Seek followed by a quality change.
8. Seek followed by an audio-track change.
9. Pause, lease expiry/reopen, and resume at the saved absolute position.
10. Preferred hardware strategy failure -> fallback -> subsequent generation
    that remembers the failed strategy.

Every transition asserts the first markers after the boundary, the restored
absolute position, startup completion, and absence of stale-generation output.

## Required pre-fix failure and refinement procedure

Production code must not be changed until F3 fails in a way that matches the
observed class of failure:

- Video and audio fragment requests both succeed.
- Transcoding is faster than real time or has already produced sufficient
  media.
- hls.js does not obtain a playable common A/V buffer, or measured initial A/V
  offset exceeds the accepted threshold.
- The player reaches its startup failure path, or the timeline-invariant test
  rejects the generated playlists.

If F3 unexpectedly passes, the fix must remain blocked. The real source may be
used read-only as a differential diagnostic oracle. Compare, in order:

1. Container start time, per-stream start time, duration, and time base.
2. Codec, profile, pixel format, transfer function, and sample entry.
3. Average and real frame rates, including VFR behavior.
4. Audio codec, sample rate, channel layout, priming, and track offset.
5. Keyframe PTS and the resulting video segment durations.
6. Audio segment boundaries and media-sequence numbering.
7. fMP4 `tfdt`/decode times and playlist discontinuities.
8. Resume position relative to keyframes and the active HLS window.
9. Fragment request ordering and hls.js buffer append errors.

General characteristics discovered by this comparison are added to or varied
in the synthetic catalog. The process continues until a general synthetic test
reproduces the failure. The production file itself must never become a required
fixture and the final regression test must not mention it.

## Reconciliation implementation after the red test

Once the failure is reproducible, Plarr will keep audio and video as separate
adaptive renditions but coordinate them through one generation timeline.

### Common timeline

- The source media timestamp is the authority; neither the audio nor video
  segment number is the authority.
- A generation owns one immutable timeline plan containing the requested
  absolute position, shared input/preroll start, media epoch, selected audio
  track, color mode, and generation identifier.
- Quality variants created for that generation use the same plan.
- A new seek, audio track, or color mode creates a new plan. A quality change
  may reuse the plan when its source and epoch are unchanged.

### Publication barrier

- Audio and video start generating into an unpublished staging area.
- Plarr reads their real initial timestamps and playable ranges.
- It calculates a temporal PTS correction, never an integer segment-number
  offset.
- Audio is the corrected lane: leading samples are trimmed and a lagging audio
  start is padded with silence as required.
- The first playlists become visible only when both lanes cover a common
  playable interval beginning at the requested position.
- Segment lookup and client-side guarding compare media times. Equal sequence
  numbers must not be assumed to identify equal intervals.

Exact correction mechanics will be selected from the evidence produced by the
red fixture. Compatible audio must not be needlessly transcoded merely to make
the implementation convenient; if exact first-fragment correction requires a
special boundary fragment, only the necessary boundary work should be done.

### Runtime verification

- Observe the actual PTS relationship after publication.
- Detect persistent drift rather than transient fetch order differences.
- Reconcile or rebuild a generation only when the measured relationship has
  moved outside the accepted tolerance.
- Count reactive reconciliations in the advanced playback diagnostics for the
  current player session.
- Preserve cancellation: abandoned staged work and every associated FFmpeg
  process must stop when its generation loses its lease.

## Execution order

1. Record the current passing Go, web, and build baseline.
2. Refactor the current verification script into reusable fixture generation,
   playback driving, inspection, and reporting modules without changing its
   existing assertions.
3. Add F1-F7 and the FFmpeg integration matrix.
4. Add timeline/playlist invariant tests.
5. Add the Chromium/hls.js runner and startup cases.
6. Add transition scenarios.
7. Run the CPU matrix and the available physical hardware matrices.
8. Confirm and archive the expected F3 failure.
9. If it does not fail, execute the refinement procedure above.
10. Implement common-timeline reconciliation and the publication barrier.
11. Re-run the focused red test until it passes.
12. Run every integration case serially and repair any general regressions or
    newly exposed defects.
13. Run:

    ```powershell
    go test ./...
    npm --prefix web test -- --run
    npm --prefix web run build
    ```

14. Produce a final machine-readable report containing every case, duration,
    strategy, offset, drift, transition, skip reason, and failure.

## Completion criteria

The work is complete only when:

- A general synthetic test reproduced the original failure before the fix.
- That unchanged regression test passes after the fix.
- Startup synchronization passes across the defined source and delivery
  matrix.
- Every transition scenario resumes with synchronized audio and video.
- The long fixture remains within the drift tolerance.
- Hardware and forced-CPU paths report and use the expected strategy.
- Runtime fallback remains synchronized.
- No existing Go or web test regresses.
- The web production build succeeds.
- Tests leave no FFmpeg process running after completion or cancellation.
- No test requires or modifies production media.
