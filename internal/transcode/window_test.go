package transcode

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/victor141516/Plarr/internal/cache"
	"github.com/victor141516/Plarr/internal/config"
	"github.com/victor141516/Plarr/internal/probe"
)

// testManager runs ffmpeg as a function instead of a process.
func testManager(t *testing.T, ffmpeg ffmpegRunner) *Manager {
	t.Helper()
	m := New(Options{
		FFmpeg: "ffmpeg-that-does-not-exist", Cache: cache.New(t.TempDir(), 1<<30),
		Hardware: []string{"nvidia"}, PreviewCPUPercent: 15, Log: discardLog,
	})
	m.ffmpeg = ffmpeg
	m.hardware.encoders = map[string]bool{"h264_nvenc": true, "hevc_nvenc": true}
	return m
}

// writesWindow stands in for an FFmpeg process that writes a whole window.
func writesWindow(t *testing.T, trailer string) ffmpegRunner {
	return func(_ context.Context, args []string, _ io.Writer) error {
		playlist := args[len(args)-1]
		suffix := playlistSuffix(args)
		if err := os.WriteFile(playlist, []byte("#EXTM3U\n#EXTINF:2.0,\nsegment-00000"+suffix+"\n"+trailer), 0o640); err != nil {
			t.Error(err)
		}
		return nil
	}
}

func playlistSuffix(args []string) string {
	pattern := args[slices.Index(args, "-hls_segment_filename")+1]
	return pattern[strings.LastIndex(pattern, "."):]
}

func argsOf(w Window, at string) string {
	out := newWindowFiles("cache", "key", w.suffix())
	switch w := w.(type) {
	case AdaptiveVideo:
		return strings.Join(w.args(softwareStrategy(videoJob{height: 720, color: w.Color}), out), " ") + at
	case AdaptiveAudio:
		return strings.Join(w.args(out), " ") + at
	default:
		return strings.Join(w.(Original).args(out), " ") + at
	}
}

func audioOf(codec string, channels int, copyMP3 bool) AudioPlan {
	return planTrack(probe.Stream{Index: 1, CodecName: codec, Channels: channels}, copyMP3)
}

func at(start float64) Position { return Position{Path: "movie.mkv", Start: start} }

func TestAdaptiveLanesStartAtTheExactRequestedTimestamp(t *testing.T) {
	for name, w := range map[string]Window{
		"SDR video":   AdaptiveVideo{Position: at(1286), Color: ColorSDR},
		"HDR video":   AdaptiveVideo{Position: at(1286), Color: ColorHDR},
		"AAC audio":   AdaptiveAudio{Position: at(1286), Audio: audioOf("ac3", 6, false)},
		"copied MP3":  AdaptiveAudio{Position: at(1286), Audio: audioOf("mp3", 2, true)},
		"copied AAC ": AdaptiveAudio{Position: at(1286), Audio: audioOf("aac", 2, false)},
	} {
		args := argsOf(w, "")
		if !strings.Contains(args, "-copyts -start_at_zero -ss 1286.000 -i movie.mkv") {
			t.Fatalf("%s retained media from before the requested window: %s", name, args)
		}
		if strings.Contains(name, "copied") && !strings.Contains(args, "-c:a copy -ss 1286.000 -output_ts_offset 1286.000") {
			t.Fatalf("%s packets were not trimmed on the source clock: %s", name, args)
		}
		if !strings.Contains(args, "-muxdelay 0") {
			t.Fatalf("%s can acquire a container-specific timestamp offset: %s", name, args)
		}
	}
}

func TestAdaptiveVideoKeepsOneGridAndNoReorderingInEveryContainer(t *testing.T) {
	for _, color := range []ColorMode{ColorSDR, ColorHDR} {
		args := argsOf(AdaptiveVideo{Position: at(1286), Color: color}, "")
		for _, required := range []string{"-force_key_frames expr:gte(t,n_forced*2)", "-bf 0", "-start_number 643"} {
			if !strings.Contains(args, required) {
				t.Fatalf("%s video lacks %q: %s", color, required, args)
			}
		}
	}
}

