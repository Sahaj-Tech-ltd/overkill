package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/Sahaj-Tech-ltd/overkill/internal/claudecode"
)

// claudeCmd manages several Claude Code logins and lets the main one delegate
// to the others. It uses the official CLI and needs no Overkill config.
var claudeCmd = &cobra.Command{
	Use:   "claude",
	Short: "Use several Claude Code accounts, with sub-accounts as sub-agents",
	Long: `Run Claude Code under several accounts. Each account is an isolated
Claude Code profile (CLAUDE_CONFIG_DIR) that you sign in to with Claude Code's
own login; Overkill never reads or stores the credentials.

The main account gets a "delegate" tool that runs tasks on the sub-accounts.

  overkill claude add main --role main
  overkill claude add sub1
  overkill claude add sub2
  overkill claude login main      # repeat for sub1 and sub2
  overkill claude status
  overkill claude start           # main account, can delegate to sub1/sub2`,
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error { return nil },
}

func claudeStore() (*claudecode.Store, error) {
	dir, err := claudecode.DefaultStoreDir()
	if err != nil {
		return nil, err
	}
	return claudecode.NewStore(dir), nil
}

var claudeAddCmd = &cobra.Command{
	Use:   "add <name>",
	Short: "Register a Claude Code account profile",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		store, err := claudeStore()
		if err != nil {
			return err
		}
		role, _ := cmd.Flags().GetString("role")
		configDir, _ := cmd.Flags().GetString("config-dir")
		model, _ := cmd.Flags().GetString("model")
		mode, _ := cmd.Flags().GetString("permission-mode")
		provider, _ := cmd.Flags().GetString("provider")
		account, err := store.Add(claudecode.Account{Name: args[0], Provider: claudecode.Provider(provider), Role: claudecode.Role(role), ConfigDir: configDir, Model: model, PermissionMode: mode})
		if err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Added %s account %q (profile: %s)\nNext: overkill claude login %s\n", account.Role, account.Name, account.ConfigDir, account.Name)
		return nil
	},
}

var claudeRemoveCmd = &cobra.Command{
	Use:   "remove <name>",
	Short: "Unregister an account (its profile folder and login are kept)",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		store, err := claudeStore()
		if err != nil {
			return err
		}
		account, err := store.Remove(args[0])
		if err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Removed %q. Its profile is still at %s; run `claude auth logout` with CLAUDE_CONFIG_DIR set there to sign it out.\n", account.Name, account.ConfigDir)
		return nil
	},
}

var claudeLoginCmd = &cobra.Command{
	Use:   "login <name>",
	Short: "Sign in to an account through Claude Code's own login",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		store, err := claudeStore()
		if err != nil {
			return err
		}
		account, err := store.Get(args[0])
		if err != nil {
			return err
		}
		binary, err := claudecode.FindBinary()
		if err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Signing in %q. Use the account you want for it; a browser window may open.\n", account.Name)
		return runAttached(cmd.Context(), binary, []string{"auth", "login"}, claudecode.Env(os.Environ(), account), "")
	},
}

var claudeStatusCmd = &cobra.Command{
	Use:     "status",
	Aliases: []string{"list", "ls"},
	Short:   "Show accounts and whether each is signed in",
	RunE: func(cmd *cobra.Command, args []string) error {
		store, err := claudeStore()
		if err != nil {
			return err
		}
		accounts, err := store.List()
		if err != nil {
			return err
		}
		if len(accounts) == 0 {
			fmt.Fprintln(cmd.OutOrStdout(), "No accounts yet. Start with: overkill claude add main --role main")
			return nil
		}
		binary, binErr := claudecode.FindBinary()
		w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "NAME\tROLE\tSIGNED IN\tACCOUNT\tPLAN")
		emails := map[string]string{}
		for _, account := range accounts {
			signedIn, email, plan := "unknown", "", ""
			if account.ProviderOrDefault() != claudecode.ProviderClaude {
				signedIn = "see desktop app"
			} else if binErr == nil {
				if status, err := claudecode.Status(cmd.Context(), binary, account); err == nil {
					signedIn, email, plan = "no", "", ""
					if status.LoggedIn {
						signedIn, email, plan = "yes", status.Email, status.SubscriptionType
						if other, dup := emails[strings.ToLower(email)]; dup && email != "" {
							email += " (same as " + other + ")"
						} else if email != "" {
							emails[strings.ToLower(email)] = account.Name
						}
					}
				}
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", account.Name, account.Role, signedIn, email, plan)
		}
		if err := w.Flush(); err != nil {
			return err
		}
		if binErr != nil {
			fmt.Fprintln(cmd.ErrOrStderr(), binErr)
		}
		return nil
	},
}

