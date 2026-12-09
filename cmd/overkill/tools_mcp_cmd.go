package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/session"
	"github.com/Sahaj-Tech-ltd/overkill/internal/tools"
	"github.com/Sahaj-Tech-ltd/overkill/internal/toolsmcp"
)

// Tools the calling agent (Claude Code, Codex) already has natively. Offering
// Overkill's copies would only duplicate them and bypass the caller's own
// approval prompts for shell and file writes.
var toolsMCPSkip = map[string]bool{
	"bash": true, "shell": true, "pty_shell": true, "read_file": true, "write_file": true,
	"edit_file": true, "multi_edit": true, "list_dir": true, "glob": true, "grep": true,
	"patch": true, "apply_patch": true, "git": true, "workspace_read": true, "ask_user": true, "fs": true,
}

var sessionNameRE = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

var toolsMCPCmd = &cobra.Command{
	Use:   "tools-mcp",
	Short: "Serve Overkill's agent tools to Claude Code or Codex over MCP (stdio)",
	Long: `Serves Overkill's own agent tools — memory, alarms, standing orders,
playbooks, learnings, journal, tags, todos, canvas, text-to-speech, image,
video and music generation, a ranked repo map (repo_map), messaging gateways,
introspection, skill extraction and more —
as an MCP server on stdin/stdout, so Claude Code and Codex sessions can use
them. Shell and file-editing tools are left out: the calling agent has its own.

Uses Postgres when DATABASE_URL or database_url is set; otherwise only the
file-backed tools are offered.`,
	RunE: runToolsMCP,
}

func runToolsMCP(cmd *cobra.Command, _ []string) error {
	workspace, _ := cmd.Flags().GetString("workspace")
	name, _ := cmd.Flags().GetString("session")
	listOnly, _ := cmd.Flags().GetBool("list")
	if workspace == "" {
		wd, err := os.Getwd()
		if err != nil {
			return err
		}
		workspace = wd
	}
	abs, err := filepath.Abs(workspace)
	if err != nil {
		return err
	}
	name = strings.Trim(sessionNameRE.ReplaceAllString(name, "-"), "-.")
	if name == "" {
		name = "external"
	}
	loaded, err := config.Load("")
	if err != nil {
		return fmt.Errorf("tools-mcp: config: %w", err)
	}
	home, err := config.ConfigDir()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	owner, err := openCommandDatabase(ctx, cmd, loaded, false)
	if err != nil {
		return fmt.Errorf("tools-mcp: database: %w", err)
	}
	defer owner.Close()
	services, err := newRuntimeServices(loaded, owner.DB, home)
	if err != nil {
		return fmt.Errorf("tools-mcp: runtime: %w", err)
	}
	runtime, err := services.BuildSession(ctx, &session.Session{ID: "mcp-" + name, Title: "MCP " + name, Folder: abs})
	if err != nil {
		return fmt.Errorf("tools-mcp: session: %w", err)
	}
	if runtime.Cleanup != nil {
		defer runtime.Cleanup()
	}
	server := &toolsmcp.Server{Name: "overkill-tools", Catalog: registryCatalog{runtime.Tools}, Filter: func(n string) bool { return !toolsMCPSkip[n] }}
	if listOnly {
		for _, def := range server.Definitions() {
			desc, _ := def["description"].(string)
			if i := strings.IndexByte(desc, '\n'); i > 0 {
				desc = desc[:i]
			}
			if len(desc) > 100 {
				desc = desc[:100] + "…"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%-26s %s\n", def["name"], desc)
		}
		return nil
	}
	err = server.Serve(ctx, cmd.InOrStdin(), cmd.OutOrStdout())
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

type registryCatalog struct{ reg *tools.Registry }

func (c registryCatalog) List() []string {
	if c.reg == nil {
		return nil
	}
	return c.reg.List()
}

func (c registryCatalog) Get(name string) (toolsmcp.Tool, error) {
	if c.reg == nil {
		return nil, fmt.Errorf("no tools")
	}
	t, err := c.reg.Get(name)
	if err != nil {
		return nil, err
	}
	return t, nil
}

func init() {
	toolsMCPCmd.Flags().String("workspace", "", "Workspace folder the tools act on (default: current folder)")
	toolsMCPCmd.Flags().String("session", "external", "Name for this caller; memory, todos and journal are kept per name")
	toolsMCPCmd.Flags().Bool("list", false, "Print the tools that would be offered and exit")
	addLocalDatabaseFlags(toolsMCPCmd)
	rootCmd.AddCommand(toolsMCPCmd)
}
