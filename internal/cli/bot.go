package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/vyto4ka/vynel/internal/buildinfo"
	"github.com/vyto4ka/vynel/internal/panel/backup"
	"github.com/vyto4ka/vynel/internal/panel/service"
)

var fetchBotUsername = defaultFetchBotUsername

func defaultFetchBotUsername(ctx context.Context, token string) string {
	if strings.TrimSpace(token) == "" {
		return ""
	}
	callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(callCtx, http.MethodGet, "https://api.telegram.org/bot"+token+"/getMe", nil)
	if err != nil {
		return ""
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var payload struct {
		OK     bool `json:"ok"`
		Result struct {
			Username string `json:"username"`
		} `json:"result"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&payload); err != nil || !payload.OK {
		return ""
	}
	return strings.TrimSpace(payload.Result.Username)
}

func adminBotCmd() *cobra.Command {
	c := &cobra.Command{
		Use: "bot", Short: "Telegram bot: token, binding admins",
		RunE: withService(func(ctx context.Context, s *service.Service, cmd *cobra.Command, _ []string) error {
			w := cmd.OutOrStdout()
			if s.BotToken(ctx) == "" {
				fmt.Fprintln(w, "token    not set: vynel admin bot token 123456:AA… (from @BotFather)")
			} else {
				fmt.Fprintln(w, "token    set")
				if s.BotPaused(ctx) {
					fmt.Fprintln(w, "paused   yes (resume with: vynel admin bot resume)")
				}
			}
			as, err := s.BotAdmins(ctx)
			if err != nil {
				return err
			}
			for _, a := range as {
				fmt.Fprintf(w, "admin    %d %s @%s (since %s)\n", a.ID, a.Name, a.Username, time.Unix(a.BoundAt, 0).Format("2006-01-02"))
			}
			if len(as) == 0 {
				fmt.Fprintln(w, "admins   none: vynel admin bot code, then send /start CODE to the bot")
			}
			return nil
		}),
	}
	token := &cobra.Command{
		Use: "token TOKEN", Short: "Set the bot token from @BotFather (empty string turns the bot off)", Args: cobra.ExactArgs(1),
		RunE: withService(func(ctx context.Context, s *service.Service, cmd *cobra.Command, args []string) error {
			if err := s.SetBotToken(ctx, service.ActorCLI, args[0]); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "saved; the panel starts the bot within a few seconds")
			return nil
		}),
	}
	code := &cobra.Command{
		Use: "code", Short: "Create a one-time code that binds your Telegram account (send /start CODE to the bot)",
		RunE: withService(func(ctx context.Context, s *service.Service, cmd *cobra.Command, _ []string) error {
			tok := s.BotToken(ctx)
			if tok == "" {
				fmt.Fprintln(cmd.ErrOrStderr(), "warning: bot token is not set; run 'vynel admin bot token TOKEN' first")
			}
			c, err := s.NewBindCode(ctx, service.ActorCLI)
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "code %s (valid %s): send the bot\n\n  /start %s\n", c, service.BindCodeTTL, c)
			if user := fetchBotUsername(ctx, tok); user != "" {
				fmt.Fprintf(w, "  https://t.me/%s?start=%s\n", user, c)
			}
			return nil
		}),
	}
	unbind := &cobra.Command{
		Use: "unbind TELEGRAM_ID", Short: "Remove an admin from the bot", Args: cobra.ExactArgs(1),
		RunE: withService(func(ctx context.Context, s *service.Service, _ *cobra.Command, args []string) error {
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return fmt.Errorf("bad id %q", args[0])
			}
			return s.RemoveBotAdmin(ctx, service.ActorCLI, id)
		}),
	}
	pause := &cobra.Command{
		Use: "pause", Short: "Pause the Telegram bot without removing its token (e.g. during panel migration)",
		RunE: withService(func(ctx context.Context, s *service.Service, cmd *cobra.Command, _ []string) error {
			if err := s.SetBotPaused(ctx, service.ActorCLI, true); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "bot paused")
			return nil
		}),
	}
	resume := &cobra.Command{
		Use: "resume", Short: "Resume a paused Telegram bot",
		RunE: withService(func(ctx context.Context, s *service.Service, cmd *cobra.Command, _ []string) error {
			if err := s.SetBotPaused(ctx, service.ActorCLI, false); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "bot resumed")
			return nil
		}),
	}
	c.AddCommand(token, code, unbind, pause, resume)
	return c
}

func adminLoginLinkCmd() *cobra.Command {
	return &cobra.Command{
		Use: "login-link", Short: "A one-time link into the web panel without a password (valid 1 minute)",
		RunE: withService(func(ctx context.Context, s *service.Service, cmd *cobra.Command, _ []string) error {
			link, exp, err := s.LoginLink(ctx, service.ActorCLI)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s\n(single use, valid until %s)\n", link, exp.Format("15:04:05 MST"))
			return nil
		}),
	}
}

func adminBackupCmd() *cobra.Command {
	var out string
	var migration, keepNodes, includeCerts bool
	c := &cobra.Command{
		Use: "backup", Short: "Write a backup (database + internal CA) to a .tar.gz",
		RunE: withService(func(ctx context.Context, s *service.Service, cmd *cobra.Command, _ []string) error {
			tmp, err := os.CreateTemp(filepath.Dir(absOr(out, ".")), ".vynel-backup-*")
			if err != nil {
				return err
			}
			defer func() { _ = os.Remove(tmp.Name()) }() // no-op after the rename
			meta, err := backup.CreateWithOptions(ctx, s.Store(), adminDataDir, buildinfo.Version, tmp, backup.CreateOptions{
				Migration:       migration,
				KeepRemoteNodes: keepNodes,
				IncludeCerts:    includeCerts,
			})
			if err != nil {
				tmp.Close()
				return err
			}
			if err := tmp.Close(); err != nil {
				return err
			}
			dst := out
			if dst == "" {
				dst = backup.FileName(meta, s.BotLocation(ctx))
			}
			if pw := s.BackupPassword(ctx); pw != "" {
				// Encryption is on (backup.password): this copy is encrypted like the others.
				plain, err := os.ReadFile(tmp.Name())
				if err != nil {
					return err
				}
				enc, err := backup.Encrypt(plain, pw)
				if err != nil {
					return err
				}
				if err := os.WriteFile(tmp.Name(), enc, 0o600); err != nil {
					return err
				}
				if out == "" {
					dst += backup.EncryptedExt
				}
			}
			if err := os.Rename(tmp.Name(), dst); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s: %d users, %d nodes\n", dst, meta.Users, meta.Nodes)
			return nil
		}),
	}
	c.Flags().StringVarP(&out, "out", "o", "", "file name (default vynel-backup-<domain>-<date>.tar.gz in the current directory)")
	c.Flags().BoolVar(&migration, "migration", false, "strip old server IP bindings for moving to a new server (also removes external nodes unless --keep-nodes is set)")
	c.Flags().BoolVar(&keepNodes, "keep-nodes", false, "with --migration, keep external nodes, their access rules and the internal CA")
	c.Flags().BoolVar(&includeCerts, "certs", false, "pack real (non-placeholder) TLS certificates and ACME account keys for zero-downtime HTTPS")
	return c
}

func absOr(p, def string) string {
	if p == "" {
		p = def
	}
	a, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	if p == def {
		return filepath.Join(a, "x")
	}
	return a
}

func promptBackupPassword(errOut io.Writer) (string, error) {
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprint(errOut, "backup password: ")
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(errOut)
		return string(b), err
	}
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return "", nil
	}
	defer tty.Close()
	if !term.IsTerminal(int(tty.Fd())) {
		return "", nil
	}
	fmt.Fprint(tty, "backup password: ")
	b, rerr := term.ReadPassword(int(tty.Fd()))
	fmt.Fprintln(tty)
	return string(b), rerr
}

func writeShellKV(w io.Writer, vals map[string]string) error {
	quote := func(s string) string {
		s = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(s)
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if _, err := fmt.Fprintf(w, "%s=%s\n", k, quote(vals[k])); err != nil {
			return err
		}
	}
	return nil
}

// isDefaultPanelDir also recognizes relative paths and symlinks to the active data directory.
func isDefaultPanelDir(dir string) bool {
	if filepath.Clean(dir) == DefaultPanelDataDir {
		return true
	}
	defaultDir, err := os.Stat(DefaultPanelDataDir)
	if err != nil {
		return false
	}
	target, err := os.Stat(dir)
	return err == nil && os.SameFile(defaultDir, target)
}

func restoreCmd() *cobra.Command {
	var dataDir, password string
	var yes, inspectShell bool
	c := &cobra.Command{
		Use:   "restore BACKUP.tar.gz",
		Short: "Restore the panel from a backup (stop the panel first: systemctl stop vynel)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if password == "" {
				password = os.Getenv("VYNEL_BACKUP_PASSWORD")
			}
			enc, err := backup.IsEncrypted(args[0])
			if err != nil {
				return err
			}
			if enc && password == "" {
				pw, perr := promptBackupPassword(cmd.ErrOrStderr())
				if perr != nil {
					return perr
				}
				password = pw
			}
			if inspectShell {
				info, err := backup.InspectSetup(cmd.Context(), args[0], password)
				if err != nil {
					return err
				}
				bool01 := func(v bool) string {
					if v {
						return "1"
					}
					return "0"
				}
				sessPaths := ""
				if info.SessionPaths {
					sessPaths = "yes"
				}
				return writeShellKV(cmd.OutOrStdout(), map[string]string{
					"BACKUP_ADMIN_LOGIN":        info.AdminLogin,
					"BACKUP_COUNTRY":            info.Country,
					"BACKUP_DOMAIN":             info.Domain,
					"BACKUP_EMAIL":              info.Email,
					"BACKUP_GATEWAY_LISTEN":     info.GatewayListen,
					"BACKUP_GATEWAY_IP_MISSING": bool01(info.GatewayIPMissing),
					"BACKUP_HAS_BOT":            bool01(info.HasBot),
					"BACKUP_HAS_CERTS":          bool01(info.Meta.HasCerts),
					"BACKUP_KEEP_REMOTE_NODES":  bool01(info.Meta.KeepRemoteNodes),
					"BACKUP_LOGIN_MODE":         info.LoginMode,
					"BACKUP_MIGRATION":          bool01(info.Meta.Migration),
					"BACKUP_MODE":               info.Mode,
					"BACKUP_NAME":               info.NodeName,
					"BACKUP_PASSWORD":           password,
					"BACKUP_REMOTE_NODES":       strconv.Itoa(info.RemoteNodes),
					"BACKUP_SESSION_PATHS":      sessPaths,
					"BACKUP_SUB_DOMAIN":         info.SubDomain,
					"BACKUP_USERS":              strconv.Itoa(info.Meta.Users),
					"BACKUP_WEB_DOMAIN":         info.WebDomain,
				})
			}
			if isDefaultPanelDir(dataDir) && exec.CommandContext(cmd.Context(), "systemctl", "is-active", "--quiet", "vynel.service").Run() == nil {
				return fmt.Errorf("vynel.service is running: stop it before restoring (`systemctl stop vynel`)")
			}
			meta, err := backup.InspectFile(args[0], password)
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "backup of %s from %s (vynel %s): %d users, %d nodes\n", meta.Domain,
				time.Unix(meta.CreatedAt, 0).Format("2006-01-02 15:04"), meta.Version, meta.Users, meta.Nodes)
			if _, err := os.Stat(filepath.Join(dataDir, "panel.db")); err == nil && !yes {
				return fmt.Errorf("%s already has data; it will be moved aside, not deleted — repeat with --yes", dataDir)
			}
			_, aside, err := backup.Restore(args[0], dataDir, password)
			if err != nil {
				return err
			}
			fmt.Fprintf(w, "restored into %s\n", dataDir)
			if aside != "" {
				fmt.Fprintf(w, "the previous data is in %s\n", aside)
			}
			fmt.Fprintln(w, "start the panel: systemctl start vynel (on a new IP, run on every node: vynel node set-panel NEW_IP:9443)")
			return nil
		},
	}
	c.Flags().StringVar(&dataDir, "data-dir", DefaultPanelDataDir, "panel data directory")
	c.Flags().BoolVar(&yes, "yes", false, "replace existing data (it is moved aside)")
	c.Flags().StringVar(&password, "password", "", "password of an encrypted backup (.age); or VYNEL_BACKUP_PASSWORD, or asked")
	c.Flags().BoolVar(&inspectShell, "inspect-shell", false, "output installation settings from the backup as shell assignments")
	_ = c.Flags().MarkHidden("inspect-shell")
	return c
}
