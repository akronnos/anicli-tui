package cli

import (
	"bufio"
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
	"golang.org/x/term"

	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/releases"
	"anicli-tui/internal/seadex"
	"anicli-tui/internal/seasons"
	"anicli-tui/internal/watch"
)

// relWish are the flags that say what will do for something that is waited
// for.
type relWish struct {
	web, every bool
	words      string
}

func (f *relWish) register(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&f.web, "web", false, i18n.T("A complete WEB version will do too"))
	cmd.Flags().BoolVar(&f.every, "any", false, i18n.T("One on disc (BDMV) will do too, without subtitles or with subtitles in another language"))
	cmd.Flags().StringVar(&f.words, "words", "", i18n.T("What the title must have, or not have: \"dual 1080p -remux\""))
}

// apply sets on w what was asked for on the command line.
func (f *relWish) apply(cmd *cobra.Command, w *releases.Wait) {
	if cmd.Flags().Changed("web") {
		w.Web = f.web
	}
	if cmd.Flags().Changed("any") {
		w.Every = f.every
	}
	if cmd.Flags().Changed("words") {
		w.Words = strings.Join(strings.Fields(f.words), " ")
	}
}

func newReleasesCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "releases",
		Short: i18n.T("Wait for the BD of a season or a film, and tell when it is out"),
		Long: i18n.T("A list of what you are waiting for: the BD of a season, or of a film. aniCLI looks\n" +
			"on Nyaa, AnimeTosho and SeaDex, every 6 hours with the TUI open (L), or with `check`.\n" +
			"Only a complete BD with English or Portuguese subtitles counts as out; volumes, discs and\n" +
			"the rest are shown with the reason why they won't do.\n" +
			"\n" +
			"  anicli releases                          the list, first what is out\n" +
			"  anicli releases add mushoku tensei 3     waits (looks the name up on AniList)\n" +
			"  anicli releases add mal:59193 --web      by its MyAnimeList number; WEB will do\n" +
			"  anicli releases show 1                   what is out of the 1st of the list\n" +
			"  anicli releases check                    looks now (works in cron)\n" +
			"  anicli releases set 1 --words \"dual\"     changes what will do\n" +
			"  anicli releases got 1                    you have it: not looked for any more\n" +
			"  anicli releases rm 1                     takes it off the list\n" +
			"  anicli releases suggest                  suggests, by what your backup lacks"),
		Args:              cobra.NoArgs,
		PersistentPreRun:  func(cmd *cobra.Command, _ []string) { syncBefore(cmd.Context()) },
		PersistentPostRun: func(cmd *cobra.Command, _ []string) { syncAfter(cmd.Context()) },
		RunE: func(cmd *cobra.Command, _ []string) error {
			store := releases.Open()
			list, err := store.List()
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				return writeReleases(out, list)
			}
			if len(list) == 0 {
				fmt.Fprintln(out, i18n.T("Nothing yet. Example: anicli releases add mushoku tensei 3"))
				return nil
			}
			now := time.Now()
			for i, w := range list {
				printWait(out, i+1, w, now)
			}
			return store.Saw(list)
		},
	}
	cmd.PersistentFlags().BoolVar(&asJSON, "json", false, i18n.T("Structured output in JSON"))

	var addWish, setWish relWish
	add := &cobra.Command{
		Use:   i18n.T("add <name, mal:number or MyAnimeList link>"),
		Short: i18n.T("Wait for the BD of a season or a film"),
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, out := cmd.Context(), cmd.OutOrStdout()
			family, at, err := findAnime(ctx, strings.Join(args, " "), cmd.InOrStdin(), cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			w := releases.Wait{Anime: releases.Of(family[0], family), AnimeAt: at, Image: family[0].Image}
			addWish.apply(cmd, &w)
			store := releases.Open()
			w, added, err := store.Add(w)
			if err != nil {
				return err
			}
			if !added {
				i18n.Fprintf(out, "%s is on the list already.\n", w.Name())
				if list, err := store.List(); err == nil && cmd.Flags().NFlag() > 0 {
					i := slices.IndexFunc(list, func(o releases.Wait) bool { return o.ID == w.ID })
					i18n.Fprintf(out, "To change what will do: anicli releases set %d …\n", i+1)
				}
				return nil
			}
			if !asJSON {
				i18n.Fprintf(out, "Waiting for: %s (will do: %s)\n", w.Name(), w.Wants())
			}
			return checkReleases(ctx, out, cmd.ErrOrStderr(), []string{w.ID}, asJSON)
		},
	}
	addWish.register(add)

	set := &cobra.Command{
		Use:   i18n.T("set <n|name>"),
		Short: i18n.T("Change what will do: --web, --any, --words"),
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !cmd.Flags().Changed("web") && !cmd.Flags().Changed("any") && !cmd.Flags().Changed("words") {
				return i18n.Error("say what to change: --web, --any (use --web=false to undo) or --words")
			}
			return changeWait(cmd.OutOrStdout(), args, func(w *releases.Wait) { setWish.apply(cmd, w) }, func(w releases.Wait) string { return i18n.F("now waits for %s", w.Wants()) })
		},
	}
	setWish.register(set)

	var again bool
	got := &cobra.Command{
		Use:   i18n.T("got <n|name>"),
		Short: i18n.T("Mark it as yours: not looked for any more (--undo waits for it again)"),
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			state, text := releases.Got, i18n.T("you have it, not looked for any more")
			if again {
				state, text = releases.Waiting, i18n.T("waited for again")
			}
			return changeWait(cmd.OutOrStdout(), args, func(w *releases.Wait) { w.State = state }, func(releases.Wait) string { return text })
		},
	}
	got.Flags().BoolVar(&again, "undo", false, i18n.T("Wait for it again"))

	rm := &cobra.Command{
		Use:   i18n.T("rm <n|name>"),
		Short: i18n.T("Take off the list"),
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return changeWait(cmd.OutOrStdout(), args, func(w *releases.Wait) { w.State = releases.Gone }, func(releases.Wait) string { return i18n.T("is off the list") })
		},
	}

	show := &cobra.Command{
		Use:   i18n.T("show <n|name>"),
		Short: i18n.T("Show what is out of one of them, and how to download it"),
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			store := releases.Open()
			w, err := pickWait(store, args)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				return writeReleases(out, []releases.Wait{w})
			}
			printWaitReleases(out, w, time.Now())
			return store.Saw([]releases.Wait{w})
		},
	}

	check := &cobra.Command{
		Use:   i18n.T("check [n|name]"),
		Short: i18n.T("Look now for what is out, and tell what is new"),
		Long: i18n.T(`Looks now, on Nyaa, AnimeTosho and SeaDex, for what you are waiting for, and tells what
came out since the last time, with a sound (in Termux, a notification). Without a name, it also
tells what SeaDex got that is clearly better than what is in the backup, as it was read
last ("anicli backup upgrades" lists all of it). With no news it writes nothing to its
output: good for cron, or for Termux's scheduler.`),
		RunE: func(cmd *cobra.Command, args []string) error {
			var ids []string
			if len(args) > 0 {
				w, err := pickWait(releases.Open(), args)
				if err != nil {
					return err
				}
				ids = []string{w.ID}
			}
			err := checkReleases(cmd.Context(), cmd.OutOrStdout(), cmd.ErrOrStderr(), ids, asJSON)
			if ids == nil && !asJSON {
				err = errors.Join(err, checkBetter(cmd.Context(), cmd.OutOrStdout()))
			}
			return err
		},
	}
	cmd.AddCommand(add, show, check, set, got, rm, newSuggestCmd(&asJSON))
	return cmd
}

