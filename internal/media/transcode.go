package media

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"

	"github.com/abema/go-mp4"
)

type TranscodePolicy string

const (
	TranscodeDisabled TranscodePolicy = "disabled"
	// TranscodeRequired transcodes videos that browsers cannot play.
	TranscodeRequired TranscodePolicy = "required"
	// TranscodeOptimal also transcodes videos larger than the target resolution.
	TranscodeOptimal TranscodePolicy = "optimal"
	TranscodeAll     TranscodePolicy = "all"
)

func ParseTranscodePolicy(s string) (TranscodePolicy, error) {
	switch p := TranscodePolicy(s); p {
	case TranscodeDisabled, TranscodeRequired, TranscodeOptimal, TranscodeAll:
		return p, nil
	}
	return "", fmt.Errorf("unknown transcode policy %q", s)
}

type TranscodeConfig struct {
	Policy TranscodePolicy
	// Resolution is the maximum length of the shorter side; 0 keeps the original size.
	Resolution int
	CRF        int
	Preset     string
}

// transcodeVersion changes whenever the transcode decision or output changes, to reprocess existing videos.
const transcodeVersion = 1

// Key identifies the settings a video was processed with, so changing them reprocesses it.
func (c TranscodeConfig) Key() string {
	return fmt.Sprintf("v%d/%s/%d/%d/%s", transcodeVersion, c.Policy, c.Resolution, c.CRF, c.Preset)
}

// TranscodeAction is what a video needs before browsers can play it.
type TranscodeAction int

const (
	TranscodeNone TranscodeAction = iota
	// TranscodeRemux copies the streams into an MP4 container, for QuickTime files Firefox won't play.
	TranscodeRemux
	TranscodeFull
)

// mp4Containers are the ISO BMFF based containers whose streams can be probed.
var mp4Containers = map[string]bool{
	"video/mp4":       true,
	"video/x-m4v":     true,
	"video/quicktime": true,
}

type videoStreams struct {
	videoCodec string
	// avcProfile is the H.264 profile_idc, 0 if not H.264.
	avcProfile    uint8
	audioCodecs   []string
	width, height int
}

// NeedsTranscode returns TranscodeFull along with any error inspecting the file.
func NeedsTranscode(path, mimeType string, cfg TranscodeConfig) (TranscodeAction, error) {
	switch cfg.Policy {
	case TranscodeDisabled:
		return TranscodeNone, nil
	case TranscodeAll:
		return TranscodeFull, nil
	}
	if !mp4Containers[mimeType] {
		return TranscodeFull, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return TranscodeFull, err
	}
	defer f.Close()
	s, err := probeMP4(f)
	if err != nil {
		return TranscodeFull, err
	}
	if !s.playable() {
		return TranscodeFull, nil
	}
	if cfg.Policy == TranscodeOptimal && cfg.Resolution > 0 && min(s.width, s.height) > cfg.Resolution {
		return TranscodeFull, nil
	}
	if mimeType == "video/quicktime" {
		return TranscodeRemux, nil
	}
	return TranscodeNone, nil
}

func (s videoStreams) playable() bool {
	// Profiles above High (100) are 10-bit or 4:2:2/4:4:4, which browsers don't decode.
	if (s.videoCodec != "avc1" && s.videoCodec != "avc3") || s.avcProfile == 0 || s.avcProfile > 100 {
		return false
	}
	for _, a := range s.audioCodecs {
		if a != "mp4a" {
			return false
		}
	}
	return true
}

type mp4Track struct {
	handler string
	entry   string
	profile uint8
	width   int
	height  int
}

