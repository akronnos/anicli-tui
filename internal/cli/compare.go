package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"anicli-tui/internal/compare"
	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
)

func newCompareCmd() *cobra.Command {
	var (
		asJSON        bool
		search        bool
		query         string
		top           int
		askPassword   bool
		passwordStdin bool
	)
	cmd := &cobra.Command{
		Use:   i18n.T("compare <source> [sources...]"),
		Short: i18n.T("Compare versions of an anime (video, audio, subtitles, size, score) by reading an episode of each"),
		Long: i18n.T(`Reads the header of an episode of each source (of a torrent, only the pieces it needs)
and shows the video, the audio tracks and the subtitles side by side, how many episodes
and of what size, and the quality score of inspect. Takes any source of anicli: Anitsu,
World Cloud, Nyaa, AnimeTosho, .tar.enc, local folders and rclone remotes.

--search looks for the anime on Nyaa and AnimeTosho by the name of the first source, and
--query by the given text; the best releases found join the comparison (--top says how
many; with 0 they are only listed). What SeaDex recommends for the season of the sources
comes first, also when the search doesn't find it.
A folder, torrent or container with several releases counts as several sources, one for
each release, with all of the seasons it has there. To compare only some of them, give
their own folders.
At the end it suggests a mux: the best video, which is what SeaDex has as the best if
that is there, or else the best scored, with the Portuguese audio and subtitles of another
source, where it lacks them.`),
		Example: `  anicli compare "Animes/Letra S/Sousou no Frieren" nyaa:1234567 tosho:654321
  anicli compare "Animes/Letra S/Sousou no Frieren" --search
  anicli compare --query "Sousou no Frieren" --top 5`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			query = strings.TrimSpace(query)
			if len(args) == 0 && query == "" {
				return i18n.Error("give the sources, or the name of the anime with --query")
			}
			var seasons []int // of what the others are to be compared with
			if search && query == "" {
				if query = compare.Name(args[0], ""); query == "" {
					return i18n.Errorf("%s doesn't tell the name of the anime: give it with --query", args[0])
				}
			}
			if len(args) > 0 {
				seasons = compare.SeasonsOf(args[0], "")
			}
			settings, err := config.Load()
			if err != nil {
				return err
			}
			status := newStatusLine(os.Stderr)
			read := func(targets []string) ([]compare.Source, error) {
				if len(targets) == 0 {
					return nil, nil
				}
				opts, err := compareOptions(ctx, settings, targets, askPassword, passwordStdin)
				if err != nil {
					return nil, err
				}
				status.Set(i18n.F("Reading %d source(s)...", len(targets)))
				defer status.Clear()
				sources := compare.ReadAll(ctx, targets, opts, func(read, all int, s compare.Source) {
					status.Set(i18n.F("Read %d of %d source(s): %s", read, all, s.Label))
				})
				return sources, ctx.Err()
			}
			// What is there comes first: its files tell the season that SeaDex is
			// asked about.
			sources, err := read(args)
			if err != nil {
				return err
			}
			var says *compare.SeaDex
			if len(sources) > 0 {
				if says, err = compare.AskSeaDex(ctx, sources, matchingEntries(ctx, false)); err != nil {
					i18n.Fprintf(os.Stderr, "Warning: %s\n", i18n.F("SeaDex couldn't be asked what it recommends: %s", err))
				}
			}
			if query != "" {
				find := compare.SearchOptions{NyaaBaseURL: settings.NyaaBaseURL, Seasons: seasons}
				found, warnings, err := compare.Search(ctx, query, find)
				if err != nil {
					return i18n.Errorf("search %q: %w", query, err)
				}
				for _, w := range warnings {
					i18n.Fprintf(os.Stderr, "Warning: %s\n", w)
				}
				says.LookUp(ctx, found, find)
				found = says.First(found)
				printFound(os.Stdout, query, found, top)
				if says != nil {
					for _, note := range says.Notes {
						fmt.Println(note)
					}
				}
				var others []string
				for i := 0; i < len(found) && i < top; i++ {
					if !slices.Contains(args, found[i].Target) {
						others = append(others, found[i].Target)
					}
				}
				if len(args)+len(others) == 0 {
					if len(found) > 0 {
						return nil // --top 0: only the list was asked for
					}
					return i18n.Errorf("nothing found for %q", query)
				}
				more, err := read(others)
				if err != nil {
					return err
				}
				sources = append(sources, more...)
			}
			for i := range sources {
				says.Mark(&sources[i])
			}
			pick := compare.Suggest(sources)
			if asJSON {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				other := []int{}
				for i := range sources {
					if compare.OtherEdition(sources, i) {
						other = append(other, i)
					}
				}
				return enc.Encode(struct {
					Sources []compare.Source `json:"sources"`
					Pick    compare.Pick     `json:"suggested_mux"` // indexes in sources, -1 for none
					Other   []int            `json:"other_edition"` // don't line up with the first one read
				}{sources, pick, other})
			}
			printComparison(os.Stdout, sources, terminalWidth(os.Stdout))
			printSuggestion(os.Stdout, sources, pick)
			for _, s := range sources {
				if s.OK() {
					return nil
				}
			}
			return i18n.Error("no source could be read")
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, i18n.T("Show the comparison as JSON"))
	cmd.Flags().BoolVar(&search, "search", false, i18n.T("Also search Nyaa and AnimeTosho, by the name of the first source"))
	cmd.Flags().StringVar(&query, "query", "", i18n.T("Also search Nyaa and AnimeTosho, for this text"))
	cmd.Flags().IntVar(&top, "top", 3, i18n.T("How many of the releases found to compare (0: only list them)"))
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, i18n.T("Ask for the password of the containers"))
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, i18n.T("Read the password from the first line of stdin"))
	return cmd
}

