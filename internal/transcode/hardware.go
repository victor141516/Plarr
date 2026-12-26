package transcode

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
)

// videoStrategy is one way to decode, scale and encode video.
type videoStrategy struct {
	name        string
	beforeInput []string
	args        []string
}

const cpuStrategy = "cpu"

// hardware knows which encoders FFmpeg offers and remembers which of them do
// not really work on this machine.
type hardware struct {
	configured []string
	encoders   map[string]bool
	filters    map[string]bool
	renderNode bool
	log        *slog.Logger
	// A device that rejects one kind of video usually still handles the rest:
	// one 10-bit H.264 file or one tiny portrait rendition must not send every
	// other title to the CPU. Failures are therefore remembered per workload.
	failed failures
}

var (
	reportedEncoders = []string{"h264_nvenc", "hevc_nvenc", "h264_qsv", "h264_vaapi", "hevc_vaapi"}
	usedFilters      = []string{"scale_cuda", "scale_vaapi", "tonemap_cuda", "tonemap_opencl"}
)

func detectHardware(ffmpeg string, configured []string, log *slog.Logger) *hardware {
	_, err := os.Stat(renderNode)
	return &hardware{
		configured: configured,
		encoders:   listedByFFmpeg(ffmpeg, "-encoders", reportedEncoders),
		filters:    listedByFFmpeg(ffmpeg, "-filters", usedFilters),
		renderNode: err == nil,
		log:        log,
	}
}

func listedByFFmpeg(ffmpeg, list string, names []string) map[string]bool {
	listed := map[string]bool{}
	out, err := exec.Command(ffmpeg, "-hide_banner", list).Output()
	if err != nil {
		return listed
	}
	for _, name := range names {
		listed[name] = strings.Contains(string(out), " "+name+" ")
	}
	return listed
}

func (h *hardware) capabilities() map[string]any {
	detected := []string{}
	for _, name := range reportedEncoders {
		if h.encoders[name] {
			detected = append(detected, name)
		}
	}
	return map[string]any{"detectedEncoders": detected, "configured": h.configured, "cpuFallback": true}
}

func (h *hardware) enabled(name string) bool {
	for _, configured := range h.configured {
		configured = strings.ToLower(strings.TrimSpace(configured))
		if configured == "auto" || configured == "all" || configured == name {
			return true
		}
	}
	return false
}

// scalesWithCUDA reports whether frames can be shrunk without leaving the GPU.
func (h *hardware) scalesWithCUDA() bool { return h.enabled("nvidia") && h.filters["scale_cuda"] }

// failures remembers what did not work, for the lifetime of the process.
type failures struct {
	mu    sync.Mutex
	known map[failure]bool
}

type failure struct{ strategy, subject string }

func (f *failures) has(strategy, subject string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.known[failure{strategy, subject}]
}

func (f *failures) remember(strategy, subject string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.known == nil {
		f.known = map[failure]bool{}
	}
	f.known[failure{strategy, subject}] = true
}

func (f *failures) forget(strategy, subject string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.known, failure{strategy, subject})
}

// encode tries the strategies for a job from fastest to safest until one works.
// try reports whether it already delivered output, after which starting over
// with another strategy would corrupt it.
func (h *hardware) encode(ctx context.Context, operation string, job videoJob, trace *strategyTrace, try func(videoStrategy) (committed bool, err error)) error {
	workload := job.workload()
	var rejected []string
	var last error
	for _, strategy := range h.strategies(job) {
		if h.failed.has(strategy.name, workload) {
			trace.skipped(strategy.name)
			continue
		}
		trace.started(strategy.name)
		committed, err := try(strategy)
		if err == nil {
			trace.succeeded()
			h.log.Info("FFmpeg video finished", "operation", operation, "backend", strategy.name)
			return nil
		}
		if ctx.Err() != nil {
			trace.canceled()
			return ctx.Err()
		}
		trace.failed(err)
		if committed {
			return err
		}
		last = err
		if strategy.name == cpuStrategy {
			// Nothing can encode this file, so it says nothing about the devices.
			for _, name := range rejected {
				h.failed.forget(name, workload)
			}
			break
		}
		h.failed.remember(strategy.name, workload)
		rejected = append(rejected, strategy.name)
		h.log.Warn("FFmpeg video path unavailable; trying fallback", "operation", operation, "backend", strategy.name, "error", err)
	}
	return last
}

func (h *hardware) strategies(job videoJob) []videoStrategy {
	list := h.nvidiaStrategies(job)
	list = append(list, h.quickSyncStrategies(job)...)
	list = append(list, h.vaapiStrategies(job)...)
	return append(list, softwareStrategy(job))
}

// softwareFilter scales, and tone maps when needed, without any device.
func softwareFilter(job videoJob) string {
	switch {
	case job.toneMapped():
		// Tone mapping is the slow part, so it only sees the pixels that remain.
		return fmt.Sprintf("scale=-2:%d,format=yuv420p10le,zscale=t=linear:npl=100:p=bt709,format=gbrpf32le,tonemap=hable:desat=0,zscale=t=bt709:m=bt709:r=tv,format=yuv420p", job.height)
	case job.color == ColorHDR:
		return fmt.Sprintf("scale=-2:%d,format=yuv420p10le", job.height)
	default:
		return fmt.Sprintf("scale=-2:%d,format=yuv420p", job.height)
	}
}

func softwareStrategy(job videoJob) videoStrategy {
	args := []string{"-vf", softwareFilter(job)}
	if job.color == ColorHDR {
		args = append(args, "-c:v", "libx265", "-preset", "veryfast", "-profile:v", "main10", "-pix_fmt", "yuv420p10le", "-tag:v", "hvc1", "-x265-params", "open-gop=0:scenecut=0")
	} else {
		args = append(args, "-c:v", "libx264", "-preset", "veryfast", "-tune", "zerolatency", "-profile:v", "high", "-level", "4.1", "-x264-params", "open-gop=0:scenecut=0")
	}
	return videoStrategy{name: cpuStrategy, args: args}
}

func (h *hardware) quickSyncStrategies(job videoJob) []videoStrategy {
	if job.color == ColorHDR || !h.enabled("intel") || !h.encoders["h264_qsv"] || !h.renderNode {
		return nil
	}
	return []videoStrategy{{name: "intel-qsv", args: []string{
		"-vf", softwareFilter(job) + ",format=nv12",
		"-c:v", "h264_qsv", "-preset", "veryfast", "-profile:v", "high",
	}}}
}
