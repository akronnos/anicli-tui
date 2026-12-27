package cli

import (
	"cmp"
	"context"
	"encoding/json"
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
	"anicli-tui/internal/mal"
	"anicli-tui/internal/releases"
)

func newBackupUpgradesCmd() *cobra.Command {
	var refresh, asJSON, askPass, stdinPass bool
	cmd := &cobra.Command{
		Use:   "upgrades",
		Short: i18n.T("Show what the backup has in a clearly worse version than there is"),
		Long: i18n.T(`Compares each season and film of the backup with the releases that SeaDex recommends, a
list kept by people who compare them, and shows those where the difference would be seen:

  - the picture is smaller (720p, and there is 1080p);
  - it is from DVD, TV or WEB, and there is a BD;
  - it was compressed a lot (less than what "anicli inspect" takes for good), and the
    other wasn't.

What is only different, or larger without looking better, isn't shown. It goes by the
names and sizes of the files. Where the names don't say the picture's size or the codec,
and that could change the verdict, the start of one episode is read, once. "anicli
compare" with yours and one of the releases tells the tracks of each. SeaDex looks at the
picture and at the English subtitles, not at Portuguese ones: "anicli mux" joins the
picture of one with the audio and subtitles of the other.

What came out since you last saw them is marked as new, and comes first.

SeaDex and AniList are only sent the numbers of the anime. What they answer is kept for 3
days; --refresh asks again.`),
		Example: `  anicli backup upgrades
  anicli backup upgrades --json`,
		Args: cobra.NoArgs,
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
			pass, err := config.ResolvePassword(settings, config.PasswordOptions{AskInteractive: askPass, FromStdin: stdinPass, PromptLabel: i18n.T("Password of the .tar.enc containers")})
			if err != nil {
				return err
			}
			rep, listErr, err := readBackup(ctx, cmd.ErrOrStderr(), settings, pass, false, asJSON, mal.StatusAll)
			if err != nil {
				return err
			}
			if listErr != nil && !errors.Is(listErr, mal.ErrNoSession) {
				i18n.Fprintf(cmd.ErrOrStderr(), "Warning: without the MyAnimeList list, the order isn't that of your scores: %v\n", listErr)
			}
			found, err := releases.FindUpgrades(ctx, rep, refresh)
			if found == nil {
				return i18n.Errorf("couldn't look for better releases: %w", err)
			}
			if err != nil {
				i18n.Fprintf(cmd.ErrOrStderr(), "Warning: this is what was known before: %v\n", err)
			}
			if n := found.Unsure(); n > 0 {
				archive.EnableRemoteListDaemon(true) // stopped by Execute, with the serve pool
				progress := newLineProgress(os.Stderr, asJSON)
				reading := func(done, total int) {
					progress(i18n.F("Reading the files whose names don't say how they were made: %d of %d", done, total))
				}
				reading(0, n)
				found, err = releases.LookInside(ctx, rep, found, releases.LookOptions{Password: pass, RcloneBin: settings.RcloneBin, RcloneFlags: settings.RcloneFlags, FFmpegBin: settings.FFmpegBin, On: reading})
				progress("")
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err != nil {
					i18n.Fprintf(cmd.ErrOrStderr(), "Warning: %v\n", err)
				}
			}
			store := releases.Open()
			if err := store.MarkNew(found); err != nil {
				return err
			}
			if asJSON {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				if err := enc.Encode(upgradesJSON(found)); err != nil {
					return err
				}
			} else {
				printUpgrades(cmd.OutOrStdout(), found)
			}
			return store.SawBetter(found)
		},
	}
	cmd.Flags().BoolVar(&refresh, "refresh", false, i18n.T("Ask SeaDex again, even if it was asked a short time ago"))
	cmd.Flags().BoolVar(&asJSON, "json", false, i18n.T("JSON output"))
	cmd.Flags().BoolVar(&askPass, "ask-password", false, i18n.T("Ask for the password"))
	cmd.Flags().BoolVar(&stdinPass, "password-stdin", false, i18n.T("Read the password from the first line of stdin"))
	return cmd
}

