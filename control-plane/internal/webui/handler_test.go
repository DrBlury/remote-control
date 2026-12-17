package webui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	full := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func serve(h http.Handler, method, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}

func TestHandlerServesSPA(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "index.html", "<!doctype html><title>app</title>")
	writeFile(t, dir, "assets/app-123.js", "console.log(1)")
	writeFile(t, dir, ".gitkeep", "placeholder")
	h := Handler(dir)

	if !Available(dir) {
		t.Fatal("expected built client to be available")
	}

	for _, target := range []string{"/", "/index.html", "/agents/web-1", "/commands"} {
		rec := serve(h, http.MethodGet, target)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<title>app</title>") {
			t.Fatalf("%s: expected index.html, got %d %q", target, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Cache-Control") != "no-cache" {
			t.Fatalf("%s: index must not be cached long-term, got %q", target, rec.Header().Get("Cache-Control"))
		}
		if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "default-src 'self'") {
			t.Fatalf("%s: missing CSP", target)
		}
		if rec.Header().Get("X-Frame-Options") != "DENY" {
			t.Fatalf("%s: missing X-Frame-Options", target)
		}
	}

	rec := serve(h, http.MethodGet, "/assets/app-123.js")
	if rec.Code != http.StatusOK || rec.Body.String() != "console.log(1)" {
		t.Fatalf("asset: got %d %q", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("hashed assets should be immutable, got %q", rec.Header().Get("Cache-Control"))
	}

	if rec := serve(h, http.MethodGet, "/assets/missing.js"); rec.Code != http.StatusNotFound {
		t.Fatalf("missing asset: expected 404, got %d", rec.Code)
	}
	if rec := serve(h, http.MethodGet, "/.gitkeep"); rec.Code != http.StatusNotFound {
		t.Fatalf("dotfile: expected 404, got %d", rec.Code)
	}
	if rec := serve(h, http.MethodGet, "/../../etc/passwd"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "app") {
		t.Fatalf("traversal must stay inside the client directory, got %d %q", rec.Code, rec.Body.String())
	}
	if rec := serve(h, http.MethodPost, "/"); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST: expected 405, got %d", rec.Code)
	}
}

func TestHandlerPlaceholderWhenNotBuilt(t *testing.T) {
	dir := t.TempDir()
	if Available(dir) {
		t.Fatal("empty directory must not count as a built client")
	}
	rec := serve(Handler(dir), http.MethodGet, "/agents")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "make webui") {
		t.Fatalf("expected placeholder, got %d %q", rec.Code, rec.Body.String())
	}
}
