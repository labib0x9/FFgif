package ffmpeg

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"

	"github.com/labib0x9/ffgif/internal/media"
)

type ProbeExtractor struct {
	cmd *exec.Cmd
}

func NewProbeExtractor(
	ctx context.Context,
	inputPath string,
) *ProbeExtractor {
	return &ProbeExtractor{
		cmd: newProbeExec(ctx, inputPath),
	}
}

func (f *ProbeExtractor) Run() (*FFprobeOutput, error) {
	if f.cmd == nil {
		return nil, NilPointerErr
	}

	out, err := f.cmd.Output()
	if err != nil {
		// ffprobe exits non-zero for files it cannot parse.
		return nil, fmt.Errorf("%w: ffprobe: %w%s", media.ErrInvalidMedia, err, stderrOf(f.cmd))
	}

	var res FFprobeOutput
	if err := json.Unmarshal(out, &res); err != nil {
		return nil, fmt.Errorf("%w: ffprobe output: %w", media.ErrInvalidMedia, err)
	}

	return &res, nil
}

func newProbeExec(ctx context.Context, input string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "ffprobe",
		"-v", "quiet",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		"-select_streams", "v:0",
		input,
	)
	cmd.Stderr = newTail()
	return cmd
}
