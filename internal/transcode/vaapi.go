package transcode

import "fmt"

const renderNode = "/dev/dri/renderD128"

// vaapiStrategies covers AMD and Intel. Decoding and scaling stay on the device
// when it supports the source; the last strategy only uploads for encoding.
func (h *hardware) vaapiStrategies(job videoJob) []videoStrategy {
	encoder, profile, format := "h264_vaapi", "high", "nv12"
	if job.color == ColorHDR {
		encoder, profile, format = "hevc_vaapi", "main10", "p010le"
	}
	if !h.renderNode || !h.encoders[encoder] || (!h.enabled("amd") && !h.enabled("intel")) {
		return nil
	}
	encode := []string{"-c:v", encoder, "-profile:v", profile}
	if job.color == ColorHDR {
		encode = append(encode, "-tag:v", "hvc1")
	}
	with := func(filter string) []string { return append([]string{"-vf", filter}, encode...) }
	upload := []string{"-vaapi_device", renderNode}
	decode := append(append([]string{}, upload...), "-hwaccel", "vaapi", "-hwaccel_output_format", "vaapi", "-threads", "1")

	var list []videoStrategy
	switch {
	case !h.filters["scale_vaapi"]:
	case job.toneMapped():
		// Tone mapping runs on the CPU between hardware decoding and encoding.
		// Vulkan would avoid the copy, but its userptr imports can panic affected
		// amdgpu kernels, and DMA-BUF interop produced black frames on Rembrandt.
		filter := fmt.Sprintf("scale_vaapi=w=-2:h=%d:format=p010le,hwdownload,format=p010le,%s,format=nv12,hwupload", job.height, softwareFilter(job))
		list = append(list, videoStrategy{"vaapi-decode-tonemap", decode, with(filter)})
	default:
		filter := fmt.Sprintf("scale_vaapi=w=-2:h=%d:format=%s", job.height, format)
		if job.color == ColorSDR {
			// Output color flags alone would make FFmpeg insert a software scaler,
			// which cannot take frames that live on the device.
			filter += ",setparams=color_primaries=bt709:color_trc=bt709:colorspace=bt709"
		}
		list = append(list, videoStrategy{"vaapi-decode", decode, with(filter)})
	}
	return append(list, videoStrategy{"vaapi", upload, with(softwareFilter(job) + ",format=" + format + ",hwupload")})
}
