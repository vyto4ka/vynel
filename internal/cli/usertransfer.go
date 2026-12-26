package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/vyto4ka/vynel/internal/panel/service"
	"github.com/vyto4ka/vynel/internal/panel/store"
	"github.com/vyto4ka/vynel/internal/panel/usertransfer"
)

// userTransferCmd is `vynel admin user transfer export|import`: moving users between
// installations (vynel panels, Remnawave, 3x-ui) without a full backup.
func userTransferCmd() *cobra.Command {
	c := &cobra.Command{Use: "transfer", Short: "Move users between panels (export and import without a backup)"}

	var status, search, password string
	export := &cobra.Command{
		Use: "export [FILE]", Short: "Write the users as a JSON file (default: users-export.json)", Args: cobra.MaximumNArgs(1),
		RunE: withService(func(ctx context.Context, s *service.Service, cmd *cobra.Command, args []string) error {
			path := "users-export.json"
			if len(args) == 1 {
				path = args[0]
			}
			f, err := usertransfer.Export(ctx, s.Store(), usertransfer.ExportOptions{Filter: store.UserFilter{Status: status, Search: search}})
			if err != nil {
				return err
			}
			b, err := f.Marshal()
			if err != nil {
				return err
			}
			if password != "" {
				if b, err = usertransfer.Encrypt(b, password); err != nil {
					return err
				}
			}
			if err := writeUserExport(path, b); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "exported %d users to %s\n", f.Meta.Users, path)
			return nil
		}),
	}
	export.Flags().StringVar(&status, "status", "", "only this status: active|disabled|limited|expired")
	export.Flags().StringVar(&search, "search", "", "substring of username or note")
	export.Flags().StringVar(&password, "password", "", "encrypt the file with this password (age; the file has tokens, so protect it)")

	var mode, importPassword string
	var dryRun, reissue, withTraffic, createGroups bool
	importCmd := &cobra.Command{
		Use: "import FILE", Short: "Read users from a vynel export file (or raw Remnawave /api/users JSON)", Args: cobra.ExactArgs(1),
		RunE: withService(func(ctx context.Context, s *service.Service, cmd *cobra.Command, args []string) error {
			b, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			if b, err = usertransfer.Decrypt(b, importPassword); err != nil {
				return err
			}
			f, err := usertransfer.Unmarshal(b)
			if err != nil {
				return err
			}
			rep, err := importFile(ctx, s, f, usertransfer.ImportOptions{
				Mode:          mode,
				DryRun:        dryRun,
				WithTraffic:   withTraffic,
				ReissueTokens: reissue,
				CreateGroups:  createGroups,
				Actor:         "cli",
			})
			if err != nil {
				return err
			}
			printImportReport(cmd.OutOrStdout(), f, rep, dryRun)
			return nil
		}),
	}
	importCmd.Flags().StringVar(&mode, "mode", "skip", "what to do with users already here: skip, upsert or rename")
	importCmd.Flags().StringVar(&importPassword, "password", "", "password of an encrypted export file")
	importCmd.Flags().BoolVar(&dryRun, "dry-run", false, "only report what would happen")
	importCmd.Flags().BoolVar(&withTraffic, "with-traffic", true, "copy used traffic counters from the file")
	importCmd.Flags().BoolVar(&createGroups, "create-groups", false, "auto-create missing groups and grant them access to all inbounds")
	importCmd.Flags().BoolVar(&reissue, "reissue-tokens", false, "give imported users new subscription links and print them")

	var rnURL, rnToken string
	var rnMode string
	var rnDryRun, rnReissue, rnWithTraffic, rnCreateGroups bool
	importRn := &cobra.Command{
		Use: "import-remnawave", Short: "Pull users from a Remnawave panel over its API", Args: cobra.NoArgs,
		RunE: withService(func(ctx context.Context, s *service.Service, cmd *cobra.Command, _ []string) error {
			// CLI runs locally under admin control: the source panel may sit in a private LAN or loopback.
			f, err := usertransfer.FetchRemnawave(ctx, usertransfer.RemnawavePanel{BaseURL: rnURL, Token: rnToken, AllowPrivate: true})
			if err != nil {
				return err
			}
			rep, err := importFile(ctx, s, f, usertransfer.ImportOptions{
				Mode:          rnMode,
				DryRun:        rnDryRun,
				WithTraffic:   rnWithTraffic,
				ReissueTokens: rnReissue,
				CreateGroups:  rnCreateGroups,
				Actor:         "cli",
			})
			if err != nil {
				return err
			}
			printImportReport(cmd.OutOrStdout(), f, rep, rnDryRun)
			return nil
		}),
	}
	importRn.Flags().StringVar(&rnURL, "url", "", "Remnawave panel address, e.g. https://panel.example.com")
	importRn.Flags().StringVar(&rnToken, "token", "", "Remnawave API token (Panel → API tokens)")
	importRn.Flags().StringVar(&rnMode, "mode", "skip", "what to do with users already here: skip, upsert or rename")
	importRn.Flags().BoolVar(&rnDryRun, "dry-run", false, "only report what would happen")
	importRn.Flags().BoolVar(&rnWithTraffic, "with-traffic", true, "copy used traffic counters from Remnawave")
	importRn.Flags().BoolVar(&rnCreateGroups, "create-groups", true, "auto-create missing Internal Squads as groups with access to all inbounds")
	importRn.Flags().BoolVar(&rnReissue, "reissue-tokens", false, "mint new subscription tokens instead of keeping Remnawave shortUuid")

	var xuiMode string
	var xuiDryRun, xuiReissue bool
	importXUI := &cobra.Command{
		Use: "import-3xui DB", Short: "Pull users from a 3x-ui database file", Args: cobra.ExactArgs(1),
		RunE: withService(func(ctx context.Context, s *service.Service, cmd *cobra.Command, args []string) error {
			f, err := usertransfer.FetchXUI(ctx, args[0])
			if err != nil {
				return err
			}
			rep, err := importFile(ctx, s, f, usertransfer.ImportOptions{
				Mode: xuiMode, DryRun: xuiDryRun, ReissueTokens: xuiReissue, WithTraffic: true, Actor: "cli",
			})
			if err != nil {
				return err
			}
			printImportReport(cmd.OutOrStdout(), f, rep, xuiDryRun)
			return nil
		}),
	}
	importXUI.Flags().StringVar(&xuiMode, "mode", "skip", "what to do with users already here: skip, upsert or rename")
	importXUI.Flags().BoolVar(&xuiDryRun, "dry-run", false, "only report what would happen")
	importXUI.Flags().BoolVar(&xuiReissue, "reissue-tokens", false, "give imported users new subscription links and print them")

	c.AddCommand(export, importCmd, importRn, importXUI)
	return c
}

