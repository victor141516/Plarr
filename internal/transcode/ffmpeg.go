package transcode

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// ffmpegRunner runs one FFmpeg process to completion, sending its output to
// stdout when that is not nil. Tests replace it.
type ffmpegRunner func(ctx context.Context, args []string, stdout io.Writer) error

func newFFmpeg(binary string) ffmpegRunner {
	// FFmpeg starts one filter thread for every CPU of the machine. In a
	// container with fewer, they fight for its quota and halve the speed.
	threads := strconv.Itoa(max(1, int(assignedCPUCapacity())))
	return func(ctx context.Context, args []string, stdout io.Writer) error {
		args = append([]string{"-filter_threads", threads}, args...)
		return runFFmpeg(ctx, exec.CommandContext(ctx, binary, args...), stdout, nil)
	}
}

const ffmpegFailure = "FFmpeg failed: "

// runFFmpeg runs a prepared process, calling started once it exists.
func runFFmpeg(ctx context.Context, cmd *exec.Cmd, stdout io.Writer, started func(pid int)) error {
	var stderr bytes.Buffer
	cmd.Stdout = stdout
	cmd.Stderr = &stderr
	err := cmd.Start()
	if err == nil {
		if started != nil {
			started(cmd.Process.Pid)
		}
		err = cmd.Wait()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf(ffmpegFailure+"%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

const hlsSegmentSeconds = 2

func seconds(value float64) string { return strconv.FormatFloat(value, 'f', 3, 64) }

// cacheKey names a cache entry after everything that determines its content.
func cacheKey(path string, parts ...string) string {
	sum := sha256.Sum256([]byte(path + "\x00" + strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

// exactSeekArgs opens the input at start and discards what comes before it.
// Only encoded streams can start between keyframes. Source timestamps are kept
// so that separately encoded audio and video share one clock.
func exactSeekArgs(start float64) []string {
	if start <= 0 {
		return nil
	}
	return []string{"-copyts", "-start_at_zero", "-ss", seconds(start)}
}

// unindexedSeekMargin covers the longest usual distance between keyframes in
// recordings and discs.
const unindexedSeekMargin = 10

// keyframeSeekArgs opens the input at the last keyframe before start and keeps
// everything from there, as copied video requires. Containers without an index
// land on the keyframe after the requested time instead, or on none near the
// end of the file, so they are opened earlier.
func keyframeSeekArgs(path string, start float64) []string {
	if start <= 0 {
		return nil
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".ts", ".m2ts", ".mts", ".mpg", ".mpeg", ".vob":
		start = max(0.001, start-unindexedSeekMargin)
	}
	return append(exactSeekArgs(start), "-noaccurate_seek")
}

// hlsOutputArgs writes an HLS window. Every playlist grows while it is watched,
// so files only appear under their final name once they are complete.
func hlsOutputArgs(out windowFiles, start float64) []string {
	args := []string{
		// MPEG-TS otherwise adds its historical 1.4 second offset, which the
		// separate audio lane does not have.
		"-muxdelay", "0",
		"-f", "hls",
		"-hls_time", strconv.Itoa(hlsSegmentSeconds),
		"-hls_playlist_type", "event",
		"-hls_flags", "independent_segments+temp_file",
		// Media sequence numbers identify a position in the programme.
		"-start_number", strconv.Itoa(int(max(0, start) / hlsSegmentSeconds)),
	}
	if out.suffix == fragmentSuffix {
		args = append(args,
			"-hls_segment_type", "fmp4",
			"-hls_fmp4_init_filename", initSegmentName,
			// Store the source timestamp in each fragment. The muxer otherwise
			// puts the window start in an edit list, which hls.js ignores but
			// browsers apply: separate lanes then never overlap, and the player
			// cannot tell where a copied window really begins.
			"-hls_segment_options", "movflags=+frag_discont",
		)
	}
	return append(args,
		"-hls_segment_filename", out.segmentPattern(),
		out.playlist,
	)
}
