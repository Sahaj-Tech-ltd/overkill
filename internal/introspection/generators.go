package introspection

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/atomicfile"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
)

// System prompts for the LLM-written notes. Each is paired with real
// repository material (RepoMaterial.inputFor) in the user message; the model
// must stay within what that material shows.
const (
	systemPromptCodebase     = "You write CODEBASE.md for a coding agent that is about to work in this repository. Using ONLY the repository material provided (a structural scan and the README), describe: what the project is, the directory layout, the key packages or modules and what each does, the main entry points, and how to build and test it if the material says. Do not invent files, packages or commands that are not in the material; say \"not shown\" when something is missing. Markdown, concise, under 900 words."
	systemPromptArchitecture = "You write ARCHITECTURE.md for a coding agent working in this repository. Using ONLY the repository material provided (README, documentation file list, structural scan), document the main components and how they fit together, notable patterns and conventions, and the architectural decisions the material states or clearly implies, as short ADR-style entries (Decision, Context, Consequence). Mark inferences as inferred. Do not invent components. Markdown, under 900 words."
	systemPromptKnownIssues  = "You write KNOWN_ISSUES.md for a coding agent working in this repository. Using ONLY the material provided (TODO/FIXME/HACK markers with file:line, documentation list, README), group the open problems into a Markdown checklist by area, keeping the file:line references, and note any gotchas or workarounds the material states. Do not invent issues. If there are no markers, say so. Under 900 words."
)

// generationMaxTokens bounds one generated note.
const generationMaxTokens = 4096

// SetRepo points generation at a repository root and bounds what it reads.
// Without a root, only MODEL_CARD.md can be generated.
func (i *Introspector) SetRepo(root string, opts GatherOptions) {
	i.root = root
	i.opts = opts.withDefaults()
	i.material = nil
}

// SetProviderName labels MODEL_CARD.md.
func (i *Introspector) SetProviderName(name string) { i.providerName = name }

// Dir reports where the notes are written.
func (i *Introspector) Dir() string { return i.dir }

func (i *Introspector) repoMaterial() (*RepoMaterial, error) {
	if i.material != nil {
		return i.material, nil
	}
	if i.root == "" {
		return nil, fmt.Errorf("introspection: no repository root set, so there is no content to describe")
	}
	m, err := GatherRepo(i.root, i.opts)
	if err != nil {
		return nil, err
	}
	i.material = m
	return m, nil
}

func generateCodebase(ctx context.Context, i *Introspector) (*IntrospectionFile, error) {
	m, err := i.repoMaterial()
	if err != nil {
		return nil, err
	}
	if i.provider == nil {
		// No model: the deterministic scan is still real repository content.
		return writeNote(i.dir, FileCodebase, RenderCodebaseMarkdown(m.Scan))
	}
	body, err := complete(ctx, i, systemPromptCodebase, m.inputFor(FileCodebase, i.opts.MaxInputChars))
	if err != nil {
		return nil, err
	}
	return writeNote(i.dir, FileCodebase, provenance(i, "structural scan + README")+body)
}

func generateArchitecture(ctx context.Context, i *Introspector) (*IntrospectionFile, error) {
	m, err := i.repoMaterial()
	if err != nil {
		return nil, err
	}
	if i.provider == nil {
		return nil, fmt.Errorf("introspection: ARCHITECTURE.md needs a configured provider")
	}
	body, err := complete(ctx, i, systemPromptArchitecture, m.inputFor(FileArchitecture, i.opts.MaxInputChars))
	if err != nil {
		return nil, err
	}
	return writeNote(i.dir, FileArchitecture, provenance(i, "README + docs + structural scan")+body)
}

func generateKnownIssues(ctx context.Context, i *Introspector) (*IntrospectionFile, error) {
	m, err := i.repoMaterial()
	if err != nil {
		return nil, err
	}
	if i.provider == nil {
		if len(m.Todos) == 0 {
			return writeNote(i.dir, FileKnownIssues, "# Known issues\n\nNo TODO/FIXME/HACK/XXX/BUG markers were found in the source.\n")
		}
		return writeNote(i.dir, FileKnownIssues, "# Known issues\n\nMarkers found in the source:\n\n- [ ] "+strings.Join(m.Todos, "\n- [ ] ")+"\n")
	}
	body, err := complete(ctx, i, systemPromptKnownIssues, m.inputFor(FileKnownIssues, i.opts.MaxInputChars))
	if err != nil {
		return nil, err
	}
	return writeNote(i.dir, FileKnownIssues, provenance(i, fmt.Sprintf("%d TODO/FIXME markers + docs + README", len(m.Todos)))+body)
}

func generateModelCard(_ context.Context, i *Introspector) (*IntrospectionFile, error) {
	var models []providers.Model
	if i.provider != nil {
		models = i.provider.Models()
	}
	return writeNote(i.dir, FileModelCard, RenderModelCard(i.providerName, i.currentModel(), models, time.Now()))
}

func (i *Introspector) currentModel() string {
	if i.inUse != "" {
		return i.inUse
	}
	return i.model
}

// SetModelInUse names the session model for MODEL_CARD.md (the generation
// model may be a cheaper one).
func (i *Introspector) SetModelInUse(model string) { i.inUse = model }

func provenance(i *Introspector, from string) string {
	return fmt.Sprintf("<!-- generated %s by %s from %s of %s -->\n", time.Now().UTC().Format(time.RFC3339), i.model, from, filepath.Base(i.root))
}

func complete(ctx context.Context, i *Introspector, system, input string) (string, error) {
	resp, err := i.provider.Complete(ctx, providers.Request{
		Model:        i.model,
		SystemPrompt: system,
		Messages:     []providers.Message{{Role: "user", Content: input}},
		MaxTokens:    generationMaxTokens,
	})
	if err != nil {
		return "", fmt.Errorf("introspection: llm complete: %w", err)
	}
	body := strings.TrimSpace(resp.Content)
	if body == "" {
		return "", fmt.Errorf("introspection: the model returned an empty note")
	}
	return body + "\n", nil
}

func writeNote(dir string, ft FileType, body string) (*IntrospectionFile, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("introspection: create dir: %w", err)
	}
	path := filepath.Join(dir, string(ft))
	if err := atomicfile.WriteFile(path, []byte(body), 0o600); err != nil {
		return nil, fmt.Errorf("introspection: write %s: %w", ft, err)
	}
	return &IntrospectionFile{Type: ft, Path: path, Content: body, UpdatedAt: time.Now(), Exists: true}, nil
}
