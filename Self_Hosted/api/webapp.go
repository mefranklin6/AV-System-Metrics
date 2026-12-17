package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"sort"
	"strings"
	"time"
)

// defaultWebDir is where the image keeps the web apps: the Monitoring
// Dashboard's build at the top (served only with ENABLE_DASHBOARD=true) and
// the Metrics Visualizer's build in visualizer/. WEB_DIR overrides it for
// development.
const defaultWebDir = "/app/web"

// webAppCSP lets the Flutter web build run and nothing else: every request
// stays on this origin. 'wasm-unsafe-eval' compiles the rendering engine's
// WebAssembly and does not allow JavaScript eval; Flutter adds style
// elements at run time, hence 'unsafe-inline' for styles only.
const webAppCSP = "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; " +
	"style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self'; " +
	"connect-src 'self'; worker-src 'self' blob:; manifest-src 'self'; object-src 'none'; " +
	"base-uri 'self'; frame-ancestors 'none'; form-action 'none'"

// webApp serves the web apps' static files. The file list and each file's
// ETag (a content digest) are read once at startup, so a request can only
// reach a file that was in a build, and browsers revalidate cheaply after
// an image update even though Flutter's file names do not change.
type webApp struct {
	fsys  fs.FS
	files map[string]webFile // by URL path; "/x/" is x/index.html
	apps  []string           // URL paths of the folders with an index.html
}

type webFile struct {
	name     string // path within fsys
	etag     string
	redirect string // "/x" redirects to "/x/" so the app's relative URLs work
}

// loadWebApp indexes the builds in fsys. It returns nil, and no error, when
// there is no file to serve: the image was built without the web apps.
func loadWebApp(fsys fs.FS) (*webApp, error) {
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
		return nil, fmt.Errorf("read the web app builds: %w", err)
	}
	if len(app.files) == 0 {
		return nil, nil
	}
	for urlPath := range app.files {
		if dir, ok := strings.CutSuffix(urlPath, "/index.html"); ok {
			app.apps = append(app.apps, dir+"/")
		}
	}
	sort.Strings(app.apps)
	for _, dir := range app.apps {
		app.files[dir] = app.files[dir+"index.html"]
		if dir != "/" {
			app.files[strings.TrimSuffix(dir, "/")] = webFile{redirect: dir}
		}
	}
	return app, nil
}

// withoutDashboard returns the apps in their own folders (the visualizer)
// without the build at the top, the Monitoring Dashboard. It returns nil
// when nothing is left to serve.
func (a *webApp) withoutDashboard() *webApp {
	if a == nil {
		return nil
	}
	kept := &webApp{fsys: a.fsys, files: map[string]webFile{}}
	for _, dir := range a.apps {
		if dir != "/" {
			kept.apps = append(kept.apps, dir)
		}
	}
	for urlPath, file := range a.files {
		for _, dir := range kept.apps {
			if strings.HasPrefix(urlPath, dir) || urlPath == strings.TrimSuffix(dir, "/") {
				kept.files[urlPath] = file
				break
			}
		}
	}
	if len(kept.files) == 0 {
		return nil
	}
	return kept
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
	if file.redirect != "" {
		w.Header().Set("Cache-Control", "no-cache")
		http.Redirect(w, r, file.redirect, http.StatusMovedPermanently)
		return
	}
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
