package site

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Media is one file of a gallery post. Width and Height are output pixels.
type Media struct {
	Kind     string  `json:"kind"`
	Src      string  `json:"src"`
	Thumb    string  `json:"thumb"`
	Poster   string  `json:"poster,omitempty"`
	Width    int     `json:"width,omitempty"`
	Height   int     `json:"height,omitempty"`
	Duration float64 `json:"duration,omitempty"`
	Audio    bool    `json:"audio,omitempty"`
}

// Rejected is a validation failure with a fixed message that is safe to show
// the uploader. Tool failures are plain errors.
type Rejected string

func (r Rejected) Error() string { return string(r) }

const (
	maxUpload   = 1 << 30
	maxImage    = 64 << 20
	maxAnimated = 16 << 20
	// GitHub warns on files over 50 MiB.
	maxVideoOut = 45 << 20
	// ffprobe and identify print a few hundred KiB at most.
	maxToolOut = 4 << 20
)

// threads leaves a tenth of the cores to the desktop.
var threads = max(1, runtime.NumCPU()*9/10)

// run executes name with args, never through a shell, and returns its stdout.
// The tool's stderr goes to the log, not to the client.
func run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...) // #nosec G204 -- name is a fixed tool, args are a list with no shell, and paths are our own temp files
	cmd.WaitDelay = 5 * time.Second
	stdout, stderr := &capped{limit: maxToolOut}, &capped{limit: 4096}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Run(); err != nil {
		slog.Error("media tool failed", "tool", name, "err", err, "output", string(bytes.TrimSpace(stderr.buf.Bytes())))
		if bytes.Contains(stderr.buf.Bytes(), []byte("list length exceeds limit")) {
			return nil, Rejected("animation has more than 500 frames")
		}
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if stdout.over {
		return nil, fmt.Errorf("%s: output over %d bytes", name, maxToolOut)
	}
	return stdout.buf.Bytes(), nil
}

// capped keeps the first limit bytes and discards the rest, so a tool that
// prints for minutes cannot grow the poster's heap. over reports a discard.
type capped struct {
	buf   bytes.Buffer
	limit int
	over  bool
}

func (c *capped) Write(p []byte) (int, error) {
	n := len(p)
	if room := c.limit - c.buf.Len(); n > room {
		c.over = true
		p = p[:room]
	}
	c.buf.Write(p)
	return n, nil
}

// limits stop a tiny header that declares a huge canvas from filling memory
// or the disk with magick's pixel cache, and one that declares endless frames
// from filling it with per-frame structs. list-length is the animation frame
// cap plus one, so the count check still sees an overrun.
func limits(memory, disk string) []string {
	return []string{"-limit", "memory", memory, "-limit", "disk", disk, "-limit", "thread", strconv.Itoa(threads), "-limit", "width", "16KP", "-limit", "height", "16KP", "-limit", "area", "128MP", "-limit", "list-length", "501", "-limit", "time", "120"}
}

func magick(ctx context.Context, lim []string, args ...string) ([]byte, error) {
	return run(ctx, "magick", append(slices.Clone(lim), args...)...)
}

func identify(ctx context.Context, format, input string) ([]byte, error) {
	return run(ctx, "magick", slices.Concat([]string{"identify"}, limits("256MiB", "1GiB"), []string{"-ping", "-format", format, input})...)
}

func ffmpeg(ctx context.Context, args ...string) error {
	_, err := run(ctx, "ffmpeg", append([]string{"-nostdin", "-hide_banner", "-loglevel", "error", "-y", "-protocol_whitelist", "file"}, args...)...)
	return err
}

