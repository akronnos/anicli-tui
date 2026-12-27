package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/spf13/cobra"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/stats"
	"anicli-tui/internal/watch"
)

const (
	allPages  = "all"
	widestOut = 100 // columns
)

// statsList asks for the user's list. Tests have their own.
var statsList = func(ctx context.Context) ([]mal.MatchedAnime, error) {
	return loadMatchedMAL(ctx, "all", "", false, false, true)
}

func newStatsCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   i18n.T("stats [page]"),
		Short: i18n.T("Show statistics: your list, what you watched, the backup and the transfers"),
		Long: i18n.T("Shows the summary if you don't name a page. The pages are:\n" +
			"\n" +
			"  summary         a bit of each\n" +
			"  list            your MAL list: status, scores, types, eras and what is left to watch\n" +
			"  tastes          genres and studios you watch most, and those you rate highest\n" +
			"  watched         what you watched with aniCLI: hours a day, streaks and anime\n" +
			"  backup          the largest anime, quality, codec and who released them\n" +
			"  transfers       what was downloaded and sent, how fast, and the re-encodes\n" +
			"  all             all of them\n" +
			"\n" +
			"What you watched and transferred counts on all the devices that sync (see `anicli sync`),\n" +
			"since aniCLI began to count. The backup is as it was read last: `anicli backup` reads it\n" +
			"again. Only your list is asked of MyAnimeList."),
		Example: i18n.T(`  anicli stats
  anicli stats tastes
  anicli stats all --json`),
		Args:             cobra.MaximumNArgs(1),
		ValidArgs:        append(slices.Clone(stats.Keys), allPages),
		PersistentPreRun: func(cmd *cobra.Command, _ []string) { syncBefore(cmd.Context()) },
		RunE: func(cmd *cobra.Command, args []string) error {
			pages := stats.Keys[:1]
			if len(args) > 0 {
				var err error
				if pages, err = statsPages(args[0]); err != nil {
					return err
				}
			}
			if asJSON {
				pages = stats.Keys
			}
			st, err := readStats(cmd.Context(), cmd.ErrOrStderr(), pages, asJSON)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return enc.Encode(st)
			}
			printStats(out, st, pages)
			if len(args) == 0 {
				i18n.Fprintf(out, "\nMore: anicli stats %s or %s\n", strings.Join(stats.Keys[1:], ", "), allPages)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, i18n.T("All the pages as JSON"))
	return cmd
}

// statsPages are the pages that name asks for: "trans" will do.
func statsPages(name string) ([]string, error) {
	asked := catalog.Normalize(name)
	if asked == allPages {
		return stats.Keys, nil
	}
	for i, k := range stats.Keys {
		if asked != "" && strings.HasPrefix(k, asked) {
			return stats.Keys[i : i+1], nil
		}
	}
	return nil, i18n.Errorf("there is no page %q: use %s or %s", name, strings.Join(stats.Keys, ", "), allPages)
}

// readStats works out what pages take. What they have no use for isn't asked
// for.
func readStats(ctx context.Context, warn io.Writer, pages []string, quiet bool) (*stats.Stats, error) {
	var (
		list    []mal.MatchedAnime
		entries []catalog.Entry
	)
	if slices.ContainsFunc(pages, func(k string) bool { return k != "watched" && k != "transfers" }) {
		progress := newLineProgress(os.Stderr, quiet)
		progress(i18n.T("Reading your MyAnimeList list"))
		var err error
		list, err = statsList(ctx)
		progress("")
		if err != nil && !errors.Is(err, mal.ErrNoSession) { // the pages speak of that one
			i18n.Fprintf(warn, "Warning: without the MyAnimeList list: %v\n", err)
		}
		entries = matchingEntries(ctx, false)
	}
	src, err := stats.Read(ctx, watch.Open(), list, entries)
	if err != nil {
		return nil, err
	}
	return stats.Of(src), nil
}

func printStats(out io.Writer, st *stats.Stats, pages []string) {
	r := lipgloss.NewRenderer(out) // no colours but on a terminal that has them
	paint := func(s lipgloss.Style) func(string) string { return func(text string) string { return s.Render(text) } }
	accent := r.NewStyle().Foreground(lipgloss.Color("5"))
	ink := stats.Ink{Title: paint(accent.Bold(true)), Strong: paint(r.NewStyle().Bold(true)), Bar: paint(accent)}
	first := true
	for _, s := range st.Sections() {
		if !slices.Contains(pages, s.Key) {
			continue
		}
		if !first {
			fmt.Fprintln(out)
		}
		first = false
		if len(pages) > 1 {
			fmt.Fprintf(out, "%s\n\n", ink.Strong(strings.ToUpper(s.Title)))
		}
		for _, l := range s.Draw(min(terminalWidth(os.Stdout), widestOut), ink) {
			fmt.Fprintln(out, l)
		}
	}
}
