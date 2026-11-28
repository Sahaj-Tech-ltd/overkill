// Package introspection generates and reads the knowledge notes
// (CODEBASE.md, ARCHITECTURE.md, KNOWN_ISSUES.md, MODEL_CARD.md) the agent
// keeps about a repository (master plan §5.8). Generation reads real
// repository content (sources.go); the agent reads the notes through the
// overkill_introspect tool and a short system-prompt section.
package introspection

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/atomicfile"
	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
)

type FileType string

const (
	FileCodebase     FileType = "CODEBASE.md"
	FileModelCard    FileType = "MODEL_CARD.md"
	FileKnownIssues  FileType = "KNOWN_ISSUES.md"
	FileArchitecture FileType = "ARCHITECTURE.md"
)

type IntrospectionFile struct {
	Type      FileType  `json:"type"`
	Path      string    `json:"path"`
	Content   string    `json:"content"`
	UpdatedAt time.Time `json:"updated_at"`
	Exists    bool      `json:"exists"`
}

type Introspector struct {
	dir          string
	provider     providers.Provider
	model        string
	root         string
	opts         GatherOptions
	material     *RepoMaterial
	providerName string
	inUse        string
}

func NewIntrospector(dir string, provider providers.Provider, model string) *Introspector {
	return &Introspector{
		dir:      dir,
		provider: provider,
		model:    model,
		opts:     GatherOptions{}.withDefaults(),
	}
}

func (i *Introspector) Get(fileType FileType) (*IntrospectionFile, error) {
	path := filepath.Join(i.dir, string(fileType))
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &IntrospectionFile{
				Type:   fileType,
				Path:   path,
				Exists: false,
			}, nil
		}
		return nil, fmt.Errorf("introspection: read %s: %w", fileType, err)
	}

	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("introspection: stat %s: %w", fileType, err)
	}

	return &IntrospectionFile{
		Type:      fileType,
		Path:      path,
		Content:   string(data),
		UpdatedAt: info.ModTime(),
		Exists:    true,
	}, nil
}

func (i *Introspector) Generate(ctx context.Context, fileType FileType) (*IntrospectionFile, error) {
	var generator func(context.Context, *Introspector) (*IntrospectionFile, error)

	switch fileType {
	case FileCodebase:
		generator = generateCodebase
	case FileModelCard:
		generator = generateModelCard
	case FileKnownIssues:
		generator = generateKnownIssues
	case FileArchitecture:
		generator = generateArchitecture
	default:
		return nil, fmt.Errorf("introspection: unknown file type: %s", fileType)
	}

	f, err := generator(ctx, i)
	if err != nil {
		return nil, fmt.Errorf("introspection: generate %s: %w", fileType, err)
	}

	return f, nil
}

func (i *Introspector) GenerateAll(ctx context.Context) ([]IntrospectionFile, error) {
	types := []FileType{FileCodebase, FileModelCard, FileKnownIssues, FileArchitecture}
	results := make([]IntrospectionFile, 0, len(types))

	for _, ft := range types {
		f, err := i.Generate(ctx, ft)
		if err != nil {
			return nil, fmt.Errorf("introspection: generate all (%s): %w", ft, err)
		}
		results = append(results, *f)
	}

	return results, nil
}

func (i *Introspector) IsStale(fileType FileType, maxAge time.Duration) bool {
	f, err := i.Get(fileType)
	if err != nil || !f.Exists {
		return true
	}

	return time.Since(f.UpdatedAt) > maxAge
}

// WriteCodebaseFromScan walks the given source directory deterministically,
// renders a CODEBASE.md, and writes it to the introspector's directory.
// Returns the resulting file. Used by /init to seed the deep-wiki without an
// LLM call.
func WriteCodebaseFromScan(sourceDir, outDir string) (*IntrospectionFile, error) {
	res, err := WalkAndSummarize(sourceDir)
	if err != nil {
		return nil, fmt.Errorf("introspection: scan: %w", err)
	}
	body := RenderCodebaseMarkdown(res)
	if err := os.MkdirAll(outDir, 0o750); err != nil {
		return nil, fmt.Errorf("introspection: mkdir: %w", err)
	}
	path := filepath.Join(outDir, string(FileCodebase))
	if err := atomicfile.WriteFile(path, []byte(body), 0o600); err != nil {
		return nil, fmt.Errorf("introspection: write: %w", err)
	}
	return &IntrospectionFile{
		Type:      FileCodebase,
		Path:      path,
		Content:   body,
		UpdatedAt: time.Now(),
		Exists:    true,
	}, nil
}

