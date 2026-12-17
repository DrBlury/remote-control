// Package webui serves the operator web client. The production build of /web
// is emitted into dist/ and embedded into the control-plane binary.
package webui

import (
	"embed"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"
)

//go:embed all:dist
var embedded embed.FS

// Handler serves the single-page application. When dir is non-empty, assets
// are read from that directory instead of the embedded copy (useful while
// developing the client).
func Handler(dir string) http.Handler {
	var assets fs.FS
	if dir != "" {
		assets = os.DirFS(dir)
	} else {
		sub, err := fs.Sub(embedded, "dist")
		if err != nil {
			panic(err)
		}
		assets = sub
	}
	return &spaHandler{assets: assets, files: http.FileServer(http.FS(assets))}
}

// Available reports whether a built client is present.
func Available(dir string) bool {
	if dir != "" {
		_, err := os.Stat(path.Join(dir, "index.html"))
		return err == nil
	}
	_, err := fs.Stat(embedded, "dist/index.html")
	return err == nil
}

type spaHandler struct {
	assets fs.FS
	files  http.Handler
}

func (h *spaHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if name == "" {
		name = "index.html"
	}
	if strings.HasPrefix(path.Base(name), ".") {
		http.NotFound(w, r)
		return
	}

	info, err := fs.Stat(h.assets, name)
	if err != nil || info.IsDir() {
		// Unknown paths without a file extension fall back to the SPA entry
		// point; missing assets are a real 404.
		if path.Ext(name) != "" {
			http.NotFound(w, r)
			return
		}
		name = "index.html"
		if _, err := fs.Stat(h.assets, name); err != nil {
			servePlaceholder(w)
			return
		}
	}

	setSecurityHeaders(w)
	if strings.HasPrefix(name, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}

	req := r.Clone(r.Context())
	req.URL.Path = "/" + name
	if name == "index.html" {
		// http.FileServer redirects /index.html to /; serve the bytes directly.
		content, err := fs.ReadFile(h.assets, name)
		if err != nil {
			servePlaceholder(w)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(content)
		return
	}
	h.files.ServeHTTP(w, req)
}

func setSecurityHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'; object-src 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
}

func servePlaceholder(w http.ResponseWriter) {
	setSecurityHeaders(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(`<!doctype html><html><head><meta charset="utf-8"><title>Remote Controller</title></head>
<body style="font-family:system-ui;background:#0b0d12;color:#e6e8ee;display:grid;place-items:center;height:100vh;margin:0">
<div style="max-width:32rem;line-height:1.5"><h1>Web client not built</h1>
<p>The control plane is running, but this binary was built without the web client.
Run <code>make webui</code> and rebuild the control plane, or point <code>WEBUI_DIR</code> at a built client directory.</p>
<p>The JSON API is available under <code>/api/v1</code>.</p></div></body></html>`))
}
