package server

import (
	"testing"

	"github.com/victor141516/Plarr/internal/probe"
)

func TestHLSVideoCodecDescribesHEVCMain10(t *testing.T) {
	got := hlsVideoCodec(&probe.Stream{CodecName: "hevc", Profile: "Main 10", PixFmt: "yuv420p10le"})
	if got != "hvc1.2.4.L153.B0" {
		t.Fatalf("unexpected Main 10 codec string: %s", got)
	}
}

func TestManifestsNameTheSourceHDRCurve(t *testing.T) {
	for transfer, want := range map[string]string{"smpte2084": ",VIDEO-RANGE=PQ", "arib-std-b67": ",VIDEO-RANGE=HLG", "bt709": ""} {
		if got := videoRangeAttribute(&probe.Stream{ColorTransfer: transfer}); got != want {
			t.Fatalf("%s source was advertised as %q", transfer, got)
		}
	}
}
