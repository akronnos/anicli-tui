package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/transfer"
)

func newBackupCopyCmd() *cobra.Command {
	var (
		to                                                string
		check, replace, anew, noTrash, askPass, stdinPass bool
	)
	cmd := &cobra.Command{
		Use:   i18n.T("copy [file.tar.enc|folder]..."),
		Short: i18n.T("Copy the backup to a second place: a disk, or another service"),
		Long: i18n.T(`Makes a second copy of the containers, in the same folders, on an external disk or on
another rclone remote. Copies them all if you don't say which: those of the anime you
rated highest on MyAnimeList come first. What is already there is skipped, so you can
stop with Ctrl+C and go on another day with the same command, even in the middle of a
file (on a disk).

On its way, each container is opened and read to its end: one that is damaged in the
backup already is copied all the same, but you are told. What goes to a disk is read
back from it. Between two Google Drive accounts, Google may copy directly, without
passing through here: that is much faster, but nobody looks inside; with --check it
passes through here.

Nothing is deleted there because it left the backup. A container that changed only
replaces the old one once it is copied and checked, and only if the old one has nothing
more (--replace does it all the same).`),
		Example: i18n.T(`  anicli config set second_copy /mnt/d/Anime
  anicli backup copy
  anicli backup copy Frieren.tar.enc "Letra S"
  anicli backup copy --to other:Anime`),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			settings, err := config.Load()
			if err != nil {
				return err
			}
			archive.SetBackupRemotes(settings.Remotes())
			if len(settings.Remotes()) == 0 {
				return i18n.Error("no remote is set: `anicli config set default_remote gdrive:Animes`")
			}
			if to != "" {
				if err := settings.SetSecondCopy(to); err != nil {
					return err
				}
			}
			if settings.SecondCopy == "" {
				return i18n.Error("where the second copy goes is missing: `anicli config set second_copy /mnt/d/Anime` (or remote:folder), or --to")
			}
			if note := settings.SecondCopyNote(); note != "" {
				i18n.Fprintf(cmd.ErrOrStderr(), "Warning: %s\n", note)
			}
			pass, err := config.ResolvePassword(settings, config.PasswordOptions{AskInteractive: askPass, FromStdin: stdinPass, PromptLabel: i18n.T("Password of the .tar.enc containers")})
			if err != nil {
				return err
			}
			targets := resolveAll(ctx, settings, settings.DefaultRemote, args)
			if len(args) == 0 {
				rep, listErr, err := readBackup(ctx, cmd.ErrOrStderr(), settings, pass, false, false, mal.StatusAll)
				if err != nil {
					return err
				}
				if listErr != nil && !errors.Is(listErr, mal.ErrNoSession) {
					i18n.Fprintf(cmd.ErrOrStderr(), "Warning: without the MyAnimeList list, the order isn't that of your scores: %v\n", listErr)
				}
				targets = append(rep.Second(settings.SecondCopy).Targets(), settings.DefaultRemote) // and what came since
			}
			return runLong(cmd, i18n.T("Second copy"), func(tracker *transfer.Tracker) error {
				err := archive.CopyToSecond(ctx, targets, archive.SecondOptions{
					DeleteOptions: queue.DeleteOptions(settings, noTrash), To: settings.SecondCopy, Password: pass,
					Replace: replace, Through: check, Anew: anew, DriveChunkSize: settings.DriveChunkSize, Tracker: tracker,
				})
				if gone := (*archive.SecondGoneError)(nil); errors.As(err, &gone) {
					return i18n.Errorf("%w (if it really was emptied, use --anew)", err)
				}
				return err
			})
		},
	}
	cmd.Flags().StringVar(&to, "to", "", i18n.T("Where the second copy is, just this time (default: second_copy)"))
	cmd.Flags().BoolVar(&check, "check", false, i18n.T("Also read what Google would copy directly between two accounts"))
	cmd.Flags().BoolVar(&replace, "replace", false, i18n.T("Also replace the containers that have more there than in the backup"))
	cmd.Flags().BoolVar(&anew, "anew", false, i18n.T("Copy everything again, if the folder there was emptied"))
	cmd.Flags().BoolVar(&noTrash, "no-trash", false, i18n.T("Delete for good what is replaced there, without Google Drive's trash"))
	cmd.Flags().BoolVar(&askPass, "ask-password", false, i18n.T("Ask for the password"))
	cmd.Flags().BoolVar(&stdinPass, "password-stdin", false, i18n.T("Read the password from the first line of stdin"))
	return cmd
}

