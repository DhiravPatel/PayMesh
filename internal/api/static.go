package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/paymesh/paymesh/internal/httpx"
)

// Static browser builds: the dashboard SPA under /dashboard/, the public landing and Help pages,
// and checkout.js.
func (s *Server) staticRoutes(m httpx.Mux) {
	dash := &staticFS{fsys: s.cfg.Dashboard}
	m.Handle("GET /dashboard/{path...}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.serveDashboard(w, r, dash)
	}))
	m.Handle("GET /dashboard", http.RedirectHandler("/dashboard/", http.StatusMovedPermanently))
	m.Handle("GET /{$}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.serveLanding(w, r, dash)
	}))
	m.Handle("GET /help", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.serveHelp(w, r, dash)
	}))
	m.Handle("GET /help/{$}", http.RedirectHandler("/help", http.StatusMovedPermanently))
	co := &staticFS{fsys: s.cfg.Checkout}
	m.Handle("GET /checkout/v1/checkout.js", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveCheckoutJS(w, r, co)
	}))
	// The script of the hosted provider page (internal/checkout/provider.go), same origin only.
	m.Handle("GET /checkout/v1/provider.js", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sf, err := co.file("provider.js")
		if err != nil {
			notBuilt(w, "provider.js")
			return
		}
		serveStatic(w, r, "provider.js", sf, "no-cache")
	}))
}

// staticFS serves files of an fs.FS with strong ETags computed once per file (embedded files
// have no modification time).
type staticFS struct {
	fsys fs.FS
	mu   sync.Mutex
	tags map[string]staticFile
}

type staticFile struct {
	body []byte
	etag string
}

var errStaticMissing = errors.New("not found")

func (f *staticFS) file(name string) (staticFile, error) {
	if f.fsys == nil {
		return staticFile{}, errStaticMissing
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if sf, ok := f.tags[name]; ok {
		return sf, nil
	}
	st, err := fs.Stat(f.fsys, name)
	if err != nil || st.IsDir() {
		return staticFile{}, errStaticMissing
	}
	b, err := fs.ReadFile(f.fsys, name)
	if err != nil {
		return staticFile{}, errStaticMissing
	}
	sum := sha256.Sum256(b)
	sf := staticFile{body: b, etag: `"` + hex.EncodeToString(sum[:12]) + `"`}
	if f.tags == nil {
		f.tags = map[string]staticFile{}
	}
	f.tags[name] = sf
	return sf, nil
}

func contentType(name string) string {
	switch path.Ext(name) {
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".html":
		return "text/html; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".json", ".map":
		return "application/json"
	case ".woff2":
		return "font/woff2"
	case ".pdf": // the setup guide offered by the Help page
		return "application/pdf"
	case ".sri", ".txt":
		return "text/plain; charset=utf-8"
	}
	if t := mime.TypeByExtension(path.Ext(name)); t != "" {
		return t
	}
	return "application/octet-stream"
}

func serveStatic(w http.ResponseWriter, r *http.Request, name string, sf staticFile, cache string) {
	h := w.Header()
	h.Set("Content-Type", contentType(name))
	h.Set("Cache-Control", cache)
	h.Set("ETag", sf.etag)
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(sf.body))
}

func notBuilt(w http.ResponseWriter, what string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(what + " is not built into this binary; run `make web` and rebuild.\n"))
}

// serveDashboard serves the SPA: existing files directly (content-hashed assets/ cached for a
// year, other files for an hour), and index.html (never cached, so deploys take effect) for
// every client-side route. A missing file with an extension is a 404, not index.html, so a
// stale asset reference fails loudly instead of parsing HTML as JavaScript.
func (s *Server) serveDashboard(w http.ResponseWriter, r *http.Request, dash *staticFS) {
	name := strings.TrimPrefix(path.Clean("/"+r.PathValue("path")), "/")
	if name != "" && name != "index.html" {
		if sf, err := dash.file(name); err == nil {
			cache := "public, max-age=3600"
			if strings.HasPrefix(name, "assets/") {
				cache = "public, max-age=31536000, immutable"
			}
			serveStatic(w, r, name, sf, cache)
			return
		}
		if path.Ext(name) != "" {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
	}
	sf, err := dash.file("index.html")
	if err != nil {
		notBuilt(w, "The dashboard")
		return
	}
	serveStatic(w, r, "index.html", sf, "no-cache")
}

// The public pages: further pages of the dashboard build that are served outside /dashboard/.
// They are static documents with no data and no session. Their scripts and stylesheets are
// content-hashed files under /dashboard/assets/.
const (
	landingPage = "landing.html" // web/dashboard/landing.html, served at /
	helpPage    = "help.html"    // web/dashboard/help.html, served at /help
)

// servePublicPage serves one of the public pages, never cached so deploys take effect, under
// the dashboard's content security policy (same-origin scripts only) and not frameable. It
// reports false, having written nothing, when the build does not contain the page (for example
// a binary built before `make web`).
func servePublicPage(w http.ResponseWriter, r *http.Request, dash *staticFS, name string) bool {
	sf, err := dash.file(name)
	if err != nil {
		return false
	}
	h := w.Header()
	h.Set("Content-Security-Policy", cspDashboard)
	h.Set("X-Frame-Options", "DENY")
	serveStatic(w, r, name, sf, "no-cache")
	return true
}

// serveLanding serves the landing page at the site root. A build without the page keeps the
// old behaviour and redirects to the dashboard.
func (s *Server) serveLanding(w http.ResponseWriter, r *http.Request, dash *staticFS) {
	if !servePublicPage(w, r, dash, landingPage) {
		http.Redirect(w, r, "/dashboard/", http.StatusFound)
	}
}

// serveHelp serves the Help page at /help: the setup walkthrough, which links to the production
// setup guide (a PDF among the dashboard's files, /dashboard/paymesh-production-setup-guide.pdf).
func (s *Server) serveHelp(w http.ResponseWriter, r *http.Request, dash *staticFS) {
	if !servePublicPage(w, r, dash, helpPage) {
		notBuilt(w, "The help page")
	}
}

// serveCheckoutJS serves checkout.js for merchant pages on any origin: CORS-readable (needed
// for Subresource Integrity checks), embeddable cross-origin (CORP), and cached briefly so a
// release propagates within minutes (merchants pin it with the published SRI hash).
func serveCheckoutJS(w http.ResponseWriter, r *http.Request, co *staticFS) {
	sf, err := co.file("checkout.js")
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Cross-Origin-Resource-Policy", "cross-origin")
	if err != nil {
		notBuilt(w, "checkout.js")
		return
	}
	if sri, err := co.file("checkout.js.sri"); err == nil {
		if v := strings.TrimSpace(string(sri.body)); v != "" && len(v) < 200 && !strings.ContainsAny(v, "\r\n") {
			h.Set("PayMesh-Integrity", v)
		}
	}
	serveStatic(w, r, "checkout.js", sf, "public, max-age=300")
}
