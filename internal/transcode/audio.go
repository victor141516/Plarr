package transcode

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/victor141516/Plarr/internal/probe"
)

// AudioPlan says which audio stream is delivered and how. It is the only place
// that decides between copying and encoding.
type AudioPlan struct {
	Index    int // -1 when there is no audio
	Copy     bool
	codec    string
	channels int
	bitrate  int
}

var noAudio = AudioPlan{Index: -1}

// PlanAudio chooses the requested stream, or the first one when the request
// does not name any. Browsers play AAC everywhere; MP3 is copied only for
// clients that announced support for it.
func PlanAudio(p probe.Result, requested string, copyMP3 bool) AudioPlan {
	if len(p.Audio) == 0 {
		return noAudio
	}
	if index, err := strconv.Atoi(requested); err == nil {
		if plan, ok := PlanAudioStream(p, index, copyMP3); ok {
			return plan
		}
	}
	return planTrack(p.Audio[0], copyMP3)
}

// PlanAudioStream plans exactly the given stream, if it is an audio stream.
func PlanAudioStream(p probe.Result, index int, copyMP3 bool) (AudioPlan, bool) {
	for _, track := range p.Audio {
		if track.Index == index {
			return planTrack(track, copyMP3), true
		}
	}
	return noAudio, false
}

func planTrack(track probe.Stream, copyMP3 bool) AudioPlan {
	codec := strings.ToLower(track.CodecName)
	bitrate, _ := strconv.Atoi(track.BitRate)
	return AudioPlan{
		Index:    track.Index,
		Copy:     codec == "aac" || (codec == "mp3" && copyMP3),
		codec:    codec,
		channels: track.Channels,
		bitrate:  bitrate,
	}
}

func (a AudioPlan) Present() bool { return a.Index >= 0 }

// IsMP3 reports whether MP3 reaches the browser untouched.
func (a AudioPlan) IsMP3() bool { return a.Copy && a.codec == "mp3" }

// Bitrate is the delivered bitrate. It does not depend on the video rendition.
func (a AudioPlan) Bitrate() int {
	switch {
	case a.Copy && a.bitrate > 0:
		return a.bitrate
	case a.channels == 1:
		return 96_000
	case a.channels <= 2:
		return 192_000
	default:
		return 320_000
	}
}

// ExtraBitrate is how much bandwidth encoding adds over the source stream.
func (a AudioPlan) ExtraBitrate() int { return max(0, a.Bitrate()-a.bitrate) }

func (a AudioPlan) mode() string {
	switch {
	case !a.Present():
		return "none"
	case a.Copy:
		return "copy"
	default:
		return "encode"
	}
}

// mapArgs selects the stream, or disables audio when there is none.
func (a AudioPlan) mapArgs() []string {
	if !a.Present() {
		return []string{"-an"}
	}
	return []string{"-map", "0:" + strconv.Itoa(a.Index)}
}

// Browsers only accept AAC in the channel configurations its header can name.
// For any other layout FFmpeg writes a custom one: 5.1(side) and 7.1 then play
// silently and 6.1 fails to load. These layouts are kept as they are; the rest
// are converted to the closest one.
const browserAudioLayouts = "mono|stereo|3.0|4.0|5.0|5.1"

// codecArgs copies or encodes the stream. Encoded audio is silent before
// muteBefore, where a copied video still shows its keyframe pre-roll.
func (a AudioPlan) codecArgs(muteBefore float64) []string {
	if !a.Present() {
		return nil
	}
	if a.Copy {
		return []string{"-c:a", "copy"}
	}
	filters := "aformat=channel_layouts=" + browserAudioLayouts
	if muteBefore > 0 {
		filters += fmt.Sprintf(",volume=enable='lt(t,%.3f)':volume=0", muteBefore)
	}
	return []string{"-c:a", "aac", "-b:a", strconv.Itoa(a.Bitrate()), "-af", filters}
}
