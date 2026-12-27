package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"anicli-tui/internal/i18n"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/watch"
)

func newContinueCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "continue",
		Short: i18n.T("Show what you are watching and the next episode of each anime"),
		Long: i18n.T("aniCLI notes what you watch with `play`, with P in the TUI and through the library on the\n" +
			"phone or the TV: how far you got, and when an episode ends. The position is an estimate,\n" +
			"made from what the player reads of the file.\n" +
			"\n" +
			"  anicli continue          the list, latest first\n" +
			"  anicli continue play 2   watches the 2nd of the list from where you stopped (or the next)\n" +
			"  anicli continue mal      updates MyAnimeList with what you finished\n" +
			"  anicli continue rm 2     takes the 2nd off the list (it is back once you watch it again)\n" +
			"\n" +
			"What you watched somewhere else can be marked in the TUI: b on an episode, or in window\n" +
			"W."),
		Args:              cobra.NoArgs,
		PersistentPreRun:  func(cmd *cobra.Command, _ []string) { syncBefore(cmd.Context()) },
		PersistentPostRun: func(cmd *cobra.Command, _ []string) { syncAfter(cmd.Context()) },
		RunE: func(cmd *cobra.Command, _ []string) error {
			list := watch.Open().Continuing()
			out := cmd.OutOrStdout()
			if len(list) == 0 {
				fmt.Fprintln(out, i18n.T("Nothing yet: what you watch with `anicli play`, with P in the TUI or through the library shows here."))
				return nil
			}
			now := time.Now()
			for i, c := range list {
				away := ""
				if c.Away {
					away = i18n.T(" · neither on this device nor on Anitsu")
				}
				fmt.Fprintf(out, "%2d. %s\n    %s · %s%s\n", i+1, c.Anime, c.Status(), watch.Ago(c.Last.At, now), away)
			}
			if n := len(watch.Open().Pending()); n > 0 {
				i18n.Fprintf(out, "\n%d finished episode(s) that MAL doesn't know of: anicli continue mal\n", n)
			}
			return nil
		},
	}
	pick := func(arg string) (watch.Continue, error) {
		list := watch.Open().Continuing()
		n, err := strconv.Atoi(arg)
		if err == nil && n >= 1 && n <= len(list) {
			return list[n-1], nil
		}
		for _, c := range list {
			if strings.EqualFold(c.Anime, arg) {
				return c, nil
			}
		}
		return watch.Continue{}, i18n.Errorf("%q isn't on the list (see `anicli continue`)", arg)
	}
	play := &cobra.Command{
		Use:                i18n.T("play [n] [options of play]"),
		Short:              i18n.T("Watch an anime of the list from where you stopped, or its next episode"),
		DisableFlagParsing: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			which := "1"
			if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
				which, args = args[0], args[1:]
			}
			c, err := pick(which)
			if err != nil {
				return err
			}
			if c.Away {
				return i18n.Errorf("%s is neither on this device nor on Anitsu (it was watched from %s): give `anicli play` the place where it is", c.Anime, c.Last.Dir)
			}
			target := c.Last.Dir
			if target == "" {
				target = c.Last.Target
			}
			playArgs := append([]string{target, "--from", c.Last.Target}, args...)
			if c.Next() {
				playArgs = append(playArgs, "--next")
			}
			p := newPlayCmd()
			p.SetArgs(playArgs)
			p.SetOut(cmd.OutOrStdout())
			p.SetErr(cmd.ErrOrStderr())
			return p.ExecuteContext(cmd.Context())
		},
	}
	rm := &cobra.Command{
		Use:   "rm <n|anime>",
		Short: i18n.T("Take an anime off the list until you watch an episode of it again"),
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := pick(args[0])
			if err != nil {
				return err
			}
			store := watch.Open()
			store.Hide(c.Anime)
			if err := store.Flush(); err != nil {
				return err
			}
			i18n.Fprintf(cmd.OutOrStdout(), "%s is off the list.\n", c.Anime)
			return nil
		},
	}
	var yes bool
	malCmd := &cobra.Command{
		Use:   "mal",
		Short: i18n.T("Update MyAnimeList with the episodes you finished (asks first)"),
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return continueMAL(cmd.Context(), cmd.InOrStdin(), cmd.OutOrStdout(), yes)
		},
	}
	malCmd.Flags().BoolVarP(&yes, "yes", "y", false, i18n.T("Don't ask: update everything"))
	cmd.AddCommand(play, rm, malCmd)
	return cmd
}

// continueMAL proposes, anime by anime, what to tell MAL of the episodes
// finished, and does it where the answer is yes.
func continueMAL(ctx context.Context, in io.Reader, out io.Writer, yes bool) error {
	store := watch.Open()
	defer func() { _ = store.Flush() }()
	pending := store.Pending()
	if len(pending) == 0 {
		fmt.Fprintln(out, i18n.T("No finished episode is waiting for MAL."))
		return nil
	}
	client, _, err := requireMALClient()
	if err != nil {
		return err
	}
	items, err := client.GetUserAnimeList(ctx, "", "")
	if err != nil {
		return err
	}
	entries, _ := loadCatalog(ctx, false)
	rels := mal.LoadRelationsCache()
	matched := mal.MatchAgainstCatalogWithRelations(items, entries, rels)

	byAnime := make(map[string][]watch.Episode)
	var order []string
	for _, e := range pending {
		k := strings.ToLower(e.Anime)
		if byAnime[k] == nil {
			order = append(order, k)
		}
		byAnime[k] = append(byAnime[k], e)
	}
	answers := bufio.NewScanner(in)
	asked := 0
	for _, k := range order {
		eps := byAnime[k]
		anime := eps[0].Anime
		cands := watch.Candidates(anime, matched, entries, rels)
		counted := watch.Accounted(eps, cands)
		store.SetMAL(anime, counted, watch.MALDone)
		if eps = slices.DeleteFunc(eps, counted); len(eps) == 0 {
			continue // MAL has them already
		}
		props := watch.Propose(eps, cands)
		if len(props) == 0 {
			i18n.Fprintf(out, "%s: I can't tell which entry of MAL these episodes are of; they wait for later.\n", anime)
			continue
		}
		for _, p := range props {
			asked++
			answer := "y"
			if !yes {
				i18n.Fprintf(out, "%s: %s. Update? [y/N/i=never] ", anime, p.Describe())
				answer = ""
				if answers.Scan() {
					answer = strings.ToLower(strings.TrimSpace(answers.Text()))
				}
			}
			switch {
			case i18n.Yes(answer):
				to := p.To
				st, err := client.UpdateAnimeStatus(ctx, p.Node.ID, mal.UpdateInput{Status: p.Status, EpisodesWatched: &to})
				if err != nil {
					return fmt.Errorf("MAL: %w", err)
				}
				store.SetMAL(anime, p.Covers, watch.MALDone)
				i18n.Fprintf(out, "  MAL: %s, %d episode(s)\n", mal.StatusLabel(st.Status), st.NumEpisodesWatched)
			case answer == "i" || answer == i18n.T("never##answer"):
				store.SetMAL(anime, p.Covers, watch.MALSkipped)
			}
		}
	}
	if asked == 0 {
		fmt.Fprintln(out, i18n.T("Nothing to ask."))
	}
	return nil
}
