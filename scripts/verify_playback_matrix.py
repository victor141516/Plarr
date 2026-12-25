"""Run Plarr's general A/V synchronization integration matrix.

The suite uses generated marker media only. It intentionally has no knowledge
of production titles or files. Hardware cases are serialized by this process.
"""

from __future__ import annotations

import argparse
import json
import pathlib
import subprocess
import sys
import time
import urllib.parse

from playback_verification import (
    DockerRuntime,
    Fixture,
    PlaybackCase,
    PlarrAPI,
    VerificationError,
    capture_hls,
    inspect_synchronized_markers,
    media_id,
    playback_master_path,
)


def arguments() -> argparse.Namespace:
    parser = argparse.ArgumentParser()
    parser.add_argument("--container", required=True)
    parser.add_argument("--base", required=True)
    parser.add_argument(
        "--container-base",
        default="",
        help="Origin reachable from FFmpeg inside --container (defaults to --base)",
    )
    parser.add_argument("--fixtures", required=True)
    parser.add_argument("--prefix", default="")
    parser.add_argument("--backend", choices=["amd", "nvidia", "cpu"], required=True)
    parser.add_argument("--expected-strategy", default="")
    parser.add_argument("--expect-failed-strategy", action="append", default=[])
    parser.add_argument(
        "--fallback-memory-strategy",
        default="",
        help="First adaptive case must fail this strategy; later cases must skip it",
    )
    parser.add_argument("--report", required=True)
    parser.add_argument("--chrome", default="")
    parser.add_argument("--include-drift", action="store_true")
    parser.add_argument("--include-2160p", action="store_true")
    parser.add_argument("--fixture", action="append", default=[])
    parser.add_argument("--case", action="append", default=[])
    return parser.parse_args()


def marker_video(size: str, rate: str, duration: int) -> str:
    return (
        f"color=black:s={size}:r={rate}:d={duration},"
        "drawbox=color=white:t=fill:enable='lt(mod(t,1),0.125)'"
    )


def marker_audio(sample_rate: int, duration: int) -> str:
    return (
        "aevalsrc=if(lt(mod(t\\,1)\\,0.125)\\,"
        f"0.5*sin(2*PI*1000*t)\\,0):s={sample_rate}:d={duration}"
    )


