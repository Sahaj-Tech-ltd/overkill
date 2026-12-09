// Package docsllm supplies the optional model-backed parts of the docs plane
// (internal/docsctx): an LLM that rewrites snippet titles and descriptions,
// and an embeddings provider. Both speak the OpenAI-compatible HTTP API
// (OpenAI, OpenRouter, Ollama, LM Studio, vLLM…) and are enabled only by
// environment variables, so nothing is called unless someone configures it:
//
//	OVERKILL_DOCS_LLM_URL      base URL, e.g. https://openrouter.ai/api/v1
//	OVERKILL_DOCS_LLM_MODEL    chat model id
//	OVERKILL_DOCS_LLM_API_KEY  bearer token (optional for local servers)
//
//	OVERKILL_DOCS_EMBED_URL      base URL, e.g. http://localhost:11434/v1
//	OVERKILL_DOCS_EMBED_MODEL    embedding model id
//	OVERKILL_DOCS_EMBED_API_KEY  bearer token (optional for local servers)
package docsllm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/docsctx"
)

// FromEnv returns the configured enricher and embedder; either is nil when
// its variables are unset.
func FromEnv() (docsctx.Enricher, docsctx.Embedder) {
	var enr docsctx.Enricher
	var emb docsctx.Embedder
	if c := clientFromEnv("OVERKILL_DOCS_LLM"); c != nil {
		enr = &Enricher{c}
	}
	if c := clientFromEnv("OVERKILL_DOCS_EMBED"); c != nil {
		emb = &Embedder{c}
	}
	return enr, emb
}

// Describe names what is configured, for status output.
func Describe() string {
	var parts []string
	if c := clientFromEnv("OVERKILL_DOCS_LLM"); c != nil {
		parts = append(parts, "LLM enrichment ("+c.model+")")
	} else {
		parts = append(parts, "heuristic enrichment")
	}
	if c := clientFromEnv("OVERKILL_DOCS_EMBED"); c != nil {
		parts = append(parts, "embeddings ("+c.model+") + BM25")
	} else {
		parts = append(parts, "BM25")
	}
	return strings.Join(parts, ", ")
}

type client struct {
	base, model, key string
	http             *http.Client
}

func clientFromEnv(prefix string) *client {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv(prefix+"_URL")), "/")
	model := strings.TrimSpace(os.Getenv(prefix + "_MODEL"))
	if base == "" || model == "" {
		return nil
	}
	return &client{base: base, model: model, key: os.Getenv(prefix + "_API_KEY"), http: &http.Client{Timeout: 60 * time.Second}}
}

// NewClientForTest points a client at a test server.
func newClient(base, model string) *client {
	return &client{base: base, model: model, http: &http.Client{Timeout: 10 * time.Second}}
}

func (c *client) post(ctx context.Context, path string, body, out any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		msg := string(raw)
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return fmt.Errorf("%s: HTTP %d: %s", path, resp.StatusCode, msg)
	}
	return json.Unmarshal(raw, out)
}

// Embedder calls POST /embeddings.
type Embedder struct{ c *client }

// Embed returns one vector per text, batching 64 at a time.
func (e *Embedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += 64 {
		end := min(start+64, len(texts))
		var resp struct {
			Data []struct {
				Index     int       `json:"index"`
				Embedding []float32 `json:"embedding"`
			} `json:"data"`
		}
		if err := e.c.post(ctx, "/embeddings", map[string]any{"model": e.c.model, "input": texts[start:end]}, &resp); err != nil {
			return nil, err
		}
		if len(resp.Data) != end-start {
			return nil, fmt.Errorf("embeddings: got %d vectors for %d texts", len(resp.Data), end-start)
		}
		batch := make([][]float32, end-start)
		for _, d := range resp.Data {
			if d.Index < 0 || d.Index >= len(batch) {
				return nil, fmt.Errorf("embeddings: bad index %d", d.Index)
			}
			batch[d.Index] = d.Embedding
		}
		out = append(out, batch...)
	}
	return out, nil
}

// Enricher asks a chat model for a better TITLE and DESCRIPTION.
type Enricher struct{ c *client }

const enrichPrompt = `You write index entries for code documentation snippets.
Given a documentation section, reply with exactly two lines:
TITLE: <at most 12 words naming what the snippet shows>
DESCRIPTION: <one or two sentences on what it does and when to use it>
Do not invent APIs that are not in the section.`

// Enrich rewrites the snippet's title and description; the code is kept.
func (e *Enricher) Enrich(ctx context.Context, s docsctx.Snippet) (docsctx.Snippet, error) {
	var body strings.Builder
	fmt.Fprintf(&body, "Heading: %s\nText: %s\n", s.Title, s.Description)
	for i, c := range s.Code {
		if i == 2 {
			break
		}
		code := c.Code
		if len(code) > 2000 {
			code = code[:2000]
		}
		fmt.Fprintf(&body, "Code (%s):\n%s\n", c.Lang, code)
	}
	var resp struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	req := map[string]any{"model": e.c.model, "temperature": 0, "max_tokens": 200,
		"messages": []map[string]string{{"role": "system", "content": enrichPrompt}, {"role": "user", "content": body.String()}}}
	if err := e.c.post(ctx, "/chat/completions", req, &resp); err != nil {
		return s, err
	}
	if len(resp.Choices) == 0 {
		return s, fmt.Errorf("enrich: empty reply")
	}
	title, desc := "", ""
	for _, line := range strings.Split(resp.Choices[0].Message.Content, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(strings.ToUpper(line), "TITLE:"):
			title = strings.TrimSpace(line[6:])
		case strings.HasPrefix(strings.ToUpper(line), "DESCRIPTION:"):
			desc = strings.TrimSpace(line[12:])
		}
	}
	if title == "" || desc == "" {
		return s, fmt.Errorf("enrich: reply not in TITLE/DESCRIPTION form")
	}
	s.Title, s.Description = title, desc
	return s, nil
}