// compareOptions opens what the targets need: a login for Anitsu, the
// password for containers.
func compareOptions(ctx context.Context, settings config.Settings, targets []string, askPassword, passwordStdin bool) (compare.Options, error) {
	reenc := transfer.ReencodeOptionsFromSettings(settings)
	res := player.ResolveOptions{
		RcloneBin:       settings.RcloneBin,
		RcloneFlags:     settings.RcloneFlags,
		NyaaBaseURL:     settings.NyaaBaseURL,
		TempDir:         reenc.TempDir,
		FallbackTempDir: reenc.FallbackTempDir,
	}
	needs := player.NeedsFor(targets)
	if len(needs.Anitsu) > 0 {
		client, _, err := requireClientForTargets(ctx, needs.Anitsu)
		if err != nil {
			return compare.Options{}, err
		}
		res.Client = client
	}
	if needs.Password {
		pass, err := config.ResolvePassword(settings, config.PasswordOptions{
			AskInteractive: askPassword,
			FromStdin:      passwordStdin,
			PromptLabel:    i18n.T("Password of the container (.tar.enc)"),
		})
		if err != nil {
			return compare.Options{}, err
		}
		res.Password = pass
	}
	return compare.Options{Resolve: res, FFmpegBin: reenc.Bin}, nil
}

func terminalWidth(f *os.File) int {
	if term.IsTerminal(int(f.Fd())) {
		if w, _, err := term.GetSize(int(f.Fd())); err == nil && w > 0 {
			return w
		}
	}
	return 80
}

func printFound(w io.Writer, query string, found []compare.Found, top int) {
	i18n.Fprintf(w, "Found on Nyaa/AnimeTosho for %q (%d):\n", query, len(found))
	for i, f := range found {
		mark := " "
		if i < top {
			mark = "*" // compared
		}
		fmt.Fprintf(w, "%s %2d. %s\n      %s\n      %s\n", mark, i+1, f.Title, f.Summary(), f.Target)
	}
	if len(found) > 0 && top > 0 {
		i18n.Fprintf(w, `(* compared; --top changes how many)

`)
	}
}