func printWait(out io.Writer, n int, w releases.Wait, now time.Time) {
	fmt.Fprintf(out, "%2d. %s\n    %s%s\n", n, w.Name(), w.Status(now), mark(len(w.New()) > 0, i18n.T(" · new")))
	if rs := w.Out(); w.State == releases.Waiting && len(rs) > 0 {
		fmt.Fprintf(out, "    %s\n", rs[0].About(now))
	}
	if w.State == releases.Waiting && w.Trouble != "" {
		fmt.Fprintf(out, "    %s\n", w.Trouble)
	}
}

func mark(on bool, text string) string {
	if on {
		return text
	}
	return ""
}

func printWaitReleases(out io.Writer, w releases.Wait, now time.Time) {
	i18n.Fprintf(out, `%s
Will do: %s
`, w.Name(), w.Wants())
	if !w.Checked.IsZero() {
		i18n.Fprintf(out, "Looked for %s\n", watch.Ago(w.Checked, now))
	}
	if len(w.Found) == 0 {
		fmt.Fprintf(out, "%s\n", w.Status(now))
		return
	}
	fresh := w.New()
	for _, r := range w.Found {
		why := w.Why(r)
		if why != "" {
			why = i18n.F("won't do: %s", why)
		} else if slices.ContainsFunc(fresh, func(n releases.Release) bool { return n.Key == r.Key }) {
			why = i18n.T("new")
		}
		fmt.Fprintf(out, "\n%s\n  %s%s\n  anicli download %q\n", r.Title, r.About(now), mark(why != "", " · "+why), r.Target)
	}
}

