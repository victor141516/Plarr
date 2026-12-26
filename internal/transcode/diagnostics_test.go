package transcode

import (
	"errors"
	"strings"
	"testing"
)

func TestDiagnosticsShowFallbacksAndTheSelectedPath(t *testing.T) {
	traces := newStrategyTraces()
	trace := traces.begin("browser", "window", &PlaybackStrategyDiagnostics{Rendition: "1080p", Height: 1080, Color: ColorSDR, SourceHDR: true})
	trace.started("nvidia-cuda-tonemap")
	trace.failed(errors.New("CUDA device unavailable"))
	trace.skipped("nvidia-opencl")
	trace.started("nvidia")
	trace.active()

	got := traces.snapshot("browser")
	if got.Selected != "nvidia" || got.Rendition != "1080p" || !got.SourceHDR {
		t.Fatalf("unexpected summary: %#v", got)
	}
	if len(got.Attempts) != 3 || got.Attempts[0].Status != attemptFailed || got.Attempts[1].Status != attemptSkipped || got.Attempts[2].Status != attemptActive {
		t.Fatalf("unexpected attempts: %#v", got.Attempts)
	}
	got.Attempts[0].Error = "mutated"
	if traces.snapshot("browser").Attempts[0].Error != "CUDA device unavailable" {
		t.Fatal("returned diagnostics share mutable storage")
	}
}

func TestReplacedJobCannotOverwriteTheCurrentTrace(t *testing.T) {
	traces := newStrategyTraces()
	replaced := traces.begin("session", "old", &PlaybackStrategyDiagnostics{Rendition: "720p"})
	replaced.started("cpu")
	current := traces.begin("session", "new", &PlaybackStrategyDiagnostics{Rendition: "1080p"})
	current.started("nvidia-cuda")
	replaced.canceled()
	current.active()
	if got := traces.snapshot("session"); got.Rendition != "1080p" || got.Selected != "nvidia-cuda" || len(got.Attempts) != 1 {
		t.Fatalf("old job changed current diagnostics: %#v", got)
	}
}

func TestStrategyErrorSummaryIsSingleLineAndBounded(t *testing.T) {
	message := "FFmpeg failed: " + strings.Repeat("x", 300) + "\nsecret second line"
	got := strategyErrorSummary(errors.New(message))
	if len(got) > 240 || strings.Contains(got, "secret") || strings.ContainsAny(got, "\r\n") {
		t.Fatalf("unsafe diagnostic error summary: %q", got)
	}
}