func TestFragmentsCarryTheirSourceTimestamp(t *testing.T) {
	for _, w := range []Window{AdaptiveVideo{Position: at(4800), Color: ColorHDR}, Original{Position: at(4800), Video: VideoSource{codec: "hevc"}, Audio: noAudio}} {
		if args := argsOf(w, ""); !strings.Contains(args, "-hls_segment_type fmp4") || !strings.Contains(args, "movflags=+frag_discont") {
			t.Fatalf("fragments hide the window start in an edit list: %s", args)
		}
	}
}

func TestHDRRenditionKeepsTheSourceTransferCurve(t *testing.T) {
	for _, transfer := range []string{"arib-std-b67", "smpte2084"} {
		w := AdaptiveVideo{Position: at(0), Color: ColorHDR, Source: DescribeVideo(&probe.Stream{ColorTransfer: transfer})}
		if args := argsOf(w, ""); !strings.Contains(args, "-color_trc "+transfer) {
			t.Fatalf("%s source was labelled with another curve: %s", transfer, args)
		}
	}
}

func TestOriginalCopiesVideoFromThePrecedingKeyframe(t *testing.T) {
	args := argsOf(Original{Position: at(192), Video: VideoSource{codec: "hevc"}, Audio: audioOf("ac3", 6, false)}, "")
	for _, required := range []string{
		"-ss 192.000 -noaccurate_seek -i movie.mkv -map 0:V:0 -map 0:1 -c:v copy -tag:v hvc1",
		"-c:a aac -b:a 320000", ",volume=enable='lt(t,192.000)':volume=0",
	} {
		if !strings.Contains(args, required) {
			t.Fatalf("Original lacks %q: %s", required, args)
		}
	}
	silent := argsOf(Original{Position: at(0), Video: VideoSource{codec: "h264"}, Audio: noAudio}, "")
	if !strings.Contains(silent, "-map 0:V:0 -an -c:v copy") || strings.Contains(silent, "-ss") {
		t.Fatalf("video-only original was not preserved: %s", silent)
	}
}

func TestCopiedSeekOpensUnindexedContainersEarlier(t *testing.T) {
	if got := strings.Join(keyframeSeekArgs("movie.mkv", 60), " "); !strings.Contains(got, "-ss 60.000") {
		t.Fatalf("indexed container was not opened at the requested time: %s", got)
	}
	if got := strings.Join(keyframeSeekArgs("tv/Recording.TS", 60), " "); !strings.Contains(got, "-ss 50.000") {
		t.Fatalf("transport stream could start after the requested time: %s", got)
	}
}

func TestWindowsWithDifferentContentNeverShareACacheEntry(t *testing.T) {
	m := testManager(t, nil)
	rendition := config.Rendition{Label: "720p", Height: 720}
	windows := []Window{
		AdaptiveVideo{Position: at(0), Rendition: rendition, Color: ColorSDR},
		AdaptiveVideo{Position: at(0), Rendition: rendition, Color: ColorHDR},
		AdaptiveVideo{Position: at(2), Rendition: rendition, Color: ColorSDR},
		AdaptiveAudio{Position: at(0), Audio: audioOf("mp3", 2, true)},
		AdaptiveAudio{Position: at(0), Audio: audioOf("mp3", 2, false)},
		Original{Position: at(0), Audio: audioOf("mp3", 2, true)},
		Original{Position: at(0), Audio: audioOf("mp3", 2, false)},
		Original{Position: at(0), Audio: noAudio},
	}
	seen := map[string]int{}
	for index, w := range windows {
		key := m.files(w).key
		if other, taken := seen[key]; taken {
			t.Fatalf("windows %d and %d share a cache entry", other, index)
		}
		seen[key] = index
	}
}

func TestCompleteWindowIsReusedWithoutEncodingAgain(t *testing.T) {
	m := testManager(t, writesWindow(t, "#EXT-X-ENDLIST\n"))
	w := AdaptiveVideo{Position: at(0), Rendition: config.Rendition{Label: "720p", Height: 720}, Color: ColorSDR}
	if _, err := m.Playlist(context.Background(), "a", w); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, m, w)
	m.ffmpeg = func(context.Context, []string, io.Writer) error {
		t.Error("a complete window was encoded again")
		return nil
	}
	if _, err := m.Playlist(context.Background(), "b", w); err != nil {
		t.Fatal(err)
	}
	if got := m.StrategyDiagnostics("b").Selected; got != "hls-cache" {
		t.Fatalf("diagnostics report %q for a cached window", got)
	}
	if _, _, err := m.Segment(context.Background(), "b", w, "segment-99999.ts"); !errors.Is(err, ErrNoSuchSegment) {
		t.Fatalf("missing segment of a complete window returned %v", err)
	}
}

