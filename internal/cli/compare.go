package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"anicli-tui/internal/compare"
	"anicli-tui/internal/config"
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
		Use:     "compare <fonte> [fontes...]",
		Aliases: []string{"comparar"},
		Short:   "Compara versões de um anime (vídeo, áudio, legendas, tamanho, nota) lendo um episódio de cada",
		Long: "Lê o cabeçalho de um episódio de cada fonte (de um torrent, só os pedaços de que\n" +
			"ele precisa) e mostra lado a lado o vídeo, as faixas de áudio e as legendas,\n" +
			"quantos episódios e de que tamanho, e a nota de qualidade do inspect. Aceita\n" +
			"qualquer fonte do anicli: Anitsu, World Cloud, Nyaa, AnimeTosho, .tar.enc,\n" +
			"pastas locais e remotos rclone.\n\n" +
			"--search procura o anime no Nyaa e no AnimeTosho pelo nome da primeira fonte, e\n" +
			"--query pelo texto dado; os melhores lançamentos achados entram na comparação\n" +
			"(--top diz quantos; com 0, só são listados).\n" +
			"No fim, sugere um mux: o melhor vídeo com o áudio e as legendas em português de\n" +
			"outra fonte, quando faltam nele.",
		Example: `  anicli compare "Animes/Letra S/Sousou no Frieren" nyaa:1234567 tosho:654321
  anicli compare "Animes/Letra S/Sousou no Frieren" --search
  anicli compare --query "Sousou no Frieren" --top 5`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			query = strings.TrimSpace(query)
			if len(args) == 0 && query == "" {
				return errors.New("informe as fontes, ou o nome do anime com --query")
			}
			if search && query == "" {
				if query = compare.Name(args[0], ""); query == "" {
					return fmt.Errorf("%s não diz o nome do anime: informe-o com --query", args[0])
				}
			}
			settings, err := config.Load()
			if err != nil {
				return err
			}
			targets := append([]string(nil), args...)
			if query != "" {
				found, warnings, err := compare.Search(ctx, query, compare.SearchOptions{NyaaBaseURL: settings.NyaaBaseURL})
				if err != nil {
					return fmt.Errorf("buscar %q: %w", query, err)
				}
				for _, w := range warnings {
					fmt.Fprintf(os.Stderr, "Aviso: %s\n", w)
				}
				printFound(os.Stdout, query, found, top)
				for i := 0; i < len(found) && i < top; i++ {
					targets = append(targets, found[i].Target)
				}
				if len(targets) == 0 {
					if len(found) > 0 {
						return nil // --top 0: only the list was asked for
					}
					return fmt.Errorf("nada achado para %q", query)
				}
			}

			opts, err := compareOptions(ctx, settings, targets, askPassword, passwordStdin)
			if err != nil {
				return err
			}
			status := newStatusLine(os.Stderr)
			status.Set(fmt.Sprintf("Lendo %d fonte(s)...", len(targets)))
			var done atomic.Int32
			sources := compare.ReadAll(ctx, targets, opts, func(_ int, s compare.Source) {
				status.Set(fmt.Sprintf("Lidas %d de %d fonte(s): %s", done.Add(1), len(targets), s.Label))
			})
			status.Clear()
			if err := ctx.Err(); err != nil {
				return err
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
			return errors.New("nenhuma fonte pôde ser lida")
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Exibir a comparação em JSON")
	cmd.Flags().BoolVar(&search, "search", false, "Também buscar no Nyaa e no AnimeTosho, pelo nome da primeira fonte")
	cmd.Flags().StringVar(&query, "query", "", "Também buscar no Nyaa e no AnimeTosho, por este texto")
	cmd.Flags().IntVar(&top, "top", 3, "Quantos dos lançamentos achados comparar (0: só listar)")
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, "Perguntar a senha dos contêineres interativamente")
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "Ler a senha da primeira linha do stdin")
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
			PromptLabel:    "Senha do contêiner (.tar.enc)",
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
	fmt.Fprintf(w, "Achados no Nyaa/AnimeTosho para %q (%d):\n", query, len(found))
	for i, f := range found {
		mark := " "
		if i < top {
			mark = "*" // compared
		}
		fmt.Fprintf(w, "%s %2d. %s\n      %s\n      %s\n", mark, i+1, f.Title, f.Summary(), f.Target)
	}
	if len(found) > 0 && top > 0 {
		fmt.Fprintf(w, "(* comparados; --top muda quantos)\n\n")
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
		fmt.Fprintln(tw, "#\tFonte\tEp\tMin\tTam/ep\tVídeo\tÁudio\tLegendas\tNota")
		for i, s := range sources {
			if !s.OK() {
				fmt.Fprintf(tw, "%d\t%s %s\t—\t—\t—\tnão lida: %s\t\t\t\n", i+1, s.Badge, truncRunes(s.Label, 40), s.Err)
				continue
			}
			fmt.Fprintf(tw, "%d\t%s %s\t%d\t%d\t%s\t%s\t%s\t%s\t%d %s %s\n", i+1, s.Badge, truncRunes(s.Label, 40), s.Count(), s.Minutes(),
				transfer.FormatBytes(s.PerEpisode()), s.VideoLine(), s.AudioLine(), s.SubsLine(), s.Info.Score.Total, s.Info.Score.Grade, star(i))
		}
		_ = tw.Flush()
		for i := range sources {
			if note := compare.EditionNote(sources, i); note != "" {
				fmt.Fprintf(w, "%d: %s\n", i+1, note)
			}
		}
		return
	}
	for i, s := range sources {
		fmt.Fprintf(w, "%d. %s %s\n", i+1, s.Badge, s.Label)
		if !s.OK() {
			fmt.Fprintf(w, "   não lida: %s\n\n", s.Err)
			continue
		}
		fmt.Fprintf(w, "   %d episódio(s) de %d min · %s/ep · %s\n", s.Count(), s.Minutes(), transfer.FormatBytes(s.PerEpisode()), transfer.FormatBytes(s.Size))
		if note := compare.EditionNote(sources, i); note != "" {
			fmt.Fprintf(w, "   %s\n", note)
		}
		fmt.Fprintf(w, "   vídeo:    %s\n", s.VideoLine())
		fmt.Fprintf(w, "   áudio:    %s\n", s.AudioLine())
		fmt.Fprintf(w, "   legendas: %s\n", s.SubsLine())
		fmt.Fprintf(w, "   nota:     %d/100 (%s) %s\n", s.Info.Score.Total, s.Info.Score.Grade, star(i))
		fmt.Fprintf(w, "   lido:     %s\n\n", s.Sample)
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
	args := []string{"anicli mux download", "--video " + shellQuote(sources[p.Video].Target)}
	parts = append(parts, fmt.Sprintf("vídeo da %d", p.Video+1))
	if p.Audio >= 0 {
		parts = append(parts, fmt.Sprintf("áudio em português da %d", p.Audio+1))
		args = append(args, "--audio "+shellQuote(sources[p.Audio].Target), "--audio-lang por", "--keep-audio")
	}
	if p.Subs >= 0 {
		parts = append(parts, fmt.Sprintf("legendas em português da %d", p.Subs+1))
		args = append(args, "--subs "+shellQuote(sources[p.Subs].Target), "--subs-lang por")
	}
	fmt.Fprintf(w, "Sugestão de mux: %s\n  %s\n", strings.Join(parts, ", "), strings.Join(args, " "))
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
