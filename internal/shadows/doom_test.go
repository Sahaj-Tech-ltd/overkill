package shadows

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestServeDoomAssets checks the routes the desktop opens on the
// desktop-server's loopback origin.
func TestServeDoomAssets(t *testing.T) {
	mux := http.NewServeMux()
	ServeDoomAssets(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	if missing := MissingPlayerFiles(); len(missing) > 0 {
		t.Fatalf("js-dos player files missing: %v", missing)
	}
	page := string(DoomPage())
	for _, want := range []string{`src="/shadows/js-dos.js"`, `href="/shadows/js-dos.css"`, `pathPrefix: "/shadows/"`, `backend: "dosbox"`, `noCloud: true`} {
		if !strings.Contains(page, want) {
			t.Errorf("DOOM page lacks %s", want)
		}
	}
	for path, wantType := range map[string]string{
		"/doom":                               "text/html",
		"/shadows/js-dos.js":                  "javascript",
		"/shadows/js-dos.css":                 "text/css",
		"/shadows/emulators.js":               "javascript",
		"/shadows/wdosbox.js":                 "javascript",
		"/shadows/wdosbox.wasm":               "application/wasm",
		"/shadows/wlibzip.js":                 "javascript",
		"/shadows/wlibzip.wasm":               "application/wasm",
		"/shadows/doom.jsdos":                 "",
		"/shadows/LICENSE-js-dos-GPL-2.0.txt": "text/plain",
	} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || len(body) == 0 {
			t.Fatalf("GET %s: status %d, %d bytes", path, resp.StatusCode, len(body))
		}
		if got := resp.Header.Get("Content-Type"); !strings.Contains(got, wantType) {
			t.Errorf("GET %s: Content-Type %q, want %q", path, got, wantType)
		}
	}
}