// probeMP4 reports the first video track and every audio track.
func probeMP4(r io.ReadSeeker) (videoStreams, error) {
	var tracks []*mp4Track
	_, err := mp4.ReadBoxStructure(r, func(h *mp4.ReadHandle) (any, error) {
		t := h.BoxInfo.Type
		switch t {
		case mp4.BoxTypeMoov(), mp4.BoxTypeMdia(), mp4.BoxTypeMinf(), mp4.BoxTypeStbl():
			return h.Expand()
		case mp4.BoxTypeTrak():
			tracks = append(tracks, &mp4Track{})
			return h.Expand()
		}
		if len(tracks) == 0 {
			return nil, nil
		}
		cur := tracks[len(tracks)-1]
		parent := mp4.BoxType{}
		if len(h.Path) >= 2 {
			parent = h.Path[len(h.Path)-2]
		}
		switch {
		case t == mp4.BoxTypeTkhd():
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, err
			}
			if tkhd, ok := box.(*mp4.Tkhd); ok {
				cur.width, cur.height = int(tkhd.GetWidthInt()), int(tkhd.GetHeightInt())
			}
		case t == mp4.BoxTypeHdlr() && parent == mp4.BoxTypeMdia():
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, err
			}
			if hdlr, ok := box.(*mp4.Hdlr); ok {
				cur.handler = string(hdlr.HandlerType[:])
			}
		case t == mp4.BoxTypeStsd():
			return h.Expand()
		case parent == mp4.BoxTypeStsd():
			if cur.entry == "" {
				cur.entry = t.String()
			}
			if t == mp4.BoxTypeAvc1() || t == mp4.StrToBoxType("avc3") {
				return h.Expand()
			}
		case t == mp4.BoxTypeAvcC():
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, err
			}
			if avcC, ok := box.(*mp4.AVCDecoderConfiguration); ok {
				cur.profile = avcC.Profile
			}
		}
		return nil, nil
	})
	if err != nil {
		return videoStreams{}, fmt.Errorf("reading mp4 structure: %w", err)
	}

	var s videoStreams
	for _, t := range tracks {
		switch t.handler {
		case "vide":
			if s.videoCodec == "" {
				s.videoCodec, s.avcProfile, s.width, s.height = t.entry, t.profile, t.width, t.height
			}
		case "soun":
			s.audioCodecs = append(s.audioCodecs, t.entry)
		}
	}
	if s.videoCodec == "" {
		return s, fmt.Errorf("no video track")
	}
	return s, nil
}

// Transcode writes an H.264/AAC MP4 of src to dst.
func (g *Generator) Transcode(ctx context.Context, src, dst string, cfg TranscodeConfig) error {
	if g.FFmpegPath == "" {
		return fmt.Errorf("ffmpeg is not available")
	}
	cmd := exec.CommandContext(ctx, g.FFmpegPath, transcodeArgs(src, dst, cfg)...)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("ffmpeg: %w: %s", err, bytes.TrimSpace(output))
	}
	return nil
}

// Remux copies the first video and audio streams of src into an MP4 at dst.
func (g *Generator) Remux(ctx context.Context, src, dst string) error {
	if g.FFmpegPath == "" {
		return fmt.Errorf("ffmpeg is not available")
	}
	cmd := exec.CommandContext(ctx, g.FFmpegPath,
		"-hide_banner", "-loglevel", "error", "-nostdin",
		"-i", src,
		"-map", "0:v:0", "-map", "0:a:0?",
		"-c", "copy",
		"-movflags", "+faststart",
		"-f", "mp4", "-y", dst,
	)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("ffmpeg: %w: %s", err, bytes.TrimSpace(output))
	}
	return nil
}

func transcodeArgs(src, dst string, cfg TranscodeConfig) []string {
	// libx264 with yuv420p needs even dimensions. The filter sees the frame after ffmpeg's autorotation.
	scale := "scale=trunc(iw/2)*2:trunc(ih/2)*2"
	if r := strconv.Itoa(cfg.Resolution); cfg.Resolution > 0 {
		scale = "scale=w='if(gte(iw,ih),-2,trunc(min(iw," + r + ")/2)*2)':h='if(gte(iw,ih),trunc(min(ih," + r + ")/2)*2,-2)'"
	}
	return []string{
		"-hide_banner", "-loglevel", "error", "-nostdin",
		"-i", src,
		"-map", "0:v:0", "-map", "0:a:0?",
		"-vf", scale + ",setsar=1,format=yuv420p",
		"-c:v", "libx264", "-preset", cfg.Preset, "-crf", strconv.Itoa(cfg.CRF),
		"-c:a", "aac", "-b:a", "128k",
		"-movflags", "+faststart",
		"-f", "mp4", "-y", dst,
	}
}

// StripMetadata copies the first video and audio streams of src into an MP4 at dst without metadata or chapters.
func (g *Generator) StripMetadata(ctx context.Context, src, dst string) error {
	if g.FFmpegPath == "" {
		return fmt.Errorf("ffmpeg is not available")
	}
	cmd := exec.CommandContext(ctx, g.FFmpegPath,
		"-hide_banner", "-loglevel", "error", "-nostdin",
		"-i", src,
		"-map", "0:v:0", "-map", "0:a:0?",
		"-map_metadata", "-1", "-map_chapters", "-1",
		"-c", "copy",
		"-fflags", "+bitexact", "-flags:v", "+bitexact", "-flags:a", "+bitexact",
		"-movflags", "+faststart",
		"-f", "mp4", "-y", dst,
	)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("ffmpeg: %w: %s", err, bytes.TrimSpace(output))
	}
	return nil
}
