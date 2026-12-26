package transcode

import (
	"bytes"
	"strings"
	"testing"
)

func TestRemuxKeepsTheVideoAndMutesEncodedPreroll(t *testing.T) {
	encoded := strings.Join(remuxArgs(Original{Position: at(4534.228), Video: VideoSource{codec: "h264"}, Audio: audioOf("ac3", 6, false)}), " ")
	for _, required := range []string{"-ss 4534.228 -noaccurate_seek -i movie.mkv", "-c:v copy", "-c:a aac", ",volume=enable='lt(t,4534.228)':volume=0", "pipe:1"} {
		if !strings.Contains(encoded, required) {
			t.Fatalf("remux lacks %q: %s", required, encoded)
		}
	}
}

func TestStartupWriterDoesNotCommitPartialEncoderAttempt(t *testing.T) {
	var dst bytes.Buffer
	w := &startupWriter{dst: &dst, limit: 8}
	if _, err := w.Write([]byte("broken")); err != nil {
		t.Fatal(err)
	}
	if w.committed || dst.Len() != 0 {
		t.Fatal("startup bytes were committed before the encoder proved viable")
	}
}

func TestStartupWriterFlushesAndThenStreams(t *testing.T) {
	var dst bytes.Buffer
	w := &startupWriter{dst: &dst, limit: 8}
	if _, err := w.Write([]byte("fragment")); err != nil {
		t.Fatal(err)
	}
	if !w.committed || dst.String() != "fragment" {
		t.Fatalf("startup buffer was not flushed: committed=%v output=%q", w.committed, dst.String())
	}
	if _, err := w.Write([]byte("-next")); err != nil {
		t.Fatal(err)
	}
	if dst.String() != "fragment-next" {
		t.Fatalf("subsequent bytes were not streamed: %q", dst.String())
	}
}
