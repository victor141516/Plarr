package transcode

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strconv"

	"github.com/victor141516/Plarr/internal/config"
	"github.com/victor141516/Plarr/internal/probe"
)

// fragmentedMP4 can be written to a pipe while it is produced.
var fragmentedMP4 = []string{
	"-movflags", "frag_keyframe+empty_moov+default_base_moof",
	"-frag_duration", "2000000", "-f", "mp4", "pipe:1",
}

// StreamRemux repackages the untouched source video as fragmented MP4. It
// reports whether any output was delivered, after which the response can no
// longer become an error.
func (m *Manager) StreamRemux(ctx context.Context, source Original, dst io.Writer) (committed bool, err error) {
	return m.stream(ctx, remuxArgs(source), dst)
}

func remuxArgs(source Original) []string {
	args := []string{"-hide_banner", "-loglevel", "error"}
	args = append(args, keyframeSeekArgs(source.Path, source.Start)...)
	args = append(args, "-i", source.Path)
	args = append(args, copiedVideoArgs(source.VideoCodec, source.Audio, source.Start)...)
	return append(args, fragmentedMP4...)
}

// StreamDownload encodes a whole file as fragmented MP4 while it is downloaded.
func (m *Manager) StreamDownload(ctx context.Context, path string, video *probe.Stream, r config.Rendition, dst io.Writer) (committed bool, err error) {
	job := videoJob{source: DescribeVideo(video), height: r.Height, color: ColorSDR}
	if video != nil {
		job.height = min(job.height, video.Height)
	}
	if job.height <= 0 {
		return false, errors.New("invalid source resolution")
	}
	err = m.hardware.encode(ctx, "download.stream", job, nil, func(s videoStrategy) (bool, error) {
		var attemptErr error
		committed, attemptErr = m.stream(ctx, downloadArgs(path, s, r), dst)
		return committed, attemptErr
	})
	return committed, err
}

func downloadArgs(path string, s videoStrategy, r config.Rendition) []string {
	args := []string{"-hide_banner", "-loglevel", "error"}
	args = append(args, s.beforeInput...)
	args = append(args, "-i", path, "-map", "0:V:0", "-map", "0:a:0?")
	args = append(args, s.args...)
	args = append(args, "-fps_mode", "passthrough")
	args = append(args, bitrateArgs(r.VideoBitrate)...)
	args = append(args, "-g", "48", "-c:a", "aac", "-b:a", strconv.Itoa(downloadAudioBitrate), "-ac", "2")
	return append(args, fragmentedMP4...)
}

const downloadAudioBitrate = 96_000

// stream sends FFmpeg's output to dst, holding back the beginning until the
// process has proved that it works.
func (m *Manager) stream(ctx context.Context, args []string, dst io.Writer) (committed bool, err error) {
	w := &startupWriter{dst: dst, limit: 16 << 10}
	if err := m.ffmpeg(ctx, args, w); err != nil {
		return w.committed, err
	}
	err = w.Flush()
	return w.committed, err
}

type startupWriter struct {
	dst       io.Writer
	buffer    bytes.Buffer
	limit     int
	committed bool
}

func (w *startupWriter) Write(p []byte) (int, error) {
	if w.committed {
		return w.dst.Write(p)
	}
	n, _ := w.buffer.Write(p)
	if w.buffer.Len() < w.limit {
		return n, nil
	}
	if err := w.Flush(); err != nil {
		return 0, err
	}
	return n, nil
}

func (w *startupWriter) Flush() error {
	if w.committed || w.buffer.Len() == 0 {
		return nil
	}
	n, err := w.dst.Write(w.buffer.Bytes())
	if n > 0 {
		w.committed = true
	}
	if err == nil && n != w.buffer.Len() {
		err = io.ErrShortWrite
	}
	w.buffer.Reset()
	return err
}
