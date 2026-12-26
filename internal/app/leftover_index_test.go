package app

import (
	"bytes"
	"encoding/binary"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vasilistotskas/homecloud/internal/config"
	"github.com/vasilistotskas/homecloud/internal/platform"
	"github.com/vasilistotskas/homecloud/internal/thumbs"
	"github.com/vasilistotskas/homecloud/internal/verify"
)

// TestVideoWithLeftoverIndex: iOS 27 leaves the index a Live Photo's video was
// started with in the file, renamed from moov to hoov, before the real one
// (#41). ffmpeg reads that one instead unless told to be strict. Such a video
// is healthy and has a preview; one without the real index is damaged.
func TestVideoWithLeftoverIndex(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not on PATH")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not on PATH")
	}
	cfg := config.FFmpeg{
		FFmpeg: ffmpeg, FFprobe: ffprobe, Renderers: 1,
		ProbeTimeout: config.Duration(time.Minute), RenderTimeout: config.Duration(time.Minute),
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "source.mov")
	// faststart puts the index before the media, where the leftover one sits.
	out, err := platform.Command(t.Context(), ffmpeg, "-v", "error", "-f", "lavfi", "-i", "color=red:s=64x48:d=1",
		"-c:v", "mpeg4", "-movflags", "+faststart", source).CombinedOutput()
	if err != nil {
		t.Fatalf("make a video: %v: %s", err, out)
	}
	video, err := os.ReadFile(source) //nolint:gosec // written above
	if err != nil {
		t.Fatal(err)
	}
	at := bytes.Index(video, []byte("moov")) - 4
	if at < 0 {
		t.Fatal("the video has no moov box")
	}
	index := bytes.Clone(video[at : at+int(binary.BigEndian.Uint32(video[at:]))])
	copy(video[at+4:], "hoov")
	// The leftover index knows none of the samples recorded after it.
	table := bytes.Index(video, []byte("stbl"))
	if table < 0 {
		t.Fatal("the index has no sample table")
	}
	copy(video[table:], "skip")

	check := func(name string, data []byte) (path string, structure, probe error) {
		path = filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil { //nolint:gosec // a name under t.TempDir()
			t.Fatal(err)
		}
		return path, verify.Structure(path), verify.Probe(t.Context(), cfg, path)
	}

	path, structure, probe := check("complete.mov", append(bytes.Clone(video), index...))
	if structure != nil || probe != nil {
		t.Errorf("a complete video: structure %v, probe %v; want both to pass", structure, probe)
	}
	renderer := thumbs.New(cfg, t.TempDir(), slog.New(slog.DiscardHandler))
	if _, err := renderer.Ensure(t.Context(), thumbs.Source{Path: path, SHA256: strings.Repeat("a", 64)}, thumbs.Preview); err != nil {
		t.Errorf("preview: %v", err)
	}

	_, structure, probe = check("no-index.mov", video)
	if !errors.Is(structure, verify.ErrMismatch) || !errors.Is(probe, verify.ErrMismatch) {
		t.Errorf("without the real index: structure %v, probe %v; want both to call it damaged", structure, probe)
	}
	_, structure, _ = check("cut.mov", append(bytes.Clone(video), index[:len(index)/2]...))
	if !errors.Is(structure, verify.ErrMismatch) {
		t.Errorf("with the real index cut off: structure %v; want it called damaged", structure)
	}
}
