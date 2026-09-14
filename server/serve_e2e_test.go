package server

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Accept headers as browsers send them:
//   - navigationAccept: address bar, reload, bookmark, link, crawler
//   - resourceAccept:   <script>, <link>, <img>, fetch(), curl
const (
	navigationAccept = "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8"
	resourceAccept   = "*/*"
)

const (
	spaIndexBody = "SPA-INDEX"
	notFoundBody = "404 Not Found"
)

// TestE2E boots the real server over real HTTP against a Vite style SPA build and
// checks the contract a SPA frontend depends on - most importantly the HTML5
// browser history fallback - plus the cache policy that keeps a deployed build in
// sync with what browsers already have.
func TestE2E(t *testing.T) {
	dist := newSPADist(t)

	// A SPA is served either at the root or under a base path (the admin deploys
	// under /adminTfjkdSjdsk), so the whole matrix runs for both topologies.
	for _, prefix := range []string{"/", "/adminTfjkdSjdsk"} {
		t.Run("prefix="+prefix, func(t *testing.T) {
			srv := startTestServer(t, prefix, dist)

			t.Run("browser history fallback", func(t *testing.T) {
				runCases(t, srv, historyFallbackCases())
			})

			t.Run("static files", func(t *testing.T) {
				runCases(t, srv, staticFileCases())
			})

			t.Run("missing static files are 404", func(t *testing.T) {
				runCases(t, srv, missingAssetCases())
			})

			t.Run("non navigation requests keep previous behavior", func(t *testing.T) {
				runCases(t, srv, nonNavigationCases())
			})

			t.Run("the document revalidates", func(t *testing.T) {
				assertRevalidates(t, srv)
			})
		})
	}
}

// TestE2EAgainstDeployment runs the same contract against an already deployed site
// instead of a fixture, which is what to run before and after rolling out a new
// serve image:
//
//	SERVE_E2E_BASE_URL=https://mp-test.yss.yestargroup.com/adminTfjkdSjdsk \
//	  go test ./server/ -run Deployment -v
func TestE2EAgainstDeployment(t *testing.T) {
	base := strings.TrimSuffix(os.Getenv("SERVE_E2E_BASE_URL"), "/")
	if base == "" {
		t.Skip("set SERVE_E2E_BASE_URL to verify a deployment")
	}

	client := &http.Client{Timeout: 15 * time.Second}

	t.Run("deep link returns the document", func(t *testing.T) {
		res, body := doRequest(t, client, base+"/__serve_e2e_missing_route__", navigationAccept)

		if res.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200", res.StatusCode)
		}

		if contentType := res.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "text/html") {
			t.Errorf("Content-Type = %q, want text/html", contentType)
		}

		if cacheControl := res.Header.Get("Cache-Control"); !strings.Contains(cacheControl, "no-cache") {
			t.Errorf("Cache-Control = %q, want it to contain no-cache (stale documents are the bug this guards)", cacheControl)
		}

		if strings.TrimSpace(body) == "" {
			t.Error("body is empty, want the SPA document")
		}
	})

	t.Run("missing asset is 404", func(t *testing.T) {
		for _, p := range []string{"/assets/__serve_e2e_missing__.js", "/__serve_e2e_missing__.png"} {
			res, body := doRequest(t, client, base+p, resourceAccept)

			if res.StatusCode != http.StatusNotFound {
				t.Errorf("GET %s status = %d, want 404 (old builds answer 200 + the document)", p, res.StatusCode)
			}

			if contentType := res.Header.Get("Content-Type"); strings.HasPrefix(contentType, "application/javascript") {
				t.Errorf("GET %s Content-Type = %q, want an error, not a script", p, contentType)
			}

			if strings.Contains(body, "<div id=\"app\">") && res.StatusCode != http.StatusOK {
				t.Errorf("GET %s returned the SPA document with status %d", p, res.StatusCode)
			}
		}
	})
}

type e2eCase struct {
	name string
	// path is relative to the base URL (the mount prefix is added by the server).
	path   string
	accept string

	wantStatus int
	// wantType is matched as a prefix of Content-Type; empty means "do not check".
	wantType string
	// wantBody must be contained in the body; empty means "do not check".
	wantBody string
	// wantNotBody must NOT be contained in the body.
	wantNotBody string
	// wantCacheControl is the exact expected Cache-Control; empty means the header
	// must be absent.
	wantCacheControl string
}

