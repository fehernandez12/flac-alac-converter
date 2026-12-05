package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// AudioInfo describes a probed input file.
type AudioInfo struct {
	Codec      string
	SampleRate int
	Channels   int
	BitDepth   int
	Duration   float64

	HasArt    bool
	ArtStream int
	ArtCodec  string
	ArtWidth  int
	ArtHeight int

	Tags Metadata
}

// Converter wraps the ffmpeg/ffprobe executables.
type Converter struct {
	FFmpeg  string
	FFprobe string

	// IPod limits output to what the iPod Classic 5th gen can play:
	// ALAC up to 16-bit/48 kHz stereo, and a baseline JPEG cover of at most
	// IPodArtSize pixels per side.
	IPod        bool
	IPodArtSize int

	soxrOnce sync.Once
	hasSoxr  bool
}

const (
	iPodMaxRate     = 48000
	iPodMaxBits     = 16
	iPodMaxChannels = 2
	defaultArtSize  = 1000
)

func (c *Converter) artSize() int {
	if c.IPodArtSize > 0 {
		return c.IPodArtSize
	}
	return defaultArtSize
}

// iPodOutputFormat returns the sample rate and bit depth written in iPod mode.
// Rates above 48 kHz are reduced to the 44.1 or 48 kHz family member.
func iPodOutputFormat(info *AudioInfo) (rate, bits int) {
	rate, bits = info.SampleRate, info.BitDepth
	if rate > iPodMaxRate {
		rate = iPodMaxRate
		if info.SampleRate%44100 == 0 {
			rate = 44100
		}
	}
	if bits == 0 || bits > iPodMaxBits {
		bits = iPodMaxBits
	}
	return rate, bits
}

// needsIPodConversion reports whether the audio must be resampled, requantized
// or downmixed (i.e. is not bit-exact) to play on an iPod.
func needsIPodConversion(info *AudioInfo) bool {
	rate, bits := iPodOutputFormat(info)
	return rate != info.SampleRate || bits != info.BitDepth || info.Channels > iPodMaxChannels
}

// iPodAudioFilter builds the aresample filter that converts to 16-bit (with
// TPDF dither when reducing precision) and, if needed, a lower sample rate.
// 16-bit sources at supported rates pass through unchanged.
func (c *Converter) iPodAudioFilter(ctx context.Context, info *AudioInfo) string {
	rate, _ := iPodOutputFormat(info)
	f := "aresample=osf=s16p:dither_method=triangular_hp"
	if rate != info.SampleRate {
		if c.soxrAvailable(ctx) {
			f += ":resampler=soxr:precision=28"
		} else {
			f += ":filter_size=64:phase_shift=10:cutoff=0.97"
		}
		f += ":osr=" + strconv.Itoa(rate)
	}
	return f
}

func framesToSamples(frames, rate int) int64 {
	return (int64(frames)*int64(rate) + cueFramesPerSec/2) / cueFramesPerSec
}

// segmentFilter returns the filters that cut seg out of a stream at rate, and
// the expected number of samples (-1 if the segment runs to end of file).
func segmentFilter(seg CueSegment, rate int) (string, int64) {
	start := framesToSamples(seg.StartFrame, rate)
	f := "asettb=1/sr,atrim=start_pts=" + strconv.FormatInt(start, 10)
	want := int64(-1)
	if seg.EndFrame >= 0 {
		end := framesToSamples(seg.EndFrame, rate)
		f += ":end_pts=" + strconv.FormatInt(end, 10)
		want = end - start
	}
	return f + ",asetpts=PTS-STARTPTS", want
}

// sampleCount returns the number of audio samples in an MP4 file.
func (c *Converter) sampleCount(ctx context.Context, path string) (int64, error) {
	out, err := exec.CommandContext(ctx, c.FFprobe, "-v", "error", "-select_streams", "a:0",
		"-show_entries", "stream=duration_ts", "-of", "csv=p=0", "--", path).Output()
	if err != nil {
		return 0, fmt.Errorf("ffprobe: %w", err)
	}
	return strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
}

