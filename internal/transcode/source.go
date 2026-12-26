package transcode

import (
	"fmt"
	"strings"

	"github.com/victor141516/Plarr/internal/probe"
)

// VideoSource holds the source properties that decide how its video is encoded.
type VideoSource struct {
	HDR      bool
	width    int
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
		width:    stream.Width,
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

// Hardware H.264 encoders accept no wider pictures.
const maxH264Width = 4096

// newVideoJob plans one rendition of a source. The picture is never enlarged:
// the browser does that better than a larger encode, which on wide films can
// even exceed what the encoders support.
func newVideoJob(source VideoSource, renditionHeight int, color ColorMode) videoJob {
	height := renditionHeight
	if source.height > 0 && source.width > 0 {
		height = min(height, source.height)
		if color == ColorSDR {
			height = min(height, maxH264Width*source.height/source.width)
		}
	}
	return videoJob{source: source, height: height &^ 1, color: color} // 4:2:0 needs even sides
}

// toneMapped reports whether HDR must be converted to SDR.
func (j videoJob) toneMapped() bool { return j.source.HDR && j.color == ColorSDR }

// workload identifies jobs that a device either all accepts or all rejects.
func (j videoJob) workload() string {
	return fmt.Sprintf("%s>%d:%s", j.source.shape, j.height, j.color)
}
