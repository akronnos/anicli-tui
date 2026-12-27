package cli

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/charmbracelet/x/ansi"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/i18n"
)

// reading says on the terminal that a catalog is being read, which takes
// seconds, and most of a minute the first time for World Cloud's.
func reading(what string) (onProgress func(done, total int), end func()) {
	status := newStatusLine(os.Stderr)
	status.Set(i18n.F("Reading the %s catalog…", what))
	var mu sync.Mutex
	return func(done, total int) {
		mu.Lock()
		defer mu.Unlock()
		if status.tty {
			status.Set(i18n.F("Reading the %s catalog: %d of %d", what, done, total))
		}
	}, status.Clear
}

func loadCatalog(ctx context.Context, refresh bool) ([]catalog.Entry, error) {
	if cached, ok := catalog.LoadCache(catalog.CacheTTL); ok && !refresh {
		return cached, nil
	}
	progress, end := reading("Anitsu")
	defer end()
	return catalog.LoadOrFetch(ctx, refresh, progress)
}

func loadWorldsub(ctx context.Context, refresh bool) ([]catalog.Entry, error) {
	if cached, ok := catalog.LoadWorldsubCache(catalog.WorldsubCacheTTL); ok && !refresh {
		return cached, nil
	}
	progress, end := reading("World Cloud")
	defer end()
	return catalog.LoadOrFetchWorldsub(ctx, refresh, progress)
}

