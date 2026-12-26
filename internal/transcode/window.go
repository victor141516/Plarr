package transcode

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/victor141516/Plarr/internal/config"
)

// ErrWindowExpired tells the player to reopen at its current position, because
// the window it was watching was interrupted and cannot be continued.
var ErrWindowExpired = errors.New("HLS generation window expired")

var errInvalidHeight = errors.New("invalid rendition height")

// ErrNoSuchSegment means that a window does not and will not have a segment.
var ErrNoSuchSegment = errors.New("no such segment")

// Window is an HLS stream that begins at one position of one file. Its three
// kinds differ only in what they write; Manager handles their life in common.
type Window interface {
	position() Position
	lane() lane
	suffix() string
	// identity names the kind of window and every choice that changes its
	// content, apart from the position.
	identity() []string
	// summary describes the encode for diagnostics, if there is one.
	summary() *PlaybackStrategyDiagnostics
	write(ctx context.Context, m *Manager, out windowFiles, trace *strategyTrace) error
}

// Position is where a window starts.
type Position struct {
	Path  string
	Start float64
}

func (p Position) position() Position { return p }

// AdaptiveVideo is one rendition of the adaptive ladder, without audio.
type AdaptiveVideo struct {
	Position
	Rendition config.Rendition
	Color     ColorMode
	Source    VideoSource
}

func (AdaptiveVideo) lane() lane { return laneVideo }

func (w AdaptiveVideo) suffix() string {
	if w.Color == ColorHDR {
		return fragmentSuffix // HDR10 needs HEVC in fragmented MP4
	}
	return transportSuffix
}

func (w AdaptiveVideo) identity() []string {
	return []string{"adaptive-video", w.Rendition.Label, string(w.Color)}
}

func (w AdaptiveVideo) summary() *PlaybackStrategyDiagnostics {
	return &PlaybackStrategyDiagnostics{
		Rendition: w.Rendition.Label,
		Height:    w.Rendition.Height,
		Color:     w.Color,
		SourceHDR: w.Source.HDR,
	}
}

func (w AdaptiveVideo) write(ctx context.Context, m *Manager, out windowFiles, trace *strategyTrace) error {
	if w.Rendition.Height <= 0 {
		return errInvalidHeight
	}
	job := videoJob{source: w.Source, height: w.Rendition.Height, color: w.Color}
	return m.hardware.encode(ctx, "transcode", job, trace, func(s videoStrategy) (bool, error) {
		// A failed attempt may have left segments that the next must not mix in.
		// Starting over is safe even if some were delivered, because every
		// strategy cuts the same segments.
		if err := out.reset(); err != nil {
			return false, err
		}
		return false, m.ffmpeg(ctx, w.args(s, out), nil)
	})
}

func (w AdaptiveVideo) args(s videoStrategy, out windowFiles) []string {
	args := []string{"-hide_banner", "-loglevel", "error", "-y"}
	args = append(args, s.beforeInput...)
	args = append(args, exactSeekArgs(w.Start)...)
	args = append(args, "-i", w.Path, "-map", "0:V:0", "-an")
	args = append(args, s.args...)
	args = append(args,
		"-fps_mode", "passthrough",
		// Audio lives in a separate lane. B-frame reordering gives video negative
		// decode times, which the muxer corrects by shifting only that lane.
		"-bf", "0",
		"-flags", "+cgop",
	)
	args = append(args, bitrateArgs(w.Rendition)...)
	// Every rendition cuts its segments on one grid measured from the window
	// start, whatever the keyframes of the source.
	args = append(args, "-force_key_frames", fmt.Sprintf("expr:gte(t,n_forced*%d)", hlsSegmentSeconds))
	if w.Color == ColorHDR {
		args = append(args, "-color_primaries", "bt2020", "-color_trc", w.Source.hdrTransfer(), "-colorspace", "bt2020nc")
	} else {
		args = append(args, "-color_primaries", "bt709", "-color_trc", "bt709", "-colorspace", "bt709")
	}
	return append(args, hlsOutputArgs(out, w.Start)...)
}

func bitrateArgs(r config.Rendition) []string {
	return []string{
		"-b:v", strconv.Itoa(r.VideoBitrate),
		"-maxrate", strconv.Itoa(r.PeakBitrate()),
		"-bufsize", strconv.Itoa(r.VideoBitrate * 2),
	}
}

// AdaptiveAudio is one audio stream shared by every adaptive rendition.
type AdaptiveAudio struct {
	Position
	Audio AudioPlan
}

func (AdaptiveAudio) lane() lane                            { return laneAudio }
func (AdaptiveAudio) summary() *PlaybackStrategyDiagnostics { return nil }

func (w AdaptiveAudio) suffix() string {
	if w.Audio.IsMP3() {
		return transportSuffix
	}
	return aacSuffix
}

func (w AdaptiveAudio) identity() []string {
	return []string{"adaptive-audio", w.Audio.mode(), strconv.Itoa(w.Audio.Index)}
}

func (w AdaptiveAudio) write(ctx context.Context, m *Manager, out windowFiles, _ *strategyTrace) error {
	return m.ffmpeg(ctx, w.args(out), nil)
}

