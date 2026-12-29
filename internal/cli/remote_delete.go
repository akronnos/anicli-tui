package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/mux"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/transfer"
)

func newRemoteDeleteCmd() *cobra.Command {
	var (
		remoteDir     string
		noTrash       bool
		dryRun        bool
		yes           bool
		askPassword   bool
		passwordStdin bool
	)
	cmd := &cobra.Command{
		Use:     i18n.T("delete <file.tar.enc>..."),
		Aliases: []string{"rm"},
		Short:   i18n.T("Delete containers, after telling what is nowhere else in the backup"),
		Long: i18n.T(`Deletes containers with all their parts. Before asking, it reads what is new in the backup and
tells what becomes of what they have: ✗ is nowhere else, ✓ stays in another container, and
! is what you may miss, such as openings and songs. Several are considered all together.

On Google Drive they go to the trash, which still takes up space until it is emptied (in the
TUI: o, then e); with --no-trash they are deleted for good. To delete only some of the files
of a container, use "anicli remote edit".`),
		Example: "  anicli remote delete Frieren.tar.enc\n" +
			"  anicli remote delete \"gdrive2:Animes/Frieren.tar.enc\" --dry-run",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, out := cmd.Context(), cmd.OutOrStdout()
			settings, err := config.Load()
			if err != nil {
				return err
			}
			archive.SetBackupRemotes(settings.Remotes())
			pass, err := config.ResolvePassword(settings, config.PasswordOptions{
				AskInteractive: askPassword,
				FromStdin:      passwordStdin,
				PromptLabel:    i18n.T("Password of the .tar.enc containers"),
			})
			if err != nil {
				return err
			}
			opts := queue.DeleteOptions(settings, noTrash)
			targets := make([]string, len(args))
			for i, a := range args {
				targets[i] = archive.ResolveRemoteArchiveTarget(ctx, nonEmpty(remoteDir, settings.DefaultRemote), a, settings.RcloneBin, settings.RcloneFlags)
			}
			found := archive.FindDeletions(ctx, targets, opts)
			var ds []archive.Found
			for i, d := range found {
				switch {
				case d.Err != nil:
					return fmt.Errorf("%s: %w", args[i], d.Err)
				case !d.Entry.IsArchive:
					return i18n.Errorf("%s isn't a .tar.enc container", args[i])
				}
				again := false // a part stands for its container
				for _, o := range ds {
					again = again || o.Entry.RemotePath == d.Entry.RemotePath
				}
				if !again {
					ds = append(ds, d)
				}
			}
			inv, err := backupNow(ctx, cmd.ErrOrStderr(), settings, pass)
			if err != nil {
				return err
			}
			trash := tellDeletion(ctx, out, inv, ds, opts)
			if dryRun {
				i18n.Fprintf(out, "Nothing was changed (--dry-run).\n")
				return nil
			}
			if !yes && !agrees(cmd.InOrStdin(), out, i18n.F("Delete %d container(s)? [y/N] ", len(ds))) {
				i18n.Fprintf(out, "Nothing was changed.\n")
				return nil
			}
			var failed []error
			var gone []string
			archive.DeleteRemote(ctx, ds, opts, func(i int, err error) {
				e := ds[i].Entry
				switch {
				case err != nil:
					failed = append(failed, fmt.Errorf("%s: %w", e.RemotePath, err))
					return
				case trash[i]:
					i18n.Fprintf(out, "✓ %s went to Google Drive's trash\n", e.RemotePath)
				default:
					i18n.Fprintf(out, "✓ %s deleted: %s freed\n", e.RemotePath, transfer.FormatBytes(ds[i].Size()))
				}
				gone = append(gone, e.RemotePath)
			})
			if len(gone) > 0 {
				backup.Forget(gone)
			}
			return errors.Join(failed...)
		},
	}
	cmd.Flags().BoolVar(&noTrash, "no-trash", false, i18n.T("Delete for good, without Google Drive's trash"))
	cmd.Flags().BoolVarP(&dryRun, "dry-run", "n", false, i18n.T("Only show what it would do"))
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, i18n.T("Delete without asking"))
	cmd.Flags().StringVarP(&remoteDir, "remote", "r", "", i18n.T("Base rclone remote directory (default: default_remote)"))
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, i18n.T("Ask for the password"))
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, i18n.T("Read the password from the first line of stdin"))
	return cmd
}