// soxrAvailable checks whether this ffmpeg build links libsoxr (some builds
// list the option but fail at runtime).
func (c *Converter) soxrAvailable(ctx context.Context) bool {
	c.soxrOnce.Do(func() {
		cmd := exec.CommandContext(ctx, c.FFmpeg, "-hide_banner", "-nostdin", "-v", "error",
			"-f", "lavfi", "-i", "anullsrc=r=96000", "-t", "0.01",
			"-af", "aresample=resampler=soxr:osr=48000", "-f", "null", "-")
		c.hasSoxr = cmd.Run() == nil
	})
	return c.hasSoxr
}

type probeOutput struct {
	Streams []struct {
		Index            int               `json:"index"`
		CodecName        string            `json:"codec_name"`
		CodecType        string            `json:"codec_type"`
		SampleRate       string            `json:"sample_rate"`
		Channels         int               `json:"channels"`
		SampleFmt        string            `json:"sample_fmt"`
		BitsPerRawSample string            `json:"bits_per_raw_sample"`
		Width            int               `json:"width"`
		Height           int               `json:"height"`
		Tags             map[string]string `json:"tags"`
		Disposition      struct {
			AttachedPic int `json:"attached_pic"`
		} `json:"disposition"`
	} `json:"streams"`
	Format struct {
		Duration string            `json:"duration"`
		Tags     map[string]string `json:"tags"`
	} `json:"format"`
}

func tagValue(tags map[string]string, key string) string {
	for k, v := range tags {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}

func (c *Converter) Probe(ctx context.Context, path string) (*AudioInfo, error) {
	cmd := exec.CommandContext(ctx, c.FFprobe, "-v", "error", "-print_format", "json", "-show_format", "-show_streams", "--", path)
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			return nil, fmt.Errorf("ffprobe: %s", strings.TrimSpace(string(ee.Stderr)))
		}
		return nil, fmt.Errorf("ffprobe: %w", err)
	}
	var p probeOutput
	if err := json.Unmarshal(out, &p); err != nil {
		return nil, fmt.Errorf("ffprobe: parsing output: %w", err)
	}

	info := &AudioInfo{ArtStream: -1}
	info.Duration, _ = strconv.ParseFloat(p.Format.Duration, 64)
	tags := map[string]string{}
	foundAudio, artIsFront := false, false
	for _, s := range p.Streams {
		switch {
		case s.CodecType == "audio" && !foundAudio:
			foundAudio = true
			info.Codec = s.CodecName
			info.SampleRate, _ = strconv.Atoi(s.SampleRate)
			info.Channels = s.Channels
			info.BitDepth, _ = strconv.Atoi(s.BitsPerRawSample)
			if info.BitDepth == 0 && strings.HasPrefix(s.SampleFmt, "s16") {
				info.BitDepth = 16
			}
			for k, v := range s.Tags { // Ogg-FLAC stores comments on the stream
				tags[k] = v
			}
		case s.CodecType == "video" && s.Disposition.AttachedPic == 1 && s.Width > 0 && s.Height > 0:
			// Prefer the picture marked as the front cover, then the largest.
			front := strings.EqualFold(tagValue(s.Tags, "comment"), "Cover (front)")
			bigger := s.Width*s.Height > info.ArtWidth*info.ArtHeight
			if !info.HasArt || (front && !artIsFront) || (front == artIsFront && bigger) {
				info.HasArt, artIsFront = true, front
				info.ArtStream, info.ArtCodec = s.Index, s.CodecName
				info.ArtWidth, info.ArtHeight = s.Width, s.Height
			}
		}
	}
	if !foundAudio {
		return nil, errors.New("no audio stream found")
	}
	for k, v := range p.Format.Tags {
		tags[k] = v
	}
	info.Tags = metadataFromTags(tags)
	return info, nil
}

