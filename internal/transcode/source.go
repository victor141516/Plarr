package transcode

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/victor141516/Plarr/internal/probe"
)

// VideoSource holds the source properties that decide how its video is encoded.
type VideoSource struct {
	HDR      bool
	transfer string
	shape    string
}

func DescribeVideo(stream *probe.Stream) VideoSource {
	if stream == nil {
		return VideoSource{}
	}
	return VideoSource{
		HDR:      probe.IsHDR(stream),
		transfer: strings.ToLower(stream.ColorTransfer),
		shape:    fmt.Sprintf("%s/%s/%dx%d", stream.CodecName, stream.PixFmt, stream.Width, stream.Height),
	}
}

// workload identifies what an encoder is asked to do: one kind of source
// scaled to one height.
func (s VideoSource) workload(height int) string {
	return fmt.Sprintf("%s>%d", s.shape, height)
}

// hdrTransfer is the curve that HDR renditions keep. Labelling HLG as PQ, or
// the reverse, makes displays apply the wrong brightness curve.
func (s VideoSource) hdrTransfer() string {
	if s.transfer == "arib-std-b67" {
		return s.transfer
	}
	return "smpte2084"
}

// unindexedSeekMargin covers the longest usual distance between keyframes in
// recordings and discs.
const unindexedSeekMargin = 10

// streamCopySeekArgs opens the input at the last keyframe before start and
// keeps source timestamps. Containers without an index land on the keyframe
// after the requested time instead, or on none near the end of the file, so
// they are opened earlier.
func streamCopySeekArgs(path string, start float64) []string {
	if start <= 0 {
		return nil
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".ts", ".m2ts", ".mts", ".mpg", ".mpeg", ".vob":
		start = max(0.001, start-unindexedSeekMargin)
	}
	return []string{"-copyts", "-start_at_zero", "-ss", strconv.FormatFloat(start, 'f', 3, 64), "-noaccurate_seek"}
}