func TestLateSegmentRequestDoesNotBringTheSessionBack(t *testing.T) {
	write := writesWindow(t, "")
	m := testManager(t, func(ctx context.Context, args []string, stdout io.Writer) error {
		_ = write(ctx, args, stdout)
		<-ctx.Done()
		return ctx.Err()
	})
	t.Cleanup(m.Close)
	rendition := func(height int) AdaptiveVideo {
		return AdaptiveVideo{Position: at(0), Rendition: config.Rendition{Label: strconv.Itoa(height), Height: height}, Color: ColorSDR}
	}
	left, current := rendition(720), rendition(1080)
	for _, step := range []struct {
		session string
		w       Window
	}{{"viewer", left}, {"another", left}, {"viewer", current}} {
		if _, err := m.Playlist(context.Background(), step.session, step.w); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	if _, _, err := m.Segment(ctx, "viewer", left, "segment-00007.ts"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unexpected result: %v", err)
	}
	if j := m.jobs.find(m.files(current).key); j == nil || j.stopping {
		t.Fatal("a late request stopped the encoder of the current window")
	}
	m.CancelSession("another")
	waitIdle(t, m, left)
	if _, _, err := m.Segment(context.Background(), "viewer", left, "segment-00007.ts"); !errors.Is(err, ErrWindowExpired) {
		t.Fatalf("a segment without a writer returned %v", err)
	}
}

func TestWindowOnlyServesTheFilesItWrites(t *testing.T) {
	files := newWindowFiles("cache", "key", fragmentSuffix)
	for name, want := range map[string]bool{
		"segment-00012.m4s": true, "init.mp4": true,
		"segment-00012.ts": false, "../key/segment-00012.m4s": false, "segment-..m4s": false, "index.m3u8": false,
	} {
		if files.canContain(name) != want {
			t.Errorf("canContain(%q) = %v", name, !want)
		}
	}
}

func TestInterruptedWindowOfEveryKindAsksThePlayerToReopen(t *testing.T) {
	m := testManager(t, writesWindow(t, "")) // ends without completing the window
	for _, w := range []Window{
		AdaptiveVideo{Position: at(120), Rendition: config.Rendition{Label: "720p", Height: 720}, Color: ColorHDR},
		AdaptiveAudio{Position: at(120), Audio: audioOf("ac3", 6, false)},
		Original{Position: at(120), Video: VideoSource{codec: "h264"}, Audio: noAudio},
	} {
		if _, err := m.Playlist(context.Background(), "viewer", w); err != nil {
			t.Fatal(err)
		}
		waitIdle(t, m, w)
		if _, err := m.Playlist(context.Background(), "viewer", w); !errors.Is(err, ErrWindowExpired) {
			t.Fatalf("%T continued an interrupted window: %v", w, err)
		}
		if _, err := m.Playlist(context.Background(), "viewer", w); err != nil {
			t.Fatalf("%T did not start afresh after expiring: %v", w, err)
		}
		waitIdle(t, m, w)
	}
}

func TestWindowWithoutASessionStillStopsWhenAbandoned(t *testing.T) {
	stopped := make(chan struct{})
	write := writesWindow(t, "")
	m := testManager(t, func(ctx context.Context, args []string, stdout io.Writer) error {
		_ = write(ctx, args, stdout)
		<-ctx.Done()
		close(stopped)
		return ctx.Err()
	})
	m.jobs.idle = 50 * time.Millisecond
	if _, err := m.Playlist(context.Background(), "", Original{Position: at(0), Audio: noAudio}); err != nil {
		t.Fatal(err)
	}
	expectStopped(t, stopped, "a request without a session left FFmpeg running forever")
}

func waitIdle(t *testing.T, m *Manager, w Window) {
	t.Helper()
	if j := m.jobs.find(m.files(w).key); j != nil {
		<-j.done
	}
}
