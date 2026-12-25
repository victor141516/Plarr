"""Shared helpers for Plarr's real-media playback verification suites."""

from __future__ import annotations

import array
import base64
import json
import pathlib
import subprocess
import time
import urllib.parse
import urllib.request
from dataclasses import dataclass
from typing import Any, Iterable


class VerificationError(AssertionError):
    """A playback output violated a measurable verification invariant."""


@dataclass(frozen=True)
class Fixture:
    key: str
    filename: str
    color: str
    description: str
    duration: float
    timeline_start: float = 0.0
    # Markers are at every whole source second plus this phase.
    marker_phase: float = 0.0


@dataclass(frozen=True)
class PlaybackCase:
    name: str
    fixture: str
    quality: str
    color: str
    start: float
    capture_seconds: float
    mode: str = "adaptive"
    audio: int | None = None
    expected_strategy: str | None = None


class DockerRuntime:
    def __init__(self, container: str):
        self.container = container

    def command(self, *arguments: str, check: bool = True) -> bytes:
        result = subprocess.run(
            ["docker", "exec", self.container, *arguments],
            capture_output=True,
        )
        if check and result.returncode:
            stderr = result.stderr.decode(errors="replace")[-8_000:]
            stdout = result.stdout.decode(errors="replace")[-2_000:]
            raise RuntimeError(
                f"container command failed ({result.returncode}): {stderr or stdout}"
            )
        return result.stdout

    def ffmpeg(self, *arguments: str) -> bytes:
        return self.command(
            "ffmpeg", "-hide_banner", "-loglevel", "error", "-y", *arguments
        )

    def ffprobe_json(self, *arguments: str) -> dict[str, Any]:
        output = self.command("ffprobe", "-v", "error", *arguments, "-of", "json")
        return json.loads(output)

    def ensure_directory(self, path: str) -> None:
        self.command("mkdir", "-p", path)

    def copy_from(self, source: str, destination: pathlib.Path) -> None:
        destination.parent.mkdir(parents=True, exist_ok=True)
        subprocess.run(
            ["docker", "cp", f"{self.container}:{source}", str(destination)],
            check=True,
            capture_output=True,
        )
        destination.chmod(0o644)

    def ffmpeg_processes(self) -> list[str]:
        result = subprocess.run(
            ["docker", "top", self.container, "-eo", "pid,comm,args"],
            capture_output=True,
            text=True,
            check=True,
        )
        return [
            line.strip()
            for line in result.stdout.splitlines()[1:]
            if "ffmpeg" in line.lower()
        ]

    def wait_for_no_ffmpeg(self, timeout_seconds: float = 20) -> list[str]:
        deadline = time.monotonic() + timeout_seconds
        processes = self.ffmpeg_processes()
        while processes and time.monotonic() < deadline:
            time.sleep(0.1)
            processes = self.ffmpeg_processes()
        return processes


class PlarrAPI:
    def __init__(self, base: str):
        self.base = base.rstrip("/")

    def request(self, path: str, *, post: bool = False, timeout: int = 120) -> bytes:
        request = urllib.request.Request(
            self.base + path,
            data=b"" if post else None,
        )
        with urllib.request.urlopen(request, timeout=timeout) as response:
            return response.read()

    def json(self, path: str) -> dict[str, Any]:
        return json.loads(self.request(path))


def media_id(relative_path: str) -> str:
    return base64.urlsafe_b64encode(relative_path.encode()).decode().rstrip("=")


def playback_master_path(
    media: str,
    case: PlaybackCase,
    session: str,
    generation: int = 1,
) -> str:
    family = "original/master" if case.mode == "original" else "master"
    query = {
        "session": session,
        "generation": str(generation),
        "start": f"{case.start:.3f}",
        "color": case.color,
    }
    if case.mode != "original":
        query["quality"] = case.quality
    if case.audio is not None:
        query["audio"] = str(case.audio)
    return (
        f"/api/v1/media/{media}/hls/{family}.m3u8?"
        + urllib.parse.urlencode(query)
    )


def _first_stream(
    streams: Iterable[dict[str, Any]], codec_type: str
) -> dict[str, Any]:
    try:
        return next(stream for stream in streams if stream.get("codec_type") == codec_type)
    except StopIteration as error:
        raise VerificationError(f"output contains no {codec_type} stream") from error


