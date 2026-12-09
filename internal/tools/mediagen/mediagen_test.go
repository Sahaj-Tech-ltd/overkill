package mediagen

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
)

const testKey = "test-fal-key-123"

// fakeFal emulates fal's queue API: submit → IN_QUEUE → IN_PROGRESS →
// COMPLETED → result pointing at a media file it also serves.
type fakeFal struct {
	t        *testing.T
	srv      *httptest.Server
	mu       sync.Mutex
	payload  map[string]any
	model    string
	auth     []string
	statuses []string // returned in order; the last repeats
	polls    int
	cancels  int
	result   func(base string) any
	failure  string // COMPLETED with this error
	// submitStatus/submitBody override the submit response.
	submitStatus int
	submitBody   string
	statusURL    string // overrides status_url in the submit response
	media        []byte
}

func newFakeFal(t *testing.T) *fakeFal {
	f := &fakeFal{t: t, statuses: []string{"IN_QUEUE", "IN_PROGRESS", "COMPLETED"}, media: []byte("FAKE-MEDIA-BYTES")}
	f.result = func(base string) any {
		return map[string]any{"video": map[string]any{"url": base + "/media/clip.mp4", "content_type": "video/mp4"}}
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeFal) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	base := f.srv.URL
	if strings.HasPrefix(r.URL.Path, "/media/") {
		if r.Header.Get("Authorization") != "" {
			f.t.Errorf("media download must not carry the API key")
		}
		w.Header().Set("Content-Type", "video/mp4")
		_, _ = w.Write(f.media)
		return
	}
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	switch {
	case r.Method == http.MethodPost:
		f.model = strings.TrimPrefix(r.URL.Path, "/")
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &f.payload)
		if f.submitStatus != 0 {
			w.WriteHeader(f.submitStatus)
			_, _ = io.WriteString(w, f.submitBody)
			return
		}
		parts := strings.SplitN(f.model, "/", 3)
		app := parts[0] + "/" + parts[1]
		statusURL := base + "/" + app + "/requests/req-1/status"
		if f.statusURL != "" {
			statusURL = f.statusURL
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"request_id":   "req-1",
			"status_url":   statusURL,
			"response_url": base + "/" + app + "/requests/req-1",
			"cancel_url":   base + "/" + app + "/requests/req-1/cancel",
		})
	case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/requests/req-1/cancel"):
		f.cancels++
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, `{"status":"CANCELLATION_REQUESTED"}`)
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/requests/req-1/status"):
		if strings.Count(strings.TrimPrefix(r.URL.Path, "/"), "/") != 4 {
			w.WriteHeader(http.StatusMethodNotAllowed) // fal rejects endpoint subpaths here
			return
		}
		i := f.polls
		if i >= len(f.statuses) {
			i = len(f.statuses) - 1
		}
		f.polls++
		st := map[string]any{"status": f.statuses[i]}
		if f.statuses[i] == "COMPLETED" {
			if f.failure != "" {
				st["error"] = f.failure
				st["error_type"] = "runner_error"
			}
		} else {
			w.WriteHeader(http.StatusAccepted)
		}
		_ = json.NewEncoder(w).Encode(st)
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/requests/req-1"):
		_ = json.NewEncoder(w).Encode(f.result(base))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func testCfg(f *fakeFal, outDir string) config.MediaGenConfig {
	return config.MediaGenConfig{
		FalKey:            testKey,
		QueueURL:          f.srv.URL,
		VideoModel:        "fal-ai/test-video/v1/text-to-video",
		ImageToVideoModel: "fal-ai/test-video/v1/image-to-video",
		MusicModel:        "fal-ai/test-music/text-to-audio",
		OutputDir:         outDir,
	}
}

func fastClient(c *client) {
	c.pollStart = time.Millisecond
	c.pollMax = 5 * time.Millisecond
	c.insecureMedia = true
	c.download = http.DefaultClient
	c.getenv = func(string) string { return "" }
}