// historyFallbackCases is the core contract: a SPA using HTML5 browser history
// must receive the document for every navigation, no matter how the route looks.
func historyFallbackCases() []e2eCase {
	return []e2eCase{
		{name: "document root", path: "/", accept: navigationAccept, wantStatus: 200, wantType: "text/html", wantBody: spaIndexBody, wantCacheControl: noCache},
		{name: "explicit index.html", path: "/index.html", accept: navigationAccept, wantStatus: 200, wantType: "text/html", wantBody: spaIndexBody, wantCacheControl: noCache},
		{name: "route", path: "/users", accept: navigationAccept, wantStatus: 200, wantType: "text/html", wantBody: spaIndexBody, wantCacheControl: noCache},
		{name: "nested route", path: "/users/123/profile", accept: navigationAccept, wantStatus: 200, wantType: "text/html", wantBody: spaIndexBody, wantCacheControl: noCache},
		{name: "route with dot in an earlier segment", path: "/v1.2/orders", accept: navigationAccept, wantStatus: 200, wantType: "text/html", wantBody: spaIndexBody, wantCacheControl: noCache},
		{name: "route with a dot in the last segment", path: "/user/john.doe", accept: navigationAccept, wantStatus: 200, wantType: "text/html", wantBody: spaIndexBody, wantCacheControl: noCache},
		{name: "route that looks like a file", path: "/files/report.pdf", accept: navigationAccept, wantStatus: 200, wantType: "text/html", wantBody: spaIndexBody, wantCacheControl: noCache},
		{name: "route under an assets segment", path: "/assets/list", accept: navigationAccept, wantStatus: 200, wantType: "text/html", wantBody: spaIndexBody, wantCacheControl: noCache},
		{name: "route with a query string", path: "/settings?tab=profile", accept: navigationAccept, wantStatus: 200, wantType: "text/html", wantBody: spaIndexBody, wantCacheControl: noCache},
		{name: "navigation to a missing asset still gets the document", path: "/assets/index-OLD.js", accept: navigationAccept, wantStatus: 200, wantType: "text/html", wantBody: spaIndexBody, wantCacheControl: noCache},
	}
}

func staticFileCases() []e2eCase {
	immutable := "public, max-age=31536000, immutable"

	return []e2eCase{
		{name: "hashed js", path: "/assets/index-BKwDZG2i.js", accept: resourceAccept, wantStatus: 200, wantType: "application/javascript", wantBody: "console.log", wantCacheControl: immutable},
		{name: "hashed css with a digit free hash", path: "/assets/index-CQzWhgwy.css", accept: resourceAccept, wantStatus: 200, wantType: "text/css", wantBody: "color:red", wantCacheControl: immutable},
		{name: "favicon", path: "/favicon.ico", accept: resourceAccept, wantStatus: 200, wantType: "image/x-icon", wantBody: "ICODATA"},
		{name: "unhashed image", path: "/logo.png", accept: resourceAccept, wantStatus: 200, wantType: "image/png", wantBody: "PNGDATA"},
		{name: "manifest", path: "/manifest.json", accept: resourceAccept, wantStatus: 200, wantType: "application/json", wantBody: "{}"},
	}
}

// missingAssetCases is the regression that started all of this: a missing asset
// used to be answered with 200 + the SPA document, so browsers refused the module
// script (MIME text/html is not JavaScript) and showed a blank page.
func missingAssetCases() []e2eCase {
	return []e2eCase{
		{name: "missing hashed js", path: "/assets/index-OLD.js", accept: resourceAccept, wantStatus: 404, wantType: "text/plain", wantBody: notFoundBody, wantNotBody: spaIndexBody},
		{name: "missing hashed js with cache buster", path: "/assets/index-OLD.js?v=2", accept: resourceAccept, wantStatus: 404, wantType: "text/plain", wantBody: notFoundBody, wantNotBody: spaIndexBody},
		{name: "missing hashed css", path: "/assets/index-OLD.css", accept: resourceAccept, wantStatus: 404, wantType: "text/plain", wantBody: notFoundBody, wantNotBody: spaIndexBody},
		{name: "missing css", path: "/css/missing.css", accept: resourceAccept, wantStatus: 404, wantType: "text/plain", wantBody: notFoundBody, wantNotBody: spaIndexBody},
		{name: "missing png", path: "/img/missing.png", accept: resourceAccept, wantStatus: 404, wantType: "text/plain", wantBody: notFoundBody, wantNotBody: spaIndexBody},
		{name: "missing jpeg", path: "/img/missing.jpeg", accept: resourceAccept, wantStatus: 404, wantType: "text/plain", wantBody: notFoundBody, wantNotBody: spaIndexBody},
		{name: "missing font", path: "/fonts/missing.woff2", accept: resourceAccept, wantStatus: 404, wantType: "text/plain", wantBody: notFoundBody, wantNotBody: spaIndexBody},
		{name: "missing ico", path: "/favicon-missing.ico", accept: resourceAccept, wantStatus: 404, wantType: "text/plain", wantBody: notFoundBody, wantNotBody: spaIndexBody},
	}
}

