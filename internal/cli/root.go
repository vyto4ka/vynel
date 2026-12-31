// Package cli wires the vynel subcommands.
package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/vyto4ka/vynel/internal/buildinfo"
)

func newRootCommand() *cobra.Command {
	var logLevel string
	root := &cobra.Command{
		Use:           "vynel",
		Short:         "vynel: VPN panel and node (Xray + nginx)",
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.NoArgs,
		RunE:          runMenu,
		PersistentPreRunE: func(*cobra.Command, []string) error {
			var lvl slog.Level
			if err := lvl.UnmarshalText([]byte(logLevel)); err != nil {
				return fmt.Errorf("bad --log-level: %w", err)
			}
			slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl})))
			return nil
		},
	}
	root.PersistentFlags().StringVar(&logLevel, "log-level", "info", "debug|info|warn|error")
	root.AddCommand(versionCmd(), panelCmd(), nodeCmd(), adminCmd(), installCmd(), restoreCmd(), migrateCmd(), firewallCmd(), netCmd(), setupTUICmd(), updateCmd())
	return root
}

// Execute runs the CLI and returns the process exit code.
func Execute() int {
	root := newRootCommand()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := root.ExecuteContext(ctx); err != nil {
		if errors.Is(err, context.Canceled) {
			return 0
		}
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	return 0
}

func versionCmd() *cobra.Command {
	var readinessProtocol bool
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Print the version",
		Run: func(cmd *cobra.Command, _ []string) {
			if readinessProtocol {
				fmt.Fprintln(cmd.OutOrStdout(), "1")
				return
			}
			fmt.Fprintln(cmd.OutOrStdout(), "vynel", buildinfo.String())
		},
	}
	cmd.Flags().BoolVar(&readinessProtocol, "readiness-protocol", false, "Report the startup readiness socket protocol")
	_ = cmd.Flags().MarkHidden("readiness-protocol")
	return cmd
}

func installCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "install",
		Short: "Print the server installer command",
		RunE: func(cmd *cobra.Command, _ []string) error {
			fmt.Fprintln(cmd.OutOrStdout(), "Run the installer on the server as root:")
			fmt.Fprintln(cmd.OutOrStdout(), "  bash <(curl -fsSL https://github.com/vyto4ka/vynel/releases/latest/download/install.sh)")
			return nil
		},
	}
}
