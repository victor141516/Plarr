package transcode

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/victor141516/Plarr/internal/probe"
)

func testHardware(vendor string) *hardware {
	return &hardware{
		configured: []string{vendor},
		encoders:   map[string]bool{"h264_nvenc": true, "hevc_nvenc": true, "h264_vaapi": true, "hevc_vaapi": true},
		filters:    map[string]bool{"scale_cuda": true, "tonemap_cuda": true, "tonemap_opencl": true, "scale_vaapi": true},
		renderNode: true,
		log:        discardLog,
	}
}

var (
	sdrJob     = videoJob{height: 720, color: ColorSDR}
	hdrJob     = videoJob{height: 720, color: ColorHDR, source: VideoSource{HDR: true}}
	toneMapJob = videoJob{height: 720, color: ColorSDR, source: VideoSource{HDR: true}}
)

func names(list []videoStrategy) string {
	var result []string
	for _, strategy := range list {
		result = append(result, strategy.name)
	}
	return strings.Join(result, " ")
}

func TestStrategiesGoFromFastestToSafest(t *testing.T) {
	for _, tc := range []struct {
		vendor string
		job    videoJob
		want   string
	}{
		{"nvidia", sdrJob, "nvidia-cuda nvidia cpu"},
		{"nvidia", hdrJob, "nvidia-cuda nvidia cpu"},
		{"nvidia", toneMapJob, "nvidia-cuda-tonemap nvidia-opencl nvidia cpu"},
		{"amd", sdrJob, "vaapi-decode vaapi cpu"},
		{"amd", hdrJob, "vaapi-decode vaapi cpu"},
		{"amd", toneMapJob, "vaapi-decode-tonemap vaapi cpu"},
		{"cpu", sdrJob, "cpu"},
	} {
		if got := names(testHardware(tc.vendor).strategies(tc.job)); got != tc.want {
			t.Errorf("%s %s (HDR source %v): %s, want %s", tc.vendor, tc.job.color, tc.job.source.HDR, got, tc.want)
		}
	}
}

func TestEveryStrategyDeliversTheRequestedColor(t *testing.T) {
	for _, vendor := range []string{"nvidia", "amd", "cpu"} {
		for _, job := range []videoJob{sdrJob, hdrJob, toneMapJob} {
			for _, strategy := range testHardware(vendor).strategies(job) {
				args := strings.Join(strategy.args, " ")
				if job.toneMapped() && !strings.Contains(args, "tonemap=hable") {
					t.Errorf("%s delivers HDR as SDR without tone mapping: %s", strategy.name, args)
				}
				if job.color == ColorHDR && (!strings.Contains(args, "main10") || !strings.Contains(args, "-tag:v hvc1") || strings.Contains(args, "tonemap")) {
					t.Errorf("%s does not preserve ten-bit HEVC: %s", strategy.name, args)
				}
				if strings.Contains(args, "nvenc") && strings.Contains(args, "zerolatency") {
					t.Errorf("%s enables the NVENC mode that current drivers reject: %s", strategy.name, args)
				}
				if strings.Contains(strings.Join(strategy.beforeInput, " ")+args, "vulkan") {
					t.Errorf("%s uses Vulkan imports that can panic amdgpu", strategy.name)
				}
			}
		}
	}
}

func TestDeviceOptionsPrecedeTheInput(t *testing.T) {
	for _, vendor := range []string{"nvidia", "amd"} {
		strategy := testHardware(vendor).strategies(toneMapJob)[0]
		args := AdaptiveVideo{Position: at(2), Color: ColorSDR}.args(strategy, newWindowFiles("cache", "key", transportSuffix))
		if hwaccel, input := slices.Index(args, "-hwaccel"), slices.Index(args, "-i"); hwaccel < 0 || hwaccel > input {
			t.Errorf("%s decodes in software: %v", vendor, args)
		}
	}
}

func TestVAAPIFramesKeepTheirColorsWithoutASoftwareScaler(t *testing.T) {
	args := strings.Join(testHardware("amd").strategies(sdrJob)[0].args, " ")
	if !strings.Contains(args, "setparams=color_primaries=bt709:color_trc=bt709:colorspace=bt709") {
		t.Fatalf("hardware frames would trigger implicit software conversion: %s", args)
	}
}

func TestEncodeFallsBackAndRemembersPerKindOfVideo(t *testing.T) {
	h := testHardware("nvidia")
	tenBit := videoJob{height: 720, color: ColorSDR, source: DescribeVideo(&probe.Stream{CodecName: "h264", PixFmt: "yuv420p10le"})}
	var tried []string
	try := func(s videoStrategy) (bool, error) {
		tried = append(tried, s.name)
		if s.name == "nvidia-cuda" {
			return false, errors.New("unsupported")
		}
		return false, nil
	}
	encode := func(job videoJob) string {
		tried = nil
		if err := h.encode(context.Background(), "test", job, nil, try); err != nil {
			t.Fatal(err)
		}
		return strings.Join(tried, " ")
	}
	if got := encode(tenBit); got != "nvidia-cuda nvidia" {
		t.Fatalf("first attempt tried %s", got)
	}
	if got := encode(tenBit); got != "nvidia" {
		t.Fatalf("a known-broken path was tried again: %s", got)
	}
	if got := encode(sdrJob); got != "nvidia-cuda nvidia" {
		t.Fatalf("one undecodable file disabled hardware for other videos: %s", got)
	}
}

func TestEncodeDoesNotBlameHardwareForCancellationOrBrokenFiles(t *testing.T) {
	h := testHardware("nvidia")
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	err := h.encode(ctx, "test", sdrJob, nil, func(videoStrategy) (bool, error) {
		calls++
		cancel()
		return false, ctx.Err()
	})
	if !errors.Is(err, context.Canceled) || calls != 1 || len(h.failed.known) != 0 {
		t.Fatalf("cancellation: err=%v calls=%d remembered=%v", err, calls, h.failed.known)
	}
	broken := errors.New("broken file")
	if err := h.encode(context.Background(), "test", sdrJob, nil, func(videoStrategy) (bool, error) { return false, broken }); !errors.Is(err, broken) {
		t.Fatalf("the reason of the failure was lost: %v", err)
	}
	if len(h.failed.known) != 0 {
		t.Fatalf("a file that nothing can encode disabled hardware for others like it: %v", h.failed.known)
	}
}

func TestEncodeNeverRestartsDeliveredOutput(t *testing.T) {
	calls := 0
	err := testHardware("nvidia").encode(context.Background(), "test", sdrJob, nil, func(videoStrategy) (bool, error) {
		calls++
		return true, errors.New("connection lost")
	})
	if err == nil || calls != 1 {
		t.Fatalf("a second encoder would append to a half-sent file: calls=%d err=%v", calls, err)
	}
}