// checkBetter tells what SeaDex got since the last time that is clearly better
// than what the backup has, as it was read last.
func checkBetter(ctx context.Context, out io.Writer) error {
	settings, err := config.Load()
	if err != nil {
		return err
	}
	archive.SetBackupRemotes(settings.Remotes())
	cs := backup.Known()
	if len(cs) == 0 {
		return nil
	}
	status := newStatusLine(os.Stderr)
	defer status.Clear()
	if status.tty {
		status.Set(i18n.T("Asking SeaDex for the best releases…"))
	}
	list, err := statsList(ctx)
	if err != nil && !errors.Is(err, mal.ErrNoSession) { // it tells what was dropped
		return i18n.Errorf("your MyAnimeList list didn't come: %w", err)
	}
	archive.EnableRemoteListDaemon(true) // stopped by Execute, with the serve pool
	_, news, err := releases.Open().CheckBetter(ctx, backup.Identify(ctx, cs, matchingEntries(ctx, false), false).Report(list, nil), releases.LookOptions{
		Password: cmp.Or(os.Getenv(config.EnvPasswordVar), settings.DefaultPassword), RcloneBin: settings.RcloneBin, RcloneFlags: settings.RcloneFlags, FFmpegBin: settings.FFmpegBin,
	})
	status.Clear()
	for _, up := range news {
		i18n.Fprintf(out, "Better release: %s\n", up.Group.Name())
		fmt.Fprintf(out, "  %s\n", up.Gain())
		for _, r := range up.To {
			if r.New {
				fmt.Fprintf(out, "  %s\n  anicli download %q\n", r.Label(), r.Target)
			}
		}
	}
	if len(news) > 0 {
		sound(i18n.F("Better release: %s", news[0].Group.Name()), news[0].To[0].Label())
	}
	if err != nil {
		return i18n.Errorf("couldn't look for better releases: %w", err)
	}
	return nil
}

func printUpgrades(w io.Writer, u *releases.Upgrades) {
	fmt.Fprintln(w, u.Summary())
	for _, up := range u.List {
		gain := up.Gain()
		if up.Score > 0 {
			gain += " · " + i18n.F("score %d", up.Score)
		}
		fmt.Fprintf(w, "\n%s\n  %s\n  %s\n", up.Group.Name(), gain, up.Own.Target())
		for _, r := range up.To {
			line := r.Label()
			if why := r.Flaws(); len(why) > 0 {
				line += " (" + strings.Join(why, ", ") + ")"
			}
			if r.New {
				line += i18n.T(" · new")
			}
			fmt.Fprintf(w, "  %s\n    %s\n", line, r.Target)
		}
	}
	if len(u.List) > 0 {
		i18n.Fprintf(w, "\nTo see one side by side with yours:\n  anicli compare %s %s\n", quoted(u.List[0].Own.Target()), quoted(u.List[0].To[0].Target))
	}
}

// quoted is s as a single word of a shell, whatever it has.
func quoted(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

type upgradeReleaseJSON struct {
	releases.Made
	Group  string   `json:"group"`
	Best   bool     `json:"best"`
	Tags   []string `json:"tags,omitempty"`
	Target string   `json:"target"`
	Size   int64    `json:"size"`
	New    bool     `json:"new,omitempty"` // since they were last shown
}

type upgradeJSON struct {
	Title    string               `json:"title"`
	MALID    int64                `json:"mal_id"`
	Score    int                  `json:"score,omitempty"`
	Target   string               `json:"target"`
	Mine     releases.Made        `json:"mine"`
	Releases []upgradeReleaseJSON `json:"releases"`
}

func upgradesJSON(u *releases.Upgrades) any {
	list := make([]upgradeJSON, 0, len(u.List))
	for _, up := range u.List {
		j := upgradeJSON{Title: up.Group.Name(), MALID: up.Group.MALID, Score: up.Score, Target: up.Own.Target(), Mine: up.Mine}
		for _, r := range up.To {
			j.Releases = append(j.Releases, upgradeReleaseJSON{r.Made, r.Group, r.Best, r.Tags, r.Target, r.Total, r.New})
		}
		list = append(list, j)
	}
	return struct {
		Seasons  int           `json:"seasons"`
		Best     int           `json:"best"`
		Closed   int           `json:"closed"`
		Unknown  int           `json:"unknown"`
		Upgrades []upgradeJSON `json:"upgrades"`
	}{u.Seasons, u.Best, u.Closed, u.Unknown, list}
}
