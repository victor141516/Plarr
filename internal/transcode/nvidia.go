package transcode

import "fmt"

// cudaDecode keeps decoded frames on the GPU. More decoder threads make the
// CUDA path unstable.
var cudaDecode = []string{"-hwaccel", "cuda", "-hwaccel_output_format", "cuda", "-threads", "1"}

// nvidiaStrategies prefers paths that never leave the GPU. The last one decodes
// and filters in software, which still handles whatever the decoder rejects.
func (h *hardware) nvidiaStrategies(job videoJob) []videoStrategy {
	encoder, gpuFormat := "h264_nvenc", "nv12"
	if job.color == ColorHDR {
		encoder, gpuFormat = "hevc_nvenc", "p010le"
	}
	if !h.enabled("nvidia") || !h.encoders[encoder] {
		return nil
	}
	var list []videoStrategy
	if job.toneMapped() {
		if h.filters["tonemap_cuda"] && h.filters["scale_cuda"] {
			filter := fmt.Sprintf("scale_cuda=-2:%d:format=p010le,tonemap_cuda=tonemap=hable:desat=0:format=nv12:range=tv:primaries=bt709:transfer=bt709:matrix=bt709:tradeoff=1:tonemap_mode=auto", job.height)
			list = append(list, videoStrategy{"nvidia-cuda-tonemap", cudaDecode, nvencArgs(job, filter)})
		}
		if h.filters["tonemap_opencl"] {
			// Native Linux drivers may expose OpenCL. WSL has CUDA but usually no
			// OpenCL platform, where this fails once and software takes over.
			filter := fmt.Sprintf("scale=-2:%d:flags=fast_bilinear,format=p010le,hwupload,tonemap_opencl=tonemap=hable:desat=0:format=nv12:range=tv:primaries=bt709:transfer=bt709:matrix=bt709,hwdownload,format=nv12", job.height)
			list = append(list, videoStrategy{"nvidia-opencl", []string{"-init_hw_device", "opencl=ocl", "-filter_hw_device", "ocl"}, nvencArgs(job, filter)})
		}
	} else if h.filters["scale_cuda"] {
		filter := fmt.Sprintf("scale_cuda=-2:%d:format=%s", job.height, gpuFormat)
		list = append(list, videoStrategy{"nvidia-cuda", cudaDecode, nvencArgs(job, filter)})
	}
	software := nvencArgs(job, softwareFilter(job))
	if job.color == ColorHDR {
		software = append(software, "-pix_fmt", gpuFormat)
	}
	return append(list, videoStrategy{name: "nvidia", args: software})
}

// nvencArgs leaves out NVENC's zerolatency mode: current drivers can reject
// tone-mapped frames with it and corrupt the CUDA context.
func nvencArgs(job videoJob, filter string) []string {
	args := []string{"-vf", filter}
	if job.color == ColorHDR {
		args = append(args, "-c:v", "hevc_nvenc", "-preset", "p4", "-profile:v", "main10", "-tag:v", "hvc1")
	} else {
		args = append(args, "-c:v", "h264_nvenc", "-preset", "p4", "-profile:v", "high")
	}
	return append(args, "-forced-idr", "1", "-no-scenecut", "1", "-strict_gop", "1")
}
