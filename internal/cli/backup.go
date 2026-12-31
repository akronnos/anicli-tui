package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"anicli-tui/internal/backup"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/transfer"
)

func newBackupCmd() *cobra.Command {
	var (
		status        string
		asJSON        bool
		missingOnly   bool
		refresh       bool
		askPassword   bool
		passwordStdin bool
	)
	cmd := &cobra.Command{
		Use:   "backup",
		Short: i18n.T("Show what is in the backup, what is incomplete, and what your MAL list has that it lacks"),
		Long: i18n.T("Reads the index of each .tar.enc of the backup (without downloading the files) and tells\n" +
			"which anime and season it is, whatever the container is called. Compares that with your\n" +
			"MyAnimeList list and shows:\n" +
			"\n" +
			"  - what you completed and isn't in the backup (--status picks another than \"completed\");\n" +
			"  - what is only there in part: the seasons and episodes it lacks;\n" +
			"  - what is stored twice, and how much space that takes;\n" +
			"  - what has no second copy (see `anicli backup copy`), and what is damaged.\n" +
			"\n" +
			"The index is kept once read: the second time, only new or changed containers are read.\n" +
			"Nothing changes on the remote. Seasons are recognised with AniList's public API, which\n" +
			"is only sent the number of the anime."),
		Example: `  anicli backup
  anicli backup --missing --status watching
  anicli backup --status all --json
  anicli backup upgrades
  anicli backup copy
  anicli backup check`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			settings, err := config.Load()
			if err != nil {
				return err
			}
			if len(settings.Remotes()) == 0 {
				return i18n.Error("no remote is set: `anicli config set default_remote gdrive:Animes`")
			}
			st, err := mal.ParseStatus(status)
			if err != nil {
				return err
			}
			pass, err := config.ResolvePassword(settings, config.PasswordOptions{AskInteractive: askPassword, FromStdin: passwordStdin, PromptLabel: i18n.T("Password of the .tar.enc containers")})
			if err != nil {
				return err
			}
			rep, listErr, err := readBackup(ctx, cmd.ErrOrStderr(), settings, pass, refresh, asJSON, st)
			if err != nil {
				return err
			}
			if listErr != nil {
				i18n.Fprintf(cmd.ErrOrStderr(), "Warning: without the MyAnimeList list, only what is in the backup counts: %v\n", listErr)
			}
			if asJSON {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(backupJSON(rep, settings.Remotes(), rep.Second(settings.SecondCopy)))
			}
			printBackup(cmd.OutOrStdout(), rep, settings.Remotes(), st, missingOnly)
			printSecond(cmd.OutOrStdout(), rep.Second(settings.SecondCopy))
			return nil
		},
	}
	cmd.Flags().StringVarP(&status, "status", "s", "completed", i18n.T("MAL status to compare: completed, watching, ptw, on_hold, dropped or all"))
	cmd.Flags().BoolVarP(&missingOnly, "missing", "m", false, i18n.T("Show only what is missing and what is incomplete"))
	cmd.Flags().BoolVar(&refresh, "refresh", false, i18n.T("Read all the containers again"))
	cmd.Flags().BoolVar(&asJSON, "json", false, i18n.T("JSON output"))
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, i18n.T("Ask for the password"))
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, i18n.T("Read the password from the first line of stdin"))
	cmd.AddCommand(newBackupUpgradesCmd(), newBackupCopyCmd(), newBackupCheckCmd())
	return cmd
}

