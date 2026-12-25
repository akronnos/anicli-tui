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
	"anicli-tui/internal/mal"
	"anicli-tui/internal/stats"
	"anicli-tui/internal/watch"
)

const (
	allPages  = "tudo"
	widestOut = 100 // columns
)

// statsList asks for the user's list. Tests have their own.
var statsList = func(ctx context.Context) ([]mal.MatchedAnime, error) {
	return loadMatchedMAL(ctx, "all", "", false, false, true)
}

func newStatsCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:     "stats [página]",
		Aliases: []string{"estatisticas", "estatísticas"},
		Short:   "Mostra as estatísticas: a sua lista, o que você assistiu, o backup e as transferências",
		Long: "Sem dizer a página, mostra o resumo. As páginas são:\n\n" +
			"  resumo          um pouco de cada\n" +
			"  lista           a sua lista do MAL: situação, notas, tipos, épocas e o que falta ver\n" +
			"  gostos          gêneros e estúdios que você mais vê, e os das suas maiores notas\n" +
			"  vistos          o que você viu com o aniCLI: horas por dia, sequências e animes\n" +
			"  backup          os maiores animes, qualidade, codec e quem lançou\n" +
			"  transferencias  o que foi baixado e enviado, a que velocidade, e os re-encodes\n" +
			"  tudo            todas\n\n" +
			"O que você viu e transferiu conta em todos os dispositivos que sincronizam (veja\n" +
			"`anicli sync`), desde que o aniCLI passou a contar. O backup é como foi lido da última\n" +
			"vez: `anicli backup` lê de novo. Só a sua lista é pedida ao MyAnimeList.",
		Example: `  anicli stats
  anicli stats gostos
  anicli stats tudo --json`,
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
				fmt.Fprintf(out, "\nMais: anicli stats %s ou %s\n", strings.Join(stats.Keys[1:], ", "), allPages)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Todas as páginas em JSON")
	return cmd
}

// statsPages are the pages that name asks for: "transf" will do.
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
	return nil, fmt.Errorf("não há a página %q: use %s ou %s", name, strings.Join(stats.Keys, ", "), allPages)
}

// readStats works out what pages take. What they have no use for isn't asked
// for.
func readStats(ctx context.Context, warn io.Writer, pages []string, quiet bool) (*stats.Stats, error) {
	var (
		list    []mal.MatchedAnime
		entries []catalog.Entry
	)
	if slices.ContainsFunc(pages, func(k string) bool { return k != "vistos" && k != "transferencias" }) {
		progress := newLineProgress(os.Stderr, quiet)
		progress("Lendo a sua lista do MyAnimeList")
		var err error
		list, err = statsList(ctx)
		progress("")
		if err != nil && !errors.Is(err, mal.ErrNoSession) { // the pages speak of that one
			fmt.Fprintf(warn, "Aviso: sem a lista do MyAnimeList: %v\n", err)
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
