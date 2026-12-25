// Package media serves thumbnails and previews of archived files over
// signed, expiring URLs. Image elements cannot send the API's bearer token or
// rely on its session checks, so each URL carries an HMAC of its path, its
// expiry and the principal it was made for instead: only the agent can mint
// them, only for ledger entries, and they stop working when that principal's
// access ends (a revoked device, an ended session).
package media

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"

	"github.com/vasilistotskas/homecloud/internal/auth"
	"github.com/vasilistotskas/homecloud/internal/ledger"
	"github.com/vasilistotskas/homecloud/internal/thumbs"
)

// Prefix is the URL path under which media is served.
const Prefix = "/media/"

const (
	// window is the granularity of expiry times: URLs minted within one window
	// are identical, so browsers can cache the images.
	window = 6 * time.Hour
	// validity is how long a URL works at least.
	validity = 12 * time.Hour
	keyBytes = 32
)

// cacheFor lets browsers keep an image as long as the shortest remaining
// validity of its URL.
var cacheFor = fmt.Sprintf("private, max-age=%d", int(validity/time.Second))

// Signer mints and checks media URLs with a key that changes every time the
// agent starts.
type Signer struct {
	key []byte
	now func() time.Time
}

// NewSigner returns a Signer with a fresh random key.
func NewSigner(now func() time.Time) (*Signer, error) {
	key := make([]byte, keyBytes)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("media signing key: %w", err)
	}
	return &Signer{key: key, now: now}, nil
}

func (s *Signer) mac(path, principal string, exp int64) string {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(path + "\n" + principal + "\n" + strconv.FormatInt(exp, 10)))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// URL returns a signed URL for one rendition at size, for principal p.
func (s *Signer) URL(p auth.Principal, size thumbs.Size, library, assetID, version string) string {
	return s.Sign(p, Prefix+url.PathEscape(string(size))+"/"+url.PathEscape(library)+"/"+
		url.PathEscape(assetID)+"/"+url.PathEscape(version))
}

// Sign returns escapedPath, an escaped URL path the agent serves, with the
// query that makes it a link for principal p (Admit). Links minted within one
// window are identical, so browsers can cache what they fetch.
func (s *Signer) Sign(p auth.Principal, escapedPath string) string {
	exp := s.now().Add(validity).Truncate(window).Add(window).Unix()
	principal := p.String()
	return escapedPath + "?p=" + url.QueryEscape(principal) + "&exp=" + strconv.FormatInt(exp, 10) +
		"&sig=" + s.mac(escapedPath, principal, exp)
}

// verify checks a request's signature and expiry and returns the principal
// its URL was made for.
func (s *Signer) verify(r *http.Request) (auth.Principal, error) {
	q := r.URL.Query()
	exp, err := strconv.ParseInt(q.Get("exp"), 10, 64)
	if err != nil {
		return auth.Principal{}, errors.New("missing or malformed expiry")
	}
	if s.now().Unix() > exp {
		return auth.Principal{}, errors.New("link expired")
	}
	if !hmac.Equal([]byte(q.Get("sig")), []byte(s.mac(r.URL.EscapedPath(), q.Get("p"), exp))) {
		return auth.Principal{}, errors.New("bad signature")
	}
	return auth.ParsePrincipal(q.Get("p")) //nolint:wrapcheck // package auth's own error
}

// Admit checks that r is a signed link (Sign) whose principal a still
// admits, and answers the request with the reason when it is not.
func (s *Signer) Admit(w http.ResponseWriter, r *http.Request, a *auth.Authenticator, log *slog.Logger) bool {
	p, err := s.verify(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return false
	}
	switch ok, validErr := a.Valid(r.Context(), p); {
	case validErr != nil:
		log.ErrorContext(r.Context(), "signed link refused: its access could not be checked", "err", validErr)
		http.Error(w, "access cannot be checked right now", http.StatusServiceUnavailable)
		return false
	case !ok:
		http.Error(w, "the access this link was made for has ended", http.StatusForbidden)
		return false
	}
	return true
}

// Ledger finds a rendition's file.
type Ledger interface {
	Rendition(ctx context.Context, library, assetID, version string) (ledger.RenditionFile, error)
}

// Handler serves GET /media/{size}/{library}/{asset}/{version}, renderings of
// the files of the archive at root, to links whose principal a still admits.
func Handler(root string, s *Signer, a *auth.Authenticator, db Ledger, renderer *thumbs.Renderer, log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+Prefix+"{size}/{library}/{asset}/{version}", func(w http.ResponseWriter, r *http.Request) {
		if !s.Admit(w, r, a, log) {
			return
		}
		size, err := thumbs.ParseSize(r.PathValue("size"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		f, err := db.Rendition(r.Context(), r.PathValue("library"), r.PathValue("asset"), r.PathValue("version"))
		if errors.Is(err, ledger.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			log.ErrorContext(r.Context(), "media link refused: the file could not be looked up", "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		path, err := renderer.Ensure(r.Context(), thumbs.Source{Path: f.LocalPath.In(root), SHA256: f.SHA256}, size)
		if err != nil { // the renderer logs it
			http.Error(w, "could not render this file", http.StatusUnprocessableEntity)
			return
		}
		serveFile(w, r, path)
	})
	return mux
}

func serveFile(w http.ResponseWriter, r *http.Request, path string) {
	file, err := os.Open(path) //nolint:gosec // path is inside the renderer's cache
	if err != nil {
		http.Error(w, "rendering vanished", http.StatusInternalServerError)
		return
	}
	defer file.Close() //nolint:errcheck // read-only
	info, err := file.Stat()
	if err != nil {
		http.Error(w, "rendering vanished", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/webp")
	w.Header().Set("Cache-Control", cacheFor)
	http.ServeContent(w, r, "", info.ModTime(), file)
}