// readBackup reads the backup and compares it with what the user's list has as
// status, as far as there is a list: listErr is why there is none.
func readBackup(ctx context.Context, warn io.Writer, settings config.Settings, pass string, refresh, quiet bool, status string) (rep *backup.Report, listErr, err error) {
	var matched []mal.MatchedAnime
	var entries []catalog.Entry
	ready := make(chan error, 1)
	go func() {
		var err error
		matched, err = loadMatchedMAL(ctx, "all", "", false, false, true)
		entries = matchingEntries(ctx, false)
		ready <- err
	}()
	progress, told := newLineProgress(os.Stderr, quiet), false
	cs, warning, err := backup.Scan(ctx, backup.Options{
		Remote: settings.DefaultRemote, Password: pass, RcloneBin: settings.RcloneBin, RcloneFlags: settings.RcloneFlags, Refresh: refresh,
		OnRead: func(done, total int, sofar []backup.Container) {
			if slow := backup.Slow(sofar); slow != "" && !told {
				progress("")
				fmt.Fprintln(warn, slow)
				told = true
			}
			if total > 0 {
				progress(i18n.F("Reading the containers: %d of %d", done, total))
			}
		},
	})
	progress("")
	if err != nil {
		return nil, nil, err
	}
	if warning != "" {
		i18n.Fprintf(warn, "Warning: %s\n", warning)
	}
	listErr = <-ready
	rep = backup.Identify(ctx, cs, entries, false).Report(matched, func(s string) bool { return status == mal.StatusAll || s == status })
	if rep.Warning != "" {
		i18n.Fprintf(warn, "Warning: %s\n", rep.Warning)
	}
	return rep, listErr, nil
}

// newLineProgress shows a line that is written over, when out is a terminal.
// An empty text clears it.
func newLineProgress(out *os.File, quiet bool) func(text string) {
	if quiet || !term.IsTerminal(int(out.Fd())) {
		return func(string) {}
	}
	width := terminalWidth(out)
	return func(text string) { fmt.Fprintf(out, "\r\x1b[K%s", truncRunes(text, width-1)) }
}

func printBackup(w io.Writer, r *backup.Report, remotes []string, status string, missingOnly bool) {
	total := len(r.Partial) + len(r.Whole)
	i18n.Fprintf(w, "%d anime in the backup, %s on %s\n", total, transfer.FormatBytes(r.Size), strings.Join(remotes, i18n.T(" and ")))

	if len(r.Missing) > 0 {
		what := i18n.T("of your MAL list")
		if status != mal.StatusAll {
			what += " (" + mal.StatusLabel(status) + ")"
		}
		i18n.Fprintf(w, "\nNot in the backup: %d anime %s\n", len(r.Missing), what)
		if c := r.Caveat(); c != "" {
			i18n.Fprintf(w, "  Note: %s\n", c)
		}
		for _, a := range r.Missing {
			fmt.Fprintf(w, "  %s\n", a.Name)
			if s := a.Summary(); s != "" {
				fmt.Fprintf(w, "    %s\n", s)
			}
		}
	}
	if len(r.Partial) > 0 {
		i18n.Fprintf(w, "\nIncomplete: %d\n", len(r.Partial))
		for _, a := range r.Partial {
			fmt.Fprintf(w, "  %s\n    %s\n", a.Name, a.Summary())
			for _, l := range a.Gaps() {
				fmt.Fprintf(w, "    %s\n", l)
			}
		}
	}
	if len(r.Whole) > 0 && !missingOnly {
		i18n.Fprintf(w, "\nIn the backup: %d\n", len(r.Whole))
		for _, a := range r.Whole {
			fmt.Fprintf(w, "  %s\n    %s\n", a.Name, a.Summary())
		}
	}
	if len(r.Copies) > 0 && !missingOnly {
		i18n.Fprintf(w, "\nStored more than once: %s to spare\n", transfer.FormatBytes(r.Spare()))
		for _, c := range r.Copies {
			fmt.Fprintf(w, "  %s\n", c.Summary())
			for _, b := range c.Containers {
				fmt.Fprintf(w, "    %s\n", b.Target)
			}
		}
	}
	if len(r.Versions) > 0 && !missingOnly {
		i18n.Fprintf(w, "\nIn different versions: %d\n", len(r.Versions))
		for _, v := range r.Versions {
			fmt.Fprintf(w, "  %s\n", v.Group.Name())
			for _, rel := range v.Releases {
				fmt.Fprintf(w, "    %s\n", rel.Summary())
				for _, b := range rel.Containers {
					fmt.Fprintf(w, "      %s\n", b.Target)
				}
			}
		}
	}
	if len(r.Unread) > 0 {
		i18n.Fprintf(w, "\nNot read: %d\n", len(r.Unread))
		for _, c := range r.Unread {
			fmt.Fprintf(w, "  %s: %s\n", c.Target, c.Err)
		}
	}
}

