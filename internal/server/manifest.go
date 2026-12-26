package server

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/victor141516/Plarr/internal/config"
	"github.com/victor141516/Plarr/internal/probe"
	"github.com/victor141516/Plarr/internal/transcode"
)

// adaptiveManifest lists every rendition, lowest bitrate first, with the audio
// streams as a separate group that all of them share.
func adaptiveManifest(p playback, renditions []config.Rendition) string {
	query := p.query()
	version, videoCodec, videoRange := 6, "avc1.640029", ""
	if p.color == transcode.ColorHDR {
		version, videoCodec, videoRange = 7, "hvc1.2.4.L153.B0", videoRangeAttribute(p.source.Video)
	}
	var m strings.Builder
	fmt.Fprintf(&m, "#EXTM3U\n#EXT-X-VERSION:%d\n", version)

	selected := p.audioPlan()
	codecs, audioGroup, audioBitrate := []string{videoCodec}, "", 0
	for _, track := range p.source.Audio {
		plan, _ := transcode.PlanAudioStream(p.source, track.Index, p.copyMP3)
		if codec := audioCodec(plan); !slices.Contains(codecs, codec) {
			codecs = append(codecs, codec)
		}
		audioGroup = `,AUDIO="audio"`
		audioBitrate = max(audioBitrate, plan.Bitrate())
		language := track.Tags["language"]
		if language == "" {
			language = "und"
		}
		name := track.Tags["title"]
		if name == "" {
			name = strings.ToUpper(language)
		}
		isDefault := "NO"
		if track.Index == selected.Index {
			isDefault = "YES"
		}
		fmt.Fprintf(&m, "#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"audio\",NAME=\"%s\",LANGUAGE=\"%s\",DEFAULT=%s,AUTOSELECT=YES,URI=\"audio/%d/index.m3u8%s\"\n",
			manifestValue(name), manifestValue(language), isDefault, track.Index, query)
	}
	// Players name each level after this height, so it is the one of the ladder
	// even when a smaller source is not enlarged to it.
	for _, rendition := range renditions {
		fmt.Fprintf(&m, "#EXT-X-STREAM-INF:BANDWIDTH=%d,AVERAGE-BANDWIDTH=%d,RESOLUTION=%dx%d,CODECS=\"%s\",NAME=\"%s\"%s%s\n%s/index.m3u8%s\n",
			rendition.PeakBitrate()+audioBitrate, rendition.VideoBitrate+audioBitrate,
			scaledWidth(p.source.Video, rendition.Height), rendition.Height,
			strings.Join(codecs, ","), rendition.Label, audioGroup, videoRange,
			rendition.Label, query)
	}
	return m.String()
}

// originalManifest offers the source video with its selected audio muxed in.
func originalManifest(p playback) string {
	audio := p.audioPlan()
	codecs := videoCodec(p.source.Video)
	bandwidth, _ := strconv.Atoi(p.source.Format.BitRate)
	if audio.Present() {
		codecs += "," + audioCodec(audio)
		bandwidth += audio.ExtraBitrate()
	}
	resolution := ""
	if video := p.source.Video; video != nil {
		resolution = fmt.Sprintf(",RESOLUTION=%dx%d", video.Width, video.Height)
	}
	bandwidth = max(1, bandwidth)
	return fmt.Sprintf("#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-STREAM-INF:BANDWIDTH=%d,AVERAGE-BANDWIDTH=%d%s,CODECS=\"%s\"%s\nvideo/index.m3u8%s\n",
		bandwidth, bandwidth, resolution, codecs, videoRangeAttribute(p.source.Video), p.query())
}

func scaledWidth(video *probe.Stream, height int) int {
	if video == nil || video.Height <= 0 {
		return height * 16 / 9
	}
	width := height * video.Width / video.Height
	return width - width%2
}

func audioCodec(plan transcode.AudioPlan) string {
	if plan.IsMP3() {
		return "mp4a.40.34"
	}
	return "mp4a.40.2"
}

func videoCodec(video *probe.Stream) string {
	if video == nil {
		return "avc1.4d4028"
	}
	switch strings.ToLower(video.CodecName) {
	case "hevc":
		if strings.Contains(strings.ToLower(video.Profile), "10") || strings.Contains(strings.ToLower(video.PixFmt), "10") {
			return "hvc1.2.4.L153.B0"
		}
		return "hvc1.1.6.L120.B0"
	case "h264":
		return "avc1.640029"
	case "vp9":
		if strings.Contains(video.PixFmt, "10") {
			return "vp09.02.51.10"
		}
		return "vp09.00.51.08"
	case "av1":
		if strings.Contains(video.PixFmt, "10") {
			return "av01.0.13M.10"
		}
		return "av01.0.13M.08"
	default:
		return "avc1.4d4028"
	}
}

func videoRangeAttribute(video *probe.Stream) string {
	switch {
	case !probe.IsHDR(video):
		return ""
	case strings.EqualFold(video.ColorTransfer, "arib-std-b67"):
		return ",VIDEO-RANGE=HLG"
	default:
		return ",VIDEO-RANGE=PQ"
	}
}

func manifestValue(v string) string {
	return strings.NewReplacer("\\", "", "\"", "'", "\r", " ", "\n", " ").Replace(v)
}

var manifestURI = regexp.MustCompile(`URI="([^"]+)"`)

// withQuery adds the query to every URL of a playlist written by FFmpeg.
func withQuery(playlist, query string) string {
	if query == "" {
		return playlist
	}
	lines := strings.Split(playlist, "\n")
	for i, line := range lines {
		switch trimmed := strings.TrimSpace(line); {
		case strings.HasPrefix(trimmed, "#EXT-X-MAP:"):
			lines[i] = manifestURI.ReplaceAllString(line, `URI="$1`+query+`"`)
		case trimmed != "" && !strings.HasPrefix(trimmed, "#"):
			lines[i] = trimmed + query
		}
	}
	return strings.Join(lines, "\n")
}

// offeredRenditions is the ladder for one source, or only the requested rung.
func (s *Server) offeredRenditions(source probe.Result, requested string) []config.Rendition {
	offered := slices.Clone(s.Config.Renditions)
	if source.Video != nil {
		offered = playableRenditions(offered, source.Video.Height)
	}
	sort.SliceStable(offered, func(i, j int) bool { return offered[i].VideoBitrate < offered[j].VideoBitrate })
	return requestedRenditions(offered, requested)
}

func requestedRenditions(all []config.Rendition, requested string) []config.Rendition {
	for _, rendition := range all {
		if strings.EqualFold(rendition.Label, requested) {
			return []config.Rendition{rendition}
		}
	}
	return all
}

const maxRenditionOvershoot = 0.30

// playableRenditions keeps every downscaled level and also the immediately
// higher rung when the source fills at least 70% of it. Measuring the missing
// portion against the target makes an 808px source eligible for 1080p
// (272/1080 = 25.2%) without also exposing 2160p.
func playableRenditions(all []config.Rendition, sourceHeight int) []config.Rendition {
	items := append([]config.Rendition(nil), all...)
	sort.SliceStable(items, func(i, j int) bool { return items[i].Height < items[j].Height })
	result := make([]config.Rendition, 0, len(items))
	for _, item := range items {
		if item.Height <= sourceHeight {
			result = append(result, item)
			continue
		}
		if sourceHeight > 0 && float64(item.Height-sourceHeight)/float64(item.Height) < maxRenditionOvershoot {
			result = append(result, item)
		}
		break
	}
	return result
}