func newBackupCheckCmd() *cobra.Command {
	var second, again, askPass, stdinPass bool
	cmd := &cobra.Command{
		Use:   i18n.T("check [file.tar.enc|folder|video]..."),
		Short: i18n.T("Read the backup's containers to their end, and tell which are damaged"),
		Long: i18n.T(`Downloads each container without keeping anything, and checks that it opens, that all its
files are there and whole, and that it is what the service says it has (MD5). Checks
them all if you don't say which, which may take days: you can stop with Ctrl+C, and the
same command goes on. What was checked and hasn't changed is skipped; --again reads it
again, beginning with what was checked longest ago.

It also looks through each MKV for damage that it had before it was sent, as merges of
torrents could have, and names the episode and the time. A video or a folder of this
device can be looked through too: ./episode.mkv, ~/Downloads/Anime.

With --second it checks the second copy, and whether that is still like the backup.`),
		Example: "  anicli backup check Frieren.tar.enc\n" +
			"  anicli backup check --second --again\n" +
			"  anicli backup check ~/Downloads/Frieren",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			settings, err := config.Load()
			if err != nil {
				return err
			}
			archive.SetBackupRemotes(settings.Remotes())
			root := settings.DefaultRemote
			if second {
				root = settings.SecondCopy
			}
			if root == "" {
				return errors.New(map[bool]string{
					false: i18n.T("no remote is set: `anicli config set default_remote gdrive:Animes`"),
					true:  i18n.T("where the second copy goes is missing: `anicli config set second_copy /mnt/d/Anime` (or remote:folder)"),
				}[second])
			}
			pass, err := config.ResolvePassword(settings, config.PasswordOptions{AskInteractive: askPass, FromStdin: stdinPass, PromptLabel: i18n.T("Password of the .tar.enc containers")})
			if err != nil {
				return err
			}
			targets := resolveAll(ctx, settings, root, args)
			if len(args) == 0 {
				targets = []string{root}
			}
			err = runLong(cmd, i18n.T("Check##title"), func(tracker *transfer.Tracker) error {
				return archive.Check(ctx, targets, archive.CheckOptions{
					DeleteOptions: queue.DeleteOptions(settings, false), Password: pass, Second: settings.SecondCopy, Again: again, Tracker: tracker,
				})
			})
			for i, a := range args { // the backup has folders with names like these too, so it goes first
				if st, serr := os.Stat(a); err != nil && serr == nil && st.IsDir() && archive.IsRcloneRemotePath(targets[i]) {
					i18n.Fprintf(cmd.ErrOrStderr(), "%s was looked for in the backup. For the folder of this device: anicli backup check ./%s\n", a, a)
				}
			}
			return err
		},
	}
	cmd.Flags().BoolVar(&second, "second", false, i18n.T("Check the second copy instead of the backup"))
	cmd.Flags().BoolVar(&again, "again", false, i18n.T("Also read what was checked already"))
	cmd.Flags().BoolVar(&askPass, "ask-password", false, i18n.T("Ask for the password"))
	cmd.Flags().BoolVar(&stdinPass, "password-stdin", false, i18n.T("Read the password from the first line of stdin"))
	return cmd
}

// resolveAll finds the containers and folders below root that args name.
func resolveAll(ctx context.Context, settings config.Settings, root string, args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = archive.ResolveRemoteArchiveTarget(ctx, root, a, settings.RcloneBin, settings.RcloneFlags)
	}
	return out
}

// runLong runs do, which is about many containers, and tells how it went.
func runLong(cmd *cobra.Command, label string, do func(*transfer.Tracker) error) error {
	pr := NewProgressRenderer(cmd.ErrOrStderr())
	tracker := transfer.NewTracker(label, pr.Update)
	err := do(tracker)
	snap := tracker.Snapshot()
	pr.Finish(snap)
	var trouble *archive.Trouble
	if errors.As(err, &trouble) {
		printTrouble(cmd.ErrOrStderr(), trouble)
		return i18n.Error("not everything worked: see above")
	}
	if err == nil {
		fmt.Fprintf(cmd.OutOrStdout(), "✓ %s\n", snap.Message)
	}
	return err
}