// writeUserExport replaces regular files atomically. Exports contain live subscription tokens,
// so the replacement must have private permissions even when an existing file was shared.
func writeUserExport(path string, data []byte) error {
	if info, err := os.Stat(path); err == nil {
		if !info.Mode().IsRegular() {
			return os.WriteFile(path, data, 0o600) // allow output to a named pipe or device
		}
		path, err = filepath.EvalSymlinks(path)
		if err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".vynel-users-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// importFile runs an import through the service so tokens and links come from it.
func importFile(ctx context.Context, s *service.Service, f *usertransfer.ExportFile, opt usertransfer.ImportOptions) (*usertransfer.Report, error) {
	im := usertransfer.NewImporter(s.Store(), opt)
	im.NewTokenFn = service.NewSubToken
	im.LinkFn = func(u *store.User) (string, error) { return s.SubscriptionURL(ctx, u) }
	return im.Import(ctx, f)
}

func printImportReport(w io.Writer, f *usertransfer.ExportFile, rep *usertransfer.Report, dryRun bool) {
	title := "imported"
	if dryRun {
		title = "would import"
	}
	fmt.Fprintf(w, "%s %d of %d users: created %d, updated %d, skipped %d, renamed %d, failed %d\n",
		title, rep.Created+rep.Updated, f.Meta.Users, rep.Created, rep.Updated, rep.Skipped, rep.Renamed, rep.Failed)
	for _, p := range rep.Problems {
		fmt.Fprintf(w, "  problem: %s\n", p)
	}
	if created := rep.CreatedGroups(); len(created) > 0 {
		fmt.Fprintf(w, "created groups (with access to all inbounds): %v\n", created)
	}
	if missing := rep.MissingGroups(); len(missing) > 0 {
		fmt.Fprintf(w, "groups not on this panel (users landed without them): %v\n", missing)
	}
	for _, l := range rep.Links {
		fmt.Fprintf(w, "  new link: %s  %s\n", l.Username, l.Link)
	}
}
