package site

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func needTools(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"magick", "ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
}

func gen(t *testing.T, name string, args ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	cmd := exec.Command(args[0], append(args[1:], path)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %v: %s", args, err, out)
	}
	return path
}

func ffgen(t *testing.T, name string, args ...string) string {
	t.Helper()
	return gen(t, name, append([]string{"ffmpeg", "-nostdin", "-hide_banner", "-loglevel", "error", "-y"}, args...)...)
}

func ingest(t *testing.T, file string) (Media, string, error) {
	t.Helper()
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	dir := t.TempDir()
	m, err := Ingest(t.Context(), f, dir, "1")
	return m, dir, err
}

func ident(t *testing.T, format, file string) string {
	t.Helper()
	out, err := exec.Command("magick", "identify", "-ping", "-format", format, file).Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func probeTags(t *testing.T, file string) string {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "format_tags:stream_tags", "-of", "json", file).Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestIngest_StaticImage(t *testing.T) {
	needTools(t)
	src := gen(t, "big.png", "magick", "-size", "3000x1000", "gradient:red-blue")
	m, dir, err := ingest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	if m.Kind != "image" || m.Src != "1.webp" || m.Thumb != "1-thumb.webp" || m.Width != 2000 || m.Height != 667 || m.Duration != 0 {
		t.Errorf("media = %+v", m)
	}
	if got := ident(t, "%w %h", "webp:"+filepath.Join(dir, "1-thumb.webp")); got != "800 267" {
		t.Errorf("thumb is %s", got)
	}
}

func TestIngest_AnimatedImages(t *testing.T) {
	needTools(t)
	gif := ffgen(t, "x.gif", "-f", "lavfi", "-i", "testsrc2=size=64x48:rate=10", "-t", "1")
	webp := gen(t, "x.webp", "magick", "gif:"+gif, "-coalesce")
	for name, src := range map[string]string{"gif": gif, "webp": webp} {
		t.Run(name, func(t *testing.T) {
			m, dir, err := ingest(t, src)
			if err != nil {
				t.Fatal(err)
			}
			if m.Kind != "animated" || m.Src != "1.webp" || m.Width != 64 || m.Height != 48 || m.Duration != 1 {
				t.Errorf("media = %+v", m)
			}
			if got := strings.Fields(ident(t, "%n\n", filepath.Join(dir, "1.webp")))[0]; got != "10" {
				t.Errorf("output has %s frames, want 10", got)
			}
			if got := ident(t, "%n", filepath.Join(dir, "1-thumb.webp")); got != "1" {
				t.Errorf("thumb has %s frames", got)
			}
		})
	}
}

func TestIngest_APNGStaysStill(t *testing.T) {
	needTools(t)
	src := ffgen(t, "x.png", "-f", "lavfi", "-i", "testsrc2=size=64x48:rate=10", "-t", "1", "-plays", "0", "-f", "apng")
	m, dir, err := ingest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	if m.Kind != "image" || ident(t, "%n", filepath.Join(dir, "1.webp")) != "1" {
		t.Errorf("apng became %+v", m)
	}
}

func TestIngest_PhoneVideo(t *testing.T) {
	needTools(t)
	src := ffgen(t, "x.mp4", "-f", "lavfi", "-i", "testsrc2=size=1080x1920:rate=30", "-f", "lavfi", "-i", "sine", "-t", "1", "-c:v", "mpeg4", "-c:a", "aac", "-metadata", "location=+40.0000-074.0000/")
	if !bytes.Contains([]byte(probeTags(t, src)), []byte("+40.0000")) {
		t.Fatal("fixture has no location tag")
	}
	m, dir, err := ingest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	if m.Kind != "video" || m.Src != "1.webm" || m.Poster != "1-poster.webp" || m.Thumb != "1-thumb.webp" || m.Width != 720 || m.Height != 1280 || !m.Audio || m.Duration < 0.9 || m.Duration > 1.2 {
		t.Errorf("media = %+v", m)
	}
	if tags := probeTags(t, filepath.Join(dir, "1.webm")); strings.Contains(tags, "40.0000") || strings.Contains(tags, "location") {
		t.Errorf("output keeps the location: %s", tags)
	}
	if got := ident(t, "%w %h", "webp:"+filepath.Join(dir, "1-poster.webp")); got != "720 1280" {
		t.Errorf("poster is %s", got)
	}
	if got := ident(t, "%w %h", "webp:"+filepath.Join(dir, "1-thumb.webp")); got != "450 800" {
		t.Errorf("thumb is %s", got)
	}
}

func TestIngest_SmallSilentVideoIsNotUpscaled(t *testing.T) {
	needTools(t)
	src := ffgen(t, "x.mkv", "-f", "lavfi", "-i", "testsrc2=size=320x240:rate=10", "-t", "1")
	m, _, err := ingest(t, src)
	if err != nil {
		t.Fatal(err)
	}
	if m.Kind != "video" || m.Width != 320 || m.Height != 240 || m.Audio {
		t.Errorf("media = %+v", m)
	}
}

func TestIngest_Rejects(t *testing.T) {
	needTools(t)
	long := ffgen(t, "long.mp4", "-f", "lavfi", "-i", "color=c=red:s=32x32:r=1", "-t", "181", "-c:v", "mpeg4")
	two := ffgen(t, "two.mkv", "-f", "lavfi", "-i", "testsrc2=size=64x48:rate=10", "-f", "lavfi", "-i", "testsrc2=size=64x48:rate=10", "-map", "0", "-map", "1", "-t", "1")
	text := filepath.Join(t.TempDir(), "fake.mp4")
	if err := os.WriteFile(text, []byte("not a video"), 0o600); err != nil {
		t.Fatal(err)
	}
	svg := filepath.Join(t.TempDir(), "x.svg")
	if err := os.WriteFile(svg, []byte(`<svg xmlns="http://www.w3.org/2000/svg"><image href="file:///etc/passwd"/></svg>`), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ file, want string }{
		"over 180 s":        {long, "between 0 and 180 seconds"},
		"two video streams": {two, "exactly one video stream"},
		"text as mp4":       {text, "unsupported file"},
		"svg":               {svg, "unsupported file"},
	} {
		t.Run(name, func(t *testing.T) {
			_, dir, err := ingest(t, tc.file)
			var rej Rejected
			if !errors.As(err, &rej) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want a rejection containing %q", err, tc.want)
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Errorf("rejected upload left %d files", len(entries))
			}
		})
	}
}