// LoadCodebaseSnippet returns a project-context snippet suitable for injection
// into the agent's system prompt. Returns "" if no CODEBASE.md exists at dir.
// Truncates to maxChars to keep the system prompt budget under control.
func LoadCodebaseSnippet(dir string, maxChars int) string {
	if maxChars <= 0 {
		maxChars = 8000
	}
	path := filepath.Join(dir, string(FileCodebase))
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	body := string(data)
	if len(body) > maxChars {
		// B090: use rune slicing to avoid splitting a multi-byte
		// UTF-8 codepoint mid-byte.
		runes := []rune(body)
		if len(runes) > maxChars {
			body = string(runes[:maxChars]) + "\n\n[truncated]"
		}
	}
	return "## Project context (from CODEBASE.md)\n\n" + body
}

func (i *Introspector) List() ([]IntrospectionFile, error) {
	types := []FileType{FileCodebase, FileModelCard, FileKnownIssues, FileArchitecture}
	results := make([]IntrospectionFile, 0, len(types))

	for _, ft := range types {
		f, err := i.Get(ft)
		if err != nil {
			return nil, fmt.Errorf("introspection: list: %w", err)
		}
		results = append(results, *f)
	}

	return results, nil
}

// AllFileTypes lists the notes in generation order.
var AllFileTypes = []FileType{FileCodebase, FileArchitecture, FileKnownIssues, FileModelCard}

// Topics maps the overkill_introspect topic names to note files.
var Topics = map[string]FileType{
	"codebase":     FileCodebase,
	"architecture": FileArchitecture,
	"issues":       FileKnownIssues,
	"model":        FileModelCard,
}

// TopicFor resolves a topic name or file name ("codebase", "CODEBASE.md").
func TopicFor(name string) (FileType, bool) {
	key := strings.ToLower(strings.TrimSpace(name))
	if ft, ok := Topics[key]; ok {
		return ft, true
	}
	for _, ft := range AllFileTypes {
		if strings.EqualFold(key, string(ft)) {
			return ft, true
		}
	}
	return "", false
}

// TopicName is the inverse of TopicFor.
func TopicName(ft FileType) string {
	for name, t := range Topics {
		if t == ft {
			return name
		}
	}
	return strings.ToLower(strings.TrimSuffix(string(ft), ".md"))
}

// WorkspaceDir is where the notes for one workspace live:
// <home>/introspection/<name>-<hash of the absolute path>. An empty
// workspace uses <home>/introspection itself.
func WorkspaceDir(home, workspace string) string {
	base := filepath.Join(home, "introspection")
	if strings.TrimSpace(workspace) == "" {
		return base
	}
	abs, err := filepath.Abs(workspace)
	if err != nil {
		abs = workspace
	}
	abs = filepath.Clean(abs)
	key := abs
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	sum := sha256.Sum256([]byte(key))
	name := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		}
		return '-'
	}, filepath.Base(abs))
	if name == "" || name == "." || name == "-" {
		name = "workspace"
	}
	if len(name) > 40 {
		name = name[:40]
	}
	return filepath.Join(base, name+"-"+hex.EncodeToString(sum[:])[:10])
}

// NoteStatus is one note's state on disk.
type NoteStatus struct {
	Topic     string    `json:"topic"`
	File      FileType  `json:"file"`
	Path      string    `json:"path"`
	Exists    bool      `json:"exists"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
	Bytes     int64     `json:"bytes,omitempty"`
}

// Status reports every note in dir.
func Status(dir string) []NoteStatus {
	out := make([]NoteStatus, 0, len(AllFileTypes))
	for _, ft := range AllFileTypes {
		st := NoteStatus{Topic: TopicName(ft), File: ft, Path: filepath.Join(dir, string(ft))}
		if info, err := os.Stat(st.Path); err == nil && !info.IsDir() {
			st.Exists, st.UpdatedAt, st.Bytes = true, info.ModTime(), info.Size()
		}
		out = append(out, st)
	}
	return out
}
