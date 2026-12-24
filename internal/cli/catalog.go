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
)

// reading says on the terminal that a catalog is being read, which takes
// seconds, and most of a minute the first time for World Cloud's.
func reading(what string) (onProgress func(done, total int), end func()) {
	status := newStatusLine(os.Stderr)
	status.Set("Lendo o catálogo do " + what + "…")
	var mu sync.Mutex
	return func(done, total int) {
		mu.Lock()
		defer mu.Unlock()
		if status.tty {
			status.Set(fmt.Sprintf("Lendo o catálogo do %s: %d de %d", what, done, total))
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
		Use:   "catalog [busca]",
		Short: "Lista o catálogo de animes, por gênero, estúdio, ano, nota… (Anitsu / World Cloud)",
		Long: "Lista o catálogo de animes com o que o MyAnimeList diz deles.\n\n" +
			"Os gêneros são aceitos em português ou inglês, e incluem temas (Escola, Isekai,\n" +
			"Viagem no tempo) e públicos (Shounen, Josei). Vários --genre pedem todos eles;\n" +
			"vários --studio, --type ou --year, qualquer um. Um pedaço do nome do estúdio basta.\n\n" +
			"Na TUI: f na aba 3 Catálogo, e I para a sinopse.",
		Example: "  anicli catalog --genre comédia --genre romance --score 8 --sort nota\n" +
			"  anicli catalog --studio ghibli --synopsis\n" +
			"  anicli catalog --type filme --year 2015-2019\n" +
			"  anicli catalog --genres\n" +
			"  anicli catalog info frieren",
		RunE: func(cmd *cobra.Command, args []string) error {
			var f catalog.Filter
			for _, g := range genres {
				v, ok := catalog.ParseGenre(g)
				if !ok {
					return fmt.Errorf("gênero desconhecido %q (veja: anicli catalog --genres)", g)
				}
				f.Genres = append(f.Genres, v)
			}
			for _, t := range types {
				v, ok := catalog.ParseType(t)
				if !ok {
					return fmt.Errorf("tipo desconhecido %q (tv, filme, ova, ona, especial, clipe)", t)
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
			case "", "titulo", "title":
			case "nota", "score":
				f.Order = catalog.ByScore
			case "ano", "novos", "year":
				f.Order = catalog.ByYear
			case "popularidade", "populares", "popular", "fame":
				f.Order = catalog.ByFame
			default:
				return fmt.Errorf("ordem desconhecida %q (titulo, nota, ano, popularidade)", sorted)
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
					return fmt.Errorf("nenhum estúdio com %q no nome (veja: anicli catalog --studios)", s)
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
			head := fmt.Sprintf("Catálogo: %d anime(s)", len(entries))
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
					fmt.Fprintf(out, "... (mostrando %d de %d; use --limit 0 para todos)\n", limit, len(entries))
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
	cmd.Flags().StringVar(&letter, "letter", "", "Filtrar por letra inicial (A-Z ou #)")
	cmd.Flags().StringArrayVarP(&genres, "genre", "g", nil, "Gênero, tema ou público (repetível: todos eles)")
	cmd.Flags().StringArrayVar(&studios, "studio", nil, "Estúdio, ou parte do nome (repetível: qualquer um)")
	cmd.Flags().StringSliceVar(&types, "type", nil, "Tipo: tv, filme, ova, ona, especial (repetível: qualquer um)")
	cmd.Flags().StringSliceVar(&years, "year", nil, "Ano ou anos: 2015 ou 2010-2019 (repetível: qualquer um)")
	cmd.Flags().Float64Var(&score, "score", 0, "Nota mínima no MyAnimeList")
	cmd.Flags().StringVar(&sorted, "sort", "", "Ordem: titulo (padrão), nota, ano, popularidade")
	cmd.Flags().BoolVar(&synopses, "synopsis", false, "Mostrar também a sinopse (em inglês)")
	cmd.Flags().BoolVar(&listGenres, "genres", false, "Listar os gêneros e quantos animes têm cada um")
	cmd.Flags().BoolVar(&listStudios, "studios", false, "Listar os estúdios e quantos animes têm cada um")
	cmd.Flags().BoolVar(&refresh, "refresh", false, "Forçar atualização do cache do catálogo")
	cmd.Flags().BoolVar(&worldsubOnly, "worldsub", false, "Listar o catálogo do World Cloud (worldfansub.xyz)")
	cmd.Flags().IntVar(&limit, "limit", 40, "Máximo de itens exibidos (0 = todos)")
	cmd.AddCommand(newCatalogInfoCmd())
	return cmd
}

func newCatalogInfoCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "info <anime>",
		Short: "Mostra do que trata um anime: sinopse (em inglês), gêneros, estúdio, ano e nota",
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
					return fmt.Errorf("nenhum anime com o nome %q no catálogo", name)
				}
				entries, i = hits, 0
			}
			e := entries[i]
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "%s%s\n", e.Title, formatCatalogMeta(e))
			for _, l := range [][2]string{
				{"Outros nomes", strings.Join(slices.DeleteFunc(e.AllTitles(), func(t string) bool { return t == e.Title }), " · ")},
				{"Tipo", catalog.TypeLabel(e.Type)},
				{"Gêneros", strings.Join(e.GenreLabels(), ", ")},
				{"Estúdio", strings.Join(e.Studios, ", ")},
				{"Pasta", e.Folder()},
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