// printComparison shows each source: a table when the terminal is wide
// enough, else one block per source.
func printComparison(w io.Writer, sources []compare.Source, width int) {
	best := compare.Best(sources)
	star := func(i int) string {
		if i == best {
			return "★"
		}
		return ""
	}
	if width >= 120 {
		tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
		fmt.Fprintln(tw, i18n.T("#\tSource\tEp\tMin\tSize/ep\tVideo\tAudio\tSubtitles\tScore"))
		for i, s := range sources {
			if !s.OK() {
				i18n.Fprintf(tw, "%d\t%s %s\t—\t—\t—\tnot read: %s\t\t\t\n", i+1, s.Badge, truncRunes(s.Label, 40), s.Err)
				continue
			}
			fmt.Fprintf(tw, "%d\t%s %s\t%d\t%d\t%s\t%s\t%s\t%s\t%d %s %s\n", i+1, s.Badge, truncRunes(s.Label, 40), s.Count(), s.Minutes(),
				transfer.FormatBytes(s.PerEpisode()), s.VideoLine(), s.AudioLine(), s.SubsLine(), s.Info.Score.Total, s.Info.Score.Grade, star(i))
		}
		_ = tw.Flush()
		for i, s := range sources {
			if len(s.Seasons) > 0 {
				i18n.Fprintf(w, "%d: seasons: %s\n", i+1, strings.Join(s.Seasons, ", "))
			}
			if note := compare.EditionNote(sources, i); note != "" {
				fmt.Fprintf(w, "%d: %s\n", i+1, note)
			}
			if s.Says != nil {
				fmt.Fprintf(w, "%d: %s\n", i+1, s.Says)
			}
		}
		return
	}
	for i, s := range sources {
		fmt.Fprintf(w, "%d. %s %s\n", i+1, s.Badge, s.Label)
		if len(s.Seasons) > 0 {
			i18n.Fprintf(w, "   seasons:   %s\n", strings.Join(s.Seasons, ", "))
		}
		if !s.OK() {
			i18n.Fprintf(w, `   not read: %s

`, s.Err)
			continue
		}
		i18n.Fprintf(w, "   %d episode(s) of %d min · %s/ep · %s\n", s.Count(), s.Minutes(), transfer.FormatBytes(s.PerEpisode()), transfer.FormatBytes(s.Size))
		if note := compare.EditionNote(sources, i); note != "" {
			fmt.Fprintf(w, "   %s\n", note)
		}
		i18n.Fprintf(w, "   video:     %s\n", s.VideoLine())
		i18n.Fprintf(w, "   audio:     %s\n", s.AudioLine())
		i18n.Fprintf(w, "   subtitles: %s\n", s.SubsLine())
		i18n.Fprintf(w, "   score:     %d/100 (%s) %s\n", s.Info.Score.Total, s.Info.Score.Grade, star(i))
		if s.Says != nil {
			fmt.Fprintf(w, "   %s\n", s.Says)
		}
		i18n.Fprintf(w, `   read:      %s

`, s.Sample)
	}
}

func printSuggestion(w io.Writer, sources []compare.Source, p compare.Pick) {
	if p.Video < 0 {
		if why := compare.Nothing(sources); why != "" {
			fmt.Fprintln(w, why)
		}
		return
	}
	var parts []string
	args := []string{"anicli mux download"}
	from := func(flag string, of ...int) string {
		var numbers []string
		for _, i := range of {
			numbers = append(numbers, strconv.Itoa(i+1))
			for _, t := range sources[i].From() {
				args = append(args, flag+" "+shellQuote(t))
			}
		}
		return strings.Join(numbers, " + ")
	}
	parts = append(parts, i18n.F("video of %s", from("--video", p.VideoFrom()...)))
	if p.Audio >= 0 {
		parts = append(parts, i18n.F("Portuguese audio of %s", from("--audio", p.AudioFrom()...)))
		args = append(args, "--audio-lang por", "--keep-audio")
	}
	if p.Subs >= 0 {
		parts = append(parts, i18n.F("Portuguese subtitles of %s", from("--subs", p.SubsFrom()...)))
		args = append(args, "--subs-lang por")
	}
	i18n.Fprintf(w, `Suggested mux: %s
  %s
`, strings.Join(parts, ", "), strings.Join(args, " "))
}

func shellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./:", r))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func truncRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
