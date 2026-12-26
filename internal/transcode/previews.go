package transcode

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/victor141516/Plarr/internal/cache"
)

const (
	previewCacheVersion = "timeline-preview-v2"
	previewBatchVersion = "timeline-preview-batch-v1"

	cudaPreview      = "preview-nvidia-cuda"
	cudaPreviewBatch = "preview-batch-nvidia-cuda"
)

// previews draws the thumbnails of the timeline. They are a convenience, so
// they run one at a time on a small share of the machine.
type previews struct {
	binary    string
	resources previewResources
	slot      chan struct{}
	cache     *cache.Manager
	hardware  *hardware
	jobs      *registry
	log       *slog.Logger
}

func newPreviews(o Options, hw *hardware, jobs *registry) *previews {
	resources := detectPreviewResources(o.PreviewCPUPercent)
	if resources.limiterAvailable {
		o.Log.Info("timeline preview resource budget configured", "operation", "preview.resources", "assignedCPUs", resources.assignedCPUs, "cpuPercent", o.PreviewCPUPercent, "limit", resources.limit)
	} else {
		o.Log.Warn("timeline preview CPU limiter unavailable; thread and priority safeguards remain active", "operation", "preview.resources", "assignedCPUs", resources.assignedCPUs, "cpuPercent", o.PreviewCPUPercent)
	}
	return &previews{binary: o.FFmpeg, resources: resources, slot: make(chan struct{}, 1), cache: o.Cache, hardware: hw, jobs: jobs, log: o.Log}
}

// StartTimelinePreviewBatch draws the thumbnails of a whole file in one FFmpeg
// pass, coarse positions first. Each one is published as soon as it is ready.
func (m *Manager) StartTimelinePreviewBatch(path string, duration float64, depth int, session string) {
	if duration <= 0 || depth < 0 {
		return
	}
	m.jobs.follow(session, lanePreview, previewBatchKey(path), func(ctx context.Context) error {
		return m.previews.batch(ctx, path, duration, depth)
	})
}

func (m *Manager) CancelTimelinePreviewBatch(session string) {
	m.jobs.cancelLane(session, lanePreview)
}

// PreviewFrame returns one thumbnail, taking it from the running batch when
// there is one.
func (m *Manager) PreviewFrame(ctx context.Context, path string, second float64) (string, error) {
	return m.previews.frame(ctx, path, second)
}

func previewBatchKey(path string) string { return cacheKey(path, previewBatchVersion) }

func previewKey(path string, second float64) string {
	return cacheKey(path, previewCacheVersion, previewTimeKey(second))
}

func (p *previews) target(path string, second float64) string {
	return filepath.Join(p.cache.Root, previewKey(path, second)+".jpg")
}

func (p *previews) acquireSlot(ctx context.Context) (release func(), err error) {
	select {
	case p.slot <- struct{}{}:
		return func() { <-p.slot }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *previews) canUseCUDA(strategy, path string) bool {
	return p.hardware.enabled("nvidia") && p.hardware.filters["scale_cuda"] && !p.hardware.hasFailed(strategy, path)
}

func (p *previews) frame(ctx context.Context, path string, second float64) (string, error) {
	target := p.target(path, second)
	if batch := p.jobs.find(previewBatchKey(path)); batch != nil && !fileExists(target) {
		err := p.jobs.waitUntil(ctx, batch, func() bool { return fileExists(target) })
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err != nil {
			p.log.Warn("timeline preview batch did not produce requested frame; using single-frame fallback", "operation", "preview.frame", "second", second, "error", err)
		}
	}
	return p.jobs.file(ctx, previewKey(path, second), ".jpg", func(temporary string) error {
		release, err := p.acquireSlot(ctx)
		if err != nil {
			return err
		}
		defer release()
		if p.canUseCUDA(cudaPreview, path) {
			err := p.run(ctx, previewFrameArgs(path, second, temporary, true))
			if err == nil && fileExists(temporary) {
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// No frame near the end of the video says nothing about the GPU.
			if err != nil {
				p.hardware.rememberFailure(cudaPreview, path)
			}
			p.log.Warn("GPU timeline preview unavailable; using CPU", "operation", "preview.frame", "backend", cudaPreview, "error", err)
		}
		return p.run(ctx, previewFrameArgs(path, second, temporary, false))
	})
}

func previewFrameArgs(path string, second float64, target string, cuda bool) []string {
	args := []string{"-hide_banner", "-loglevel", "error", "-y"}
	filter := "scale=-2:80:flags=fast_bilinear,format=yuvj420p"
	if cuda {
		args = append(args, cudaDecode...)
		filter = "scale_cuda=-2:80:format=yuv420p,hwdownload,format=yuv420p,format=yuvj420p"
	}
	return append(args,
		"-ss", previewTimeKey(second),
		"-i", path,
		"-map", "0:V:0",
		"-frames:v", "1",
		"-vf", filter,
		"-q:v", "8", "-an", "-f", "image2",
		target,
	)
}

func (p *previews) batch(ctx context.Context, path string, duration float64, depth int) error {
	release, err := p.acquireSlot(ctx)
	if err != nil {
		return err
	}
	defer release()
	defer p.jobs.evict()

	var frames []previewFrame
	for _, second := range timelinePreviewPlan(duration, depth) {
		frames = append(frames, previewFrame{second: second, target: p.target(path, second)})
	}
	missing := missingPreviewFrames(frames)
	if len(missing) > 0 && p.canUseCUDA(cudaPreviewBatch, path) {
		requested := len(missing)
		missing, err = p.runBatch(ctx, path, duration, missing, true)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			p.hardware.rememberFailure(cudaPreviewBatch, path)
			p.log.Warn("GPU timeline preview batch unavailable; using CPU for remaining frames", "operation", "preview.batch", "backend", cudaPreviewBatch, "remaining", len(missing), "error", err)
		} else {
			p.log.Info("FFmpeg timeline preview path selected", "operation", "preview.batch", "backend", cudaPreviewBatch, "frames", requested-len(missing))
		}
	}
	if len(missing) == 0 {
		return nil
	}
	missing, err = p.runBatch(ctx, path, duration, missing, false)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return fmt.Errorf("timeline preview batch completed with %d missing frames", len(missing))
	}
	return nil
}

