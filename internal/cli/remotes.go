package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
	"anicli-tui/internal/gdrive"
	"anicli-tui/internal/i18n"
)

func newRemotesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "remotes",
		Short: i18n.T("Show and change the remotes that the backup is on (more than one adds up their space)"),
		Long: i18n.T("The backup can be on several rclone remotes, to add up their space: another account,\n" +
			"another service or another folder. They all have the same structure (0-9, Letra A..Z)\n" +
			"and are shown together in the Remote tab, in the library and in `anicli remote ls`.\n" +
			"\n" +
			"  - A new anime goes to the default remote.\n" +
			"  - What an anime of the backup lacks goes to where it is.\n" +
			"  - --remote (or the destination in the upload window) picks another for that upload\n" +
			"    alone; the parts of an anime can be on different remotes and open as one.\n" +
			"  - `anicli remote move` takes an anime of the backup to another remote.\n" +
			"\n" +
			"`anicli remotes create` signs in to a Google Drive and makes its remote. Those of other\n" +
			"services come from `rclone config`, and `anicli remotes add` takes them."),
		Example: "  anicli remotes\n" +
			"  anicli remotes create gdrive2 --client-secret ~/Downloads\n" +
			"  anicli remotes add gdrive2:Animes\n" +
			"  anicli remotes default gdrive2:Animes\n" +
			"  anicli remotes rm gdrive2:Animes",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := config.Load()
			if err != nil {
				return err
			}
			if s.DefaultRemote == "" {
				fmt.Fprintln(cmd.OutOrStdout(), i18n.T("No remote is set: `anicli remotes add gdrive:Animes`"))
				return nil
			}
			printRemotes(cmd.Context(), cmd.OutOrStdout(), s)
			return nil
		},
	}
	change := func(use, short, done string, aliases []string, apply func(*config.Settings, string) error) *cobra.Command {
		return &cobra.Command{
			Use:     i18n.F("%s <remote:folder>", use),
			Aliases: aliases,
			Short:   short,
			Args:    cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				s, err := config.Load()
				if err != nil {
					return err
				}
				sync := s.SyncRemote
				if err := apply(&s, args[0]); err != nil {
					return err
				}
				if err := config.Save(s); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), done+"\n", args[0])
				if s.DefaultRemote != "" {
					i18n.Fprintf(cmd.OutOrStdout(), "Default: %s\n", s.DefaultRemote)
				}
				if s.SyncRemote != "" && s.SyncRemote != sync {
					i18n.Fprintf(cmd.OutOrStdout(), "The sync stays on %s (change it with `anicli config set sync_remote`).\n", s.SyncRemote)
				}
				return nil
			},
		}
	}
	add := change("add", i18n.T("Add one more remote to the backup"), i18n.T("%s is now part of the backup."), nil, (*config.Settings).AddRemote)
	save := add.RunE
	add.RunE = func(cmd *cobra.Command, args []string) error {
		s, _ := config.Load()
		ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
		defer cancel()
		// A folder that isn't there yet is fine: the first upload makes it.
		_, err := archive.ListRemote(ctx, archive.ListOptions{RemoteDir: args[0], Alone: true, RcloneBin: s.RcloneBin, RcloneFlags: s.RcloneFlags})
		if err := save(cmd, args); err != nil {
			return err
		}
		if err != nil && !archive.IsRemoteNotFound(err) {
			i18n.Fprintf(cmd.ErrOrStderr(), "Warning: it didn't answer just now: %v\n", err)
		}
		return nil
	}
	cmd.AddCommand(
		newRemotesCreateCmd(),
		add,
		change("rm", i18n.T("Take a remote off the backup (its files stay there)"), i18n.T("%s isn't part of the backup any more; its files stay there."), []string{"remove", "del"}, (*config.Settings).RemoveRemote),
		change("default", i18n.T("Pick where new anime go"), i18n.T("New anime go to %s."), nil, (*config.Settings).SetDefaultRemote),
	)
	return cmd
}

// printRemotes lists the remotes with their room, asked of all at once.
func printRemotes(ctx context.Context, out io.Writer, s config.Settings) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	remotes := s.Remotes()
	room := make([]string, len(remotes))
	known := sync.OnceValue(func() []gdrive.Remote {
		all, err := gdrive.Rclone{Bin: s.RcloneBin, Flags: s.RcloneFlags}.Remotes(ctx)
		if err != nil { // then nothing is known to be missing
			for _, r := range remotes {
				all = append(all, gdrive.Remote{Name: gdrive.NameOf(r)})
			}
		}
		return all
	})
	var wg sync.WaitGroup
	for i, r := range remotes {
		wg.Go(func() {
			space, err := archive.RemoteSpace(ctx, r, s.RcloneBin, s.RcloneFlags)
			switch {
			case err != nil && ctx.Err() == nil && gdrive.Missing(r, known()):
				room[i] = i18n.F("rclone doesn't know it on this device: `anicli remotes create %s` signs in, if it is a Google Drive", gdrive.NameOf(r))
			case errors.Is(err, context.DeadlineExceeded), ctx.Err() != nil:
				room[i] = i18n.T("didn't answer")
			case err != nil:
				room[i] = i18n.T("the free space is unknown")
			default:
				room[i] = space.String()
			}
		})
	}
	wg.Wait()
	for i, r := range remotes {
		mark := " "
		if i == 0 {
			mark = "*"
		}
		fmt.Fprintf(out, "%s %-32s %s\n", mark, r, room[i])
	}
	if len(remotes) > 1 {
		fmt.Fprintln(out, i18n.T("(* default: gets the new anime)"))
	}
}