// Convert transcodes the audio of in to ALAC in an .m4a container at out,
// writing meta as tags. Without IPod the audio is bit-exact; with IPod it is
// limited to the iPod's supported formats. If art is non-nil it is embedded as cover art;
// otherwise any embedded JPEG/PNG cover from the source is carried over.
// The output is written to a temporary file and renamed into place on success.
//
// If seg is non-nil only that cue sheet track is extracted, cut at exact
// sample positions so that consecutive tracks join without gaps or overlap.
func (c *Converter) Convert(ctx context.Context, in, out string, info *AudioInfo, meta Metadata, art *Artwork, seg *CueSegment) (err error) {
	dir := filepath.Dir(out)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(out)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	tmp.Close()
	defer func() {
		if err != nil {
			os.Remove(tmpName)
		}
	}()

	args := []string{"-hide_banner", "-nostdin", "-loglevel", "error", "-y"}
	if seg != nil {
		// Seek a little early (to a FLAC frame boundary) and keep absolute
		// timestamps so atrim can cut at the exact sample; the lead-in also
		// lets the resampler settle before the cut point.
		if seek := float64(seg.StartFrame)/cueFramesPerSec - 2; seek > 0 {
			args = append(args, "-ss", strconv.FormatFloat(seek, 'f', 3, 64), "-noaccurate_seek", "-copyts")
		}
	}
	args = append(args, "-i", in)
	if art != nil {
		artFile, err := os.CreateTemp("", "flac2alac-cover-*"+art.Ext)
		if err != nil {
			return err
		}
		defer os.Remove(artFile.Name())
		_, werr := artFile.Write(art.Data)
		if cerr := artFile.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			return werr
		}
		args = append(args, "-i", artFile.Name())
	}
	args = append(args, "-map", "0:a:0")
	switch {
	case art != nil:
		args = append(args, "-map", "1:v:0")
	case info.HasArt:
		args = append(args, "-map", "0:"+strconv.Itoa(info.ArtStream))
	}
	if art != nil || info.HasArt {
		artCodec := "mjpeg"
		if art == nil {
			artCodec = info.ArtCodec
		} else if art.Ext == ".png" {
			artCodec = "png"
		}
		switch {
		case c.IPod:
			// Large, PNG or progressive covers make the iPod skip tracks;
			// re-encode as a bounded baseline JPEG.
			n := strconv.Itoa(c.artSize())
			args = append(args,
				"-filter:v", "scale=w='min(iw,"+n+")':h='min(ih,"+n+")':force_original_aspect_ratio=decrease:flags=lanczos,format=yuvj420p",
				"-c:v", "mjpeg", "-q:v", "2")
		case artCodec != "mjpeg" && artCodec != "png":
			// MP4 cover art must be JPEG or PNG (e.g. BMP/GIF covers would be dropped).
			args = append(args, "-filter:v", "format=yuvj444p", "-c:v", "mjpeg", "-q:v", "1")
		default:
			args = append(args, "-c:v", "copy")
		}
		args = append(args, "-disposition:v:0", "attached_pic")
	}
	var filters []string
	outRate := info.SampleRate
	if c.IPod {
		if f := c.iPodAudioFilter(ctx, info); f != "" {
			filters = append(filters, f)
		}
		outRate, _ = iPodOutputFormat(info)
		if info.Channels > 2 {
			args = append(args, "-ac", "2")
		}
	}
	var wantSamples int64 = -1
	if seg != nil {
		f, n := segmentFilter(*seg, outRate)
		filters = append(filters, f)
		wantSamples = n
	}
	if len(filters) > 0 {
		args = append(args, "-filter:a", strings.Join(filters, ","))
	}
	args = append(args, "-c:a", "alac")
	if seg != nil {
		// The image's own tags (e.g. its TITLE) and chapters don't describe a single track.
		args = append(args, "-map_metadata", "-1", "-map_chapters", "-1")
	} else {
		args = append(args, "-map_metadata", "0")
	}
	args = append(args, meta.ffmpegArgs()...)
	args = append(args, "-movflags", "+faststart", "-f", "ipod", tmpName)

	cmd := exec.CommandContext(ctx, c.FFmpeg, args...)
	if output, err := cmd.CombinedOutput(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("ffmpeg: %v: %s", err, strings.TrimSpace(string(output)))
	}
	if art != nil || info.HasArt {
		// Make sure the cover really made it into the file.
		out, err := c.Probe(ctx, tmpName)
		if err != nil {
			return err
		}
		if !out.HasArt {
			return errors.New("cover art is missing from the converted file")
		}
	}
	if seg != nil {
		got, err := c.sampleCount(ctx, tmpName)
		if err != nil {
			return err
		}
		if got == 0 || (wantSamples >= 0 && got != wantSamples) {
			return fmt.Errorf("split track has %d samples, expected %d: the cue sheet may not match this file", got, wantSamples)
		}
	}
	// CreateTemp uses mode 0600; give the result normal file permissions.
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return err
	}
	return os.Rename(tmpName, out)
}
