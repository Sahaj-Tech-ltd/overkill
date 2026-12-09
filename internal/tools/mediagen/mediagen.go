// Package mediagen provides the generate_video and generate_music tools,
// backed by fal.ai's queue REST API:
//
//	POST {queue}/{model}                          → request_id, status_url, response_url, cancel_url
//	GET  {queue}/{owner}/{app}/requests/{id}/status → IN_QUEUE | IN_PROGRESS | COMPLETED
//	GET  {queue}/{owner}/{app}/requests/{id}        → model output (video.url / audio.url)
//	PUT  {queue}/{owner}/{app}/requests/{id}/cancel
//
// Authentication is "Authorization: Key <FAL_KEY>". The key comes from
// [media_gen] fal_key or the FAL_KEY environment variable. Model ids and the
// model-specific input field names are config values (see
// config.MediaGenConfig); the defaults live in internal/config.
package mediagen

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools/imagegen"
)

const (
	maxPromptLen     = 8192
	maxInputBytes    = 16384
	maxAPIBody       = 4 << 20
	maxMediaBytes    = 1 << 30 // 1 GiB
	maxStartImage    = 20 << 20
	defaultPollStart = 2 * time.Second
	defaultPollMax   = 15 * time.Second
)

// client holds everything both tools share.
type client struct {
	cfg  config.MediaGenConfig
	root string
	api  *http.Client
	// download fetches the generated media. Production uses the public-HTTPS
	// guarded client from imagegen; tests swap in a plain client.
	download      *http.Client
	insecureMedia bool
	pollStart     time.Duration
	pollMax       time.Duration
	getenv        func(string) string
	// timeoutOverride lets tests use sub-second deadlines.
	timeoutOverride time.Duration
}

func newClient(cfg config.MediaGenConfig) *client {
	return &client{
		cfg:       cfg,
		api:       &http.Client{Timeout: 60 * time.Second},
		pollStart: defaultPollStart,
		pollMax:   defaultPollMax,
		getenv:    os.Getenv,
	}
}

func (c *client) key() string {
	if k := strings.TrimSpace(c.cfg.FalKey); k != "" {
		return k
	}
	return strings.TrimSpace(c.getenv("FAL_KEY"))
}

func (c *client) queueURL() string {
	if q := strings.TrimRight(strings.TrimSpace(c.cfg.QueueURL), "/"); q != "" {
		return q
	}
	return config.DefaultFalQueueURL
}

func (c *client) timeout() time.Duration {
	if c.timeoutOverride > 0 {
		return c.timeoutOverride
	}
	if c.cfg.TimeoutSeconds > 0 {
		return time.Duration(c.cfg.TimeoutSeconds) * time.Second
	}
	return time.Duration(config.DefaultMediaGenTimeoutSec) * time.Second
}

func orDefault(v, def string) string {
	if v = strings.TrimSpace(v); v != "" {
		return v
	}
	return def
}

// Output is the JSON result of both tools.
type Output struct {
	Path      string `json:"path"`
	URL       string `json:"url"`
	Model     string `json:"model"`
	RequestID string `json:"request_id"`
	Prompt    string `json:"prompt"`
}

type submitResponse struct {
	RequestID   string `json:"request_id"`
	StatusURL   string `json:"status_url"`
	ResponseURL string `json:"response_url"`
	CancelURL   string `json:"cancel_url"`
}

type statusResponse struct {
	Status    string          `json:"status"`
	Error     json.RawMessage `json:"error"`
	ErrorType string          `json:"error_type"`
}