type backupItemJSON struct {
	MALID  int64  `json:"mal_id"`
	Title  string `json:"title"`
	Status string `json:"status"`
	Have   int    `json:"have"`
	Want   int    `json:"want,omitempty"`
}

type backupAnimeJSON struct {
	Name       string           `json:"name"`
	Folder     string           `json:"folder,omitempty"`
	Score      int              `json:"score,omitempty"`
	Size       int64            `json:"size,omitempty"`
	Containers []string         `json:"containers,omitempty"`
	Lacks      []backupItemJSON `json:"lacks,omitempty"`
	Seasons    []*backup.Group  `json:"seasons,omitempty"`
}

func backupJSON(r *backup.Report, remotes []string, second *backup.Second) any {
	conv := func(as []backup.Anime) []backupAnimeJSON {
		out := make([]backupAnimeJSON, 0, len(as))
		for _, a := range as {
			j := backupAnimeJSON{Name: a.Name, Folder: a.Folder, Score: a.Score, Size: a.Size, Seasons: a.Groups}
			for _, c := range a.Containers {
				j.Containers = append(j.Containers, c.Target)
			}
			for _, it := range a.Lacks() {
				j.Lacks = append(j.Lacks, backupItemJSON{it.Node.ID, it.Name(), it.ListStatus.Status, it.Have, it.Want})
			}
			out = append(out, j)
		}
		return out
	}
	type copyJSON struct {
		Containers []string `json:"containers"`
		Size       int64    `json:"size"`
		Whole      bool     `json:"whole"`
	}
	type releaseJSON struct {
		Release    string   `json:"release,omitempty"`
		Episodes   int      `json:"episodes"`
		Size       int64    `json:"size"`
		Containers []string `json:"containers"`
	}
	type versionsJSON struct {
		Anime    string        `json:"anime"`
		Title    string        `json:"title"`
		MALID    int64         `json:"mal_id,omitempty"`
		Releases []releaseJSON `json:"releases"`
	}
	type unreadJSON struct {
		Container string `json:"container"`
		Error     string `json:"error"`
	}
	copies, versions, unread := []copyJSON{}, []versionsJSON{}, []unreadJSON{}
	for _, c := range r.Copies {
		j := copyJSON{Size: c.Size, Whole: c.Whole}
		for _, b := range c.Containers {
			j.Containers = append(j.Containers, b.Target)
		}
		copies = append(copies, j)
	}
	for _, v := range r.Versions {
		j := versionsJSON{Anime: path.Base(v.Group.Anime), Title: v.Group.Name(), MALID: v.Group.MALID}
		for _, rel := range v.Releases {
			k := releaseJSON{Release: rel.Release, Episodes: len(rel.Episodes), Size: rel.Size}
			for _, b := range rel.Containers {
				k.Containers = append(k.Containers, b.Target)
			}
			j.Releases = append(j.Releases, k)
		}
		versions = append(versions, j)
	}
	for _, c := range r.Unread {
		unread = append(unread, unreadJSON{c.Target, c.Err})
	}
	return struct {
		Remotes  []string          `json:"remotes"`
		Size     int64             `json:"size"`
		Missing  []backupAnimeJSON `json:"missing"`
		Partial  []backupAnimeJSON `json:"partial"`
		Whole    []backupAnimeJSON `json:"whole"`
		Copies   []copyJSON        `json:"copies"`
		Versions []versionsJSON    `json:"versions"`
		Unread   []unreadJSON      `json:"unread"`
		Second   any               `json:"second_copy,omitempty"`
		Damaged  []damagedJSON     `json:"damaged"`

		DamagedVideos []damagedVideoJSON `json:"damaged_videos"`
	}{remotes, r.Size, conv(r.Missing), conv(r.Partial), conv(r.Whole), copies, versions, unread, secondJSON(second), damagedOf(second), damagedVideosOf(second)}
}
