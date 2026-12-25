package archive_test

import (
	"path/filepath"
	"testing"

	"github.com/vasilistotskas/homecloud/internal/archive"
)

func TestPathGoesThereAndBack(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "Photos", "2024", "03", "Ταξίδι [1].HEIC")
	p, err := archive.Rel(root, file)
	if err != nil || p != "Photos/2024/03/Ταξίδι [1].HEIC" {
		t.Fatalf("Rel = %q, %v", p, err)
	}
	if got := p.In(root); got != file {
		t.Fatalf("In = %q, want %q", got, file)
	}
	// Another computer's archive.
	other := t.TempDir()
	if got := p.In(other); got != filepath.Join(other, "Photos", "2024", "03", "Ταξίδι [1].HEIC") {
		t.Fatalf("In another archive = %q", got)
	}
}

func TestRelRefusesWhatIsNotInTheArchive(t *testing.T) {
	root := filepath.Join(t.TempDir(), "HomeCloud")
	for _, file := range []string{root, filepath.Dir(root), root + "2", filepath.Join(filepath.Dir(root), "x.HEIC"), "Photos/x.HEIC"} {
		if p, err := archive.Rel(root, file); err == nil {
			t.Errorf("Rel(%q) = %q, want an error", file, p)
		}
	}
}
