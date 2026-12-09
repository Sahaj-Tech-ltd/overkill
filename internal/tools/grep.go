package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type GrepTool struct {
	rootDir string
}

type GrepInput struct {
	Pattern    string `json:"pattern"`
	Include    string `json:"include"`
	MaxResults int    `json:"max_results"`
}

type grepMatch struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Content string `json:"content"`
}

func NewGrepTool(rootDir string) *GrepTool {
	return &GrepTool{rootDir: rootDir}
}

func (g *GrepTool) Name() string {
	return "grep"
}

var grepToolSchema = json.RawMessage(`{"type":"object","properties":{"pattern":{"type":"string","description":"Go (RE2) regular expression matched against each line."},"include":{"type":"string","description":"Optional filename glob (matched against the base name), e.g. *.go."},"max_results":{"type":"integer","description":"Maximum matches to return (default 50)."}},"required":["pattern"]}`)

// Description implements the optional tool metadata interface.
func (g *GrepTool) Description() string {
	return "Search text files in the workspace (skipping .git, binaries and files over 1 MiB) for lines matching a regular expression, returning file, line number and content. Use to locate code or text before reading files with ranged fs reads."
}

// Schema implements the optional tool metadata interface.
func (g *GrepTool) Schema() json.RawMessage { return grepToolSchema }

func (g *GrepTool) Execute(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	var in GrepInput
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, fmt.Errorf("grep: %w", err)
	}

	if in.Pattern == "" {
		return nil, fmt.Errorf("grep: pattern is required")
	}

	re, err := regexp.Compile(in.Pattern)
	if err != nil {
		return nil, fmt.Errorf("grep: invalid pattern: %w", err)
	}

	maxResults := 50
	if in.MaxResults > 0 {
		maxResults = in.MaxResults
	}

	var includeRe *regexp.Regexp
	if in.Include != "" {
		includeRe, err = regexp.Compile(globToRegex(in.Include))
		if err != nil {
			return nil, fmt.Errorf("grep: invalid include pattern: %w", err)
		}
	}

	var matches []grepMatch
	exceeded := false
	err = filepath.WalkDir(g.rootDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}

		if ctx.Err() != nil {
			return ctx.Err()
		}

		if exceeded {
			return filepath.SkipAll
		}

		rel, relErr := filepath.Rel(g.rootDir, path)
		if relErr != nil {
			return nil
		}

		if d.IsDir() {
			if rel == ".git" || strings.HasPrefix(rel, ".git"+string(filepath.Separator)) {
				return filepath.SkipDir
			}
			return nil
		}

		if includeRe != nil && !includeRe.MatchString(filepath.Base(path)) {
			return nil
		}

		info, err := d.Info()
		if err != nil {
			return nil
		}
		if info.Size() > 1024*1024 {
			return nil
		}

		bin, err := isBinaryFile(path)
		if err != nil || bin {
			return nil
		}

		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}

		lines := strings.Split(string(data), "\n")
		for i, line := range lines {
			if len(matches) >= maxResults {
				exceeded = true
				break
			}
			if re.MatchString(line) {
				matches = append(matches, grepMatch{
					File:    rel,
					Line:    i + 1,
					Content: strings.TrimSpace(line),
				})
			}
		}
		return nil
	})
	if err != nil && err != context.Canceled {
		return nil, fmt.Errorf("grep: %w", err)
	}

	out, _ := json.Marshal(matches)
	result := ToolResult{Output: string(out), Success: true}
	raw, _ := json.Marshal(result)
	return raw, nil
}

func globToRegex(pattern string) string {
	p := regexp.QuoteMeta(pattern)
	p = strings.ReplaceAll(p, `\*\*`, ".*")
	p = strings.ReplaceAll(p, `\*`, "[^/]*")
	p = strings.ReplaceAll(p, `\?`, ".")
	return "^" + p + "$"
}