// pickWait finds what args name: a number of the list, or words of a name.
func pickWait(store *releases.Store, args []string) (releases.Wait, error) {
	list, err := store.List()
	if err != nil {
		return releases.Wait{}, err
	}
	arg := strings.TrimSpace(strings.Join(args, " "))
	if n, err := strconv.Atoi(arg); err == nil && n >= 1 && n <= len(list) {
		return list[n-1], nil
	}
	var found []releases.Wait
	for _, w := range list {
		if slices.ContainsFunc(w.Anime.Names, func(name string) bool { return strings.EqualFold(name, arg) }) {
			return w, nil
		}
		if strings.Contains(strings.ToLower(strings.Join(w.Anime.Names, "\n")), strings.ToLower(arg)) {
			found = append(found, w)
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return releases.Wait{}, i18n.Errorf("%q isn't on the list (see `anicli releases`)", arg)
	}
	return releases.Wait{}, i18n.Errorf("%q is more than one of the list: give the number (see `anicli releases`)", arg)
}

func changeWait(out io.Writer, args []string, change func(*releases.Wait), said func(releases.Wait) string) error {
	store := releases.Open()
	w, err := pickWait(store, args)
	if err != nil {
		return err
	}
	if err := store.Change(w.ID, change); err != nil {
		return err
	}
	change(&w)
	fmt.Fprintf(out, "%s: %s\n", w.Name(), said(w))
	return nil
}

var reMALAnime = regexp.MustCompile(`(?i)^(?:mal:|(?:https?://)?(?:www\.)?myanimelist\.net/anime/)(\d+)`)

// findAnime finds the anime that arg names, and its relatives after it. Of
// several with that name, it asks which.
func findAnime(ctx context.Context, arg string, in io.Reader, out io.Writer) ([]seasons.Anime, time.Time, error) {
	if m := reMALAnime.FindStringSubmatch(strings.TrimSpace(arg)); m != nil {
		id, _ := strconv.ParseInt(m[1], 10, 64)
		family, at, err := seasons.Family(ctx, id)
		if len(family) == 0 && err == nil {
			err = i18n.Errorf("AniList doesn't know anime %d of MyAnimeList", id)
		}
		if len(family) > 0 {
			err = nil // as it was told before
		}
		return family, at, err
	}
	found, err := seasons.Search(ctx, arg)
	if err != nil {
		return nil, time.Time{}, err
	}
	found = slices.DeleteFunc(found, func(a seasons.Anime) bool { return a.Format == "MUSIC" })
	found = found[:min(len(found), 9)]
	if len(found) == 0 {
		return nil, time.Time{}, i18n.Errorf("nothing is called %q on AniList", arg)
	}
	at := 0
	if len(found) > 1 {
		for i, a := range found {
			id := ""
			if a.MALID != 0 {
				id = fmt.Sprintf(" · mal:%d", a.MALID)
			}
			fmt.Fprintf(out, "%2d. %s\n    %s%s\n", i+1, a.Title, a.About(), id)
		}
		if f, ok := in.(*os.File); ok && !term.IsTerminal(int(f.Fd())) {
			return nil, time.Time{}, i18n.Error("more than one anime has that name: say which, with mal:number")
		}
		fmt.Fprint(out, i18n.T("Which one? [1] "))
		line, err := bufio.NewReader(in).ReadString('\n')
		if err != nil && line == "" {
			return nil, time.Time{}, i18n.Error("nothing was chosen")
		}
		if line = strings.TrimSpace(line); line != "" {
			n, err := strconv.Atoi(line)
			if err != nil || n < 1 || n > len(found) {
				return nil, time.Time{}, i18n.Errorf("%q isn't a number of the list", line)
			}
			at = n - 1
		}
	}
	// Its relatives tell which releases aren't of it: without them, the first
	// search asks again.
	family, when, _ := seasons.Family(ctx, found[at].MALID)
	if len(family) == 0 {
		return []seasons.Anime{found[at]}, time.Time{}, nil
	}
	return family, when, nil
}

// checkReleases asks the sites about the waits with these IDs (nil: all), and
// says what is new.
func checkReleases(ctx context.Context, out, errOut io.Writer, ids []string, asJSON bool) error {
	settings, err := config.Load()
	if err != nil {
		return err
	}
	store := releases.Open()
	status := newStatusLine(os.Stderr)
	opts := releases.Options{NyaaURL: settings.NyaaBaseURL, Pause: releasePause}
	if status.tty { // else it is run by the clock, which would mail that each time
		opts.OnStep = func(s releases.Step) {
			status.Set(i18n.F("Looking for %d of %d: %s", s.Done+1, s.Total, s.Wait.Name()))
		}
	}
	if ids != nil {
		opts.Which = func(w releases.Wait) bool { return slices.Contains(ids, w.ID) }
	}
	news, err := store.Check(ctx, opts)
	status.Clear()
	if len(news) > 0 && !asJSON {
		now := time.Now()
		for _, n := range news {
			i18n.Fprintf(out, "Out: %s\n", n.Wait.Name())
			for _, r := range n.Releases {
				fmt.Fprintf(out, "  %s\n  %s\n  anicli download %q\n", r.Title, r.About(now), r.Target)
			}
		}
	}
	if i := slices.IndexFunc(news, func(n releases.News) bool { return !n.First }); i >= 0 {
		sound(i18n.F("Out: %s", news[i].Wait.Name()), news[i].Releases[0].About(time.Now()))
	}
	if err != nil {
		return err
	}
	list, err := store.List()
	if err != nil {
		return err
	}
	asked := slices.DeleteFunc(list, func(w releases.Wait) bool {
		return w.State != releases.Waiting || ids != nil && !slices.Contains(ids, w.ID)
	})
	if asJSON {
		return writeReleases(out, asked)
	}
	silent := 0
	for _, w := range asked {
		if w.Trouble != "" {
			fmt.Fprintf(errOut, "%s: %s\n", w.Name(), w.Trouble)
			if w.Tried.After(w.Checked) { // nobody answered
				silent++
			}
		}
	}
	if silent > 0 && silent == len(asked) {
		return i18n.Error("no site answered")
	}
	if ids == nil {
		return nil
	}
	for _, w := range asked { // the user awaits an answer about each
		switch {
		case slices.ContainsFunc(news, func(n releases.News) bool { return n.Wait.ID == w.ID }):
		case len(asked) == 1:
			fmt.Fprintf(out, "%s\n", w.Status(time.Now()))
		default:
			fmt.Fprintf(out, "%s: %s\n", w.Name(), w.Status(time.Now()))
		}
	}
	return nil
}

// releasePause is how long to wait between requests; tests don't.
var releasePause time.Duration

// gotReleases tells the list that the user has what targets bring, if they
// waited for it.
func gotReleases(out io.Writer, targets []string) {
	got, _ := releases.Open().GotBy(targets)
	for _, w := range got {
		i18n.Fprintf(out, "You have %s: not looked for any more (anicli releases).\n", w.Name())
	}
}

// writeReleases writes the list for other programs.
func writeReleases(out io.Writer, list []releases.Wait) error {
	type release struct {
		Title   string       `json:"title"`
		Target  string       `json:"target"`
		Site    string       `json:"site"`
		Kind    string       `json:"kind"`
		Size    int64        `json:"size,omitempty"`
		Seeders int          `json:"seeders"`
		Date    time.Time    `json:"date,omitzero"`
		SeaDex  bool         `json:"seadex,omitempty"`
		Says    *seadex.Says `json:"seadex_says,omitempty"`
		New     bool         `json:"new,omitempty"`
		WhyNot  string       `json:"why_not,omitempty"`
	}
	type wait struct {
		Name     string    `json:"name"`
		MAL      int64     `json:"mal,omitempty"`
		AniList  int64     `json:"anilist,omitempty"`
		State    string    `json:"state"` // waiting, partial, out or got
		Web      bool      `json:"web"`
		Any      bool      `json:"any"`
		Words    string    `json:"words,omitempty"`
		Checked  time.Time `json:"checked,omitzero"`
		Trouble  string    `json:"trouble,omitempty"`
		Releases []release `json:"releases"`
	}
	all := make([]wait, 0, len(list))
	for _, w := range list {
		x := wait{Name: w.Name(), MAL: w.Anime.MAL, AniList: w.Anime.AniList, State: "waiting", Web: w.Web, Any: w.Every, Words: w.Words, Checked: w.Checked, Trouble: w.Trouble, Releases: []release{}}
		switch {
		case w.State == releases.Got:
			x.State = "got"
		case len(w.Out()) > 0:
			x.State = "out"
		case len(w.Found) > 0:
			x.State = "partial"
		}
		fresh := w.New()
		for _, r := range w.Found {
			x.Releases = append(x.Releases, release{Title: r.Title, Target: r.Target, Site: r.Site, Kind: r.Facts().Label(), Size: r.Size, Seeders: r.Seeders, Date: r.Date, SeaDex: r.SeaDex, Says: r.Says,
				New: slices.ContainsFunc(fresh, func(n releases.Release) bool { return n.Key == r.Key }), WhyNot: w.Why(r)})
		}
		all = append(all, x)
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(all)
}
