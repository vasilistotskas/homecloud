package files

import (
	"encoding/base64"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/vasilistotskas/homecloud/internal/config"
)

// An upload is created, paused, resumed and finished in a location of any
// name the configuration allows, however the client escapes it.
func TestUploadsInLocationsOfAnyName(t *testing.T) {
	names := []string{"Uploads", "Phone uploads", "Φωτογραφίες", "a (b) + {c} 100%", "#1 & more"}
	cfg := config.Files{TrashRetention: config.Duration(30 * day), UploadExpiry: config.Duration(7 * day)}
	for _, n := range names {
		cfg.Locations = append(cfg.Locations, config.Location{Name: n, Path: t.TempDir()})
	}
	svc := New(cfg, func(string) (uint64, error) { return 1 << 30, nil }, time.Now, slog.New(slog.DiscardHandler))
	h, err := Uploads(svc, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	call := func(method, target, body string, hdr ...string) (int, http.Header) {
		req, err := http.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Tus-Resumable", "1.0.0")
		req.Header.Set("Content-Type", "application/offset+octet-stream")
		for i := 0; i < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if err := res.Body.Close(); err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, res.Header
	}
	meta := "filename " + base64.StdEncoding.EncodeToString([]byte("σημείωση.txt")) + ",dir "
	for i, n := range names {
		// As the API gives it, and as a client that escapes only what a URL
		// must have escaped sends it.
		for j, path := range []string{UploadPath(n), (&url.URL{Path: UploadPrefix + n + "/"}).EscapedPath()} {
			status, created := call(http.MethodPost, srv.URL+path, "", "Upload-Length", "6", "Upload-Metadata", meta)
			if status != http.StatusCreated {
				t.Fatalf("%q: create at %s = %d", n, path, status)
			}
			at := created.Get("Location")
			if status, _ := call(http.MethodPatch, at, "abc", "Upload-Offset", "0"); status != http.StatusNoContent {
				t.Fatalf("%q: first part to %s = %d", n, at, status)
			}
			if _, head := call(http.MethodHead, at, ""); head.Get("Upload-Offset") != "3" {
				t.Fatalf("%q: resume at %q", n, head.Get("Upload-Offset"))
			}
			if status, _ := call(http.MethodPatch, at, "def", "Upload-Offset", "3"); status != http.StatusNoContent {
				t.Fatalf("%q: last part = %d", n, status)
			}
			f := &fixture{dir: cfg.Locations[i].Path}
			if got := f.read(t, []string{"σημείωση.txt", "σημείωση (2).txt"}[j]); got != "abcdef" {
				t.Fatalf("%q: saved %q", n, got)
			}
		}
	}
	if status, _ := call(http.MethodPost, srv.URL+UploadPrefix+"nowhere/", "", "Upload-Length", "1", "Upload-Metadata", meta); status != http.StatusNotFound {
		t.Fatalf("unknown location = %d", status)
	}
}
