package web

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

//go:embed static
var staticFiles embed.FS

// staticFS is the static folder, rooted at its own top.
var staticFS, _ = fs.Sub(staticFiles, "static")

// staticVersion is a hash of every static file. It is part of each static
// URL, so a URL's content never changes and browsers may keep it for a year.
var staticVersion = hashStatic()

func hashStatic() string {
	h := sha256.New()
	fs.WalkDir(staticFS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(staticFS, p)
		if err != nil {
			return err
		}
		h.Write([]byte(p + "\x00"))
		h.Write(b)
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// assetURL is the URL of one static file.
func assetURL(name string) string { return "/static/" + staticVersion + "/" + name }

// staticTypes fixes the types the system's own table may not know.
var staticTypes = map[string]string{
	".css":   "text/css; charset=utf-8",
	".woff2": "font/woff2",
	".txt":   "text/plain; charset=utf-8",
	".md":    "text/markdown; charset=utf-8",
	".svg":   "image/svg+xml",
}

// staticHandler serves /static/<version>/<file>. Any other version is not
// found, so a stale URL never gets new content under a long cache header.
func staticHandler() http.Handler {
	files := http.FileServerFS(staticFS)
	prefix := "/static/" + staticVersion + "/"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, ok := strings.CutPrefix(r.URL.Path, prefix)
		if !ok || name == "" || strings.HasSuffix(name, "/") || !fs.ValidPath(name) {
			http.NotFound(w, r)
			return
		}
		if _, err := fs.Stat(staticFS, name); err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		if t, ok := staticTypes[path.Ext(name)]; ok {
			w.Header().Set("Content-Type", t)
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path = "/" + path.Clean(name)
		files.ServeHTTP(w, r2)
	})
}
