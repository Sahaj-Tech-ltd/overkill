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

	for path, wantType := range map[string]string{
		"/doom":                 "text/html",
		"/shadows/wdosbox.js":   "javascript",
		"/shadows/wdosbox.wasm": "application/wasm",
		"/shadows/doom.jsdos":   "",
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