var claudeStartCmd = &cobra.Command{
	Use:   "start [prompt]",
	Short: "Start Claude Code on the main account with sub-account delegation",
	Long: `Start Claude Code on the main account. It gets an "overkill-accounts" MCP
server with list_accounts and delegate tools that run tasks on the sub-accounts.
With --print, runs one prompt headlessly and prints the answer.`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		store, err := claudeStore()
		if err != nil {
			return err
		}
		main, err := store.Main()
		if err != nil {
			return err
		}
		subs, err := store.Subs()
		if err != nil {
			return err
		}
		if len(subs) == 0 {
			fmt.Fprintln(cmd.ErrOrStderr(), "warning: no sub-accounts registered; delegate will fail until you add one")
		}
		binary, err := claudecode.FindBinary()
		if err != nil {
			return err
		}
		self, err := os.Executable()
		if err != nil {
			return fmt.Errorf("resolve overkill executable: %w", err)
		}
		mcpConfig, err := claudecode.MCPConfig(self)
		if err != nil {
			return err
		}
		mcpPath := filepath.Join(store.Root(), "main-mcp.json")
		if err := os.WriteFile(mcpPath, mcpConfig, 0o600); err != nil {
			return fmt.Errorf("write MCP config: %w", err)
		}
		names := make([]string, 0, len(subs))
		for _, sub := range subs {
			names = append(names, sub.Name)
		}
		print, _ := cmd.Flags().GetBool("print")
		extra, _ := cmd.Flags().GetStringArray("claude-arg")
		claudeArgs := []string{
			"--mcp-config", mcpPath,
			"--allowedTools", "mcp__" + claudecode.MCPServerName + "__list_accounts,mcp__" + claudecode.MCPServerName + "__delegate",
			"--append-system-prompt", delegationPrompt(names),
		}
		if main.Model != "" {
			claudeArgs = append(claudeArgs, "--model", main.Model)
		}
		if main.PermissionMode != "" {
			claudeArgs = append(claudeArgs, "--permission-mode", main.PermissionMode)
		}
		claudeArgs = append(claudeArgs, extra...)
		stdin := ""
		if print {
			if len(args) == 0 {
				return errors.New("--print needs a prompt")
			}
			claudeArgs = append([]string{"-p"}, claudeArgs...)
			stdin = args[0]
		} else if len(args) == 1 {
			claudeArgs = append(claudeArgs, args[0])
		}
		env := claudecode.Env(os.Environ(), main)
		// Delegated tasks run long; the default MCP tool timeout is too short.
		env = append(env, fmt.Sprintf("MCP_TOOL_TIMEOUT=%d", (claudecode.DefaultDelegateTimeout+time.Minute).Milliseconds()))
		return runAttached(cmd.Context(), binary, claudeArgs, env, stdin)
	},
}

func delegationPrompt(subs []string) string {
	return "You are the main account of a team of Claude Code accounts. Sub-accounts available: " +
		strings.Join(subs, ", ") +
		". Use the delegate tool to hand self-contained tasks to them, especially independent work that can run in parallel; each delegated task starts with no knowledge of this conversation, so give complete instructions and keep parallel tasks on separate files. Review their results before relying on them."
}

var claudeDelegateCmd = &cobra.Command{
	Use:   "delegate <task>",
	Short: "Run one task headlessly on a sub-account",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		pool, err := claudePool()
		if err != nil {
			return err
		}
		name, _ := cmd.Flags().GetString("account")
		workDir, _ := cmd.Flags().GetString("workdir")
		if workDir == "" {
			workDir, _ = os.Getwd()
		}
		timeout, _ := cmd.Flags().GetDuration("timeout")
		result, err := pool.Delegate(cmd.Context(), name, claudecode.RunRequest{Prompt: args[0], WorkDir: workDir, Timeout: timeout})
		if err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "[account: %s, turns: %d, %.1fs]\n%s\n", result.Account, result.NumTurns, float64(result.DurationMs)/1000, result.Text)
		if result.IsError {
			return errors.New("sub-agent reported an error")
		}
		return nil
	},
}

var claudeMCPCmd = &cobra.Command{
	Use:    "mcp",
	Short:  "Serve the delegation tools over stdio (started by Claude Code)",
	Hidden: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		pool, err := claudePool()
		if err != nil {
			return err
		}
		workDir, _ := os.Getwd()
		server := &claudecode.MCPServer{Pool: pool, WorkDir: workDir}
		return server.Serve(cmd.Context(), os.Stdin, os.Stdout)
	},
}

func claudePool() (*claudecode.Pool, error) {
	store, err := claudeStore()
	if err != nil {
		return nil, err
	}
	subs, err := store.Subs()
	if err != nil {
		return nil, err
	}
	binary, err := claudecode.FindBinary()
	if err != nil {
		return nil, err
	}
	return claudecode.NewPool(subs, &claudecode.Runner{Binary: binary}), nil
}

// runAttached runs Claude Code on this terminal and propagates its exit code.
func runAttached(ctx context.Context, binary string, args, env []string, stdin string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = env
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	var in io.Reader = os.Stdin
	if stdin != "" {
		in = strings.NewReader(stdin)
	}
	cmd.Stdin = in
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			os.Exit(exitErr.ExitCode())
		}
		return err
	}
	return nil
}

func init() {
	claudeAddCmd.Flags().String("role", string(claudecode.RoleSub), "main, sub or reviewer (codex: reviewer or operator); empty for any job")
	claudeAddCmd.Flags().String("provider", string(claudecode.ProviderClaude), "claude or codex")
	claudeAddCmd.Flags().String("config-dir", "", "Use an existing Claude Code config folder (e.g. ~/.claude) instead of a new profile")
	claudeAddCmd.Flags().String("model", "", "Default model for this account")
	claudeAddCmd.Flags().String("permission-mode", "", "Claude Code permission mode (sub default: acceptEdits)")
	claudeStartCmd.Flags().BoolP("print", "p", false, "Run the prompt headlessly and print the result")
	claudeStartCmd.Flags().StringArray("claude-arg", nil, "Extra argument passed to Claude Code (repeatable)")
	claudeDelegateCmd.Flags().StringP("account", "a", "", "Sub-account to use (default: least busy)")
	claudeDelegateCmd.Flags().StringP("workdir", "w", "", "Working directory (default: current)")
	claudeDelegateCmd.Flags().Duration("timeout", claudecode.DefaultDelegateTimeout, "Maximum run time")

	claudeCmd.AddCommand(claudeAddCmd, claudeRemoveCmd, claudeLoginCmd, claudeStatusCmd, claudeStartCmd, claudeDelegateCmd, claudeMCPCmd)
	rootCmd.AddCommand(claudeCmd)
}