func newCatalogCmd() *cobra.Command {
	var (
		letter, sorted                  string
		genres, studios, types, years   []string
		score                           float64
		refresh, worldsubOnly, synopses bool
		listGenres, listStudios         bool
		limit                           int
	)
	cmd := &cobra.Command{
		Use:   i18n.T("catalog [search]"),
		Short: i18n.T("List the anime catalog, by genre, studio, year, score… (Anitsu / World Cloud)"),
		Long: i18n.T(`Lists the anime catalog with what MyAnimeList says of each.

Genres are taken in English or Portuguese, and include themes (School, Isekai, Time
Travel) and audiences (Shounen, Josei). Several --genre ask for all of them; several
--studio, --type or --year, for any. A part of the studio's name is enough.

In the TUI: f in tab 3 Catalog, and I for the synopsis.`),
		Example: i18n.T(`  anicli catalog --genre comedy --genre romance --score 8 --sort score
  anicli catalog --studio ghibli --synopsis
  anicli catalog --type movie --year 2015-2019
  anicli catalog --genres
  anicli catalog info frieren`),
		RunE: func(cmd *cobra.Command, args []string) error {
			var f catalog.Filter
			for _, g := range genres {
				v, ok := catalog.ParseGenre(g)
				if !ok {
					return i18n.Errorf("unknown genre %q (see: anicli catalog --genres)", g)
				}
				f.Genres = append(f.Genres, v)
			}
			for _, t := range types {
				v, ok := catalog.ParseType(t)
				if !ok {
					return i18n.Errorf("unknown type %q (tv, movie, ova, ona, special, clip)", t)
				}
				f.Types = append(f.Types, v)
			}
			for _, y := range years {
				v, err := catalog.ParseYears(y)
				if err != nil {
					return err
				}
				f.Years = append(f.Years, v)
			}
			f.Score = score
			switch catalog.Normalize(sorted) {
			case "", "title":
			case "score":
				f.Order = catalog.ByScore
			case "year":
				f.Order = catalog.ByYear
			case "popularity", "popular", "fame":
				f.Order = catalog.ByFame
			default:
				return i18n.Errorf("unknown order %q (title, score, year, popularity)", sorted)
			}

			ctx := cmd.Context()
			entries, err := loadCatalog(ctx, refresh && !worldsubOnly)
			if worldsubOnly {
				known := entries
				if entries, err = loadWorldsub(ctx, refresh); err == nil {
					entries = catalog.Borrow(entries, known)
				}
			}
			if err != nil {
				return err
			}
			sort.Slice(entries, func(i, j int) bool {
				return strings.ToLower(entries[i].Title) < strings.ToLower(entries[j].Title)
			})
			if letter != "" {
				entries = catalog.FilterByLetter(entries, []rune(letter)[0])
			}
			if q := strings.Join(args, " "); strings.TrimSpace(q) != "" {
				entries = catalog.Search(entries, q)
			}
			for _, s := range studios {
				n := len(f.Studios)
				for _, c := range (catalog.Filter{}).Choices(entries, catalog.Studio) {
					if strings.Contains(catalog.Normalize(c.Value), catalog.Normalize(s)) {
						f.Studios = append(f.Studios, c.Value)
					}
				}
				if len(f.Studios) == n {
					return i18n.Errorf("no studio has %q in its name (see: anicli catalog --studios)", s)
				}
			}
			out := cmd.OutOrStdout()
			if listGenres || listStudios {
				kind := catalog.Genre
				if listStudios {
					kind = catalog.Studio
				}
				for _, c := range f.Choices(entries, kind) {
					name := c.Label
					if c.Value != c.Label {
						name += " (" + c.Value + ")"
					}
					fmt.Fprintf(out, "%5d  %s\n", c.Count, name)
				}
				return nil
			}
			entries = f.Pick(entries)
			head := i18n.F("Catalog: %d anime", len(entries))
			if what := f.String(); what != "" {
				head += " · " + what
			}
			fmt.Fprintln(out, head)
			var about map[int64]string
			if synopses {
				about = catalog.Synopses()
			}
			for i, e := range entries {
				if limit > 0 && i >= limit {
					i18n.Fprintf(out, "... (showing %d of %d; use --limit 0 for all)\n", limit, len(entries))
					break
				}
				fmt.Fprintf(out, "%4d. %s%s\n      %s\n", i+1, e.Title, formatCatalogMeta(e), e.Folder())
				if !f.Empty() || synopses {
					if what := aboutLine(e); what != "" {
						fmt.Fprintln(out, "      "+what)
					}
				}
				if s := about[cmp.Or(e.About, e.ID)]; s != "" {
					printText(cmd, s, "      ")
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&letter, "letter", "", i18n.T("Filter by first letter (A-Z or #)"))
	cmd.Flags().StringArrayVarP(&genres, "genre", "g", nil, i18n.T("Genre, theme or audience (repeatable: all of them)"))
	cmd.Flags().StringArrayVar(&studios, "studio", nil, i18n.T("Studio, or a part of its name (repeatable: any)"))
	cmd.Flags().StringSliceVar(&types, "type", nil, i18n.T("Type: tv, movie, ova, ona, special (repeatable: any)"))
	cmd.Flags().StringSliceVar(&years, "year", nil, i18n.T("Year or years: 2015 or 2010-2019 (repeatable: any)"))
	cmd.Flags().Float64Var(&score, "score", 0, i18n.T("Lowest score on MyAnimeList"))
	cmd.Flags().StringVar(&sorted, "sort", "", i18n.T("Order: title (default), score, year, popularity"))
	cmd.Flags().BoolVar(&synopses, "synopsis", false, i18n.T("Show the synopsis too (in English)"))
	cmd.Flags().BoolVar(&listGenres, "genres", false, i18n.T("List the genres and how many anime each has"))
	cmd.Flags().BoolVar(&listStudios, "studios", false, i18n.T("List the studios and how many anime each has"))
	cmd.Flags().BoolVar(&refresh, "refresh", false, i18n.T("Fetch the catalog again, whatever the cache has"))
	cmd.Flags().BoolVar(&worldsubOnly, "worldsub", false, i18n.T("List World Cloud's catalog (worldfansub.xyz)"))
	cmd.Flags().IntVar(&limit, "limit", 40, i18n.T("How many items to show at most (0 = all)"))
	cmd.AddCommand(newCatalogInfoCmd())
	return cmd
}

func newCatalogInfoCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "info <anime>",
		Short: i18n.T("Show what an anime is about: synopsis (in English), genres, studio, year and score"),
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			entries, err := loadCatalog(cmd.Context(), false)
			if err != nil {
				return err
			}
			name := strings.Join(args, " ")
			i := slices.IndexFunc(entries, func(e catalog.Entry) bool {
				return strings.EqualFold(strings.Trim(name, "/"), strings.Trim(e.Folder(), "/"))
			})
			if i < 0 {
				hits := catalog.Search(entries, name)
				if len(hits) == 0 {
					return i18n.Errorf("no anime is called %q in the catalog", name)
				}
				entries, i = hits, 0
			}
			e := entries[i]
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "%s%s\n", e.Title, formatCatalogMeta(e))
			for _, l := range [][2]string{
				{i18n.T("Other names"), strings.Join(slices.DeleteFunc(e.AllTitles(), func(t string) bool { return t == e.Title }), " · ")},
				{i18n.T("Type"), catalog.TypeLabel(e.Type)},
				{i18n.T("Genres"), strings.Join(e.GenreLabels(), ", ")},
				{i18n.T("Studio"), strings.Join(e.Studios, ", ")},
				{i18n.T("Folder"), e.Folder()},
			} {
				if l[1] != "" {
					printText(cmd, l[0]+": "+l[1], "")
				}
			}
			if s := catalog.Synopses()[cmp.Or(e.About, e.ID)]; s != "" {
				fmt.Fprintln(out)
				printText(cmd, s, "")
			}
			return nil
		},
	}
}

// aboutLine is what an anime is in one line: type, genres and studio.
func aboutLine(e catalog.Entry) string {
	var out []string
	for _, s := range []string{catalog.TypeLabel(e.Type), strings.Join(e.GenreLabels(), ", "), strings.Join(e.Studios, ", ")} {
		if s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, " · ")
}

// printText writes a text with as much on each line as the terminal shows.
func printText(cmd *cobra.Command, text, indent string) {
	cols := 80
	if w, _, err := term.GetSize(int(os.Stdout.Fd())); err == nil && w > 20 {
		cols = min(w, 100)
	}
	for p := range strings.SplitSeq(text, "\n") {
		for l := range strings.SplitSeq(ansi.Wordwrap(p, cols-1-len(indent), ""), "\n") {
			fmt.Fprintln(cmd.OutOrStdout(), indent+l)
		}
	}
}
