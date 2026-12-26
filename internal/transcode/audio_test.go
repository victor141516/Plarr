package transcode

import (
	"strings"
	"testing"

	"github.com/victor141516/Plarr/internal/probe"
)

func TestOnlyBrowserAudioIsCopied(t *testing.T) {
	for _, tc := range []struct {
		codec   string
		copyMP3 bool
		want    bool
	}{
		{"aac", false, true}, {"AAC", false, true},
		{"mp3", false, false}, {"mp3", true, true},
		{"ac3", true, false}, {"eac3", true, false}, {"dts", true, false}, {"truehd", true, false}, {"opus", true, false},
	} {
		if got := audioOf(tc.codec, 2, tc.copyMP3).Copy; got != tc.want {
			t.Errorf("%s copied=%v with MP3 support=%v, want %v", tc.codec, got, tc.copyMP3, tc.want)
		}
	}
}

func TestEncodedAudioIsLimitedToLayoutsBrowsersCanPlay(t *testing.T) {
	for channels, bitrate := range map[int]string{1: "96000", 2: "192000", 6: "320000", 8: "320000"} {
		args := strings.Join(audioOf("truehd", channels, false).codecArgs(0), " ")
		if args != "-c:a aac -b:a "+bitrate+" -af aformat=channel_layouts=mono|stereo|3.0|4.0|5.0|5.1" {
			t.Errorf("%d channels are encoded as %s", channels, args)
		}
	}
}

func TestCopiedAudioIsNotFiltered(t *testing.T) {
	if args := strings.Join(audioOf("aac", 6, false).codecArgs(4534), " "); args != "-c:a copy" {
		t.Fatalf("copied audio was altered: %s", args)
	}
}

func TestPlanAudioFallsBackToTheFirstStream(t *testing.T) {
	p := probe.Result{Audio: []probe.Stream{{Index: 1, CodecName: "aac"}, {Index: 2, CodecName: "ac3"}}}
	for requested, want := range map[string]int{"": 1, "2": 2, "7": 1, "x": 1} {
		if got := PlanAudio(p, requested, false).Index; got != want {
			t.Errorf("audio=%q selected stream %d, want %d", requested, got, want)
		}
	}
	if _, ok := PlanAudioStream(p, 0, false); ok {
		t.Fatal("a video stream was accepted as audio")
	}
	if PlanAudio(probe.Result{}, "1", false).Present() {
		t.Fatal("silent media reported an audio stream")
	}
}
