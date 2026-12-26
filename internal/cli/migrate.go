package cli

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/vyto4ka/vynel/internal/migratetoken"
	"github.com/vyto4ka/vynel/internal/panel/backup"
	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
)

func adminMigrateCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "migrate",
		Short: "One-command panel migration to a new server (issue, inspect or revoke a one-time token)",
	}

	var excludeNodes, noCerts bool
	var panelURL, fallbackIP string
	start := &cobra.Command{
		Use:   "start",
		Short: "Create a one-time token (valid 15m) so the new server can pull this panel directly",
		RunE: withService(func(ctx context.Context, s *service.Service, cmd *cobra.Command, _ []string) error {
			baseURL := strings.TrimSpace(panelURL)
			if baseURL == "" {
				var err error
				baseURL, err = s.MigrationPanelURL(ctx)
				if err != nil {
					return err
				}
			} else {
				u, err := url.Parse(baseURL)
				if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
					return fmt.Errorf("invalid --url %q", baseURL)
				}
				if u.Path == "" || u.Path == "/" {
					if p, perr := s.WebPath(ctx); perr == nil && p != "" {
						u.Path = p
						baseURL = u.String()
					}
				}
			}
			if baseURL == "" {
				return fmt.Errorf("panel domain is not configured: pass --url https://host[:port]/secret/")
			}

			ip := strings.TrimSpace(fallbackIP)
			if ip != "" {
				if net.ParseIP(ip) == nil {
					return fmt.Errorf("invalid --ip %q", ip)
				}
			} else {
				ip = s.PanelFallbackIP(ctx)
			}

			var certFP string
			if u, err := url.Parse(baseURL); err == nil && u.Scheme == "https" {
				certFP = service.PanelCertFingerprint(adminDataDir, u.Hostname())
			}

			secret, st, err := s.CreateMigrationToken(ctx, service.ActorCLI, service.MigrationTokenInput{
				KeepRemoteNodes: !excludeNodes,
				IncludeCerts:    !noCerts,
			})
			if err != nil {
				return err
			}
			encoded := (migratetoken.Token{
				URL:        baseURL,
				IP:         ip,
				CertSHA256: certFP,
				Secret:     secret,
			}).Encode()
			installCmd := strings.TrimSpace(s.InstallCommand(ctx))
			if installCmd == "" {
				installCmd = "bash <(curl -fsSL https://github.com/vyto4ka/vynel/releases/latest/download/install.sh)"
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "token       %s\n", encoded)
			fmt.Fprintf(w, "valid until %s (15m, single handoff)\n", time.Unix(st.ExpiresAt, 0).Format("15:04:05"))
			fmt.Fprintf(w, "nodes       %s\n", map[bool]string{true: "keep external nodes + CA", false: "exclude external nodes"}[st.KeepRemoteNodes])
			fmt.Fprintf(w, "certs       %s\n", map[bool]string{true: "pack real TLS certs", false: "skip"}[st.IncludeCerts])
			fmt.Fprintf(w, "\nRun on the new server:\n  %s --migrate-from '%s'\n", installCmd, encoded)
			fmt.Fprintln(w, "\nOptional domain overrides on the new server: --domain NEW --sub-domain NEW_SUB --web-domain NEW_WEB")
			return nil
		}),
	}
	start.Flags().BoolVar(&excludeNodes, "exclude-nodes", false, "exclude external nodes and CA (same as `admin backup --migration`)")
	start.Flags().BoolVar(&noCerts, "no-certs", false, "do not pack ACME certificates from this server")
	start.Flags().StringVar(&panelURL, "url", "", "override source panel URL (default: configured panel URL)")
	start.Flags().StringVar(&fallbackIP, "ip", "", "override fallback source IP if DNS already moved")

	statusCmd := &cobra.Command{
		Use:   "status",
		Short: "Show current panel migration token state",
		RunE: withService(func(ctx context.Context, s *service.Service, cmd *cobra.Command, _ []string) error {
			st, err := s.MigrationTokenStatus(ctx)
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			switch {
			case st.CommittedAt != 0:
				fmt.Fprintf(w, "state       committed at %s", time.Unix(st.CommittedAt, 0).Format(time.RFC3339))
				if st.NewIP != "" {
					fmt.Fprintf(w, " (new server %s)", st.NewIP)
				}
				fmt.Fprintln(w)
			case st.Active:
				fmt.Fprintf(w, "state       active (expires %s)\n", time.Unix(st.ExpiresAt, 0).Format(time.RFC3339))
				if st.PulledAt != 0 {
					fmt.Fprintf(w, "pulled      %s\n", time.Unix(st.PulledAt, 0).Format(time.RFC3339))
				}
			default:
				fmt.Fprintln(w, "state       none")
			}
			return nil
		}),
	}

	revoke := &cobra.Command{
		Use:   "revoke",
		Short: "Revoke the active migration token",
		RunE: withService(func(ctx context.Context, s *service.Service, cmd *cobra.Command, _ []string) error {
			if err := s.RevokeMigrationToken(ctx, service.ActorCLI); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "migration token revoked")
			return nil
		}),
	}

	var sourceStopped bool
	activate := &cobra.Command{
		Use: "activate", Short: "Recover a standby panel only after permanently stopping its source", Args: cobra.NoArgs,
		RunE: withService(func(ctx context.Context, s *service.Service, cmd *cobra.Command, _ []string) error {
			if !sourceStopped {
				return fmt.Errorf("permanently stop the old panel first, then confirm with --source-stopped")
			}
			if err := s.Store().Tx(ctx, func(q store.DBTX) error {
				_, _, phase, err := store.Handoff(ctx, q)
				if err != nil {
					return err
				}
				if phase != "standby" {
					return fmt.Errorf("only a restored standby panel can be activated")
				}
				if err := store.ClearHandoff(ctx, q); err != nil {
					return err
				}
				return store.AddAudit(ctx, q, store.AuditEntry{Actor: service.ActorCLI.Kind, Action: "migrate.activate", Entity: "setting", Diff: "{}"})
			}); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "standby activated, check the panel before running vynel admin bot resume")
			return nil
		}),
	}
	activate.Flags().BoolVar(&sourceStopped, "source-stopped", false, "confirm the old panel is permanently stopped")
	c.AddCommand(start, statusCmd, revoke, activate)
	return c
}

func migrateCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "migrate",
		Short: "Pull a panel snapshot from another server and coordinate bot handoff",
	}

	var outPath, sourceIP, overrideURL string
	pull := &cobra.Command{
		Use:   "pull TOKEN",
		Short: "Download a one-time migration snapshot from the source panel",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			tok, err := migratetoken.Parse(args[0])
			if err != nil {
				return err
			}
			if strings.TrimSpace(outPath) == "" {
				return fmt.Errorf("--out is required")
			}
			res, err := backup.PullMigration(cmd.Context(), tok, backup.PullOptions{
				OutPath:  outPath,
				SourceIP: sourceIP,
				URL:      overrideURL,
			})
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "pulled %s (%d bytes): %d users, %d nodes", res.Path, res.Bytes, res.Meta.Users, res.Meta.Nodes)
			if res.Meta.HasCerts {
				fmt.Fprint(w, ", TLS certs included")
			}
			if res.UsedIP != "" {
				fmt.Fprintf(w, " (via fallback IP %s)", res.UsedIP)
			}
			fmt.Fprintln(w)
			return nil
		},
	}
	pull.Flags().StringVarP(&outPath, "out", "o", "", "destination archive path")
	pull.Flags().StringVar(&sourceIP, "source-ip", "", "connect to this source IP directly (keeps TLS SNI and Host)")
	pull.Flags().StringVar(&overrideURL, "url", "", "override source panel URL from the token")

	var newIP, gatewayAddr, commitSourceIP, commitURL, dataDir string
	commit := &cobra.Command{
		Use:   "commit TOKEN",
		Short: "Confirm migration completion on the source panel, pause its Telegram bot, and switch external nodes",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			tok, err := migratetoken.Parse(args[0])
			if err != nil {
				return err
			}
			dbPath := filepath.Join(dataDir, "panel.db")
			if _, err := os.Stat(dbPath); err != nil {
				return err
			}
			dst, err := store.Open(cmd.Context(), dbPath)
			if err != nil {
				return err
			}
			defer dst.Close()
			res, err := backup.CommitMigration(cmd.Context(), tok, backup.CommitOptions{
				Destination: dst,
				NewIP:       newIP,
				GatewayAddr: gatewayAddr,
				SourceIP:    commitSourceIP,
				URL:         commitURL,
			})
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			if res.BotPaused {
				fmt.Fprint(w, "handoff committed: source Telegram bot paused")
			} else {
				fmt.Fprint(w, "handoff committed")
			}
			if res.NodesSwitched > 0 {
				fmt.Fprintf(w, "; nodes switched: %d", res.NodesSwitched)
			}
			if len(res.NodesFailed) > 0 {
				fmt.Fprintf(w, "; unconfirmed switches: %s", strings.Join(res.NodesFailed, ", "))
			}
			fmt.Fprintln(w)
			return nil
		},
	}
	commit.Flags().StringVar(&dataDir, "data-dir", DefaultPanelDataDir, "restored panel data directory")
	commit.Flags().StringVar(&newIP, "new-ip", "", "public IP of this new server (recorded in source audit log)")
	commit.Flags().StringVar(&gatewayAddr, "gateway-addr", "", "public host:port of this server's node gateway (auto-switches external nodes)")
	commit.Flags().StringVar(&commitSourceIP, "source-ip", "", "connect to this source IP directly")
	commit.Flags().StringVar(&commitURL, "url", "", "override source panel URL from the token")

	c.AddCommand(pull, commit)
	return c
}
