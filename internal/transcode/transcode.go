// Package transcode turns media files into streams a browser can play. It owns
// every FFmpeg process, the cached HLS windows they write and the sessions
// watching them.
package transcode

import (
	"context"
	"log/slog"
	"strconv"

	"github.com/victor141516/Plarr/internal/cache"
)

type ColorMode string

const (
	ColorSDR ColorMode = "sdr"
	ColorHDR ColorMode = "hdr"
)

// Options configures a Manager.
type Options struct {
	FFmpeg            string
	Cache             *cache.Manager
	Hardware          []string
	PreviewCPUPercent float64
	Log               *slog.Logger
}

// Manager is the entry point of the package. Each field owns one concern and
// guards its own state.
type Manager struct {
	ffmpeg   ffmpegRunner
	cache    *cache.Manager
	hardware *hardware
	traces   *strategyTraces
	jobs     *registry
	single   *fileCache // subtitles and thumbnails
	previews *previews
	log      *slog.Logger
}

func New(o Options) *Manager {
	jobs := newRegistry(o.Cache, o.Log)
	hw := detectHardware(o.FFmpeg, o.Hardware, o.Log)
	single := newFileCache(o.Cache, jobs.evict)
	return &Manager{
		ffmpeg:   newFFmpeg(o.FFmpeg),
		cache:    o.Cache,
		hardware: hw,
		traces:   newStrategyTraces(),
		jobs:     jobs,
		single:   single,
		previews: newPreviews(o, hw, jobs, single),
		log:      o.Log,
	}
}

// Close stops all background work. The manager cannot be used afterwards.
func (m *Manager) Close() { m.jobs.close() }

func (m *Manager) Capabilities() map[string]any { return m.hardware.capabilities() }

// TouchSession renews the lease of an active player. Encoders outlive the
// requests that start them, but never the player: when it disappears without
// closing, the lease expires and stops them.
func (m *Manager) TouchSession(session string) { m.jobs.touch(session) }

// StopPlayback stops the source a session was playing, before it opens another.
// Its thumbnails belong to the file and continue.
func (m *Manager) StopPlayback(session string) { m.jobs.cancelLanes(session, laneVideo, laneAudio) }

// CancelSession stops everything that only this session was using.
func (m *Manager) CancelSession(session string) { m.jobs.cancel(session) }

// StrategyDiagnostics reports how the session's video is being encoded.
func (m *Manager) StrategyDiagnostics(session string) PlaybackStrategyDiagnostics {
	return m.traces.snapshot(session)
}

// Subtitle converts one embedded subtitle stream to WebVTT.
func (m *Manager) Subtitle(ctx context.Context, path string, index int) (string, error) {
	key := cacheKey(path, "subtitle", strconv.Itoa(index))
	return m.single.get(ctx, key, ".vtt", func(target string) error {
		return m.ffmpeg(ctx, []string{
			"-hide_banner", "-loglevel", "error", "-y",
			"-i", path, "-map", "0:" + strconv.Itoa(index), "-f", "webvtt", target,
		}, nil)
	})
}
