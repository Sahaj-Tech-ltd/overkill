package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Sahaj-Tech-ltd/overkill/internal/atomicfile"
	"github.com/Sahaj-Tech-ltd/overkill/internal/audit"
	"github.com/Sahaj-Tech-ltd/overkill/internal/session"
)

var (
	auditWorkspace  string
	auditJSON       bool
	auditClaims     string
	auditClaimsFile string
	auditSession    string
)

var auditCmd = &cobra.Command{
	Use:   "audit",
	Short: "Completion audit: check an agent's claims against the workspace",
	Long: `The completion audit compares the workspace with a baseline captured
before the work, runs the project's build/test checks, checks each claimed
file change and asks a read-only verification sub-agent to review the claims.

  overkill audit start                     capture the baseline (before work)
  overkill audit run --claims '[...]'      audit the claims (after work)

The baseline is saved under OVERKILL_HOME/audit/baselines, one per workspace,
so start and run can be separate processes. Claims are JSON:
[{"description":"...","files":["path"],"tests_pass":true,"build_pass":true}].
With --session ID the session's transcript is given to the reviewer.`,
}

// auditBaselinePath is the saved baseline for one workspace.
func auditBaselinePath(workspace string) (string, error) {
	home, err := overkillHomeDir()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(workspace))))
	return filepath.Join(home, "audit", "baselines", hex.EncodeToString(sum[:8])+".json"), nil
}

type savedAuditBaseline struct {
	Workspace string          `json:"workspace"`
	Snapshot  *audit.Snapshot `json:"snapshot"`
}

func resolveAuditWorkspace() (string, error) {
	if auditWorkspace != "" {
		return filepath.Abs(auditWorkspace)
	}
	return os.Getwd()
}

func saveAuditBaseline(workspace string, snap *audit.Snapshot) error {
	path, err := auditBaselinePath(workspace)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	raw, err := json.Marshal(savedAuditBaseline{Workspace: workspace, Snapshot: snap})
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(path, raw, 0o600)
}

func loadAuditBaseline(workspace string) (*audit.Snapshot, error) {
	path, err := auditBaselinePath(workspace)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no audit baseline for %s; run 'overkill audit start' before the work", workspace)
	}
	if err != nil {
		return nil, err
	}
	var saved savedAuditBaseline
	if err := json.Unmarshal(raw, &saved); err != nil || saved.Snapshot == nil {
		return nil, fmt.Errorf("audit baseline %s is unreadable; run 'overkill audit start' again", path)
	}
	return saved.Snapshot, nil
}

func parseAuditClaims(inline, file string) ([]audit.Claim, error) {
	raw := []byte(inline)
	if file != "" {
		var err error
		if raw, err = os.ReadFile(file); err != nil {
			return nil, err
		}
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, errors.New(`claims required: --claims '[{"description":"...","files":["path"]}]' or --claims-file`)
	}
	var claims []audit.Claim
	if err := json.Unmarshal(raw, &claims); err != nil {
		return nil, fmt.Errorf("claims: %w", err)
	}
	if len(claims) == 0 || len(claims) > 64 {
		return nil, errors.New("audit: 1..64 claims required")
	}
	for _, c := range claims {
		if c.Description == "" || len(c.Description) > 4096 || len(c.Files) > 128 {
			return nil, errors.New("audit: each claim needs a description (≤4096 chars) and ≤128 files")
		}
	}
	return claims, nil
}

// auditTranscript loads a session's messages as reviewer evidence. Missing
// database or session is not fatal; the audit runs without a transcript.
func auditTranscript(cmd *cobra.Command, id string) string {
	if id == "" {
		return ""
	}
	owner, err := openCommandDatabase(cmd.Context(), cmd, cfg, false)
	if err != nil || owner.DB == nil {
		if owner != nil {
			_ = owner.Close()
		}
		fmt.Fprintln(os.Stderr, "audit: no session database; auditing without the transcript")
		return ""
	}
	defer owner.Close()
	store, err := session.NewPostgresStore(owner.DB)
	if err != nil {
		return ""
	}
	messages, err := store.LoadMessages(cmd.Context(), id)
	if err != nil {
		fmt.Fprintf(os.Stderr, "audit: session %s: %v; auditing without the transcript\n", id, err)
		return ""
	}
	raw, _ := json.Marshal(messages)
	return string(raw)
}

var auditStartCmd = &cobra.Command{
	Use:   "start",
	Short: "Capture the pre-work baseline for the workspace",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		workspace, err := resolveAuditWorkspace()
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Minute)
		defer cancel()
		snap, err := audit.TakeSnapshot(ctx, workspace)
		if err != nil {
			return err
		}
		if err := saveAuditBaseline(workspace, snap); err != nil {
			return err
		}
		if auditJSON {
			return printJSONIndented(cmd.OutOrStdout(), map[string]any{"captured": true, "workspace": workspace, "files": len(snap.Files), "git_sha": snap.GitSHA, "time": snap.Time})
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Audit baseline captured for %s: %d files at %s.\n", workspace, len(snap.Files), snap.GitSHA)
		return nil
	},
}

var auditRunCmd = &cobra.Command{
	Use:   "run [session-id] --claims JSON",
	Short: "Audit claims against the baseline (exit 1 if the audit fails)",
	Args:  cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) == 1 && auditSession == "" {
			auditSession = args[0]
		}
		workspace, err := resolveAuditWorkspace()
		if err != nil {
			return err
		}
		claims, err := parseAuditClaims(auditClaims, auditClaimsFile)
		if err != nil {
			return err
		}
		baseline, err := loadAuditBaseline(workspace)
		if err != nil {
			return err
		}
		auditor, stop := newCompletionAuditor(cfg, workspace)
		defer stop()
		ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Minute)
		defer cancel()
		if transcript := auditTranscript(cmd, auditSession); transcript != "" {
			ctx = audit.WithTranscript(ctx, transcript)
		}
		report := auditor.Audit(ctx, baseline, claims)
		if err := printJSONIndented(cmd.OutOrStdout(), report); err != nil {
			return err
		}
		if !report.Passed {
			return errors.New("completion audit failed; see findings")
		}
		return nil
	},
}

func init() {
	auditCmd.PersistentFlags().StringVar(&auditWorkspace, "workspace", "", "workspace to audit (default: current directory)")
	auditCmd.PersistentFlags().BoolVar(&auditJSON, "json", false, "print JSON (run always prints the JSON report)")
	auditRunCmd.Flags().StringVar(&auditClaims, "claims", "", `claims JSON: [{"description":"...","files":["path"],"tests_pass":true,"build_pass":true}]`)
	auditRunCmd.Flags().StringVar(&auditClaimsFile, "claims-file", "", "read the claims JSON from a file")
	auditRunCmd.Flags().StringVar(&auditSession, "session", "", "session whose transcript the reviewer sees")
	auditCmd.AddCommand(auditStartCmd, auditRunCmd)
	rootCmd.AddCommand(auditCmd)
}