def inspect_synchronized_markers(
    runtime: DockerRuntime,
    path: str,
    *,
    maximum_offset_seconds: float = 0.080,
    maximum_drift_seconds: float = 0.045,
    minimum_markers: int = 3,
    expected_first_tone: float | None = None,
    maximum_position_error_seconds: float = 0.150,
) -> dict[str, Any]:
    """Measure flash/tone synchronization in an already captured output.

    Fixtures put a white flash and a 1 kHz tone at the same media timestamps.
    The first marker is ignored because compressed audio priming is allowed at
    the beginning of a newly opened stream.
    """

    metadata = runtime.ffprobe_json(
        "-show_streams",
        "-show_frames",
        "-show_entries",
        (
            "stream=index,codec_type,codec_name,pix_fmt,color_transfer,"
            "color_primaries,sample_rate,channels:"
            "frame=media_type,best_effort_timestamp_time,nb_samples"
        ),
        path,
    )
    frames = metadata.get("frames", [])
    video_frames = [frame for frame in frames if frame.get("media_type") == "video"]
    audio_frames = [frame for frame in frames if frame.get("media_type") == "audio"]
    if not video_frames or not audio_frames:
        raise VerificationError("captured output does not contain decoded A/V frames")

    def timestamps(source: list[dict[str, Any]], lane: str) -> list[float]:
        try:
            values = [
                float(frame["best_effort_timestamp_time"])
                for frame in source
                if frame.get("best_effort_timestamp_time") is not None
            ]
        except (TypeError, ValueError) as error:
            raise VerificationError(f"{lane} contains an invalid PTS") from error
        if not values:
            raise VerificationError(f"{lane} contains no measurable PTS")
        if any(current + 0.000_001 < previous for previous, current in zip(values, values[1:])):
            raise VerificationError(f"{lane} PTS are not monotonic: {values}")
        return values

    video_pts = timestamps(video_frames, "video")
    audio_pts = timestamps(audio_frames, "audio")
    common_start = max(video_pts[0], audio_pts[0])
    common_end = min(video_pts[-1], audio_pts[-1])
    if common_end <= common_start:
        raise VerificationError(
            "captured audio and video have no common playable PTS interval: "
            f"video={video_pts[0]}..{video_pts[-1]}, "
            f"audio={audio_pts[0]}..{audio_pts[-1]}"
        )

    pixels = runtime.ffmpeg(
        "-i",
        path,
        "-an",
        "-vf",
        "scale=1:1,format=gray",
        "-fps_mode",
        "passthrough",
        "-f",
        "rawvideo",
        "-",
    )
    if len(pixels) != len(video_frames):
        raise VerificationError(
            f"decoded pixel/frame mismatch: {len(pixels)} != {len(video_frames)}"
        )
    if not pixels:
        raise VerificationError("captured video is empty")
    peak = max(pixels)
    if peak <= 40 or peak - min(pixels) <= 35:
        raise VerificationError("video is blank or tone mapping lost marker contrast")
    flashes = [
        float(video_frames[index]["best_effort_timestamp_time"])
        for index, value in enumerate(pixels)
        if value > peak * 0.5 and (index == 0 or pixels[index - 1] <= peak * 0.5)
    ]

    audio_stream = _first_stream(metadata.get("streams", []), "audio")
    sample_rate = int(audio_stream["sample_rate"])
    pcm = array.array(
        "f",
        runtime.ffmpeg(
            "-i",
            path,
            "-vn",
            "-ac",
            "1",
            "-c:a",
            "pcm_f32le",
            "-f",
            "f32le",
            "-",
        ),
    )
    window = max(1, sample_rate // 200)
    energies = [
        sum(sample * sample for sample in pcm[index : index + window]) / window
        for index in range(0, len(pcm), window)
    ]
    if not energies or max(energies) <= 0:
        raise VerificationError("captured audio contains no tone energy")
    threshold = max(energies) * 0.2
    audio_start = float(audio_frames[0]["best_effort_timestamp_time"])
    tones = [
        audio_start + index * window / sample_rate
        for index, energy in enumerate(energies)
        if energy > threshold and (index == 0 or energies[index - 1] <= threshold)
    ]
    if not tones:
        raise VerificationError("captured audio contains no marker onset")
    # A seek must publish media from the requested source time. Checking this
    # separately keeps an early keyframe start from being reported as A/V skew.
    if expected_first_tone is not None and (
        abs(tones[0] - expected_first_tone) > maximum_position_error_seconds
    ):
        raise VerificationError(
            "playback did not start at the requested position: first tone at "
            f"{tones[0]:.3f}s, expected {expected_first_tone:.3f}s; "
            f"flashes={flashes}, tones={tones}"
        )
    # Plarr mutes preroll retained before a stream-copy seek point, so flashes
    # preceding the first audible tone have no counterpart to compare.
    flashes = [flash for flash in flashes if flash >= tones[0] - 0.5]
    # Pair markers one-to-one in timeline order. A nearest-neighbour search
    # that can reuse one tone for multiple flashes would hide a missing or
    # duplicated marker around a seek boundary.
    offsets: list[float] = []
    remaining_tones = list(tones)
    for flash in flashes[1:]:
        if not remaining_tones:
            break
        nearest_index = min(
            range(len(remaining_tones)),
            key=lambda index: abs(remaining_tones[index] - flash),
        )
        tone = remaining_tones.pop(nearest_index)
        offsets.append(tone - flash)
    if len(offsets) < minimum_markers:
        raise VerificationError(
            f"insufficient synchronized markers: flashes={flashes}, tones={tones}"
        )
    if max(abs(offset) for offset in offsets) >= maximum_offset_seconds:
        raise VerificationError(
            f"A/V offset exceeded {maximum_offset_seconds * 1000:.0f} ms: {offsets}"
        )
    if max(offsets) - min(offsets) >= maximum_drift_seconds:
        raise VerificationError(
            f"A/V drift exceeded {maximum_drift_seconds * 1000:.0f} ms: {offsets}"
        )

    return {
        "streams": metadata.get("streams", []),
        "syncOffsetsMs": [round(offset * 1000, 2) for offset in offsets],
        "flashCount": len(flashes),
        "toneCount": len(tones),
        "firstPTS": {
            "video": video_pts[0],
            "audio": audio_pts[0],
        },
        "commonPTSInterval": {
            "start": common_start,
            "end": common_end,
        },
    }


def capture_hls(
    runtime: DockerRuntime,
    master_url: str,
    output: str,
    seconds: float,
) -> None:
    runtime.ffmpeg(
        "-extension_picky",
        "0",
        "-i",
        master_url,
        "-t",
        f"{seconds:.3f}",
        "-map",
        "0:v:0",
        "-map",
        "0:a:0",
        "-c",
        "copy",
        output,
    )
