package docsllm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Sahaj-Tech-ltd/overkill/internal/docsctx"
)

func TestFromEnvUnsetIsNil(t *testing.T) {
	for _, k := range []string{"OVERKILL_DOCS_LLM_URL", "OVERKILL_DOCS_LLM_MODEL", "OVERKILL_DOCS_EMBED_URL", "OVERKILL_DOCS_EMBED_MODEL"} {
		t.Setenv(k, "")
	}
	enr, emb := FromEnv()
	if enr != nil || emb != nil {
		t.Fatal("nothing configured, nothing returned")
	}
	if Describe() != "heuristic enrichment, BM25" {
		t.Fatalf("describe: %s", Describe())
	}
}

func TestEmbedderAndEnricher(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch r.URL.Path {
		case "/embeddings":
			in := body["input"].([]any)
			var data []map[string]any
			for i := len(in) - 1; i >= 0; i-- { // out of order on purpose
				data = append(data, map[string]any{"index": i, "embedding": []float32{float32(i), 1}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
		case "/chat/completions":
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]string{"content": "TITLE: Add a flag\nDESCRIPTION: Shows how to add a persistent flag."}}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	emb := &Embedder{newClient(srv.URL, "m")}
	vecs, err := emb.Embed(context.Background(), []string{"a", "b", "c"})
	if err != nil || len(vecs) != 3 || vecs[2][0] != 2 {
		t.Fatalf("embed: %v %v", err, vecs)
	}
	enr := &Enricher{newClient(srv.URL, "m")}
	s, err := enr.Enrich(context.Background(), docsctx.Snippet{Title: "Flags", Description: "x", Code: []docsctx.CodeBlock{{Lang: "go", Code: "cmd.PersistentFlags()"}}})
	if err != nil || s.Title != "Add a flag" || s.Code[0].Code != "cmd.PersistentFlags()" {
		t.Fatalf("enrich: %v %+v", err, s)
	}
	bad := &Enricher{newClient(srv.URL+"/nope", "m")}
	if _, err := bad.Enrich(context.Background(), docsctx.Snippet{Title: "x"}); err == nil {
		t.Fatal("want error from a failing server")
	}
}