func TestIngest_RejectsTooManyAnimationFrames(t *testing.T) {
	needTools(t)
	src := ffgen(t, "many.gif", "-f", "lavfi", "-i", "color=c=red:s=8x8:r=25", "-t", "21")
	_, _, err := ingest(t, src)
	var rej Rejected
	if !errors.As(err, &rej) || !strings.Contains(err.Error(), "500 frames") {
		t.Errorf("err = %v, want the frame limit", err)
	}
}

func TestRun_BoundsOutput(t *testing.T) {
	if _, err := exec.LookPath("head"); err != nil {
		t.Skip("head is not installed")
	}
	if _, err := run(t.Context(), "head", "-c", "5000000", "/dev/zero"); err == nil {
		t.Error("run kept 5 MB of stdout, want it refused")
	}
	if out, err := run(t.Context(), "head", "-c", "1000", "/dev/zero"); err != nil || len(out) != 1000 {
		t.Errorf("run = %d bytes, %v; want 1000 bytes", len(out), err)
	}
}

func TestIngest_ManyFramesFailFast(t *testing.T) {
	needTools(t)
	src := ffgen(t, "huge.gif", "-f", "lavfi", "-i", "color=c=red:s=2x2:r=25", "-t", "400")
	_, _, err := ingest(t, src)
	var rej Rejected
	if !errors.As(err, &rej) {
		t.Errorf("err = %v, want a rejection", err)
	}
}

func TestConvert_Animated(t *testing.T) {
	needTools(t)
	gif := ffgen(t, "x.gif", "-f", "lavfi", "-i", "testsrc2=size=64x48:rate=10", "-t", "1")
	f, err := os.Open(gif)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	dst := filepath.Join(t.TempDir(), "out.webp")
	if err := Convert(t.Context(), f, dst, "32x32>"); err != nil {
		t.Fatal(err)
	}
	if got := ident(t, "%n\n", dst); !strings.HasPrefix(got, "10") {
		t.Errorf("Convert dropped frames: %q", got)
	}
}

func TestConvert_RejectsVideo(t *testing.T) {
	needTools(t)
	mp4 := ffgen(t, "x.mp4", "-f", "lavfi", "-i", "testsrc2=size=64x48:rate=10", "-t", "1", "-c:v", "mpeg4")
	f, err := os.Open(mp4)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	err = Convert(t.Context(), f, filepath.Join(t.TempDir(), "out.webp"), "32x32>")
	if rej, ok := err.(Rejected); !ok || rej != "use an image here" {
		t.Errorf("err = %v", err)
	}
}
