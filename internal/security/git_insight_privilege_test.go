package security

import "testing"

// The git insight tools only read history and GitHub state, so reader mode
// admits them.
func TestIsWriteLikeTool_GitInsightToolsAreReadOnly(t *testing.T) {
	for _, name := range []string{"git_history", "git_blame", "git_show_commit", "git_branch_summary", "pr_inbox"} {
		if IsWriteLikeTool(name, []byte(`{}`)) {
			t.Errorf("%s should be read-only", name)
		}
	}
	if !IsWriteLikeTool("git", []byte(`{}`)) {
		t.Error("the general git tool must stay writer-only")
	}
}
