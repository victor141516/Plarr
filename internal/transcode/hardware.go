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

	mu     sync.Mutex
	failed map[string]bool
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
		failed:     map[string]bool{},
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

// A device that rejects one kind of video usually still handles the rest: one
// 10-bit H.264 file or one tiny portrait rendition must not send every other
// title to the CPU. Failures are therefore remembered per workload.
func (h *hardware) hasFailed(strategy, workload string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.failed[strategy+"|"+workload]
}

func (h *hardware) rememberFailure(strategy, workload string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.failed[strategy+"|"+workload] = true
}

// encode tries the strategies for a job from fastest to safest until one works.
// try reports whether it already delivered output, after which starting over
// with another strategy would corrupt it.
func (h *hardware) encode(ctx context.Context, operation string, job videoJob, trace *strategyTrace, try func(videoStrategy) (committed bool, err error)) error {
	workload := job.workload()
	var last error
	for _, strategy := range h.strategies(job) {
		if h.hasFailed(strategy.name, workload) {
			trace.skipped(strategy.name)
			continue
		}
		trace.started(strategy.name)
		committed, err := try(strategy)
		if err == nil {
			trace.succeeded()
			h.log.Info("FFmpeg video path selected", "operation", operation, "backend", strategy.name)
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
		// The CPU path has no alternative, so a failure there is about the file.
		if strategy.name != cpuStrategy {
			h.rememberFailure(strategy.name, workload)
			h.log.Warn("FFmpeg video path unavailable; trying fallback", "operation", operation, "backend", strategy.name, "error", err)
		}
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
		return fmt.Sprintf("zscale=t=linear:npl=100,format=gbrpf32le,zscale=p=bt709,tonemap=hable:desat=0,zscale=t=bt709:m=bt709:r=tv,scale=-2:%d,format=yuv420p", job.height)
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
