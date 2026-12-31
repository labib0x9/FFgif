package ffmpeg

import "strconv"

type Format struct {
	Filename   string `json:"filename"`
	FormatName string `json:"format_name"`
	Duration   string `json:"duration"`
	Size       string `json:"size"`
	ProbeScore int    `json:"probe_score"`
}

type Stream struct {
	CodecName       string `json:"codec_name"`
	CodecType       string `json:"codec_type"`
	Width           int    `json:"width"`
	Height          int    `json:"height"`
	MimeCodecString string `json:"mime_codec_string"`
}

// FFprobeOutput is the part of `ffprobe -print_format json` output we read.
// Only the first stream, stream[0], is used.
type FFprobeOutput struct {
	Format Format   `json:"format"`
	Stream []Stream `json:"streams"`
}

// IsValid reports whether ffprobe recognised the file with confidence, it
// has a size, and its first selected stream is video.
func (f *FFprobeOutput) IsValid() bool {
	if f.Format.ProbeScore < 50 {
		return false
	}
	size, err := strconv.ParseInt(f.Format.Size, 10, 64)
	if err != nil || size <= 0 {
		return false
	}
	return len(f.Stream) > 0 && f.Stream[0].CodecType == "video"
}