class Matrix:
    def __init__(self, options: argparse.Namespace):
        self.options = options
        self.runtime = DockerRuntime(options.container)
        self.api = PlarrAPI(options.base)
        self.tag = str(time.time_ns())
        self.container_root = f"/cache/verification/{self.tag}"
        self.host_root = pathlib.Path(options.fixtures)
        self.report_path = pathlib.Path(options.report)
        self.fixtures: dict[str, Fixture] = {}
        self.results: list[dict] = []
        self.generation_commands: list[list[str]] = []
        self.fallback_failure_seen = False
        self.runtime.ensure_directory(self.container_root)

    def fixture_ffmpeg(self, *arguments: str) -> bytes:
        self.generation_commands.append(
            ["ffmpeg", "-hide_banner", "-loglevel", "error", "-y", *arguments]
        )
        return self.runtime.ffmpeg(*arguments)

    def selected(self, key: str) -> bool:
        return not self.options.fixture or key in self.options.fixture

    def publish(
        self,
        key: str,
        source_name: str,
        *,
        color: str,
        description: str,
        duration: float,
        timeline_start: float = 0,
        marker_phase: float = 0,
    ) -> None:
        filename = f"{key}-{self.tag}{pathlib.Path(source_name).suffix}"
        self.runtime.copy_from(
            f"{self.container_root}/{source_name}", self.host_root / filename
        )
        self.fixtures[key] = Fixture(
            key=key,
            filename=filename,
            color=color,
            description=description,
            duration=duration,
            timeline_start=timeline_start,
            marker_phase=marker_phase,
        )

    def generate_f1(self) -> None:
        size = "3840x2160" if self.options.include_2160p else "1920x1080"
        output = f"{self.container_root}/f1-regular-sdr.mp4"
        self.fixture_ffmpeg(
            "-f",
            "lavfi",
            "-i",
            marker_video(size, "24", 8),
            "-f",
            "lavfi",
            "-i",
            marker_audio(48_000, 8),
            "-t",
            "8",
            "-map",
            "0:v:0",
            "-map",
            "1:a:0",
            "-c:v",
            "libx264",
            "-preset",
            "ultrafast",
            "-threads",
            "2",
            "-g",
            "48",
            "-keyint_min",
            "48",
            "-sc_threshold",
            "0",
            "-color_primaries",
            "bt709",
            "-color_trc",
            "bt709",
            "-colorspace",
            "bt709",
            "-c:a",
            "aac",
            output,
        )
        self.publish(
            "f1",
            "f1-regular-sdr.mp4",
            color="sdr",
            description="regular-GOP AVC/AAC SDR baseline",
            duration=8,
        )

    def generate_f2(self) -> None:
        base = f"{self.container_root}/f2-base.mp4"
        output = f"{self.container_root}/f2-compatibility-audio.mkv"
        self.fixture_ffmpeg(
            "-f",
            "lavfi",
            "-i",
            marker_video("1920x1080", "25", 8),
            "-f",
            "lavfi",
            "-i",
            marker_audio(48_000, 8),
            "-t",
            "8",
            "-c:v",
            "libx264",
            "-preset",
            "ultrafast",
            "-threads",
            "2",
            "-g",
            "50",
            "-keyint_min",
            "50",
            "-sc_threshold",
            "0",
            "-c:a",
            "aac",
            base,
        )
        self.fixture_ffmpeg(
            "-i",
            base,
            "-map",
            "0:v:0",
            "-map",
            "0:a:0",
            "-map",
            "0:a:0",
            "-c:v",
            "copy",
            "-c:a:0",
            "ac3",
            "-c:a:1",
            "aac",
            "-metadata:s:a:0",
            "language=eng",
            "-metadata:s:a:0",
            "title=Compatibility AC3",
            "-metadata:s:a:1",
            "language=spa",
            "-metadata:s:a:1",
            "title=Copy AAC",
            output,
        )
        self.publish(
            "f2",
            "f2-compatibility-audio.mkv",
            color="sdr",
            description="AVC with selectable AC3 and AAC tracks",
            duration=8,
        )

    def generate_f3(self) -> None:
        output = f"{self.container_root}/f3-irregular-hdr-high-pts.mkv"
        self.fixture_ffmpeg(
            "-f",
            "lavfi",
            "-i",
            marker_video("1920x804", "24000/1001", 8),
            "-f",
            "lavfi",
            "-i",
            marker_audio(48_000, 8),
            "-filter_complex",
            (
                "[0:v]setpts='if(eq(N,0),0,PTS+3210/TB)',"
                "format=yuv420p10le,"
                "setparams=color_primaries=bt2020:color_trc=smpte2084:"
                "colorspace=bt2020nc[v];"
                "[1:a]asetpts='if(eq(N,0),0,PTS+3210/TB)'[a]"
            ),
            "-map",
            "[v]",
            "-map",
            "[a]",
            "-fps_mode",
            "passthrough",
            "-c:v",
            "libx265",
            "-preset",
            "ultrafast",
            "-x265-params",
            (
                "pools=2:keyint=240:min-keyint=1:scenecut=0:"
                "colorprim=bt2020:transfer=smpte2084:colormatrix=bt2020nc"
            ),
            "-force_key_frames",
            "0,3210.042,3213.545,3216.089,3217.632",
            "-color_primaries",
            "bt2020",
            "-color_trc",
            "smpte2084",
            "-colorspace",
            "bt2020nc",
            "-c:a",
            "eac3",
            output,
        )
        metadata = self.runtime.ffprobe_json(
            "-select_streams",
            "v:0",
            "-show_entries",
            "stream=pix_fmt,color_transfer,color_primaries,start_time",
            output,
        )["streams"][0]
        if metadata.get("pix_fmt") != "yuv420p10le" or metadata.get(
            "color_transfer"
        ) != "smpte2084":
            raise VerificationError(f"F3 lost Main10/PQ metadata: {metadata}")
        self.publish(
            "f3",
            "f3-irregular-hdr-high-pts.mkv",
            color="hdr",
            description="irregular-GOP HEVC Main10 HDR with a sparse high epoch",
            duration=3218,
            timeline_start=3210,
        )

    def generate_f4(self) -> None:
        output = f"{self.container_root}/f4-vfr-sdr.mkv"
        self.fixture_ffmpeg(
            "-f",
            "lavfi",
            "-i",
            marker_video("1920x1080", "60", 9),
            "-f",
            "lavfi",
            "-i",
            marker_audio(44_100, 9),
            "-filter_complex",
            (
                "[0:v]select='if(lt(t,3),not(mod(n,2)),"
                "if(lt(t,6),not(mod(n,3)),not(mod(n,4))))'[v]"
            ),
            "-map",
            "[v]",
            "-map",
            "1:a:0",
            "-fps_mode",
            "vfr",
            "-c:v",
            "libx264",
            "-preset",
            "ultrafast",
            "-threads",
            "2",
            "-force_key_frames",
            "0,1.7,4.35,6.1,8.2",
            "-c:a",
            "aac",
            output,
        )
        self.publish(
            "f4",
            "f4-vfr-sdr.mkv",
            color="sdr",
            description="VFR AVC/AAC source with irregular keyframes and 44.1 kHz audio",
            duration=9,
        )

    def generate_f5(self) -> None:
        output = f"{self.container_root}/f5-software.webm"
        self.fixture_ffmpeg(
            "-f",
            "lavfi",
            "-i",
            marker_video("1280x720", "24", 8),
            "-f",
            "lavfi",
            "-i",
            marker_audio(48_000, 8),
            "-t",
            "8",
            "-c:v",
            "libvpx-vp9",
            "-deadline",
            "realtime",
            "-cpu-used",
            "8",
            "-row-mt",
            "1",
            "-threads",
            "2",
            "-g",
            "72",
            "-c:a",
            "libopus",
            output,
        )
        self.publish(
            "f5",
            "f5-software.webm",
            color="sdr",
            description="VP9/Opus source for software and compatibility fallbacks",
            duration=8,
        )

    def generate_f6(self) -> None:
        output = f"{self.container_root}/f6-multitrack-offsets.mkv"
        self.fixture_ffmpeg(
            "-f",
            "lavfi",
            "-i",
            marker_video("1920x1080", "24", 8),
            "-f",
            "lavfi",
            "-i",
            marker_audio(48_000, 8),
            "-filter_complex",
            (
                "[0:v]setpts=PTS+0.25/TB[v];"
                "[1:a]adelay=250|250[a0];"
                "[1:a]atrim=start=0.25,asetpts=PTS-STARTPTS+0.5/TB[a1]"
            ),
            "-map",
            "[v]",
            "-map",
            "[a0]",
            "-map",
            "[a1]",
            "-fps_mode",
            "passthrough",
            "-c:v",
            "libx264",
            "-preset",
            "ultrafast",
            "-threads",
            "2",
            "-force_key_frames",
            "0.25,2.9,4.6,7.1",
            "-c:a:0",
            "ac3",
            "-c:a:1",
            "aac",
            "-metadata:s:a:0",
            "language=eng",
            "-metadata:s:a:0",
            "title=Leading stream",
            "-metadata:s:a:1",
            "language=spa",
            "-metadata:s:a:1",
            "title=Lagging stream",
            output,
        )
        self.publish(
            "f6",
            "f6-multitrack-offsets.mkv",
            color="sdr",
            description="two aligned programme tracks with different stream starts",
            duration=8.5,
            marker_phase=0.25,
        )

    def generate_f7(self) -> None:
        output = f"{self.container_root}/f7-drift.mkv"
        self.fixture_ffmpeg(
            "-f",
            "lavfi",
            "-i",
            marker_video("426x240", "24000/1001", 60),
            "-f",
            "lavfi",
            "-i",
            marker_audio(44_100, 60),
            "-t",
            "60",
            "-c:v",
            "libx264",
            "-preset",
            "ultrafast",
            "-threads",
            "2",
            "-g",
            "96",
            "-c:a",
            "aac",
            output,
        )
        self.publish(
            "f7",
            "f7-drift.mkv",
            color="sdr",
            description="60-second low-complexity drift fixture",
            duration=60,
        )

    def generate(self) -> None:
        generators = {
            "f1": self.generate_f1,
            "f2": self.generate_f2,
            "f3": self.generate_f3,
            "f4": self.generate_f4,
            "f5": self.generate_f5,
            "f6": self.generate_f6,
        }
        if self.options.include_drift:
            generators["f7"] = self.generate_f7
        for key, generator in generators.items():
            if self.selected(key):
                print(f"Generating {key}...", flush=True)
                generator()

    def cases(self) -> list[PlaybackCase]:
        cases = [
            PlaybackCase("f1-original", "f1", "original", "sdr", 0, 7, "original"),
            PlaybackCase("f1-240p", "f1", "240p", "sdr", 0, 7),
            PlaybackCase("f1-360p", "f1", "360p", "sdr", 0, 7),
            PlaybackCase("f1-480p", "f1", "480p", "sdr", 0, 7),
            PlaybackCase("f1-720p", "f1", "720p", "sdr", 0, 7),
            PlaybackCase("f1-1080p", "f1", "1080p", "sdr", 0, 7),
            PlaybackCase("f2-audio-encode", "f2", "720p", "sdr", 0, 7, audio=1),
            PlaybackCase("f2-audio-copy", "f2", "720p", "sdr", 0, 7, audio=2),
            PlaybackCase("f2-non-keyframe", "f2", "720p", "sdr", 2.5, 5, audio=1),
            PlaybackCase("f3-hdr-high-pts", "f3", "1080p", "hdr", 3212.5, 5),
            PlaybackCase("f3-tone-map", "f3", "720p", "sdr", 3212.5, 5),
            PlaybackCase("f4-vfr", "f4", "720p", "sdr", 2.37, 6),
            PlaybackCase("f5-software", "f5", "720p", "sdr", 2.5, 5),
            PlaybackCase("f6-leading-audio-start", "f6", "720p", "sdr", 0, 7, audio=1),
            PlaybackCase("f6-lagging-audio-start", "f6", "720p", "sdr", 0, 7, audio=2),
            PlaybackCase("f6-leading-audio", "f6", "720p", "sdr", 2.3, 5, audio=1),
            PlaybackCase("f6-lagging-audio", "f6", "720p", "sdr", 2.3, 5, audio=2),
        ]
        if self.options.include_2160p:
            cases.append(PlaybackCase("f1-2160p", "f1", "2160p", "sdr", 0, 7))
        if self.options.include_drift:
            cases.append(PlaybackCase("f7-drift", "f7", "240p", "sdr", 0, 58))
        return [
            case
            for case in cases
            if case.fixture in self.fixtures
            and (not self.options.case or case.name in self.options.case)
        ]

    def save(self) -> None:
        payload = {
            "version": 1,
            "backend": self.options.backend,
            "tag": self.tag,
            "fixtures": {
                key: fixture.__dict__ for key, fixture in self.fixtures.items()
            },
            "fixtureGeneration": {
                "deterministic": True,
                "seed": "plarr-av-sync-fixtures-v1",
                "commands": self.generation_commands,
            },
            "results": self.results,
        }
        self.report_path.parent.mkdir(parents=True, exist_ok=True)
        self.report_path.write_text(json.dumps(payload, indent=2) + "\n")

    def run_case(self, case: PlaybackCase) -> None:
        fixture = self.fixtures[case.fixture]
        relative_path = self.options.prefix + fixture.filename
        identifier = media_id(relative_path)
        session = f"matrix-{case.name}-{self.tag}"
        master_path = playback_master_path(identifier, case, session)
        master_url = self.options.base.rstrip("/") + master_path
        container_master_url = (
            self.options.container_base or self.options.base
        ).rstrip("/") + master_path
        output = f"{self.container_root}/{case.name}.mkv"
        result = {
            "case": case.__dict__,
            "fixture": fixture.__dict__,
            "masterURL": master_url,
            "containerMasterURL": container_master_url,
            "status": "running",
        }
        self.results.append(result)
        self.save()
        print(f"Running {case.name}...", flush=True)
        started = time.monotonic()
        try:
            capture_hls(
                self.runtime,
                container_master_url,
                output,
                case.capture_seconds,
            )
            expected_first_tone = None
            if case.start > 0 and case.mode != "original":
                # A start inside a 125 ms marker hears the rest of it at once.
                elapsed = (case.start - fixture.marker_phase) % 1
                expected_first_tone = 0 if elapsed < 0.125 else 1 - elapsed
            result.update(
                inspect_synchronized_markers(
                    self.runtime, output, expected_first_tone=expected_first_tone
                )
            )
            self.validate_output_metadata(case, result["streams"])
            result["diagnostics"] = self.api.json(
                f"/api/v1/playback/sessions/{urllib.parse.quote(session)}/diagnostics"
            )
            if case.mode != "original":
                self.validate_strategy(result["diagnostics"])
            result["status"] = "passed"
            print(
                json.dumps(
                    {
                        "case": case.name,
                        "syncOffsetsMs": result["syncOffsetsMs"],
                        "selected": result["diagnostics"].get("selected", "copy"),
                    }
                ),
                flush=True,
            )
        except Exception as error:  # the report must retain every matrix failure
            result["status"] = "failed"
            result["error"] = str(error)
            print(f"FAIL {case.name}: {error}", file=sys.stderr, flush=True)
        finally:
            result["durationSeconds"] = round(time.monotonic() - started, 3)
            try:
                self.api.request(
                    f"/api/v1/playback/sessions/{urllib.parse.quote(session)}/close",
                    post=True,
                )
            except Exception as error:
                result["closeError"] = str(error)
            self.save()

    def validate_output_metadata(
        self, case: PlaybackCase, streams: list[dict]
    ) -> None:
        video = next(
            (stream for stream in streams if stream.get("codec_type") == "video"),
            None,
        )
        audio = next(
            (stream for stream in streams if stream.get("codec_type") == "audio"),
            None,
        )
        if video is None or audio is None:
            raise VerificationError("output must contain both video and audio")
        if case.fixture != "f3":
            return
        transfer = str(video.get("color_transfer", "")).lower()
        pixel_format = str(video.get("pix_fmt", "")).lower()
        if case.color == "hdr":
            if "10" not in pixel_format or transfer not in {"smpte2084", "arib-std-b67"}:
                raise VerificationError(
                    "HDR preservation lost Main10 or HDR transfer metadata: "
                    f"pix_fmt={pixel_format}, color_transfer={transfer}"
                )
        elif transfer in {"smpte2084", "arib-std-b67"}:
            raise VerificationError(
                f"HDR-to-SDR output still advertises {transfer}"
            )

    def validate_strategy(self, diagnostics: dict) -> None:
        attempts = diagnostics.get("attempts", [])
        expected = self.options.expected_strategy or self.options.backend

        # Track and quality switches intentionally reuse an already verified
        # video rendition. In that case diagnostics correctly identify the
        # cache as the producer and there is no hardware attempt to assert.
        if attempts and all(
            attempt.get("name") == "hls-cache"
            and attempt.get("status") == "succeeded"
            for attempt in attempts
        ):
            return

        def matches(name: str, strategy: str) -> bool:
            if strategy == "cpu":
                return name == "cpu"
            if strategy == "amd":
                return name == "vaapi" or name.startswith("vaapi-")
            return name == strategy or name.startswith(strategy + "-")

        if not any(
            attempt.get("status") == "succeeded"
            and matches(str(attempt.get("name", "")), expected)
            for attempt in attempts
        ):
            raise VerificationError(
                f"expected successful {expected} strategy, attempts={attempts}"
            )
        for failed in self.options.expect_failed_strategy:
            if not any(
                attempt.get("status") == "failed"
                and matches(str(attempt.get("name", "")), failed)
                for attempt in attempts
            ):
                raise VerificationError(
                    f"expected failed {failed} strategy before fallback, attempts={attempts}"
                )
        remembered = self.options.fallback_memory_strategy
        if remembered:
            matching = [
                attempt
                for attempt in attempts
                if matches(str(attempt.get("name", "")), remembered)
            ]
            if not self.fallback_failure_seen:
                if not any(attempt.get("status") == "failed" for attempt in matching):
                    raise VerificationError(
                        f"first generation did not fail {remembered}, attempts={attempts}"
                    )
                self.fallback_failure_seen = True
            elif any(attempt.get("status") != "skipped" for attempt in matching):
                raise VerificationError(
                    f"remembered failed strategy {remembered} was retried: {attempts}"
                )

    def run_browser_f3(self) -> None:
        if not self.options.chrome or "f3" not in self.fixtures:
            return
        fixture = self.fixtures["f3"]
        case = PlaybackCase(
            "f3-hlsjs-startup",
            "f3",
            "1080p",
            "hdr",
            3212.5,
            5,
        )
        identifier = media_id(self.options.prefix + fixture.filename)
        session = f"matrix-browser-f3-{self.tag}"
        master = self.options.base.rstrip("/") + playback_master_path(
            identifier, case, session
        )
        browser_report = self.report_path.with_name(
            self.report_path.stem + "-browser-f3.json"
        )
        command = [
            "node",
            str(pathlib.Path(__file__).with_name("verify_hls_browser.mjs")),
            "--chrome",
            self.options.chrome,
            "--master",
            master,
            "--report",
            str(browser_report),
            "--timeout-ms",
            "15000",
        ]
        completed = subprocess.run(command, capture_output=True, text=True)
        browser = (
            json.loads(browser_report.read_text())
            if browser_report.exists()
            else {
                "status": "runner-failed",
                "error": completed.stderr.strip() or completed.stdout.strip(),
            }
        )
        self.results.append(
            {
                "case": case.__dict__,
                "fixture": fixture.__dict__,
                "status": "passed" if completed.returncode == 0 else "failed",
                "browser": browser,
                "stdout": completed.stdout,
                "stderr": completed.stderr,
            }
        )
        self.save()
        try:
            self.api.request(
                f"/api/v1/playback/sessions/{urllib.parse.quote(session)}/close",
                post=True,
            )
        except Exception:
            pass

    def browser_master_url(
        self,
        fixture_key: str,
        *,
        session: str,
        generation: int,
        quality: str = "",
        color: str = "sdr",
        start: float = 0,
        audio: int | None = None,
        mode: str = "adaptive",
    ) -> str:
        fixture = self.fixtures[fixture_key]
        identifier = media_id(self.options.prefix + fixture.filename)
        case = PlaybackCase(
            f"browser-{session}-{generation}",
            fixture_key,
            quality,
            color,
            start,
            2,
            mode,
            audio,
        )
        return self.options.base.rstrip("/") + playback_master_path(
            identifier, case, session, generation
        )

    def run_browser_transitions(self) -> None:
        required = {"f1", "f2", "f3"}
        if not self.options.chrome or not required.issubset(self.fixtures):
            return

        sessions: set[str] = set()

        def session(name: str) -> str:
            value = f"matrix-{name}-{self.tag}"
            sessions.add(value)
            return value

        quality = session("quality-ladder")
        reverse = session("quality-reverse")
        automatic = session("automatic-switch")
        hdr = session("hdr-switch")
        audio = session("audio-switch")
        combined = session("combined-switch")
        seek_quality = session("seek-quality")
        seek_audio = session("seek-audio")
        resume = session("lease-resume")

        steps: list[dict] = []

        def reload_step(
            name: str,
            fixture: str,
            *,
            player_session: str,
            generation: int,
            quality_label: str = "",
            color: str = "sdr",
            start: float = 0,
            audio_index: int | None = None,
            mode: str = "adaptive",
            start_level: int | None = None,
        ) -> None:
            step = {
                "name": name,
                "action": "reload",
                "url": self.browser_master_url(
                    fixture,
                    session=player_session,
                    generation=generation,
                    quality=quality_label,
                    color=color,
                    start=start,
                    audio=audio_index,
                    mode=mode,
                ),
                "requestedAbsoluteTime": start,
                "expectedRelativeTime": 0,
                # Adaptive masters expose independently generated audio and
                # video lanes. Original playback is muxed and is verified by
                # the content analyzer instead of a two-lane browser check.
                "expectSeparateAudio": mode == "adaptive",
            }
            if start_level is not None:
                step["startLevel"] = start_level
            steps.append(step)

        for generation, label in enumerate(
            ["240p", "480p", "720p", "1080p"], start=1
        ):
            reload_step(
                f"quality-ladder:{label}",
                "f1",
                player_session=quality,
                generation=generation,
                quality_label=label,
            )
        reload_step(
            "quality-ladder:original",
            "f1",
            player_session=quality,
            generation=5,
            quality_label="original",
            mode="original",
        )

        for generation, (label, mode) in enumerate(
            [("original", "original"), ("1080p", "adaptive"), ("480p", "adaptive"), ("original", "original")],
            start=1,
        ):
            reload_step(
                f"quality-reverse:{label}:{generation}",
                "f1",
                player_session=reverse,
                generation=generation,
                quality_label=label,
                mode=mode,
            )

        reload_step(
            "automatic:low",
            "f1",
            player_session=automatic,
            generation=1,
            start_level=0,
        )
        steps.append({"name": "automatic:high", "action": "level", "level": "last"})
        reload_step(
            "automatic:original",
            "f1",
            player_session=automatic,
            generation=2,
            quality_label="original",
            mode="original",
        )
        reload_step(
            "automatic:adaptive-fallback",
            "f1",
            player_session=automatic,
            generation=3,
            quality_label="480p",
        )

        for generation, (label, color, rendition) in enumerate(
            [("hdr", "hdr", "1080p"), ("sdr", "sdr", "720p"), ("hdr-return", "hdr", "1080p")],
            start=1,
        ):
            reload_step(
                f"color:{label}",
                "f3",
                player_session=hdr,
                generation=generation,
                quality_label=rendition,
                color=color,
                start=3212.5,
            )

        for generation, track in enumerate([1, 2, 1], start=1):
            reload_step(
                f"audio-track:{track}:{generation}",
                "f2",
                player_session=audio,
                generation=generation,
                quality_label="720p",
                start=2.5,
                audio_index=track,
            )

        reload_step(
            "combined:quality",
            "f2",
            player_session=combined,
            generation=1,
            quality_label="720p",
            audio_index=1,
        )
        reload_step(
            "combined:quality-and-audio",
            "f2",
            player_session=combined,
            generation=2,
            quality_label="480p",
            audio_index=2,
        )

        reload_step(
            "seek-quality:before",
            "f1",
            player_session=seek_quality,
            generation=1,
            quality_label="240p",
        )
        reload_step(
            "seek-quality:after",
            "f1",
            player_session=seek_quality,
            generation=2,
            quality_label="720p",
            start=3.25,
        )

        reload_step(
            "seek-audio:before",
            "f2",
            player_session=seek_audio,
            generation=1,
            quality_label="720p",
            audio_index=1,
        )
        reload_step(
            "seek-audio:after",
            "f2",
            player_session=seek_audio,
            generation=2,
            quality_label="720p",
            start=2.5,
            audio_index=2,
        )

        reload_step(
            "lease:initial",
            "f1",
            player_session=resume,
            generation=1,
            quality_label="480p",
        )
        steps.append(
            {
                "name": "lease:expired",
                "action": "pause",
                "waitMs": 17_000,
                "detach": True,
            }
        )
        reload_step(
            "lease:reopen",
            "f1",
            player_session=resume,
            generation=2,
            quality_label="480p",
            start=2.0,
        )

        scenario_path = self.report_path.with_name(
            self.report_path.stem + "-transition-scenario.json"
        )
        browser_report = self.report_path.with_name(
            self.report_path.stem + "-browser-transitions.json"
        )
        scenario_path.write_text(
            json.dumps({"name": "full-transition-matrix", "steps": steps}, indent=2)
            + "\n"
        )
        command = [
            "node",
            str(pathlib.Path(__file__).with_name("verify_hls_transitions.mjs")),
            "--chrome",
            self.options.chrome,
            "--scenario",
            str(scenario_path),
            "--report",
            str(browser_report),
            "--timeout-ms",
            "20000",
        ]
        completed = subprocess.run(command, capture_output=True, text=True)
        browser = (
            json.loads(browser_report.read_text())
            if browser_report.exists()
            else {
                "status": "runner-failed",
                "error": completed.stderr.strip() or completed.stdout.strip(),
            }
        )
        self.results.append(
            {
                "case": {"name": "browser-transition-matrix"},
                "status": "passed" if completed.returncode == 0 else "failed",
                "browser": browser,
                "stdout": completed.stdout,
                "stderr": completed.stderr,
            }
        )
        self.save()
        for player_session in sessions:
            try:
                self.api.request(
                    f"/api/v1/playback/sessions/{urllib.parse.quote(player_session)}/close",
                    post=True,
                )
            except Exception:
                pass


def main() -> int:
    options = arguments()
    matrix = Matrix(options)
    matrix.generate()
    matrix.save()
    for case in matrix.cases():
        matrix.run_case(case)
    matrix.run_browser_f3()
    matrix.run_browser_transitions()
    leaked = matrix.runtime.wait_for_no_ffmpeg()
    matrix.results.append(
        {
            "case": {"name": "ffmpeg-process-leak-check"},
            "status": "failed" if leaked else "passed",
            "processes": leaked,
        }
    )
    matrix.save()
    failed = [result for result in matrix.results if result["status"] == "failed"]
    print(
        f"Matrix complete: {len(matrix.results) - len(failed)} passed, "
        f"{len(failed)} failed",
        flush=True,
    )
    return 1 if failed else 0


if __name__ == "__main__":
    raise SystemExit(main())
