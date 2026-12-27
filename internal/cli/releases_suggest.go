package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"anicli-tui/internal/backup"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/releases"
)

func newSuggestCmd(asJSON *bool) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "suggest",
		Short: i18n.T("Suggest what to wait for, by what your backup lacks"),
		Long: i18n.T("Compares the backup with your MAL list, and suggests what it only has from WEB or DVD,\n" +
			"and what ended in the last 2 years and isn't in it. What you dropped is left out.\n" +
			"What each episode was made from is what the name of its file or folder says: what says\n" +
			"nothing isn't suggested. The backup is as it was read last: `anicli backup` reads it\n" +
			"again.\n" +
			"\n" +
			"  anicli releases suggest                  shows the suggestions\n" +
			"  anicli releases suggest add 1 3-5        waits for the BD of these\n" +
			"  anicli releases suggest add all          of all of them\n" +
			"  anicli releases suggest rm 2             doesn't suggest it any more"),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			found, err := suggestions(cmd.Context(), cmd.ErrOrStderr(), *asJSON)
			if err != nil {
				return err
			}
			if *asJSON {
				return writeSuggestions(cmd.OutOrStdout(), found)
			}
			printSuggestions(cmd.OutOrStdout(), found)
			return nil
		},
	}
	add := &cobra.Command{
		Use:   i18n.T("add <n, n-n, mal:number or all>"),
		Short: i18n.T("Wait for the BD of what was suggested"),
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, out := cmd.Context(), cmd.OutOrStdout()
			some, err := pickSuggestions(ctx, cmd.ErrOrStderr(), args, *asJSON)
			if err != nil {
				return err
			}
			added, failed := releases.Open().AddSuggested(ctx, some)
			ids := make([]string, len(added))
			for i, w := range added {
				ids[i] = w.ID
				if !*asJSON {
					i18n.Fprintf(out, "Waiting for: %s\n", w.Name())
				}
			}
			if len(ids) > 0 {
				err = checkReleases(ctx, out, cmd.ErrOrStderr(), ids, *asJSON)
			}
			if failed != nil {
				failed = i18n.Errorf("%d of %d didn't go on the list: %w", len(some)-len(added), len(some), failed)
			}
			return errors.Join(failed, err)
		},
	}
	rm := &cobra.Command{
		Use:   i18n.T("rm <n, n-n, mal:number or all>"),
		Short: i18n.T("Don't suggest it any more, on this and the other devices"),
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			some, err := pickSuggestions(cmd.Context(), cmd.ErrOrStderr(), args, *asJSON)
			if err != nil {
				return err
			}
			if err := releases.Open().Refuse(some); err != nil {
				return err
			}
			for _, s := range some {
				i18n.Fprintf(cmd.OutOrStdout(), "%s: won't be suggested any more\n", s.Name)
			}
			return nil
		},
	}
	cmd.AddCommand(add, rm)
	return cmd
}

// suggestions works out what there is to suggest, by the backup as it was
// read last.
func suggestions(ctx context.Context, warn io.Writer, quiet bool) ([]releases.Suggestion, error) {
	known, err := releases.Open().All()
	if err != nil {
		return nil, err
	}
	cs := backup.Known()
	if len(cs) == 0 {
		return nil, i18n.Error("the backup wasn't read on this device yet: `anicli backup` reads it")
	}
	progress := newLineProgress(os.Stderr, quiet)
	progress(i18n.T("Reading your MyAnimeList list"))
	list, err := statsList(ctx)
	progress("")
	if errors.Is(err, mal.ErrNoSession) {
		fmt.Fprintln(warn, i18n.T("Warning: without MyAnimeList connected (`anicli mal login`), only what is in the backup can be suggested"))
	} else if err != nil { // most of them would be missing
		return nil, i18n.Errorf("your MyAnimeList list didn't come: %w", err)
	}
	return releases.Suggest(backup.Identify(ctx, cs, matchingEntries(ctx, false), false).Report(list, nil), known, time.Now()), nil
}

func printSuggestions(out io.Writer, found []releases.Suggestion) {
	if len(found) == 0 {
		fmt.Fprintln(out, i18n.T("Nothing to suggest: all that ended in the last 2 years is in the backup, in BD, or you have decided already."))
		return
	}
	for i, s := range found {
		switch away := s.From == releases.Untold; {
		case i == 0 && !away:
			fmt.Fprintln(out, i18n.T("In the backup, without BD:"))
		case away && (i == 0 || found[i-1].From != releases.Untold):
			i18n.Fprintf(out, "%sNot in the backup:\n", mark(i > 0, "\n"))
		}
		fmt.Fprintf(out, "%2d. %s\n    %s\n", i+1, s.Name, s.Why())
	}
	fmt.Fprintln(out, i18n.T("\n"+
		"To wait: anicli releases suggest add 1 (or 1 3-5, or all)\n"+
		"Not to suggest any more: anicli releases suggest rm 1"))
}

func writeSuggestions(out io.Writer, found []releases.Suggestion) error {
	type suggestion struct {
		Name     string `json:"name"`
		MAL      int64  `json:"mal"`
		Backup   string `json:"backup"` // web, tv, dvd or cam; "" when it isn't there
		Episodes int    `json:"episodes,omitempty"`
		BD       int    `json:"bd_episodes,omitempty"`
		Ended    string `json:"ended,omitempty"`
		Score    int    `json:"score,omitempty"`
	}
	all := make([]suggestion, len(found))
	for i, s := range found {
		all[i] = suggestion{s.Name, s.MAL, string(s.From), s.Have, s.BD, "", s.Score}
		if !s.Ended.IsZero() {
			all[i].Ended = s.Ended.Format(time.DateOnly)
		}
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(all)
}

var reFromTo = regexp.MustCompile(`^(\d+)(?:-(\d+))?$`)

// pickSuggestions finds what args name: "2", "3-5", "mal:59193" or "all".
func pickSuggestions(ctx context.Context, warn io.Writer, args []string, quiet bool) ([]releases.Suggestion, error) {
	found, err := suggestions(ctx, warn, quiet)
	if err != nil {
		return nil, err
	}
	return pickAmong(found, args)
}

func pickAmong(found []releases.Suggestion, args []string) ([]releases.Suggestion, error) {
	picked := make([]bool, len(found))
	for _, arg := range strings.FieldsFunc(strings.Join(args, " "), func(r rune) bool { return r == ' ' || r == ',' }) {
		if arg == "all" {
			for i := range picked {
				picked[i] = true
			}
			continue
		}
		if m := reMALAnime.FindStringSubmatch(arg); m != nil {
			i := slices.IndexFunc(found, func(s releases.Suggestion) bool { return strconv.FormatInt(s.MAL, 10) == m[1] })
			if i < 0 {
				return nil, i18n.Errorf("%s isn't among the suggestions", arg)
			}
			picked[i] = true
			continue
		}
		m := reFromTo.FindStringSubmatch(arg)
		if m == nil {
			return nil, i18n.Errorf("%q isn't a number of the suggestions, nor all", arg)
		}
		from, _ := strconv.Atoi(m[1])
		to := from
		if m[2] != "" {
			to, _ = strconv.Atoi(m[2])
		}
		if from < 1 || to < from || to > len(found) {
			return nil, i18n.Errorf("%q isn't among the suggestions, which are %d (see `anicli releases suggest`)", arg, len(found))
		}
		for i := from; i <= to; i++ {
			picked[i-1] = true
		}
	}
	var out []releases.Suggestion
	for i, s := range found {
		if picked[i] {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil, i18n.Error("nothing to suggest")
	}
	return out, nil
}
