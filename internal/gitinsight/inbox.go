package gitinsight

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
)

// GHRunner runs the GitHub CLI with args and returns its stdout.
type GHRunner func(ctx context.Context, args ...string) ([]byte, error)

// ErrGHNotFound is returned when the gh binary is not on PATH.
var ErrGHNotFound = errors.New("gitinsight: GitHub CLI (gh) not found on PATH; install it from https://cli.github.com and run `gh auth login`")

// ErrGHNotAuthenticated is returned when gh is installed but not signed in.
var ErrGHNotAuthenticated = errors.New("gitinsight: GitHub CLI is not signed in; run `gh auth login`")

// PullRequest is one open pull request in the inbox.
type PullRequest struct {
	Number    int    `json:"number"`
	Title     string `json:"title"`
	URL       string `json:"url"`
	Repo      string `json:"repo"`
	Author    string `json:"author"`
	Draft     bool   `json:"draft"`
	UpdatedAt string `json:"updated_at"`
	// ReviewDecision is APPROVED, CHANGES_REQUESTED, REVIEW_REQUIRED or empty.
	ReviewDecision string `json:"review_decision,omitempty"`
	// Mergeable is MERGEABLE, CONFLICTING or UNKNOWN.
	Mergeable string `json:"mergeable,omitempty"`
	// Checks is the last commit's status rollup: SUCCESS, FAILURE, ERROR,
	// PENDING or EXPECTED; empty when the PR has no checks.
	Checks string `json:"checks,omitempty"`
	// Why the PR is in the inbox; more than one can be true.
	ReviewRequested bool `json:"review_requested,omitempty"`
	Authored        bool `json:"authored,omitempty"`
	Assigned        bool `json:"assigned,omitempty"`
}

// Group is one inbox section.
type Group struct {
	Key   string        `json:"key"`
	Title string        `json:"title"`
	Items []PullRequest `json:"items"`
}

// Inbox is the signed-in user's open pull requests, bucketed into groups in
// a fixed order. Every group is present, possibly with no items.
type Inbox struct {
	Groups []Group `json:"groups"`
	Total  int     `json:"total"`
	// Warnings carries GraphQL errors that came back alongside data.
	Warnings []string `json:"warnings,omitempty"`
}

// Inbox group keys, in display order.
const (
	GroupNeedsReview      = "needs_review"
	GroupCIFailing        = "ci_failing"
	GroupChangesRequested = "changes_requested"
	GroupReadyToMerge     = "ready_to_merge"
	GroupConflicts        = "conflicts"
	GroupWaiting          = "waiting"
	GroupDrafts           = "drafts"
	GroupAssigned         = "assigned"
)

var inboxGroups = []struct{ key, title string }{
	{GroupNeedsReview, "Needs your review"},
	{GroupCIFailing, "Your PRs: CI failing"},
	{GroupChangesRequested, "Your PRs: changes requested"},
	{GroupReadyToMerge, "Your PRs: ready to merge"},
	{GroupConflicts, "Your PRs: merge conflicts"},
	{GroupWaiting, "Your PRs: waiting on review or checks"},
	{GroupDrafts, "Your drafts"},
	{GroupAssigned, "Assigned to you"},
}

const inboxSearchSize = 30

// InboxQuery is the single GraphQL request PRInbox sends.
var InboxQuery = fmt.Sprintf(`query {
  review: search(query: "is:open is:pr review-requested:@me archived:false", type: ISSUE, first: %[1]d) { nodes { ...InboxPR } }
  mine: search(query: "is:open is:pr author:@me archived:false", type: ISSUE, first: %[1]d) { nodes { ...InboxPR } }
  assigned: search(query: "is:open is:pr assignee:@me archived:false", type: ISSUE, first: %[1]d) { nodes { ...InboxPR } }
}
fragment InboxPR on PullRequest {
  number
  title
  url
  isDraft
  updatedAt
  repository { nameWithOwner }
  author { login }
  reviewDecision
  mergeable
  commits(last: 1) { nodes { commit { statusCheckRollup { state } } } }
}`, inboxSearchSize)

