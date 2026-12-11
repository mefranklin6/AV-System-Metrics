package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

// defaultWebDir is where the image keeps the Monitoring Dashboard's web
// build. WEB_DIR overrides it for development.
const defaultWebDir = "/app/web"

// webAppCSP lets the Flutter web build run and nothing else: every request
// stays on this origin. 'wasm-unsafe-eval' compiles the rendering engine's
// WebAssembly and does not allow JavaScript eval; Flutter adds style
// elements at run time, hence 'unsafe-inline' for styles only.
const webAppCSP = "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; " +
	"style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self'; " +
	"connect-src 'self'; worker-src 'self' blob:; manifest-src 'self'; object-src 'none'; " +
	"base-uri 'self'; frame-ancestors 'none'; form-action 'none'"

// webApp serves the dashboard's static files. The file list and each file's
// ETag (a content digest) are read once at startup, so a request can only
// reach a file that was in the build, and browsers revalidate cheaply after
// an image update even though Flutter's file names do not change.
type webApp struct {
	fsys  fs.FS
	files map[string]webFile // by URL path; "/" is index.html
}

type webFile struct {
	name string // path within fsys
	etag string
}

// loadWebApp indexes the build in fsys. It returns nil, and no error, when
// there is no index.html: the image was built without the dashboard.
func loadWebApp(fsys fs.FS) (*webApp, error) {
	if _, err := fs.Stat(fsys, "index.html"); err != nil {
		return nil, nil
	}
	app := &webApp{fsys: fsys, files: map[string]webFile{}}
	err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasPrefix(d.Name(), ".") && name != "." {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil // directories are walked; links and devices are never served
		}
		etag, err := fileDigest(fsys, name)
		if err != nil {
			return err
		}
		app.files["/"+name] = webFile{name: name, etag: etag}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the dashboard web build: %w", err)
	}
	app.files["/"] = app.files["/index.html"]
	return app, nil
}

func fileDigest(fsys fs.FS, name string) (string, error) {
	f, err := fsys.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return `"` + hex.EncodeToString(h.Sum(nil)[:16]) + `"`, nil
}

// has reports whether path is a file of the build.
func (a *webApp) has(urlPath string) bool {
	if a == nil {
		return false
	}
	_, ok := a.files[urlPath]
	return ok
}

// serve writes one file. ServeContent answers HEAD, ranges and
// If-None-Match; the content type comes from the file extension.
func (a *webApp) serve(w http.ResponseWriter, r *http.Request) {
	file := a.files[r.URL.Path]
	f, err := a.fsys.Open(file.name)
	if err != nil {
		writeError(w, http.StatusNotFound, codeNotFound, "Not found.")
		return
	}
	defer f.Close()
	content, ok := f.(io.ReadSeeker)
	if !ok {
		writeError(w, http.StatusInternalServerError, codeInternal, "The file cannot be read.")
		return
	}
	h := w.Header()
	h.Set("Content-Security-Policy", webAppCSP)
	// Revalidate every time: the ETag makes that a 304 unless the image
	// changed.
	h.Set("Cache-Control", "no-cache")
	h.Set("ETag", file.etag)
	http.ServeContent(w, r, path.Base(file.name), time.Time{}, content)
}
