package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	stdlog "log"
	"os"
	"path/filepath"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/spf13/cobra"

	"github.com/Sahaj-Tech-ltd/overkill/internal/acp/stdio"
	"github.com/Sahaj-Tech-ltd/overkill/internal/api"
	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/session"
)

// The protocol streams, captured before anything else can write to stdout.
var (
	acpStdioIn  io.Reader
	acpStdioOut io.Writer
)

// claimProtocolStdio reserves the real stdin/stdout for protocol frames and
// points os.Stdout at stderr (and os.Stdin at an empty stream), so stray
// prints, config warnings and tool children can never corrupt the protocol.
func claimProtocolStdio() {
	if acpStdioOut != nil {
		return
	}
	acpStdioIn, acpStdioOut = os.Stdin, os.Stdout
	os.Stdout = os.Stderr
	if devNull, err := os.Open(os.DevNull); err == nil {
		os.Stdin = devNull
	}
	log.Logger = log.Output(zerolog.ConsoleWriter{Out: os.Stderr, NoColor: true, TimeFormat: "15:04:05"})
	stdlog.SetOutput(os.Stderr)
}

var acpStdioCmd = &cobra.Command{
	Use:   "stdio",
	Short: "Run Overkill as an Agent Client Protocol agent on stdin/stdout (Zed, JetBrains, T3 Code)",
	Long: `Speak Zed's Agent Client Protocol (JSON-RPC 2.0, one message per line) on
stdin/stdout so editors can run Overkill's agent: Zed (agent_servers), JetBrains
IDEs (acp.json) and T3 Code (custom local ACP agent). stdout carries protocol
frames only; logs go to stderr.

Sessions are stored in PostgreSQL when DATABASE_URL / database_url is set,
otherwise as JSON files under <overkill home>/acp-sessions.

This is unrelated to "overkill acp serve", which is IBM's Agent Communication
Protocol over HTTP.`,
	Args: cobra.NoArgs,
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		claimProtocolStdio()
		return rootCmd.PersistentPreRunE(cmd, args)
	},
	RunE: func(cmd *cobra.Command, args []string) error {
		claimProtocolStdio()
		err := runACPStdio(cmd.Context(), cmd, acpStdioIn, acpStdioOut)
		if err != nil {
			fmt.Fprintf(os.Stderr, "overkill acp stdio: %v\n", err)
		}
		return err
	},
}

// runACPStdio wires the stdio protocol agent to the shared runtime and
// serves until in ends or ctx is cancelled.
func runACPStdio(ctx context.Context, cmd *cobra.Command, in io.Reader, out io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	loaded := cfg
	if loaded == nil {
		loaded = config.Default()
	}
	home, err := config.ConfigDir()
	if err != nil {
		return err
	}
	var store session.Store
	owner, dbErr := openCommandDatabase(ctx, cmd, loaded, false)
	if dbErr != nil {
		log.Warn().Err(dbErr).Msg("acp stdio: database unavailable; storing sessions as files")
		owner = nil
	}
	if owner != nil {
		defer func() { _ = owner.Close() }()
	}
	if owner != nil && owner.DB != nil {
		pg, err := session.NewPostgresStore(owner.DB)
		if err != nil {
			return fmt.Errorf("session store: %w", err)
		}
		store = pg
	} else {
		fs, err := session.NewFileStore(filepath.Join(home, "acp-sessions"))
		if err != nil {
			return err
		}
		store = fs
	}
	var database = owner
	services, err := newRuntimeServices(loaded, func() *sql.DB {
		if database == nil {
			return nil
		}
		return database.DB
	}(), home)
	if err != nil {
		return fmt.Errorf("initialize runtime: %w", err)
	}
	server := api.NewServer(services.APIConfig(store))
	defer server.Close()
	if err := server.StartBackground(ctx); err != nil && !errors.Is(err, context.Canceled) {
		log.Warn().Err(err).Msg("acp stdio: background services unavailable")
	}
	backend := server.StdioBackend()
	defer backend.Close()
	configPath := resolvedCfgPath
	if configPath == "" {
		configPath, _ = config.ConfigPath()
	}
	agent := stdio.NewAgent(backend, stdio.Options{
		Name:       "overkill",
		Version:    Version,
		ConfigPath: configPath,
		Logf:       func(format string, args ...any) { log.Debug().Msgf(format, args...) },
	})
	log.Info().Msg("acp stdio: ready")
	return agent.Serve(ctx, in, out)
}