type previewFrame struct {
	second float64
	target string
}

func previewTimeKey(second float64) string {
	return strconv.FormatFloat(float64(int64(second*1000+0.5))/1000, 'f', 3, 64)
}

func timelinePreviewPlan(duration float64, depth int) []float64 {
	if duration <= 0 || depth < 0 {
		return nil
	}
	seen := map[string]bool{}
	result := make([]float64, 0, intPow(3, depth))
	for level := 0; level <= depth; level++ {
		count := intPow(3, level)
		for index := 0; index < count; index++ {
			second := (float64(index) + 0.5) * duration / float64(count)
			key := previewTimeKey(second)
			if seen[key] {
				continue
			}
			seen[key] = true
			value, _ := strconv.ParseFloat(key, 64)
			result = append(result, value)
		}
	}
	return result
}

func intPow(base, exponent int) int {
	result := 1
	for range exponent {
		result *= base
	}
	return result
}

func ffconcatQuote(path string) string {
	return strings.ReplaceAll(filepath.ToSlash(path), "'", "'\\''")
}

func previewConcatManifest(path string, timestamps []float64, duration float64) string {
	var manifest strings.Builder
	manifest.WriteString("ffconcat version 1.0\n")
	quoted := ffconcatQuote(path)
	for _, second := range timestamps {
		end := second + 1
		if end > duration {
			end = duration
		}
		manifest.WriteString("file '")
		manifest.WriteString(quoted)
		manifest.WriteString("'\n")
		manifest.WriteString("inpoint ")
		manifest.WriteString(previewTimeKey(second))
		manifest.WriteByte('\n')
		manifest.WriteString("outpoint ")
		manifest.WriteString(previewTimeKey(end))
		manifest.WriteByte('\n')
		manifest.WriteString("duration 1.000\n")
	}
	return manifest.String()
}

func previewBatchArgs(manifest, outputPattern string, frameCount int, cuda bool) []string {
	args := []string{
		"-hide_banner", "-loglevel", "error", "-y",
		"-threads", "1", "-filter_threads", "1", "-filter_complex_threads", "1",
	}
	if cuda {
		args = append(args, "-hwaccel", "cuda", "-hwaccel_output_format", "cuda")
	}
	args = append(args,
		"-f", "concat", "-safe", "0", "-segment_time_metadata", "1",
		"-i", manifest,
		"-map", "0:v:0",
	)
	filter := "select=concatdec_select,scale=-2:80:flags=fast_bilinear,format=yuvj420p,fps=1"
	if cuda {
		filter = "select=concatdec_select,scale_cuda=-2:80:format=yuv420p,hwdownload,format=yuv420p,fps=1,format=yuvj420p"
	}
	return append(args,
		"-vf", filter,
		"-frames:v", strconv.Itoa(frameCount),
		"-q:v", "8", "-an", "-atomic_writing", "1", "-f", "image2",
		outputPattern,
	)
}

func (p *previews) runBatch(ctx context.Context, path string, duration float64, frames []previewFrame, cuda bool) ([]previewFrame, error) {
	temporary, err := os.MkdirTemp(p.cache.Root, "timeline-preview-")
	if err != nil {
		return frames, err
	}
	defer os.RemoveAll(temporary)

	timestamps := make([]float64, len(frames))
	for index, frame := range frames {
		timestamps[index] = frame.second
	}
	manifestPath := filepath.Join(temporary, "timeline.ffconcat")
	if err := os.WriteFile(manifestPath, []byte(previewConcatManifest(path, timestamps, duration)), 0o600); err != nil {
		return frames, err
	}
	outputPattern := filepath.Join(temporary, "frame-%03d.jpg")
	cmd := p.command(ctx, previewBatchArgs(manifestPath, outputPattern, len(frames), cuda))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stopThrottle, err := p.start(ctx, cmd)
	if err != nil {
		return frames, err
	}
	done := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		stopThrottle()
		done <- err
	}()

	publish := func() {
		for index, frame := range frames {
			if _, err := os.Stat(frame.target); err == nil {
				continue
			}
			source := filepath.Join(temporary, fmt.Sprintf("frame-%03d.jpg", index+1))
			if _, err := os.Stat(source); err != nil {
				continue
			}
			if err := os.Rename(source, frame.target); err != nil && !errors.Is(err, os.ErrExist) {
				p.log.Warn("timeline preview frame could not be published", "operation", "preview.publish", "second", frame.second, "error", err)
			}
		}
	}

	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			<-done
			publish()
			return missingPreviewFrames(frames), ctx.Err()
		case err := <-done:
			publish()
			remaining := missingPreviewFrames(frames)
			if err != nil {
				return remaining, fmt.Errorf("FFmpeg preview batch failed: %w: %s", err, strings.TrimSpace(stderr.String()))
			}
			return remaining, nil
		case <-ticker.C:
			publish()
		}
	}
}

func missingPreviewFrames(frames []previewFrame) []previewFrame {
	missing := make([]previewFrame, 0)
	for _, frame := range frames {
		if _, err := os.Stat(frame.target); err != nil {
			missing = append(missing, frame)
		}
	}
	return missing
}