// run submits payload to model, waits for completion, downloads the media
// named by mediaKeys in the result and returns where it was saved.
func (c *client) run(ctx context.Context, tool, model string, payload map[string]any, mediaKeys []string, defaultExt string) (*Output, error) {
	key := c.key()
	if key == "" {
		return nil, fmt.Errorf("%s: fal.ai API key not configured (set [media_gen] fal_key in config.toml or the FAL_KEY environment variable)", tool)
	}
	if strings.TrimSpace(model) == "" || strings.Contains(model, "..") || strings.HasPrefix(model, "/") {
		return nil, fmt.Errorf("%s: invalid fal model id %q", tool, model)
	}
	timeout := c.timeout()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("%s: encode request: %w", tool, err)
	}
	var sub submitResponse
	if err := c.call(ctx, http.MethodPost, c.queueURL()+"/"+model, key, body, &sub); err != nil {
		return nil, fmt.Errorf("%s: submit to %s: %w", tool, model, err)
	}
	if sub.RequestID == "" {
		return nil, fmt.Errorf("%s: submit to %s: response has no request_id", tool, model)
	}
	statusURL := c.sameOrigin(sub.StatusURL, c.requestURL(model, sub.RequestID, "/status"))
	responseURL := c.sameOrigin(sub.ResponseURL, c.requestURL(model, sub.RequestID, ""))
	cancelURL := c.sameOrigin(sub.CancelURL, c.requestURL(model, sub.RequestID, "/cancel"))

	wait := c.pollStart
	for {
		var st statusResponse
		err := c.call(ctx, http.MethodGet, statusURL, key, nil, &st)
		if err == nil {
			if st.Status == "COMPLETED" {
				if msg := errorText(st.Error); msg != "" {
					if st.ErrorType != "" {
						msg = st.ErrorType + ": " + msg
					}
					return nil, fmt.Errorf("%s: fal request %s failed: %s", tool, sub.RequestID, msg)
				}
				break
			}
			switch st.Status {
			case "IN_QUEUE", "IN_PROGRESS", "":
			default:
				return nil, fmt.Errorf("%s: fal request %s: unexpected status %q", tool, sub.RequestID, st.Status)
			}
		} else if ctx.Err() == nil && !isRetryable(err) {
			return nil, fmt.Errorf("%s: status of fal request %s: %w", tool, sub.RequestID, err)
		}
		select {
		case <-ctx.Done():
			return nil, c.timedOut(tool, sub.RequestID, cancelURL, key, timeout, ctx)
		case <-time.After(wait):
		}
		wait = wait * 3 / 2
		if wait > c.pollMax {
			wait = c.pollMax
		}
	}

	var result map[string]any
	if err := c.call(ctx, http.MethodGet, responseURL, key, nil, &result); err != nil {
		if ctx.Err() != nil {
			return nil, c.timedOut(tool, sub.RequestID, cancelURL, key, timeout, ctx)
		}
		return nil, fmt.Errorf("%s: result of fal request %s: %w", tool, sub.RequestID, err)
	}
	mediaURL, contentType := findMedia(result, mediaKeys)
	if mediaURL == "" {
		return nil, fmt.Errorf("%s: fal request %s returned no media URL", tool, sub.RequestID)
	}
	saved, err := c.save(ctx, mediaURL, contentType, defaultExt)
	if err != nil {
		if ctx.Err() != nil {
			return nil, c.timedOut(tool, sub.RequestID, cancelURL, key, timeout, ctx)
		}
		return nil, fmt.Errorf("%s: download %s: %w", tool, mediaURL, err)
	}
	return &Output{Path: saved, URL: mediaURL, Model: model, RequestID: sub.RequestID}, nil
}

func (c *client) timedOut(tool, requestID, cancelURL, key string, timeout time.Duration, ctx context.Context) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		c.cancelRequest(cancelURL, key)
		return fmt.Errorf("%s: cancelled while waiting for fal request %s", tool, requestID)
	}
	c.cancelRequest(cancelURL, key)
	return fmt.Errorf("%s: timed out after %s waiting for fal request %s (cancellation requested; raise [media_gen] timeout_seconds for longer jobs)", tool, timeout, requestID)
}

// cancelRequest is best effort: the job may already be running or done.
func (c *client) cancelRequest(cancelURL, key string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = c.call(ctx, http.MethodPut, cancelURL, key, nil, nil)
}

