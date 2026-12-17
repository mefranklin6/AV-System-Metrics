package main

import (
	"io/fs"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"testing/fstest"
)

func testWebBuild() fstest.MapFS {
	return fstest.MapFS{
		"index.html":                 {Data: []byte("<!DOCTYPE html><html lang=\"en\"><title>AV Monitoring Dashboard</title></html>")},
		"main.dart.js":               {Data: []byte("console.log('dashboard');")},
		"canvaskit/canvaskit.wasm":   {Data: []byte("\x00asm\x01\x00\x00\x00")},
		"assets/FontManifest.json":   {Data: []byte("[]")},
		".last_build_id":             {Data: []byte("x")},
		".well-known/secret.txt":     {Data: []byte("x")},
		"assets/link.js":             {Data: []byte("x"), Mode: fs.ModeSymlink},
		"api/v1/info":                {Data: []byte("not the API")},
		"api/v1/other":               {Data: []byte("not the API")},
		"assets/fonts/Roboto-1.ttf":  {Data: []byte("font")},
		"assets/packages/x/data.bin": {Data: []byte{1, 2, 3}},
		"visualizer/index.html":      {Data: []byte("<!DOCTYPE html><html lang=\"en\"><title>AV Metrics Visualizer</title></html>")},
		"visualizer/main.dart.js":    {Data: []byte("console.log('visualizer');")},
	}
}

func newWebTestServer(t *testing.T, cfg config) *server {
	t.Helper()
	web, err := loadWebApp(testWebBuild())
	if err != nil || web == nil {
		t.Fatalf("loadWebApp = %v, %v", web, err)
	}
	s := newTestServer(cfg, &fakeStore{})
	s.setWebApp(web)
	return s
}

func TestWebAppServesTheBuild(t *testing.T) {
	s := newWebTestServer(t, testConfig())

	for _, tc := range []struct{ path, contentType, body string }{
		{"/", "text/html; charset=utf-8", "<!DOCTYPE html>"},
		{"/index.html", "text/html; charset=utf-8", "<!DOCTYPE html>"},
		{"/main.dart.js", "text/javascript; charset=utf-8", "console.log"},
		{"/canvaskit/canvaskit.wasm", "application/wasm", "\x00asm"},
		{"/assets/FontManifest.json", "application/json", "[]"},
		{"/visualizer/", "text/html; charset=utf-8", "<!DOCTYPE html><html lang=\"en\"><title>AV Metrics Visualizer"},
		{"/visualizer/index.html", "text/html; charset=utf-8", "<!DOCTYPE html><html lang=\"en\"><title>AV Metrics Visualizer"},
		{"/visualizer/main.dart.js", "text/javascript; charset=utf-8", "console.log('visualizer')"},
	} {
		rec := do(t, s, http.MethodGet, tc.path)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", tc.path, rec.Code, rec.Body.String())
		}
		h := rec.Header()
		if got := h.Get("Content-Type"); got != tc.contentType {
			t.Errorf("GET %s Content-Type = %q, want %q", tc.path, got, tc.contentType)
		}
		if !strings.HasPrefix(rec.Body.String(), tc.body) {
			t.Errorf("GET %s body = %q", tc.path, rec.Body.String())
		}
		if h.Get("Content-Security-Policy") != webAppCSP || h.Get("Cache-Control") != "no-cache" ||
			h.Get("X-Content-Type-Options") != "nosniff" || h.Get("X-Frame-Options") != "DENY" ||
			h.Get("Last-Modified") != "" || !strings.HasPrefix(h.Get("ETag"), `"`) {
			t.Errorf("GET %s headers = %v", tc.path, h)
		}
	}
	if do(t, s, http.MethodGet, "/").Header().Get("ETag") != do(t, s, http.MethodGet, "/index.html").Header().Get("ETag") {
		t.Error("/ and /index.html have different ETags")
	}
	if do(t, s, http.MethodGet, "/").Header().Get("ETag") == do(t, s, http.MethodGet, "/main.dart.js").Header().Get("ETag") {
		t.Error("different files share an ETag")
	}
	if want := []string{"/", "/visualizer/"}; strings.Join(s.web.apps, " ") != strings.Join(want, " ") {
		t.Errorf("apps = %v, want %v", s.web.apps, want)
	}

	// The app's relative URLs need the trailing slash.
	rec := do(t, s, http.MethodGet, "/visualizer")
	if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/visualizer/" {
		t.Fatalf("GET /visualizer = %d %q, want a redirect to /visualizer/", rec.Code, rec.Header().Get("Location"))
	}
}

func TestWebAppRevalidatesWithETag(t *testing.T) {
	s := newWebTestServer(t, testConfig())
	etag := do(t, s, http.MethodGet, "/main.dart.js").Header().Get("ETag")
	if rec := do(t, s, http.MethodGet, "/main.dart.js", withHeader("If-None-Match", etag)); rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Fatalf("revalidation = %d %q, want 304", rec.Code, rec.Body.String())
	}
	if rec := do(t, s, http.MethodGet, "/main.dart.js", withHeader("If-None-Match", `"other"`)); rec.Code != http.StatusOK {
		t.Fatalf("changed file = %d, want 200", rec.Code)
	}
	if rec := do(t, s, http.MethodHead, "/"); rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD / = %d %q", rec.Code, rec.Body.String())
	}
}