func TestGenerateVideoHappyPath(t *testing.T) {
	f := newFakeFal(t)
	out := t.TempDir()
	tool := NewVideoTool(testCfg(f, out), "")
	fastClient(tool.c)
	raw, err := tool.Execute(context.Background(), json.RawMessage(`{"prompt":"a red fox in snow","duration_seconds":5,"aspect_ratio":"9:16"}`))
	if err != nil {
		t.Fatal(err)
	}
	var res Output
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(res.Path)
	if err != nil || string(data) != "FAKE-MEDIA-BYTES" {
		t.Fatalf("saved file %q: %v %q", res.Path, err, data)
	}
	if filepath.Dir(res.Path) != out || filepath.Ext(res.Path) != ".mp4" {
		t.Fatalf("unexpected path %s", res.Path)
	}
	if res.URL != f.srv.URL+"/media/clip.mp4" || res.RequestID != "req-1" || res.Model != "fal-ai/test-video/v1/text-to-video" || res.Prompt != "a red fox in snow" {
		t.Fatalf("output %+v", res)
	}
	if f.model != "fal-ai/test-video/v1/text-to-video" {
		t.Fatalf("submitted to %q", f.model)
	}
	if f.payload["prompt"] != "a red fox in snow" || f.payload["duration"] != "5" || f.payload["aspect_ratio"] != "9:16" {
		t.Fatalf("payload %+v", f.payload)
	}
	if f.polls != 3 {
		t.Fatalf("want 3 status polls (IN_QUEUE, IN_PROGRESS, COMPLETED), got %d", f.polls)
	}
	for _, a := range f.auth {
		if a != "Key "+testKey {
			t.Fatalf("auth header %q", a)
		}
	}
}

func TestGenerateVideoFromImage(t *testing.T) {
	f := newFakeFal(t)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "frame.png"), []byte("\x89PNG fake"), 0o600); err != nil {
		t.Fatal(err)
	}
	tool := NewVideoTool(testCfg(f, t.TempDir()), root)
	fastClient(tool.c)
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"prompt":"zoom in","image_path":"frame.png","aspect_ratio":"1:1"}`)); err != nil {
		t.Fatal(err)
	}
	if f.model != "fal-ai/test-video/v1/image-to-video" {
		t.Fatalf("image-to-video should use the image model, got %q", f.model)
	}
	img, _ := f.payload["start_image_url"].(string)
	if !strings.HasPrefix(img, "data:image/png;base64,") {
		t.Fatalf("start image not sent as data URI: %q", img)
	}
	if _, ok := f.payload["aspect_ratio"]; ok {
		t.Fatal("aspect_ratio is text-to-video only")
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"prompt":"x","image_path":"notes.txt"}`)); err == nil || !strings.Contains(err.Error(), "image_path") {
		t.Fatalf("non-image path should be refused, got %v", err)
	}
}

func TestGenerateMusicHappyPath(t *testing.T) {
	f := newFakeFal(t)
	f.result = func(base string) any {
		return map[string]any{"audio": map[string]any{"url": base + "/media/track", "content_type": "audio/wav"}, "seed": 7}
	}
	tool := NewMusicTool(testCfg(f, t.TempDir()))
	fastClient(tool.c)
	raw, err := tool.Execute(context.Background(), json.RawMessage(`{"prompt":"lofi beat","duration_seconds":30}`))
	if err != nil {
		t.Fatal(err)
	}
	var res Output
	_ = json.Unmarshal(raw, &res)
	if filepath.Ext(res.Path) != ".wav" || res.Model != "fal-ai/test-music/text-to-audio" {
		t.Fatalf("output %+v", res)
	}
	if f.payload["seconds_total"] != float64(30) {
		t.Fatalf("payload %+v", f.payload)
	}
}

func TestMissingKey(t *testing.T) {
	f := newFakeFal(t)
	cfg := testCfg(f, t.TempDir())
	cfg.FalKey = ""
	for _, tool := range []interface {
		Execute(context.Context, json.RawMessage) (json.RawMessage, error)
	}{NewVideoTool(cfg, ""), NewMusicTool(cfg)} {
		switch x := tool.(type) {
		case *VideoTool:
			fastClient(x.c)
		case *MusicTool:
			fastClient(x.c)
		}
		_, err := tool.Execute(context.Background(), json.RawMessage(`{"prompt":"hi"}`))
		if err == nil || !strings.Contains(err.Error(), "FAL_KEY") || !strings.Contains(err.Error(), "fal_key") {
			t.Fatalf("want a clear missing-key error, got %v", err)
		}
	}
	if len(f.auth) != 0 {
		t.Fatal("no request may be sent without a key")
	}
	// The environment variable is honoured.
	v := NewVideoTool(cfg, "")
	fastClient(v.c)
	v.c.getenv = func(k string) string {
		if k == "FAL_KEY" {
			return "env-key"
		}
		return ""
	}
	if _, err := v.Execute(context.Background(), json.RawMessage(`{"prompt":"hi"}`)); err != nil {
		t.Fatal(err)
	}
	if f.auth[0] != "Key env-key" {
		t.Fatalf("auth %q", f.auth[0])
	}
}

