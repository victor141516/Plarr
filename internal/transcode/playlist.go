package transcode

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	transportSuffix = ".ts"
	fragmentSuffix  = ".m4s"
	aacSuffix       = ".aac"
	initSegmentName = "init.mp4"
)

// windowFiles locates one HLS window in the cache.
type windowFiles struct {
	key      string
	dir      string
	playlist string
	suffix   string
}

func newWindowFiles(root, key, suffix string) windowFiles {
	dir := filepath.Join(root, key)
	return windowFiles{key: key, dir: dir, playlist: filepath.Join(dir, "index.m3u8"), suffix: suffix}
}

type windowState int

const (
	windowEmpty    windowState = iota
	windowPlayable             // at least one segment is published
	windowComplete             // the window reaches the end of the media
)

func (f windowFiles) state() windowState {
	contents, err := os.ReadFile(f.playlist)
	if err != nil {
		return windowEmpty
	}
	playlist := string(contents)
	switch {
	case strings.Contains(playlist, "#EXT-X-ENDLIST"):
		return windowComplete // possibly without segments, past the last packet
	case !strings.Contains(playlist, f.suffix):
		return windowEmpty
	default:
		return windowPlayable
	}
}

// reset leaves an empty directory for a new writer.
func (f windowFiles) reset() error {
	if err := os.RemoveAll(f.dir); err != nil {
		return err
	}
	return os.MkdirAll(f.dir, 0o750)
}

const segmentPrefix = "segment-"

var segmentNumber = regexp.MustCompile(`^\d{5,}$`)

func (f windowFiles) segmentPattern() string {
	return filepath.Join(f.dir, segmentPrefix+"%05d"+f.suffix)
}

// canContain rejects names that the writer of this window never produces. They
// could point outside of the window, or be waited for until the media ends.
func (f windowFiles) canContain(name string) bool {
	if f.suffix == fragmentSuffix && name == initSegmentName {
		return true
	}
	number, named := strings.CutPrefix(name, segmentPrefix)
	number, typed := strings.CutSuffix(number, f.suffix)
	return named && typed && segmentNumber.MatchString(number)
}
