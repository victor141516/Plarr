"""Run Plarr's original eight-second flash/tone regression matrix.

This compatibility entry point now shares media transport and content-based
inspection with the expanded matrix in ``playback_verification``.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import pathlib
import time
import urllib.parse

from playback_verification import (
    DockerRuntime,
    PlarrAPI,
    capture_hls,
    inspect_synchronized_markers,
    media_id,
)


def arguments() -> argparse.Namespace:
    parser = argparse.ArgumentParser()
    parser.add_argument("--container", required=True)
    parser.add_argument("--base", required=True)
    parser.add_argument("--container-base", default="http://127.0.0.1:8090")
    parser.add_argument("--fixtures", required=True)
    parser.add_argument("--prefix", default="")
    parser.add_argument("--backend", choices=["amd", "nvidia"], required=True)
    parser.add_argument("--report", required=True)
    parser.add_argument("--source-bframes", type=int, default=0, choices=[0, 3])
    return parser.parse_args()


def main() -> None:
    options = arguments()
    runtime = DockerRuntime(options.container)
    api = PlarrAPI(options.base)
    run_tag = str(time.time_ns())
    root = pathlib.Path(options.fixtures)
    root.mkdir(parents=True, exist_ok=True)
    report = pathlib.Path(options.report)

    def fixture_name(filename: str) -> str:
        source = pathlib.Path(filename)
        return f"{source.stem}-{run_tag}{source.suffix}"

    runtime.ensure_directory("/cache/verification")
    runtime.ffmpeg(
        "-f", "lavfi", "-i",
        "color=black:s=1280x720:r=24:d=8,drawbox=color=white:t=fill:enable='lt(mod(t,1),0.125)'",
        "-f", "lavfi", "-i",
        r"aevalsrc=if(lt(mod(t\,1)\,0.125)\,0.5*sin(2*PI*1000*t)\,0):s=48000:d=8",
        "-t", "8", "-c:v", "libx264", "-preset", "ultrafast",
        "-bf", str(options.source_bframes), "-g", "48",
        "-color_primaries", "bt709", "-color_trc", "bt709",
        "-colorspace", "bt709", "-c:a", "aac",
        "/cache/verification/sync-aac.mp4",
    )
    runtime.ffmpeg(
        "-i", "/cache/verification/sync-aac.mp4", "-t", "8",
        "-c:v", "copy", "-c:a", "ac3",
        "/cache/verification/sync-ac3.mkv",
    )
    runtime.ffmpeg(
        "-i", "/cache/verification/sync-ac3.mkv", "-t", "8",
        "-vf",
        "format=yuv420p10le,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc",
        "-c:v", "libx265", "-preset", "ultrafast", "-x265-params",
        "pools=2:keyint=48:min-keyint=48:scenecut=0:colorprim=bt2020:transfer=smpte2084:colormatrix=bt2020nc",
        "-color_primaries", "bt2020", "-color_trc", "smpte2084",
        "-colorspace", "bt2020nc", "-c:a", "copy",
        "/cache/verification/sync-hdr.mkv",
    )

    for filename in ["sync-aac.mp4", "sync-ac3.mkv", "sync-hdr.mkv"]:
        runtime.copy_from(
            f"/cache/verification/{filename}", root / fixture_name(filename)
        )
    hdr = runtime.ffprobe_json(
        "-select_streams", "v:0", "-show_entries",
        "stream=color_transfer,pix_fmt", "/cache/verification/sync-hdr.mkv",
    )["streams"][0]
    if hdr.get("color_transfer") != "smpte2084" or hdr.get("pix_fmt") != "yuv420p10le":
        raise AssertionError(f"HDR fixture metadata is invalid: {hdr}")

    def identifier(filename: str) -> str:
        return media_id(options.prefix + fixture_name(filename))

    original = api.request(f'/api/v1/media/{identifier("sync-aac.mp4")}/original')
    fixture_bytes = (root / fixture_name("sync-aac.mp4")).read_bytes()
    if hashlib.sha256(original).digest() != hashlib.sha256(fixture_bytes).digest():
        raise AssertionError("Direct play changed source bytes")

    results: list[dict] = [{"mode": "direct", "byteIdentical": True}]
    cases = [
        ("copy", "sync-aac.mp4", "sdr"),
        ("audio-only", "sync-ac3.mkv", "sdr"),
        ("audio-video", "sync-ac3.mkv", "sdr"),
        ("hdr-sdr", "sync-hdr.mkv", "sdr"),
        ("hdr-preserve", "sync-hdr.mkv", "hdr"),
    ]
    for mode, filename, color in cases:
        for seek in [0, 2.5]:
            session = f'verify-{mode}-{str(seek).replace(".", "-")}-{time.time_ns()}'
            family = "original/master" if mode in ["copy", "audio-only"] else "master"
            route = f'/api/v1/media/{identifier(filename)}/hls/{family}.m3u8'
            query = urllib.parse.urlencode(
                {
                    "session": session,
                    "generation": "1",
                    "start": seek,
                    "quality": "720p",
                    "color": color,
                }
            )
            output = f"/cache/verification/{mode}-{seek}.mkv"
            try:
                capture_hls(
                    runtime,
                    f'{options.container_base.rstrip("/")}{route}?{query}',
                    output,
                    8,
                )
                info = inspect_synchronized_markers(runtime, output)
                diagnostic = api.json(
                    f"/api/v1/playback/sessions/{session}/diagnostics"
                )
                if mode not in ["copy", "audio-only"]:
                    expected = "vaapi" if options.backend == "amd" else "nvidia"
                    succeeded = any(
                        attempt.get("name", "").startswith(expected)
                        and attempt.get("status") in ["active", "succeeded"]
                        for attempt in diagnostic.get("attempts", [])
                    )
                    if not succeeded:
                        raise AssertionError(
                            f"expected {expected} hardware path: {diagnostic}"
                        )
                if mode == "hdr-preserve":
                    video = next(
                        stream for stream in info["streams"]
                        if stream["codec_type"] == "video"
                    )
                    if not (
                        video["codec_name"] == "hevc"
                        and video["pix_fmt"] == "yuv420p10le"
                        and video["color_transfer"] == "smpte2084"
                    ):
                        raise AssertionError(f"HDR output metadata is invalid: {video}")
                results.append(
                    {"mode": mode, "seek": seek, **info, "diagnostics": diagnostic}
                )
                print(
                    json.dumps(
                        {
                            "mode": mode,
                            "seek": seek,
                            "syncOffsetsMs": info["syncOffsetsMs"],
                            "backend": diagnostic.get("selected", "copy"),
                        }
                    ),
                    flush=True,
                )
            finally:
                api.request(f"/api/v1/playback/sessions/{session}/close", post=True)
                report.write_text(json.dumps(results, indent=2) + "\n")
    print(
        f"PASS: direct play and {len(results) - 1} HLS/seek/sync cases on {options.backend}",
        flush=True,
    )


if __name__ == "__main__":
    main()