func TestFailedRequestReportsError(t *testing.T) {
	f := newFakeFal(t)
	f.failure = "content policy violation"
	tool := NewVideoTool(testCfg(f, t.TempDir()), "")
	fastClient(tool.c)
	_, err := tool.Execute(context.Background(), json.RawMessage(`{"prompt":"x"}`))
	if err == nil || !strings.Contains(err.Error(), "content policy violation") || !strings.Contains(err.Error(), "req-1") {
		t.Fatalf("got %v", err)
	}
}

func TestSubmitHTTPErrorIsRedacted(t *testing.T) {
	f := newFakeFal(t)
	f.submitStatus = http.StatusUnauthorized
	f.submitBody = `{"detail":"Invalid key ` + testKey + `"}`
	tool := NewMusicTool(testCfg(f, t.TempDir()))
	fastClient(tool.c)
	_, err := tool.Execute(context.Background(), json.RawMessage(`{"prompt":"x"}`))
	if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "Invalid key") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error(), testKey) {
		t.Fatalf("error leaks the key: %v", err)
	}
}

func TestTimeoutCancelsRequest(t *testing.T) {
	f := newFakeFal(t)
	f.statuses = []string{"IN_QUEUE"}
	tool := NewVideoTool(testCfg(f, t.TempDir()), "")
	fastClient(tool.c)
	tool.c.timeoutOverride = 150 * time.Millisecond
	start := time.Now()
	_, err := tool.Execute(context.Background(), json.RawMessage(`{"prompt":"x"}`))
	if err == nil || !strings.Contains(err.Error(), "timed out") || !strings.Contains(err.Error(), "req-1") {
		t.Fatalf("got %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("timeout not honoured: %s", time.Since(start))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cancels != 1 {
		t.Fatalf("want one cancel request, got %d", f.cancels)
	}
	if f.polls < 2 {
		t.Fatalf("expected repeated polling, got %d", f.polls)
	}
}

func TestForeignStatusURLIsNotTrusted(t *testing.T) {
	var foreignHits int
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		foreignHits++
		_, _ = io.WriteString(w, `{"status":"COMPLETED"}`)
	}))
	defer foreign.Close()
	f := newFakeFal(t)
	f.statusURL = foreign.URL + "/steal"
	tool := NewVideoTool(testCfg(f, t.TempDir()), "")
	fastClient(tool.c)
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"prompt":"x"}`)); err != nil {
		t.Fatal(err)
	}
	if foreignHits != 0 {
		t.Fatal("API key was sent to a host other than the queue")
	}
	if f.polls != 3 {
		t.Fatalf("fallback status URL (owner/app only) not used: %d polls", f.polls)
	}
}

func TestDefaultDownloadRefusesNonPublicURLs(t *testing.T) {
	f := newFakeFal(t)
	tool := NewVideoTool(testCfg(f, t.TempDir()), "")
	fastClient(tool.c)
	tool.c.insecureMedia = false
	tool.c.download = nil
	_, err := tool.Execute(context.Background(), json.RawMessage(`{"prompt":"x"}`))
	if err == nil || !strings.Contains(err.Error(), "public HTTPS") {
		t.Fatalf("http://127.0.0.1 media must be refused by the default downloader, got %v", err)
	}
}

func TestDefaultsComeFromConfig(t *testing.T) {
	d := config.Default().MediaGen
	if d.VideoModel != config.DefaultFalVideoModel || d.MusicModel != config.DefaultFalMusicModel || d.ImageToVideoModel != config.DefaultFalImageToVideoModel || d.TimeoutSeconds != 600 || d.QueueURL != "https://queue.fal.run" {
		t.Fatalf("defaults %+v", d)
	}
	c := newClient(config.MediaGenConfig{})
	if c.timeout() != 10*time.Minute || c.queueURL() != config.DefaultFalQueueURL {
		t.Fatal("empty config must fall back to the config defaults")
	}
	if got := c.requestURL("fal-ai/kling-video/v3/pro/text-to-video", "abc", "/status"); got != "https://queue.fal.run/fal-ai/kling-video/requests/abc/status" {
		t.Fatalf("status URL %s", got)
	}
}