func printTrouble(w io.Writer, t *archive.Trouble) {
	say := func(what string, names []string) {
		if len(names) > 0 {
			fmt.Fprintf(w, "%s:\n", what)
			for _, n := range names {
				fmt.Fprintf(w, "  %s\n", n)
			}
		}
	}
	failed := make([]string, len(t.Failed))
	for i, err := range t.Failed {
		failed[i] = err.Error()
	}
	say(i18n.T("Damaged"), t.Damaged)
	say(i18n.T("Damaged episodes, to be merged or downloaded again"), t.Videos)
	say(i18n.T("No room for"), t.NoRoom)
	say(i18n.T(archive.TooLarge), t.Large)
	say(i18n.T("Stayed as they were in the second copy"), t.Stayed)
	if t.More {
		fmt.Fprintln(w, i18n.T("  (--replace also replaces those that have more there)"))
	}
	say(i18n.T("Failed##many"), failed)
	if t.Did != "" {
		i18n.Fprintf(w, "As for the rest: %s\n", t.Did)
	}
}

const secondShown = 15 // of what has no second copy

// printSecond tells what has no second copy, and what is damaged.
func printSecond(w io.Writer, s *backup.Second) {
	if len(s.Damaged) > 0 {
		i18n.Fprintf(w, "\nDamaged: %d\n", len(s.Damaged))
		for _, d := range s.Damaged {
			where := ""
			if d.Second {
				where = i18n.T(", in the second copy")
			}
			fmt.Fprintf(w, "  %s%s: %s\n", d.Target, where, d.Defect)
		}
	}
	if len(s.Videos) > 0 {
		i18n.Fprintf(w, "\nDamaged episodes, to be merged or downloaded again: %d\n", len(s.Videos))
		for _, v := range s.Videos {
			fmt.Fprintf(w, "  %s · %s\n", v.Name, v.Video)
		}
	}
	if s.Root == "" {
		return
	}
	if s.At.IsZero() {
		i18n.Fprintf(w, "\nSecond copy in %s: nothing yet\n", s.Root)
	} else {
		i18n.Fprintf(w, "\nSecond copy in %s: %d container(s), %s (seen %s)\n", s.Root, s.Have, transfer.FormatBytes(s.Size), s.At.Local().Format(i18n.T("Jan 2 15:04")))
	}
	if len(s.Lacks) == 0 {
		return
	}
	i18n.Fprintf(w, "Without a second copy: %d, with %s\n", len(s.Lacks), transfer.FormatBytes(s.Need))
	for i, l := range s.Lacks {
		if i == secondShown && len(s.Lacks) > secondShown+1 {
			i18n.Fprintf(w, "  … and %d more\n", len(s.Lacks)-i)
			break
		}
		fmt.Fprintf(w, "  %s\n", strings.Join(slices.DeleteFunc([]string{
			map[bool]string{true: fmt.Sprintf("★ %d", l.Score)}[l.Score > 0],
			l.Target, transfer.FormatBytes(l.Need), map[bool]string{true: i18n.T("another version is there, or only a part")}[l.Old],
		}, func(s string) bool { return s == "" }), " · "))
	}
	fmt.Fprintln(w, i18n.T("  `anicli backup copy` copies them all, in this order"))
}

type damagedJSON struct {
	Container string `json:"container"`
	Defect    string `json:"defect"`
	Second    bool   `json:"second_copy,omitempty"`
}

func damagedOf(s *backup.Second) []damagedJSON {
	out := make([]damagedJSON, len(s.Damaged))
	for i, d := range s.Damaged {
		out[i] = damagedJSON{d.Target, d.Defect, d.Second}
	}
	return out
}

type damagedVideoJSON struct {
	Container string `json:"container"`
	archive.BadVideo
}

func damagedVideosOf(s *backup.Second) []damagedVideoJSON {
	out := make([]damagedVideoJSON, len(s.Videos))
	for i, v := range s.Videos {
		out[i] = damagedVideoJSON{v.Target, v.Video}
	}
	return out
}

func secondJSON(s *backup.Second) any {
	if s.Root == "" {
		return nil
	}
	type lackJSON struct {
		Container string `json:"container"`
		Anime     string `json:"anime,omitempty"`
		Score     int    `json:"score,omitempty"`
		Size      int64  `json:"size"`
		Outdated  bool   `json:"outdated,omitempty"`
	}
	lacks := make([]lackJSON, len(s.Lacks))
	for i, l := range s.Lacks {
		lacks[i] = lackJSON{l.Target, l.Anime, l.Score, l.Need, l.Old}
	}
	var at *time.Time
	if !s.At.IsZero() {
		at = &s.At
	}
	return struct {
		Place      string     `json:"place"`
		SeenAt     *time.Time `json:"seen_at,omitempty"`
		Containers int        `json:"containers"`
		Size       int64      `json:"size"`
		Lacks      []lackJSON `json:"lacks"`
	}{s.Root, at, s.Have, s.Size, lacks}
}