// requestURL builds a status/result/cancel URL. Those use only owner/app,
// not the endpoint subpath (fal returns 405 for the full path).
func (c *client) requestURL(model, requestID, suffix string) string {
	parts := strings.SplitN(model, "/", 3)
	app := model
	if len(parts) >= 2 {
		app = parts[0] + "/" + parts[1]
	}
	return c.queueURL() + "/" + app + "/requests/" + url.PathEscape(requestID) + suffix
}

// sameOrigin accepts a URL returned by the queue only when it points back at
// the queue host; the API key is sent to it.
func (c *client) sameOrigin(candidate, fallback string) string {
	if candidate == "" {
		return fallback
	}
	base, err1 := url.Parse(c.queueURL())
	u, err2 := url.Parse(candidate)
	if err1 != nil || err2 != nil || u.Scheme != base.Scheme || !strings.EqualFold(u.Host, base.Host) || u.User != nil {
		return fallback
	}
	return candidate
}

type httpError struct {
	status int
	body   string
}

func (e *httpError) Error() string {
	if e.body == "" {
		return fmt.Sprintf("HTTP %d", e.status)
	}
	return fmt.Sprintf("HTTP %d: %s", e.status, e.body)
}

func isRetryable(err error) bool {
	var he *httpError
	if errors.As(err, &he) {
		return he.status == http.StatusTooManyRequests || he.status >= 500
	}
	return true // transport errors: try again until the deadline
}

func (c *client) call(ctx context.Context, method, target, key string, body []byte, out any) error {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Key "+key)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.api.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("request failed: %w", redactErr(err, key))
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIBody))
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &httpError{status: resp.StatusCode, body: apiErrorText(data, key)}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("parse response: %w", err)
	}
	return nil
}

func redactErr(err error, key string) error {
	if key == "" || !strings.Contains(err.Error(), key) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), key, "[redacted]"))
}

// apiErrorText pulls a readable message out of an error body.
func apiErrorText(data []byte, key string) string {
	var probe struct {
		Detail  json.RawMessage `json:"detail"`
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}
	text := ""
	if json.Unmarshal(data, &probe) == nil {
		switch {
		case probe.Message != "":
			text = probe.Message
		case len(probe.Detail) > 0:
			text = errorText(probe.Detail)
		case len(probe.Error) > 0:
			text = errorText(probe.Error)
		}
	}
	if text == "" {
		text = strings.TrimSpace(string(data))
	}
	if len(text) > 500 {
		text = text[:500] + "…"
	}
	if key != "" {
		text = strings.ReplaceAll(text, key, "[redacted]")
	}
	return text
}

func errorText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var obj map[string]any
	if json.Unmarshal(raw, &obj) == nil {
		for _, k := range []string{"message", "msg", "detail"} {
			if v, ok := obj[k].(string); ok && v != "" {
				return v
			}
		}
	}
	return string(raw)
}

// findMedia locates the generated file in a model result: first under the
// preferred keys ({"video": {"url": ...}}), then any File-shaped object with
// a url, then any https URL string.
func findMedia(result map[string]any, keys []string) (string, string) {
	for _, k := range keys {
		if u, ct := fileURL(result[k]); u != "" {
			return u, ct
		}
	}
	var found, foundCT string
	var walk func(v any)
	walk = func(v any) {
		if found != "" {
			return
		}
		switch x := v.(type) {
		case map[string]any:
			if u, ct := fileURL(x); u != "" {
				found, foundCT = u, ct
				return
			}
			for _, child := range x {
				walk(child)
			}
		case []any:
			for _, child := range x {
				walk(child)
			}
		}
	}
	walk(result)
	return found, foundCT
}

func fileURL(v any) (string, string) {
	switch x := v.(type) {
	case string:
		if strings.HasPrefix(x, "https://") || strings.HasPrefix(x, "http://") {
			return x, ""
		}
	case map[string]any:
		if u, ok := x["url"].(string); ok && u != "" {
			ct, _ := x["content_type"].(string)
			return u, ct
		}
	case []any:
		if len(x) > 0 {
			return fileURL(x[0])
		}
	}
	return "", ""
}