// stage copies an upload to a temporary file and says what it is. ImageMagick
// and ffmpeg pick a decoder from content, which would expose the SVG, MVG,
// PostScript and URL coders to any upload; the sniffed coder or demuxer is
// passed explicitly instead.
func stage(src io.Reader) (path, coder, demuxer string, size int64, err error) {
	f, err := os.CreateTemp("", "ingest-*")
	if err != nil {
		return "", "", "", 0, err
	}
	defer func() {
		if err != nil {
			os.Remove(f.Name())
		}
	}()
	size, err = io.Copy(f, io.LimitReader(src, maxUpload+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", "", "", 0, fmt.Errorf("read upload: %w", err)
	}
	if size > maxUpload {
		return "", "", "", 0, Rejected("file is over 1 GiB")
	}
	head := make([]byte, 12)
	r, err := os.Open(f.Name())
	if err != nil {
		return "", "", "", 0, err
	}
	n, _ := io.ReadFull(r, head)
	r.Close()
	head = head[:n]
	brand := ""
	if n == 12 && string(head[4:8]) == "ftyp" {
		brand = string(head[8:12])
	}
	switch {
	case bytes.HasPrefix(head, []byte("\xff\xd8\xff")):
		coder = "jpeg"
	case bytes.HasPrefix(head, []byte("\x89PNG\r\n\x1a\n")):
		coder = "png"
	case bytes.HasPrefix(head, []byte("GIF8")):
		coder = "gif"
	case n == 12 && string(head[:4]) == "RIFF" && string(head[8:12]) == "WEBP":
		coder = "webp"
	case bytes.HasPrefix(head, []byte("BM")):
		coder = "bmp"
	case bytes.HasPrefix(head, []byte("II*\x00")), bytes.HasPrefix(head, []byte("MM\x00*")):
		coder = "tiff"
	case brand == "avif" || brand == "avis":
		coder = "avif"
	case slices.Contains([]string{"heic", "heix", "heim", "heis", "hevc", "mif1", "msf1"}, brand):
		coder = "heic"
	case brand != "":
		demuxer = "mov"
	case bytes.HasPrefix(head, []byte("\x1a\x45\xdf\xa3")):
		demuxer = "matroska"
	default:
		return "", "", "", 0, Rejected("unsupported file: use jpeg, png, gif, webp, bmp, tiff, avif, heic, mp4, mov, webm or mkv")
	}
	if coder != "" && size > maxImage {
		return "", "", "", 0, Rejected("image is over 64 MiB")
	}
	return f.Name(), coder, demuxer, size, nil
}

// Convert re-encodes an image as webp, dropping EXIF (camera, timestamp,
// GPS) and shrinking it to fit the given geometry. An animated gif or webp
// stays animated.
func Convert(ctx context.Context, src io.Reader, dst, geometry string) error {
	tmp, coder, _, _, err := stage(src)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	if coder == "" {
		return Rejected("use an image here")
	}
	_, _, err = convertImage(ctx, coder, tmp, dst, geometry, geometry)
	return err
}

// animatedFrames reads a gif or webp's frame count and, when it has several,
// checks the animation against the limits and returns its length in seconds.
func animatedFrames(ctx context.Context, coder, tmp string) (bool, float64, error) {
	if coder != "gif" && coder != "webp" {
		return false, 0, nil
	}
	out, err := identify(ctx, "%W %H %T\n", coder+":"+tmp)
	if err != nil {
		return false, 0, err
	}
	fields := strings.Fields(string(out))
	if len(fields)%3 != 0 {
		return false, 0, fmt.Errorf("magick identify: unexpected output %q", out)
	}
	frames := len(fields) / 3
	if frames == 1 {
		return false, 0, nil
	}
	var w, h, ticks int
	for i := 0; i < len(fields); i += 3 {
		fw, err1 := strconv.Atoi(fields[i])
		fh, err2 := strconv.Atoi(fields[i+1])
		t, err3 := strconv.Atoi(fields[i+2])
		if err := errors.Join(err1, err2, err3); err != nil {
			return false, 0, fmt.Errorf("magick identify: %w", err)
		}
		w, h, ticks = max(w, fw), max(h, fh), ticks+t
	}
	tps := 100.0
	if coder == "webp" {
		tps = 1000
	}
	seconds := float64(ticks) / tps
	switch {
	case frames > 500:
		return false, 0, Rejected("animation has more than 500 frames")
	case w > 4096 || h > 4096:
		return false, 0, Rejected("animation is wider or taller than 4096 px")
	case frames*w*h > 200_000_000:
		return false, 0, Rejected("animation is too large: fewer frames or a smaller size")
	case seconds > 60:
		return false, 0, Rejected("animation is longer than 60 s")
	}
	return true, seconds, nil
}

// convertImage writes dst as a webp: animated sources keep their frames and
// timing and fit animGeom, the rest fit staticGeom.
func convertImage(ctx context.Context, coder, tmp, dst, staticGeom, animGeom string) (animated bool, seconds float64, err error) {
	animated, seconds, err = animatedFrames(ctx, coder, tmp)
	if err != nil {
		return false, 0, err
	}
	if !animated {
		_, err = magick(ctx, limits("256MiB", "1GiB"), coder+":"+tmp+"[0]", "-auto-orient", "-strip", "-resize", staticGeom, "-quality", "82", "webp:"+dst)
		return false, 0, err
	}
	if _, err = magick(ctx, limits("512MiB", "4GiB"), coder+":"+tmp, "-coalesce", "-resize", animGeom, "-strip", "-quality", "80", "webp:"+dst); err != nil {
		return false, 0, err
	}
	info, err := os.Stat(dst)
	if err != nil {
		return false, 0, err
	}
	if info.Size() >= maxAnimated {
		os.Remove(dst)
		return false, 0, Rejected("animation is over 16 MiB after conversion: shorten or shrink it")
	}
	return true, seconds, nil
}

func thumbnail(ctx context.Context, input, dst string) error {
	_, err := magick(ctx, limits("256MiB", "1GiB"), input, "-background", "none", "-flatten", "-auto-orient", "-strip", "-resize", "800x800>", "-quality", "82", "webp:"+dst)
	return err
}

func dimensions(ctx context.Context, format, file string) (int, int, error) {
	out, err := identify(ctx, format, "webp:"+file)
	if err != nil {
		return 0, 0, err
	}
	var w, h int
	if _, err := fmt.Sscan(string(out), &w, &h); err != nil {
		return 0, 0, fmt.Errorf("magick identify: %w", err)
	}
	return w, h, nil
}

// Ingest turns an upload into a gallery media item: <base>.webp or
// <base>.webm, <base>-thumb.webp and, for video, <base>-poster.webp in dir.
func Ingest(ctx context.Context, src io.Reader, dir, base string) (m Media, err error) {
	tmp, coder, demuxer, _, err := stage(src)
	if err != nil {
		return Media{}, err
	}
	defer os.Remove(tmp)
	defer func() {
		if err != nil {
			for _, name := range []string{base + ".webp", base + ".webm", base + "-thumb.webp", base + "-poster.webp"} {
				os.Remove(filepath.Join(dir, name))
			}
		}
	}()
	if demuxer != "" {
		return ingestVideo(ctx, tmp, demuxer, dir, base)
	}
	out := filepath.Join(dir, base+".webp")
	thumb := filepath.Join(dir, base+"-thumb.webp")
	animated, seconds, err := convertImage(ctx, coder, tmp, out, "2000x2000>", "1280x1280>")
	if err != nil {
		return Media{}, err
	}
	m = Media{Kind: "image", Src: base + ".webp", Thumb: base + "-thumb.webp"}
	if animated {
		m.Kind, m.Duration = "animated", math.Round(seconds*10)/10
		if err = thumbnail(ctx, coder+":"+tmp+"[0]", thumb); err != nil {
			return Media{}, err
		}
		m.Width, m.Height, err = dimensions(ctx, "%W %H", out+"[0]")
	} else {
		if err = thumbnail(ctx, "webp:"+out+"[0]", thumb); err != nil {
			return Media{}, err
		}
		m.Width, m.Height, err = dimensions(ctx, "%w %h", out+"[0]")
	}
	if err != nil {
		return Media{}, err
	}
	return m, nil
}

type probeResult struct {
	Streams []struct {
		CodecType    string `json:"codec_type"`
		Width        int    `json:"width"`
		Height       int    `json:"height"`
		AvgFrameRate string `json:"avg_frame_rate"`
		Disposition  struct {
			AttachedPic int `json:"attached_pic"`
		} `json:"disposition"`
		SideData []struct {
			Rotation float64 `json:"rotation"`
		} `json:"side_data_list"`
	} `json:"streams"`
	Format struct {
		Duration string `json:"duration"`
	} `json:"format"`
}

func probe(ctx context.Context, demuxer, file string) (probeResult, error) {
	out, err := run(ctx, "ffprobe", "-v", "error", "-protocol_whitelist", "file", "-f", demuxer, "-show_entries",
		"stream=index,codec_type,width,height,avg_frame_rate:stream_disposition=attached_pic:stream_side_data=rotation:format=duration", "-of", "json", file)
	var p probeResult
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(out, &p); err != nil {
		return p, fmt.Errorf("ffprobe: %w", err)
	}
	return p, nil
}

func ingestVideo(ctx context.Context, tmp, demuxer, dir, base string) (Media, error) {
	p, err := probe(ctx, demuxer, tmp)
	if err != nil {
		return Media{}, err
	}
	videoStreams := 0
	w, h, fps := 0, 0, 0.0
	for _, s := range p.Streams {
		if s.CodecType != "video" || s.Disposition.AttachedPic != 0 {
			continue
		}
		videoStreams++
		w, h = s.Width, s.Height
		if len(s.SideData) > 0 {
			if r := int(math.Abs(s.SideData[0].Rotation)) % 180; r == 90 {
				w, h = h, w
			}
		}
		if num, den, ok := strings.Cut(s.AvgFrameRate, "/"); ok {
			n, _ := strconv.ParseFloat(num, 64)
			d, _ := strconv.ParseFloat(den, 64)
			if d > 0 {
				fps = n / d
			}
		}
	}
	if videoStreams != 1 {
		return Media{}, Rejected("video needs exactly one video stream")
	}
	seconds, err := strconv.ParseFloat(p.Format.Duration, 64)
	if err != nil || seconds <= 0 || seconds > 180 {
		return Media{}, Rejected("video must be between 0 and 180 seconds")
	}
	if min(w, h) < 16 || max(w, h) > 8192 {
		return Media{}, Rejected("video size must be between 16 and 8192 px")
	}

	bw, bh := 1280, 720
	if h > w {
		bw, bh = 720, 1280
	}
	filter := fmt.Sprintf("scale='min(%d,iw)':'min(%d,ih)':force_original_aspect_ratio=decrease:force_divisible_by=2,setsar=1", bw, bh)
	if fps > 60 {
		filter += ",fps=60"
	}
	out := filepath.Join(dir, base+".webm")
	enc, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	nt := strconv.Itoa(threads)
	// -map_metadata -1 drops the location tag phones write.
	err = ffmpeg(enc, "-threads", nt, "-filter_threads", nt, "-max_pixels", "67108864", "-f", demuxer, "-i", tmp, "-map", "0:v:0", "-map", "0:a:0?", "-map_metadata", "-1", "-map_chapters", "-1", "-sn", "-dn",
		"-vf", filter, "-c:v", "libvpx-vp9", "-crf", "32", "-b:v", "1800k", "-deadline", "good", "-cpu-used", "4", "-row-mt", "1", "-tile-columns", "2", "-g", "240", "-pix_fmt", "yuv420p",
		"-c:a", "libopus", "-b:a", "96k", "-ac", "2", "-threads", nt, "-fs", strconv.Itoa(maxVideoOut), "-f", "webm", out)
	if err != nil {
		return Media{}, err
	}
	info, err := os.Stat(out)
	if err != nil {
		return Media{}, err
	}
	if info.Size() >= maxVideoOut {
		return Media{}, Rejected("video is over 45 MiB after encoding: trim it")
	}

	o, err := probe(ctx, "matroska", out)
	if err != nil {
		return Media{}, err
	}
	m := Media{Kind: "video", Src: base + ".webm", Thumb: base + "-thumb.webp", Poster: base + "-poster.webp"}
	for _, s := range o.Streams {
		switch s.CodecType {
		case "video":
			m.Width, m.Height = s.Width, s.Height
		case "audio":
			m.Audio = true
		}
	}
	d, err := strconv.ParseFloat(o.Format.Duration, 64)
	if err != nil {
		return Media{}, fmt.Errorf("ffprobe: duration %q: %w", o.Format.Duration, err)
	}
	m.Duration = math.Round(d*10) / 10

	still := tmp + ".png"
	defer os.Remove(still)
	if err := ffmpeg(ctx, "-ss", strconv.FormatFloat(math.Min(1, d/2), 'f', 3, 64), "-f", "matroska", "-i", out, "-frames:v", "1", "-f", "image2", "-c:v", "png", still); err != nil {
		return Media{}, err
	}
	for _, v := range [][2]string{{m.Poster, "1280x1280>"}, {m.Thumb, "800x800>"}} {
		f, err := os.Open(still) // #nosec G304 -- still is the staged upload's own temp name plus .png
		if err != nil {
			return Media{}, err
		}
		err = Convert(ctx, f, filepath.Join(dir, v[0]), v[1])
		f.Close()
		if err != nil {
			return Media{}, err
		}
	}
	return m, nil
}