func TestWebAppServesOnlyBuildFiles(t *testing.T) {
	s := newWebTestServer(t, testConfig())
	for _, path := range []string{
		"/nope.js",
		"/.last_build_id",
		"/.well-known/secret.txt",
		"/assets/link.js",
		"/assets/",
		"/canvaskit",
		"/../index.html",
		"/index.html/",
		"/visualizer/nope.js",
		"/visualizer/index.html/",
		"/visualizer//",
	} {
		rec := do(t, s, http.MethodGet, path)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, rec.Code)
		}
	}
	// A file in the build cannot shadow an API route.
	expectError(t, do(t, s, http.MethodGet, "/api/v1/info"), http.StatusUnauthorized, codeUnauthorized)
	expectError(t, do(t, s, http.MethodGet, "/api/v1/other", withToken(testToken)), http.StatusNotFound, codeNotFound)
	rec := do(t, s, http.MethodPost, "/")
	expectError(t, rec, http.StatusMethodNotAllowed, codeMethodNotAllowed)
	if rec.Header().Get("Allow") != allowedMethods {
		t.Errorf("Allow = %q", rec.Header().Get("Allow"))
	}
	// Other routes keep the API's own policy.
	if csp := do(t, s, http.MethodGet, "/openapi.yaml").Header().Get("Content-Security-Policy"); csp == webAppCSP {
		t.Error("the OpenAPI document got the web app's CSP")
	}
}

func TestWebAppFollowsTheDashboardAllowList(t *testing.T) {
	cfg := testConfig()
	cfg.allowedNets = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
	cfg.dashboardNets = []netip.Prefix{netip.MustParsePrefix("10.30.0.0/16")}
	s := newWebTestServer(t, cfg)

	if rec := do(t, s, http.MethodGet, "/", withRemote("10.30.1.2:4000")); rec.Code != http.StatusOK {
		t.Fatalf("dashboard network = %d, want 200", rec.Code)
	}
	// API_ALLOWED_NET is for apps with tokens; it does not get the dashboard.
	expectError(t, do(t, s, http.MethodGet, "/main.dart.js", withRemote("192.0.2.10:4000")), http.StatusForbidden, codeForbidden)
	if rec := do(t, s, http.MethodGet, "/openapi.yaml", withRemote("192.0.2.10:4000")); rec.Code != http.StatusOK {
		t.Fatalf("OpenAPI from the API network = %d, want 200", rec.Code)
	}

	// Without DASHBOARD_ALLOWED_NET, the dashboard follows API_ALLOWED_NET.
	cfg.dashboardNets = nil
	s = newWebTestServer(t, cfg)
	if rec := do(t, s, http.MethodGet, "/", withRemote("192.0.2.10:4000")); rec.Code != http.StatusOK {
		t.Fatalf("API network without a dashboard list = %d, want 200", rec.Code)
	}
	expectError(t, do(t, s, http.MethodGet, "/", withRemote("10.30.1.2:4000")), http.StatusForbidden, codeForbidden)
}

func TestWebAppVisualizerOnly(t *testing.T) {
	web, err := loadWebApp(fstest.MapFS{
		"visualizer/index.html":   {Data: []byte("<!DOCTYPE html>")},
		"visualizer/main.dart.js": {Data: []byte("x")},
	})
	if web == nil || err != nil {
		t.Fatalf("loadWebApp = %v, %v", web, err)
	}
	s := newTestServer(testConfig(), &fakeStore{})
	s.setWebApp(web)
	if rec := do(t, s, http.MethodGet, "/visualizer/"); rec.Code != http.StatusOK {
		t.Fatalf("GET /visualizer/ = %d", rec.Code)
	}
	expectError(t, do(t, s, http.MethodGet, "/"), http.StatusNotFound, codeNotFound)
}

func TestWebAppWithoutDashboard(t *testing.T) {
	web, err := loadWebApp(testWebBuild())
	if web == nil || err != nil {
		t.Fatalf("loadWebApp = %v, %v", web, err)
	}
	s := newTestServer(testConfig(), &fakeStore{})
	s.setWebApp(web.withoutDashboard())
	for _, path := range []string{"/visualizer/", "/visualizer/index.html", "/visualizer/main.dart.js"} {
		if rec := do(t, s, http.MethodGet, path); rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", path, rec.Code)
		}
	}
	if rec := do(t, s, http.MethodGet, "/visualizer"); rec.Code != http.StatusMovedPermanently {
		t.Fatalf("GET /visualizer = %d, want 301", rec.Code)
	}
	for _, path := range []string{"/", "/index.html", "/main.dart.js", "/canvaskit/canvaskit.wasm", "/assets/FontManifest.json"} {
		expectError(t, do(t, s, http.MethodGet, path), http.StatusNotFound, codeNotFound)
	}
	if rec := do(t, s, http.MethodGet, "/api/v1/info", withToken(testToken)); rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/info = %d, want 200", rec.Code)
	}
}

func TestWebAppWithoutDashboardLeavesNothing(t *testing.T) {
	web, err := loadWebApp(fstest.MapFS{"index.html": {Data: []byte("<!DOCTYPE html>")}})
	if web == nil || err != nil {
		t.Fatalf("loadWebApp = %v, %v", web, err)
	}
	if kept := web.withoutDashboard(); kept != nil {
		t.Fatalf("withoutDashboard of a dashboard-only build = %+v, want nil", kept)
	}
	if (*webApp)(nil).withoutDashboard() != nil {
		t.Fatal("withoutDashboard of nil is not nil")
	}
}

func TestWebAppAbsent(t *testing.T) {
	web, err := loadWebApp(fstest.MapFS{".last_build_id": {Data: []byte("x")}})
	if web != nil || err != nil {
		t.Fatalf("a folder without builds = %v, %v; want nil, nil", web, err)
	}
	s := newTestServer(testConfig(), &fakeStore{})
	s.setWebApp(web)
	expectError(t, do(t, s, http.MethodGet, "/"), http.StatusNotFound, codeNotFound)
	expectError(t, do(t, s, http.MethodGet, "/main.dart.js"), http.StatusNotFound, codeNotFound)
}
