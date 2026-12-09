package media

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func ffmpegOrSkip(t *testing.T) string {
	t.Helper()
	p := FindFFmpeg("ffmpeg")
	if p == "" {
		t.Skip("ffmpeg unavailable")
	}
	return p
}

// makeVideo writes a one second test clip encoded with the given ffmpeg codec arguments.
func makeVideo(t *testing.T, ffmpeg, name string, width, height int, args ...string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), name)
	full := append([]string{"-hide_banner", "-loglevel", "error", "-nostdin",
		"-f", "lavfi", "-i", fmt.Sprintf("testsrc=duration=1:size=%dx%d:rate=10", width, height),
		"-f", "lavfi", "-i", "sine=duration=1",
	}, args...)
	full = append(full, "-y", out)
	if output, err := exec.Command(ffmpeg, full...).CombinedOutput(); err != nil {
		t.Skipf("unable to encode sample (%v): %s", err, output)
	}
	return out
}

func TestNeedsTranscode(t *testing.T) {
	ffmpeg := ffmpegOrSkip(t)
	h264 := []string{"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac"}
	tests := []struct {
		name     string
		file     string
		mimeType string
		size     [2]int
		args     []string
		policy   TranscodePolicy
		want     TranscodeAction
	}{
		{"h264 aac mp4", "a.mp4", "video/mp4", [2]int{640, 360}, h264, TranscodeRequired, TranscodeNone},
		{"h264 aac mov", "a.mov", "video/quicktime", [2]int{640, 360}, h264, TranscodeRequired, TranscodeRemux},
		{"large h264 mov optimal", "a.mov", "video/quicktime", [2]int{1920, 1080}, h264, TranscodeOptimal, TranscodeFull},
		{"h264 no audio", "a.mp4", "video/mp4", [2]int{640, 360}, []string{"-map", "0:v", "-c:v", "libx264", "-pix_fmt", "yuv420p"}, TranscodeRequired, TranscodeNone},
		{"h264 10-bit", "a.mp4", "video/mp4", [2]int{640, 360}, []string{"-c:v", "libx264", "-pix_fmt", "yuv420p10le", "-c:a", "aac"}, TranscodeRequired, TranscodeFull},
		{"pcm audio", "a.mov", "video/quicktime", [2]int{640, 360}, []string{"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "pcm_s16le"}, TranscodeRequired, TranscodeFull},
		{"mpeg4 video", "a.mp4", "video/mp4", [2]int{640, 360}, []string{"-c:v", "mpeg4", "-c:a", "aac"}, TranscodeRequired, TranscodeFull},
		{"mkv container", "a.mkv", "video/x-matroska", [2]int{640, 360}, h264, TranscodeRequired, TranscodeFull},
		{"optimal small", "a.mp4", "video/mp4", [2]int{640, 360}, h264, TranscodeOptimal, TranscodeNone},
		{"optimal large", "a.mp4", "video/mp4", [2]int{1920, 1080}, h264, TranscodeOptimal, TranscodeFull},
		{"all", "a.mp4", "video/mp4", [2]int{640, 360}, h264, TranscodeAll, TranscodeFull},
		{"disabled", "a.mkv", "video/x-matroska", [2]int{640, 360}, h264, TranscodeDisabled, TranscodeNone},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := makeVideo(t, ffmpeg, tt.file, tt.size[0], tt.size[1], tt.args...)
			got, err := NeedsTranscode(path, tt.mimeType, TranscodeConfig{Policy: tt.policy, Resolution: 720})
			if err != nil {
				t.Fatalf("NeedsTranscode: %v", err)
			}
			if got != tt.want {
				t.Errorf("NeedsTranscode = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestTranscode(t *testing.T) {
	ffmpeg := ffmpegOrSkip(t)
	tests := []struct {
		name          string
		width, height int
		resolution    int
		wantW, wantH  int
	}{
		{"landscape downscale", 1920, 1080, 720, 1280, 720},
		{"portrait downscale", 1080, 1920, 720, 720, 1280},
		{"small kept", 640, 360, 720, 640, 360},
		{"odd dimensions", 641, 361, 0, 640, 360},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := makeVideo(t, ffmpeg, "src.mkv", tt.width, tt.height, "-c:v", "mpeg4", "-c:a", "pcm_s16le")
			dst := filepath.Join(t.TempDir(), "out.tmp")
			g := &Generator{FFmpegPath: ffmpeg}
			cfg := TranscodeConfig{Policy: TranscodeRequired, Resolution: tt.resolution, CRF: 23, Preset: "ultrafast"}
			if err := g.Transcode(context.Background(), src, dst, cfg); err != nil {
				t.Fatalf("Transcode: %v", err)
			}
			f, err := os.Open(dst)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			s, err := probeMP4(f)
			if err != nil {
				t.Fatalf("probeMP4: %v", err)
			}
			if !s.playable() {
				t.Errorf("output not playable: %+v", s)
			}
			if len(s.audioCodecs) != 1 {
				t.Errorf("audio tracks = %v, want one", s.audioCodecs)
			}
			if s.width != tt.wantW || s.height != tt.wantH {
				t.Errorf("size = %dx%d, want %dx%d", s.width, s.height, tt.wantW, tt.wantH)
			}
		})
	}
}

func TestRemux(t *testing.T) {
	ffmpeg := ffmpegOrSkip(t)
	src := makeVideo(t, ffmpeg, "src.mov", 640, 360, "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac")
	dst := filepath.Join(t.TempDir(), "out.tmp")
	g := &Generator{FFmpegPath: ffmpeg}
	if err := g.Remux(context.Background(), src, dst); err != nil {
		t.Fatalf("Remux: %v", err)
	}
	got, err := NeedsTranscode(dst, "video/mp4", TranscodeConfig{Policy: TranscodeRequired})
	if err != nil || got != TranscodeNone {
		t.Fatalf("remuxed output needs %v: %v", got, err)
	}
}
