package server

import (
	"io"
	"log/slog"
	"net/url"
	"strings"
	"testing"

	"github.com/victor141516/Plarr/internal/cache"
	"github.com/victor141516/Plarr/internal/config"
	"github.com/victor141516/Plarr/internal/probe"
	"github.com/victor141516/Plarr/internal/transcode"
)

func testTranscoder(t *testing.T) *transcode.Manager {
	t.Helper()
	return transcode.New(transcode.Options{
		FFmpeg: "ffmpeg-that-does-not-exist", Cache: cache.New(t.TempDir(), 1<<20), PreviewCPUPercent: 15,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
}

func open(query string, source probe.Result) playback {
	values, err := url.ParseQuery(query)
	if err != nil {
		panic(err)
	}
	return parsePlayback(values, mediaFile{path: "movie.mkv"}, source)
}

func movie(video probe.Stream, audio ...probe.Stream) probe.Result {
	return probe.Result{DurationSeconds: 7200, Video: &video, Audio: audio, Format: probe.Format{BitRate: "4100000"}}
}

func TestClientChoicesReachPlaylistsAndSegments(t *testing.T) {
	const query = "start=4.500&session=player-1&generation=12&color=hdr&audio=3&audioMode=copy&playback_token=secret"
	source := movie(probe.Stream{ColorTransfer: "smpte2084"}, probe.Stream{Index: 3})
	first := open(query, source)
	again := open(strings.TrimPrefix(first.query(), "?"), source)
	if first.query() != again.query() || again.start != 4.5 || again.generation != 12 || again.session != "player-1" ||
		again.audio != "3" || !again.copyMP3 || again.token != "secret" || again.color != "hdr" {
		t.Fatalf("choices were lost between requests: %+v", again)
	}
}

func TestPlaybackIgnoresImpossibleChoices(t *testing.T) {
	p := open("start=NaN&session=../x&color=hdr&audio=9", movie(probe.Stream{ColorTransfer: "bt709"}, probe.Stream{Index: 1}))
	if p.start != 0 || p.session != "" || p.color != "sdr" || p.audioPlan().Index != 1 {
		t.Fatalf("unexpected playback: %+v", p)
	}
	if p := open("start=99999", movie(probe.Stream{})); p.start >= 7200 {
		t.Fatalf("playback starts after the end, at %v", p.start)
	}
}

func TestAdaptiveManifestOffersEveryAudioTrackBesideEachRendition(t *testing.T) {
	p := open("audio=2&start=60", movie(probe.Stream{Width: 1920, Height: 804},
		probe.Stream{Index: 1, CodecName: "eac3", Channels: 6, Tags: map[string]string{"language": "spa"}},
		probe.Stream{Index: 2, CodecName: "aac", Channels: 2, Tags: map[string]string{"language": "eng", "title": "Director \"cut\""}}))
	got := adaptiveManifest(p, []config.Rendition{{Label: "720p", Height: 720, VideoBitrate: 3_000_000}})
	for _, required := range []string{
		`NAME="SPA",LANGUAGE="spa",DEFAULT=NO,AUTOSELECT=YES,URI="audio/1/index.m3u8?audio=2&start=60.000"`,
		`NAME="Director 'cut'",LANGUAGE="eng",DEFAULT=YES`,
		`BANDWIDTH=3770000,AVERAGE-BANDWIDTH=3320000,RESOLUTION=1718x720,CODECS="avc1.640029,mp4a.40.2",NAME="720p",AUDIO="audio"`,
		"\n720p/index.m3u8?audio=2&start=60.000\n",
	} {
		if !strings.Contains(got, required) {
			t.Errorf("manifest lacks %s:\n%s", required, got)
		}
	}
}

func TestManifestsNameTheSourceHDRCurve(t *testing.T) {
	for transfer, want := range map[string]string{"smpte2084": ",VIDEO-RANGE=PQ", "arib-std-b67": ",VIDEO-RANGE=HLG"} {
		p := open("color=hdr", movie(probe.Stream{CodecName: "hevc", Profile: "Main 10", ColorTransfer: transfer}))
		for _, manifest := range []string{adaptiveManifest(p, []config.Rendition{{Label: "720p", Height: 720}}), originalManifest(p)} {
			if !strings.Contains(manifest, want) || !strings.Contains(manifest, "hvc1.2.4.L153.B0") {
				t.Errorf("%s source was advertised as:\n%s", transfer, manifest)
			}
		}
	}
}

func TestOriginalManifestDescribesTheMuxedStream(t *testing.T) {
	h264 := probe.Stream{CodecName: "h264", Width: 1920, Height: 800}
	for _, tc := range []struct {
		name, query, codecs string
		audio               []probe.Stream
	}{
		{"encoded surround", "audio=2", `"avc1.640029,mp4a.40.2"`, []probe.Stream{{Index: 2, CodecName: "ac3", Channels: 6}}},
		{"MP3 for a client without support", "", `"avc1.640029,mp4a.40.2"`, []probe.Stream{{Index: 1, CodecName: "mp3"}}},
		{"MP3 for a client with support", "audioMode=copy", `"avc1.640029,mp4a.40.34"`, []probe.Stream{{Index: 1, CodecName: "mp3"}}},
		{"silent", "", `"avc1.640029"`, nil},
	} {
		p := open(tc.query, movie(h264, tc.audio...))
		got := originalManifest(p)
		if !strings.Contains(got, "CODECS="+tc.codecs) || !strings.Contains(got, "RESOLUTION=1920x800") || !strings.HasSuffix(got, "video/index.m3u8"+p.query()+"\n") {
			t.Errorf("%s:\n%s", tc.name, got)
		}
		if strings.Contains(got, "#EXT-X-MEDIA") {
			t.Errorf("%s exposes a separate audio lane:\n%s", tc.name, got)
		}
	}
}

func TestPlaylistURLsKeepTheQueryOnSegmentsAndInit(t *testing.T) {
	got := withQuery("#EXTM3U\n#EXT-X-MAP:URI=\"init.mp4\"\n#EXTINF:2.0,\nsegment-00000.m4s\n", "?session=a")
	if want := "#EXTM3U\n#EXT-X-MAP:URI=\"init.mp4?session=a\"\n#EXTINF:2.0,\nsegment-00000.m4s?session=a\n"; got != want {
		t.Fatalf("got %q", got)
	}
}
