package transcode

import (
	"fmt"
	"strings"

	"github.com/victor141516/Plarr/internal/probe"
)

// VideoSource holds the source properties that decide how its video is encoded.
type VideoSource struct {
	HDR      bool
	height   int
	codec    string
	transfer string
	shape    string
}

func DescribeVideo(stream *probe.Stream) VideoSource {
	if stream == nil {
		return VideoSource{}
	}
	return VideoSource{
		HDR:      probe.IsHDR(stream),
		height:   stream.Height,
		codec:    strings.ToLower(stream.CodecName),
		transfer: strings.ToLower(stream.ColorTransfer),
		shape:    fmt.Sprintf("%s/%s/%dx%d", stream.CodecName, stream.PixFmt, stream.Width, stream.Height),
	}
}

// hdrTransfer is the curve that HDR renditions keep. Labelling HLG as PQ, or
// the reverse, makes displays apply the wrong brightness curve.
func (s VideoSource) hdrTransfer() string {
	if s.transfer == "arib-std-b67" {
		return s.transfer
	}
	return "smpte2084"
}

// videoJob describes one encode: what goes in and what must come out.
type videoJob struct {
	source VideoSource
	height int
	color  ColorMode
}

// toneMapped reports whether HDR must be converted to SDR.
func (j videoJob) toneMapped() bool { return j.source.HDR && j.color == ColorSDR }

// workload identifies jobs that a device either all accepts or all rejects.
func (j videoJob) workload() string {
	return fmt.Sprintf("%s>%d:%s", j.source.shape, j.height, j.color)
}