func (w AdaptiveAudio) args(out windowFiles) []string {
	args := []string{"-hide_banner", "-loglevel", "error", "-y"}
	args = append(args, exactSeekArgs(w.Start)...)
	args = append(args, "-i", w.Path)
	args = append(args, w.Audio.mapArgs()...)
	args = append(args, "-vn")
	args = append(args, w.Audio.codecArgs(0)...)
	if w.Audio.Copy && w.Start > 0 {
		// Input seeking keeps copied packets back to the preceding video
		// keyframe. Trim them on output, then undo the timestamp rebase that
		// output seeking applies so both lanes stay on the source clock.
		args = append(args, "-ss", seconds(w.Start), "-output_ts_offset", seconds(w.Start))
	}
	return append(args, hlsOutputArgs(out, w.Start)...)
}

// Original is the untouched source video with its selected audio in the same
// fragments, so a single muxer owns the timeline of both.
type Original struct {
	Position
	Video VideoSource
	Audio AudioPlan
}

func (Original) lane() lane                            { return laneVideo }
func (Original) suffix() string                        { return fragmentSuffix }
func (Original) summary() *PlaybackStrategyDiagnostics { return nil }

func (w Original) identity() []string {
	return []string{"original", w.Audio.mode(), strconv.Itoa(w.Audio.Index)}
}

func (w Original) write(ctx context.Context, m *Manager, out windowFiles, _ *strategyTrace) error {
	return m.ffmpeg(ctx, w.args(out), nil)
}

func (w Original) args(out windowFiles) []string {
	args := []string{"-hide_banner", "-loglevel", "error", "-y"}
	args = append(args, keyframeSeekArgs(w.Path, w.Start)...)
	args = append(args, "-i", w.Path)
	args = append(args, copiedVideoArgs(w.Video, w.Audio, w.Start)...)
	return append(args, hlsOutputArgs(out, w.Start)...)
}

// copiedVideoArgs keeps the source video and delivers the audio beside it.
func copiedVideoArgs(video VideoSource, audio AudioPlan, start float64) []string {
	args := append([]string{"-map", "0:V:0"}, audio.mapArgs()...)
	args = append(args, "-c:v", "copy")
	if video.codec == "hevc" {
		args = append(args, "-tag:v", "hvc1") // Safari rejects hev1
	}
	return append(args, audio.codecArgs(start)...)
}

func (m *Manager) files(w Window) windowFiles {
	at := w.position()
	key := cacheKey(at.Path, append(w.identity(), strconv.FormatInt(int64(at.Start*1000+0.5), 10))...)
	return newWindowFiles(m.cache.Root, key, w.suffix())
}

// Playlist returns the playlist of a window once it can be played, starting its
// writer if nobody has. The session keeps the window alive while it watches.
func (m *Manager) Playlist(ctx context.Context, session string, w Window) (string, error) {
	files := m.files(w)
	if session == "" {
		// Without a player to follow, the window itself holds the lease and
		// playlist refreshes renew it.
		session = "window:" + files.key
	}
	trace := m.traces.begin(session, files.key, w.summary())
	if files.state() == windowComplete {
		m.jobs.watchComplete(session, w.lane(), files.key)
		trace.cached()
		now := time.Now()
		_ = os.Chtimes(files.playlist, now, now)
		return files.playlist, nil
	}
	if m.jobs.retireInterrupted(files) {
		return "", ErrWindowExpired
	}
	err := m.jobs.watch(ctx, session, w.lane(), files, func(jobCtx context.Context) error {
		if err := files.reset(); err != nil {
			return err
		}
		if err := w.write(jobCtx, m, files, trace); err != nil {
			if jobCtx.Err() == nil {
				_ = os.RemoveAll(files.dir)
			}
			return err
		}
		m.jobs.evict()
		return nil
	})
	if err != nil {
		return "", err
	}
	trace.active()
	return files.playlist, nil
}

// Segment returns one file of a window, waiting for it when it is still being
// written. The file cannot be evicted until release is called.
func (m *Manager) Segment(ctx context.Context, session string, w Window, name string) (path string, release func(), err error) {
	files := m.files(w)
	if !files.canContain(name) {
		return "", nil, ErrNoSuchSegment
	}
	release = m.cache.Acquire(files.key)
	path = filepath.Join(files.dir, name)
	if err := m.ensureSegment(ctx, session, w, files, path); err != nil {
		release()
		return "", nil, err
	}
	return path, release, nil
}

func (m *Manager) ensureSegment(ctx context.Context, session string, w Window, files windowFiles, path string) error {
	if fileExists(path) {
		return nil
	}
	if files.state() == windowComplete {
		return ErrNoSuchSegment
	}
	// A late request for a window that the session has left must not bring the
	// session back to it, so a running writer is only waited for.
	writing, err := m.jobs.waitForFile(ctx, files.key, path)
	if !writing {
		if _, err := m.Playlist(ctx, session, w); err != nil {
			return err
		}
		_, err = m.jobs.waitForFile(ctx, files.key, path)
	}
	if err == nil && !fileExists(path) || errors.Is(err, errNothingProduced) {
		return ErrNoSuchSegment
	}
	return err
}