// tellDeletion says what becomes of what the containers ds have, and which of them
// go to a trash.
func tellDeletion(ctx context.Context, out io.Writer, inv *backup.Inventory, ds []archive.Found, opts archive.DeleteOptions) (trash []bool) {
	gone := make([]archive.RemoteEntry, len(ds))
	for i, d := range ds {
		gone[i] = d.Entry
	}
	fates, doubt := inv.Fates(gone, func(targets []string) map[string]archive.RemoteEntry {
		now := make(map[string]archive.RemoteEntry, len(targets))
		for i, d := range archive.FindDeletions(ctx, targets, opts) {
			if d.Err == nil {
				now[targets[i]] = d.Entry
			}
		}
		return now
	})
	trash = make([]bool, len(ds))
	some := false
	for i, d := range ds {
		fmt.Fprintf(out, "%s (%s)\n", d.Entry.RemotePath, transfer.FormatBytes(d.Size()))
		for _, p := range d.Entry.Parts {
			fmt.Fprintf(out, "  + %s\n", p.RemotePath)
		}
		lines := fates[i].Lines()
		if _, _, ok := archive.BackupRemoteOf(d.Entry.RemotePath); !ok {
			lines = []string{i18n.T("It is outside the backup, so I don't know what is in it.")}
		}
		for _, l := range lines {
			fmt.Fprintf(out, "  %s\n", l)
		}
		trash[i] = !opts.Forever
		for _, f := range d.Files() {
			trash[i] = trash[i] && archive.HasTrash(ctx, f.RemotePath, opts.RcloneBin, opts.RcloneFlags)
		}
		some = some || trash[i]
		if !trash[i] {
			i18n.Fprintf(out, "  It can't be undone: it doesn't go to a trash.\n")
		}
	}
	if len(doubt) > 0 {
		fmt.Fprintln(out, i18n.F("! I didn't count on %s: it went or changed after the backup was read, or the remote didn't answer.", backup.ShortTargets(doubt)))
	}
	if some {
		i18n.Fprintf(out, "On Google Drive it goes to the trash: you can get it back for %d days, but it takes up space until then.\n", archive.TrashDays)
	}
	return trash
}

// backupNow reads what is new in the backup, and sorts out what is there.
func backupNow(ctx context.Context, warn io.Writer, settings config.Settings, pass string) (*backup.Inventory, error) {
	progress := newLineProgress(os.Stderr, false)
	defer progress("")
	progress(i18n.T("Reading the backup…"))
	cs, warning, err := backup.Scan(ctx, backup.Options{
		Remote: settings.DefaultRemote, Password: pass, RcloneBin: settings.RcloneBin, RcloneFlags: settings.RcloneFlags,
		OnRead: func(done, total int, _ []backup.Container) {
			if total > 0 {
				progress(i18n.F("Reading the containers: %d of %d", done, total))
			}
		},
	})
	if err != nil {
		return nil, err
	}
	inv := backup.Identify(ctx, cs, knownAnime(ctx), false)
	progress("")
	for _, w := range []string{warning, inv.Warning} {
		if w != "" {
			i18n.Fprintf(warn, "Warning: %s\n", w)
		}
	}
	return inv, nil
}

// tellLeftovers says, after a merge, which other containers of the backup still have
// what it took the place of, and how to delete them. The merge is done by then, so
// what goes wrong here is no error of it. A backup that was never read may take many
// minutes, for which nobody asked.
func tellLeftovers(ctx context.Context, out, warn io.Writer, settings config.Settings, pass string, rs []mux.Replaced) {
	backup.NoteReplaced(rs)
	if len(rs) == 0 || len(backup.Known()) == 0 {
		return
	}
	inv, err := backupNow(ctx, warn, settings, pass)
	if err != nil {
		i18n.Fprintf(warn, "Warning: couldn't see whether the old version is anywhere else in the backup: %v\n", err)
		return
	}
	left := inv.Leftovers(rs)
	spare, others := backup.LeftBehind(left)
	if targets, _ := backup.Spare(left); len(targets) > 0 {
		quoted := make([]string, len(targets))
		for i, t := range targets {
			quoted[i] = fmt.Sprintf("%q", t)
		}
		i18n.Fprintf(out, "%s To delete it: anicli remote delete %s\n", spare, strings.Join(quoted, " "))
	}
	if others != "" {
		fmt.Fprintln(out, others)
	}
}
