package tools

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestGitDiffArgs(t *testing.T) {
	cases := []struct {
		base   string
		staged bool
		stat   bool
		paths  []string
		want   []string
	}{
		{want: []string{"diff", "--no-color"}},
		{staged: true, stat: true, want: []string{"diff", "--no-color", "--stat", "--staged"}},
		{base: "HEAD", staged: true, paths: []string{"a b.go"}, want: []string{"diff", "--no-color", "HEAD", "--", "a b.go"}},
	}
	for _, c := range cases {
		got, err := gitDiffArgs(c.base, c.staged, c.stat, c.paths)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("gitDiffArgs(%q,%v,%v,%v) = %v, %v; want %v", c.base, c.staged, c.stat, c.paths, got, err, c.want)
		}
	}
	if _, err := gitDiffArgs("--output=/tmp/x", false, false, nil); err == nil {
		t.Error("a base starting with - must be rejected")
	}
}

func TestGitToolDiffRejectsOptionBase(t *testing.T) {
	in, _ := json.Marshal(GitInput{Action: "diff", Base: "--no-index"})
	if _, err := NewGitTool(t.TempDir()).Execute(context.Background(), in); err == nil || !strings.Contains(err.Error(), "base") {
		t.Fatalf("expected base rejection, got %v", err)
	}
}

func TestGitDiffRejectsOptionPaths(t *testing.T) {
	if _, err := GitDiff(context.Background(), t.TempDir(), GitDiffOptions{Paths: []string{"-p"}}); err == nil {
		t.Fatal("a path starting with - must be rejected")
	}
	if _, err := GitDiff(context.Background(), "", GitDiffOptions{}); err == nil {
		t.Fatal("an empty folder must be rejected")
	}
}
