package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

var (
	NilPointerErr = errors.New("exec cmd nil pointer")
)

type PaletteFilter struct {
	Start     float32
	Duration  float32
	InputPath string
	Filter    string
	Path      string
}

type GifFilter struct {
	Start       float32
	Duration    float32
	InputPath   string
	PalettePath string
	Loop        string
	Filter      string
	Path        string
}

type GifConverter struct {
	pCmd *exec.Cmd
	gCmd *exec.Cmd
}

func NewGifConverter(
	ctx context.Context,
	inputPath string, outputPath string, palettePath string,
	Width int, FPS int,
	Start float32, End float32,
	Loop string,
) *GifConverter {

	// paletteFilter := fmt.Sprintf("fps=%d,scale=%d:-1:flags=lanczos,palettegen", FPS, Width)
	paletteFilter := fmt.Sprintf("fps=%d,scale=%d:-1:flags=lanczos,format=rgb24,palettegen=stats_mode=full", FPS, Width)
	Pfilter := PaletteFilter{
		Start:     Start,
		Duration:  End - Start,
		InputPath: inputPath,
		Filter:    paletteFilter,
		Path:      palettePath,
	}

	gifFilter := fmt.Sprintf("fps=%d,scale=%d:-1:flags=lanczos[x];[x][1:v]paletteuse=dither=sierra2_4a", FPS, Width)
	gFilter := GifFilter{
		Start:       Start,
		Duration:    End - Start,
		InputPath:   inputPath,
		PalettePath: palettePath,
		Loop:        Loop,
		Filter:      gifFilter,
		Path:        outputPath,
	}

	return &GifConverter{
		pCmd: newPaletteExec(ctx, &Pfilter),
		gCmd: newGifExec(ctx, &gFilter),
	}
}

func (f *GifConverter) Run() error {
	if f.pCmd == nil || f.gCmd == nil {
		return NilPointerErr
	}
	if err := f.pCmd.Run(); err != nil {
		return fmt.Errorf("palette generation failed: %w%s", err, stderrOf(f.pCmd))
	}
	if err := f.gCmd.Run(); err != nil {
		return fmt.Errorf("gif conversion failed: %w%s", err, stderrOf(f.gCmd))
	}
	return nil
}

func newPaletteExec(ctx context.Context, f *PaletteFilter) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin",
		"-ss", fmt.Sprintf("%.2f", f.Start),
		"-t", fmt.Sprintf("%.2f", f.Duration),
		"-i", f.InputPath,
		"-vf", f.Filter,
		"-update", "1",
		"-frames:v", "1",
		"-y",
		f.Path,
	)
	cmd.Stderr = newTail()
	return cmd
}

func newGifExec(ctx context.Context, f *GifFilter) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin",
		"-ss", fmt.Sprintf("%.2f", f.Start),
		"-t", fmt.Sprintf("%.2f", f.Duration),
		"-i", f.InputPath,
		"-i", f.PalettePath,
		"-filter_complex", f.Filter,
		"-loop", f.Loop,
		"-y",
		f.Path,
	)
	cmd.Stderr = newTail()
	return cmd
}

type Mp4Converter struct {
	cmd *exec.Cmd
}

func NewMp4Converter(
	ctx context.Context,
	input string,
	output string,
	codecName string,
) *Mp4Converter {
	return &Mp4Converter{
		cmd: newMp4ConverterExec(ctx, input, output, codecName),
	}
}

func (f *Mp4Converter) Run() error {
	if f.cmd == nil {
		return NilPointerErr
	}

	if err := f.cmd.Run(); err != nil {
		return fmt.Errorf("ffmpeg mp4 converter run failed: %w%s", err, stderrOf(f.cmd))
	}
	return nil
}

func newMp4ConverterExec(ctx context.Context, inputPath, outputPath string, CodecName string) *exec.Cmd {
	var cmd *exec.Cmd
	if CodecName == "h264" {
		cmd = exec.CommandContext(
			ctx, "ffmpeg", "-nostdin",
			"-i", inputPath,
			"-c:v", "copy",
			"-an",
			"-movflags", "+faststart",
			"-y",
			outputPath,
		)
	} else {
		cmd = exec.CommandContext(
			ctx, "ffmpeg", "-nostdin",
			"-i", inputPath,
			"-c:v", "libx264",
			"-preset", "medium",
			"-crf", "23",
			"-an",
			"-movflags", "+faststart",
			"-y",
			outputPath,
		)
	}
	cmd.Stderr = newTail()
	return cmd
}

type ThumbGenerator struct {
	cmd *exec.Cmd
}

// startAt = in seconds from video
func NewThumbGenerator(
	ctx context.Context,
	input string,
	output string,
	startAt float32,
) *ThumbGenerator {
	return &ThumbGenerator{
		cmd: newThumbGeneratorExec(ctx, startAt, input, output),
	}
}

func (f *ThumbGenerator) Run() error {
	if f.cmd == nil {
		return NilPointerErr
	}

	if err := f.cmd.Run(); err != nil {
		return fmt.Errorf("ffmpeg thumbnail run failed: %w%s", err, stderrOf(f.cmd))
	}
	return nil
}

func newThumbGeneratorExec(ctx context.Context, startAt float32, inputPath, outputPath string) *exec.Cmd {
	cmd := exec.CommandContext(
		ctx, "ffmpeg", "-nostdin",
		"-ss", fmt.Sprintf("%.2f", startAt),
		"-i", inputPath,
		"-vframes", "1",
		"-q:v", "2",
		"-update", "1",
		"-vf", "format=yuvj420p",
		"-y",
		outputPath,
	)

	cmd.Stderr = newTail()
	return cmd
}

// tail keeps the last bytes a command wrote to stderr, so a failure can be
// reported with ffmpeg's own message, attached to the job that failed,
// instead of being interleaved on the process's stderr.
type tail struct {
	buf []byte
	max int
}

func newTail() *tail { return &tail{max: 2048} }

func (t *tail) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.max; over > 0 {
		t.buf = t.buf[over:]
	}
	return len(p), nil
}

func stderrOf(cmd *exec.Cmd) string {
	if t, ok := cmd.Stderr.(*tail); ok && len(t.buf) > 0 {
		return ": " + strings.TrimSpace(string(t.buf))
	}
	return ""
}