// nonNavigationCases guards the requests that are not navigations and not assets:
// curl, probes and scripts asking for an extensionless path keep the old 200.
func nonNavigationCases() []e2eCase {
	return []e2eCase{
		{name: "probe", path: "/healthz", accept: resourceAccept, wantStatus: 200, wantType: "text/html", wantBody: spaIndexBody, wantCacheControl: noCache},
		{name: "unknown extensionless path", path: "/some/missing/route", accept: resourceAccept, wantStatus: 200, wantType: "text/html", wantBody: spaIndexBody, wantCacheControl: noCache},
	}
}

func runCases(t *testing.T, srv *testServer, cases []e2eCase) {
	t.Helper()

	client := &http.Client{Timeout: 5 * time.Second}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			res, body := doRequest(t, client, srv.base+tt.path, tt.accept)

			if res.StatusCode != tt.wantStatus {
				t.Errorf("GET %s (Accept: %s) status = %d, want %d", tt.path, tt.accept, res.StatusCode, tt.wantStatus)
			}

			if tt.wantType != "" {
				if contentType := res.Header.Get("Content-Type"); !strings.HasPrefix(contentType, tt.wantType) {
					t.Errorf("GET %s Content-Type = %q, want prefix %q", tt.path, contentType, tt.wantType)
				}
			}

			if tt.wantBody != "" && !strings.Contains(body, tt.wantBody) {
				t.Errorf("GET %s body = %q, want it to contain %q", tt.path, body, tt.wantBody)
			}

			if tt.wantNotBody != "" && strings.Contains(body, tt.wantNotBody) {
				t.Errorf("GET %s body contains %q, want it not to", tt.path, tt.wantNotBody)
			}

			cacheControl := res.Header.Get("Cache-Control")
			if cacheControl != tt.wantCacheControl {
				t.Errorf("GET %s Cache-Control = %q, want %q", tt.path, cacheControl, tt.wantCacheControl)
			}
		})
	}
}

// assertRevalidates checks that no-cache documents are cheap: the second request
// revalidates against Last-Modified and gets a 304 instead of a new body.
func assertRevalidates(t *testing.T, srv *testServer) {
	t.Helper()

	client := &http.Client{Timeout: 5 * time.Second}

	res, _ := doRequest(t, client, srv.base+"/", navigationAccept)
	lastModified := res.Header.Get("Last-Modified")
	if lastModified == "" {
		t.Fatalf("GET %s/ has no Last-Modified, cannot revalidate", srv.base)
	}

	req, err := http.NewRequest(http.MethodGet, srv.base+"/", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Accept", navigationAccept)
	req.Header.Set("If-Modified-Since", lastModified)

	res, err = client.Do(req)
	if err != nil {
		t.Fatalf("conditional request: %v", err)
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusNotModified {
		t.Errorf("conditional GET / status = %d, want 304", res.StatusCode)
	}
}

type testServer struct {
	base string
}

func startTestServer(t *testing.T, prefix, dir string) *testServer {
	t.Helper()

	port := freePort(t)
	base := fmt.Sprintf("http://127.0.0.1:%d%s", port, strings.TrimSuffix(prefix, "/"))

	// Serve blocks until the process exits and has no shutdown API; the test only
	// needs it listening.
	go func() {
		_ = Serve(&Config{Port: int64(port), Prefix: prefix, Dir: dir})
	}()

	waitUntilReady(t, base)

	return &testServer{base: base}
}

// newSPADist writes a realistic Vite style build to a temporary directory.
func newSPADist(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()

	writeFile(t, filepath.Join(dir, "index.html"), `<!DOCTYPE html><html><head><title>spa</title></head><body><div id="app">`+spaIndexBody+`</div></body></html>`)
	writeFile(t, filepath.Join(dir, "assets", "index-BKwDZG2i.js"), "console.log('v1')")
	writeFile(t, filepath.Join(dir, "assets", "index-CQzWhgwy.css"), "body{color:red}")
	writeFile(t, filepath.Join(dir, "favicon.ico"), "ICODATA")
	writeFile(t, filepath.Join(dir, "logo.png"), "PNGDATA")
	writeFile(t, filepath.Join(dir, "manifest.json"), "{}")

	return dir
}

func doRequest(t *testing.T, client *http.Client, url, accept string) (*http.Response, string) {
	t.Helper()

	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("new request %s: %v", url, err)
	}
	req.Header.Set("Accept", accept)

	res, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer res.Body.Close()

	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read body of %s: %v", url, err)
	}

	return res, string(body)
}

func writeFile(t *testing.T, name, content string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(name), err)
	}

	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func freePort(t *testing.T) int {
	t.Helper()

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("find free port: %v", err)
	}
	defer lis.Close()

	return lis.Addr().(*net.TCPAddr).Port
}

func waitUntilReady(t *testing.T, base string) {
	t.Helper()

	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(15 * time.Second)

	for time.Now().Before(deadline) {
		res, err := client.Get(base + "/")
		if err == nil {
			res.Body.Close()
			return
		}

		time.Sleep(50 * time.Millisecond)
	}

	t.Fatalf("server at %s did not become ready", base)
}
