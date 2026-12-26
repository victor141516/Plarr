package transcode

import (
	"strings"
	"testing"

	"github.com/victor141516/Plarr/internal/config"
)

func TestAudioHLSStartsOnTheSameTimelineAsVideoHLS(t *testing.T) {
	args := audioHLSArgs("movie.mkv", 1, 880, "cache", "cache/index.m3u8", 440, false, "aac", 2)
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "-muxdelay 0 -f hls") {
		t.Fatalf("audio HLS retained FFmpeg's default 1.4 second MPEG timestamp offset: %s", joined)
	}
	if !strings.Contains(joined, "-copyts -start_at_zero -ss 880.000") {
		t.Fatalf("audio HLS did not preserve the source timeline across level switches: %s", joined)
	}
}

func TestEveryVideoContainerUsesTheSourcePTSWithoutMuxOffset(t *testing.T) {
	r := config.Rendition{Label: "240p", Height: 240, VideoBitrate: 180_000}
	for _, color := range []ColorMode{ColorSDR, ColorHDR} {
		joined := strings.Join(hlsVideoOutputArgs(r, 1286, 0, color, "smpte2084", "cache", "cache/index.m3u8"), " ")
		if !strings.Contains(joined, "-force_key_frames expr:gte(t,n_forced*2)") {
			t.Fatalf("%s video does not use the shared two-second grid: %s", color, joined)
		}
		if !strings.Contains(joined, "-bf 0") {
			t.Fatalf("%s video allows reordered DTS to shift the independent audio timeline: %s", color, joined)
		}
		if !strings.Contains(joined, "-muxdelay 0 -f hls") {
			t.Fatalf("%s video can acquire a container-specific timestamp offset: %s", color, joined)
		}
		if color == ColorHDR && !strings.Contains(joined, "-hls_segment_options movflags=+frag_discont") {
			t.Fatalf("HDR fragments hide the window start in an edit list: %s", joined)
		}
	}
}

func TestAdaptiveLanesStartAtTheExactRequestedTimestamp(t *testing.T) {
	for lane, args := range map[string][]string{
		"video":      hlsVideoInputArgs("movie.mkv", 1286),
		"audio":      audioHLSArgs("movie.mkv", 1, 1286, "cache", "cache/index.m3u8", 643, false, "ac3", 2),
		"copied MP3": audioHLSArgs("movie.mkv", 1, 1286, "cache", "cache/index.m3u8", 643, true, "mp3", 2),
	} {
		joined := strings.Join(args, " ")
		if !strings.Contains(joined, "-copyts -start_at_zero -ss 1286.000 -i movie.mkv") {
			t.Fatalf("%s retained media from before the requested window: %s", lane, joined)
		}
		if lane == "copied MP3" && !strings.Contains(joined, "-c:a copy -ss 1286.000 -output_ts_offset 1286.000") {
			t.Fatalf("copied packets were not trimmed on the source clock: %s", joined)
		}
	}
}

func TestAACCompatibilityPreservesChannelsAndSampleRate(t *testing.T) {
	for channels, bitrate := range map[int]string{1: "96000", 2: "192000", 6: "320000", 8: "320000"} {
		args := audioHLSArgs("movie.mkv", 1, 0, "cache", "cache/index.m3u8", 0, false, "aac", channels)
		joined := strings.Join(args, " ")
		if !strings.Contains(joined, "-c:a aac -b:a "+bitrate) || strings.Contains(joined, "-ac ") || strings.Contains(joined, "-ar ") {
			t.Fatalf("%d-channel audio was downmixed or undersampled: %s", channels, joined)
		}
	}
}

func TestEncodedAudioIsLimitedToLayoutsBrowsersCanPlay(t *testing.T) {
	joined := strings.Join(audioHLSArgs("movie.mkv", 2, 0, "cache", "cache/index.m3u8", 0, false, "truehd", 8), " ")
	if !strings.Contains(joined, "-af aformat=channel_layouts=mono|stereo|3.0|4.0|5.0|5.1 ") || strings.Contains(joined, "-ac ") {
		t.Fatalf("7.1 audio would be encoded in a layout that browsers play silently: %s", joined)
	}
}

func TestCopiedMP3UsesTransportStreamSegments(t *testing.T) {
	args := audioHLSArgs("movie.mkv", 1, 0, "cache", "cache/index.m3u8", 0, true, "mp3", 2)
	joined := strings.Join(args, " ")
	if audioHLSSuffix(true, "mp3") != ".ts" || !strings.Contains(joined, "-c:a copy") || !strings.Contains(joined, "audio-%05d.ts") {
		t.Fatalf("MP3 copy mode was not packaged as MPEG-TS: %s", joined)
	}
}