type ghPRNode struct {
	Number     int    `json:"number"`
	Title      string `json:"title"`
	URL        string `json:"url"`
	IsDraft    bool   `json:"isDraft"`
	UpdatedAt  string `json:"updatedAt"`
	Repository *struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
	Author *struct {
		Login string `json:"login"`
	} `json:"author"`
	ReviewDecision string `json:"reviewDecision"`
	Mergeable      string `json:"mergeable"`
	Commits        *struct {
		Nodes []struct {
			Commit struct {
				StatusCheckRollup *struct {
					State string `json:"state"`
				} `json:"statusCheckRollup"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
}

type ghSearch struct {
	Nodes []ghPRNode `json:"nodes"`
}

type ghInboxResponse struct {
	Data *struct {
		Review   *ghSearch `json:"review"`
		Mine     *ghSearch `json:"mine"`
		Assigned *ghSearch `json:"assigned"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

// PRInbox asks GitHub, through gh, for open PRs that request the user's
// review, that the user authored, or that are assigned to the user, and
// buckets them. Pass DefaultGH to use the installed gh. Read-only.
func PRInbox(ctx context.Context, runGH GHRunner) (*Inbox, error) {
	if runGH == nil {
		runGH = DefaultGH
	}
	out, runErr := runGH(ctx, "api", "graphql", "-f", "query="+InboxQuery)
	var resp ghInboxResponse
	parseErr := json.Unmarshal(out, &resp)
	if runErr != nil {
		if parseErr == nil && len(resp.Errors) > 0 && resp.Data == nil {
			return nil, fmt.Errorf("gitinsight: GitHub: %s", joinGHErrors(resp))
		}
		return nil, runErr
	}
	if parseErr != nil {
		return nil, fmt.Errorf("gitinsight: unexpected gh output: %w", parseErr)
	}
	if resp.Data == nil {
		if len(resp.Errors) > 0 {
			return nil, fmt.Errorf("gitinsight: GitHub: %s", joinGHErrors(resp))
		}
		return nil, fmt.Errorf("gitinsight: gh returned no data")
	}
	inbox := bucketInbox(resp.Data.Review, resp.Data.Mine, resp.Data.Assigned)
	for _, e := range resp.Errors {
		inbox.Warnings = append(inbox.Warnings, e.Message)
	}
	return inbox, nil
}

func joinGHErrors(resp ghInboxResponse) string {
	msgs := make([]string, 0, len(resp.Errors))
	for _, e := range resp.Errors {
		msgs = append(msgs, e.Message)
	}
	return strings.Join(msgs, "; ")
}

func bucketInbox(review, mine, assigned *ghSearch) *Inbox {
	byURL := map[string]*PullRequest{}
	var order []string
	add := func(s *ghSearch, mark func(*PullRequest)) {
		if s == nil {
			return
		}
		for _, n := range s.Nodes {
			if n.URL == "" { // not a pull request
				continue
			}
			pr, ok := byURL[n.URL]
			if !ok {
				pr = prFromNode(n)
				byURL[n.URL] = pr
				order = append(order, n.URL)
			}
			mark(pr)
		}
	}
	add(review, func(p *PullRequest) { p.ReviewRequested = true })
	add(mine, func(p *PullRequest) { p.Authored = true })
	add(assigned, func(p *PullRequest) { p.Assigned = true })

	idx := map[string]int{}
	inbox := &Inbox{Groups: make([]Group, len(inboxGroups))}
	for i, g := range inboxGroups {
		inbox.Groups[i] = Group{Key: g.key, Title: g.title, Items: []PullRequest{}}
		idx[g.key] = i
	}
	for _, u := range order {
		pr := byURL[u]
		key := classifyPR(pr)
		g := &inbox.Groups[idx[key]]
		g.Items = append(g.Items, *pr)
		inbox.Total++
	}
	for i := range inbox.Groups {
		items := inbox.Groups[i].Items
		sort.SliceStable(items, func(a, b int) bool { return items[a].UpdatedAt > items[b].UpdatedAt })
	}
	return inbox
}

func prFromNode(n ghPRNode) *PullRequest {
	pr := &PullRequest{
		Number: n.Number, Title: n.Title, URL: n.URL, Draft: n.IsDraft, UpdatedAt: n.UpdatedAt,
		ReviewDecision: n.ReviewDecision, Mergeable: n.Mergeable,
	}
	if n.Repository != nil {
		pr.Repo = n.Repository.NameWithOwner
	}
	if n.Author != nil {
		pr.Author = n.Author.Login
	}
	if n.Commits != nil && len(n.Commits.Nodes) > 0 {
		if r := n.Commits.Nodes[len(n.Commits.Nodes)-1].Commit.StatusCheckRollup; r != nil {
			pr.Checks = r.State
		}
	}
	return pr
}

// classifyPR picks exactly one group. A review request wins, then the
// user's own PRs (drafts first, since failing checks or missing reviews are
// expected on a draft), then assignments.
func classifyPR(pr *PullRequest) string {
	if pr.ReviewRequested && !pr.Authored {
		return GroupNeedsReview
	}
	if pr.Authored {
		switch {
		case pr.Draft:
			return GroupDrafts
		case pr.Checks == "FAILURE" || pr.Checks == "ERROR":
			return GroupCIFailing
		case pr.ReviewDecision == "CHANGES_REQUESTED":
			return GroupChangesRequested
		case pr.Mergeable == "CONFLICTING":
			return GroupConflicts
		case pr.ReviewDecision == "APPROVED" && (pr.Checks == "SUCCESS" || pr.Checks == ""):
			return GroupReadyToMerge
		default:
			return GroupWaiting
		}
	}
	return GroupAssigned
}

// DefaultGH runs the installed gh binary with prompts disabled and returns
// stdout (capped at 16 MiB). It returns ErrGHNotFound when gh is missing and
// wraps ErrGHNotAuthenticated when gh is not signed in.
func DefaultGH(ctx context.Context, args ...string) ([]byte, error) {
	bin, err := exec.LookPath("gh")
	if err != nil {
		return nil, ErrGHNotFound
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "NO_COLOR=1", "CLICOLOR=0")
	stdout := &capWriter{max: maxGitOutput}
	stderr := &capWriter{max: maxStderr}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.buf.String())
		if ghNotSignedIn(msg) {
			return stdout.buf.Bytes(), ErrGHNotAuthenticated
		}
		if msg == "" {
			msg = err.Error()
		}
		return stdout.buf.Bytes(), fmt.Errorf("gh %s: %s", subcommand(args), msg)
	}
	return stdout.buf.Bytes(), nil
}

func ghNotSignedIn(stderr string) bool {
	s := strings.ToLower(stderr)
	for _, needle := range []string{"gh auth login", "not logged in", "not logged into", "authentication required", "http 401", "bad credentials"} {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}