// save downloads mediaURL into the output directory and returns the path.
func (c *client) save(ctx context.Context, mediaURL, contentType, defaultExt string) (string, error) {
	httpClient := c.download
	if !c.insecureMedia {
		if err := imagegen.ValidatePublicHTTPS(mediaURL); err != nil {
			return "", err
		}
	}
	if httpClient == nil {
		httpClient = imagegen.PublicDownloadClient(c.timeout())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, mediaURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("transport failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxMediaBytes {
		return "", fmt.Errorf("file exceeds 1 GiB limit")
	}
	if contentType == "" {
		contentType = resp.Header.Get("Content-Type")
	}
	ext := extensionFor(mediaURL, contentType, defaultExt)
	dir := strings.TrimSpace(c.cfg.OutputDir)
	if dir != "" {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return "", err
		}
	}
	f, err := os.CreateTemp(dir, "overkill-media-*"+ext)
	if err != nil {
		return "", err
	}
	name := f.Name()
	ok := false
	defer func() {
		_ = f.Close()
		if !ok {
			_ = os.Remove(name)
		}
	}()
	n, err := io.Copy(f, io.LimitReader(resp.Body, maxMediaBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("body read failed")
	}
	if n > maxMediaBytes {
		return "", fmt.Errorf("file exceeds 1 GiB limit")
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	ok = true
	return name, nil
}

var allowedExt = map[string]bool{".mp4": true, ".webm": true, ".mov": true, ".gif": true, ".wav": true, ".mp3": true, ".ogg": true, ".flac": true, ".m4a": true, ".aac": true}

func extensionFor(mediaURL, contentType, def string) string {
	if u, err := url.Parse(mediaURL); err == nil {
		if ext := strings.ToLower(path.Ext(u.Path)); allowedExt[ext] {
			return ext
		}
	}
	if contentType != "" {
		mt, _, _ := mime.ParseMediaType(contentType)
		switch mt {
		case "video/mp4":
			return ".mp4"
		case "video/webm":
			return ".webm"
		case "audio/wav", "audio/x-wav", "audio/wave":
			return ".wav"
		case "audio/mpeg", "audio/mp3":
			return ".mp3"
		case "audio/ogg":
			return ".ogg"
		case "audio/flac":
			return ".flac"
		}
	}
	return def
}

// imageInput turns image_path into something fal accepts: an https URL is
// passed through; a local image becomes a base64 data URI.
func (c *client) imageInput(p string) (string, error) {
	p = strings.TrimSpace(p)
	if strings.HasPrefix(p, "https://") {
		if err := imagegen.ValidatePublicHTTPS(p); err != nil {
			return "", err
		}
		return p, nil
	}
	if !filepath.IsAbs(p) && c.root != "" {
		p = filepath.Join(c.root, p)
	}
	var mimeType string
	switch strings.ToLower(filepath.Ext(p)) {
	case ".png":
		mimeType = "image/png"
	case ".jpg", ".jpeg":
		mimeType = "image/jpeg"
	case ".webp":
		mimeType = "image/webp"
	case ".gif":
		mimeType = "image/gif"
	default:
		return "", fmt.Errorf("image_path must be a .png, .jpg, .jpeg, .webp or .gif file or an https URL")
	}
	info, err := os.Stat(p)
	if err != nil {
		return "", fmt.Errorf("image_path: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("image_path is not a regular file")
	}
	if info.Size() > maxStartImage {
		return "", fmt.Errorf("image_path exceeds 20 MiB")
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return "", fmt.Errorf("image_path: %w", err)
	}
	return "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(data), nil
}

func decodeStrict(tool string, input json.RawMessage, dst any) error {
	if len(input) > maxInputBytes {
		return fmt.Errorf("%s: input exceeds bound", tool)
	}
	dec := json.NewDecoder(bytes.NewReader(input))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("%s: %w", tool, err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("%s: one input object required", tool)
	}
	return nil
}

func marshal(tool string, out *Output, prompt string) (json.RawMessage, error) {
	out.Prompt = prompt
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("%s: marshal output: %w", tool, err)
	}
	return raw, nil
}

func itoa(n int) string { return strconv.Itoa(n) }
