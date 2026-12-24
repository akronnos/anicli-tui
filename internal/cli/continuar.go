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

	"anicli-tui/internal/catalog"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/watch"
)

func newContinueCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "continuar",
		Aliases: []string{"continue", "progresso"},
		Short:   "Mostra o que você está assistindo e o próximo episódio de cada anime",
		Long: "O aniCLI anota o que você assiste com `play`, com P na TUI e pela biblioteca no\n" +
			"celular ou na TV: até onde foi, e quando um episódio termina. A posição é uma\n" +
			"estimativa, feita pelo que o player lê do arquivo.\n\n" +
			"  anicli continuar          lista, o mais recente primeiro\n" +
			"  anicli continuar play 2   assiste o 2º da lista de onde parou (ou o próximo)\n" +
			"  anicli continuar mal      atualiza o MyAnimeList com o que você terminou\n" +
			"  anicli continuar rm 2     tira o 2º da lista (volta se assistir de novo)\n\n" +
			"O que você viu em outro lugar pode ser marcado na TUI: b em um episódio, ou na\n" +
			"janela W.",
		Args:              cobra.NoArgs,
		PersistentPreRun:  func(cmd *cobra.Command, _ []string) { syncBefore(cmd.Context()) },
		PersistentPostRun: func(cmd *cobra.Command, _ []string) { syncAfter(cmd.Context()) },
		RunE: func(cmd *cobra.Command, _ []string) error {
			list := watch.Open().Continuing()
			out := cmd.OutOrStdout()
			if len(list) == 0 {
				fmt.Fprintln(out, "Nada ainda: o que você assistir com `anicli play`, com P na TUI ou pela biblioteca aparece aqui.")
				return nil
			}
			now := time.Now()
			for i, c := range list {
				away := ""
				if c.Away {
					away = " · não está neste dispositivo nem no Anitsu"
				}
				fmt.Fprintf(out, "%2d. %s\n    %s · %s%s\n", i+1, c.Anime, c.Status(), watch.Ago(c.Last.At, now), away)
			}
			if n := len(watch.Open().Pending()); n > 0 {
				fmt.Fprintf(out, "\n%d episódio(s) terminado(s) que o MAL não sabe: anicli continuar mal\n", n)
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
		return watch.Continue{}, fmt.Errorf("%q não está na lista (veja `anicli continuar`)", arg)
	}
	play := &cobra.Command{
		Use:                "play [n] [opções do play]",
		Short:              "Assiste um anime da lista de onde parou, ou o episódio seguinte",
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
				return fmt.Errorf("%s não está neste dispositivo nem no Anitsu (foi visto de %s): passe a `anicli play` de onde estiver", c.Anime, c.Last.Dir)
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
		Short: "Tira um anime da lista até você assistir um episódio dele de novo",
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
			fmt.Fprintf(cmd.OutOrStdout(), "%s saiu da lista.\n", c.Anime)
			return nil
		},
	}
	var yes bool
	malCmd := &cobra.Command{
		Use:   "mal",
		Short: "Atualiza o MyAnimeList com os episódios que você terminou (pergunta antes)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return continueMAL(cmd.Context(), cmd.InOrStdin(), cmd.OutOrStdout(), yes)
		},
	}
	malCmd.Flags().BoolVarP(&yes, "yes", "y", false, "Não perguntar: atualizar tudo")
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
		fmt.Fprintln(out, "Nenhum episódio terminado à espera do MAL.")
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
	entries, _ := catalog.LoadOrFetch(ctx, false, nil)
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
			fmt.Fprintf(out, "%s: não sei a que entrada do MAL estes episódios são; ficam para depois.\n", anime)
			continue
		}
		for _, p := range props {
			asked++
			answer := "s"
			if !yes {
				fmt.Fprintf(out, "%s: %s. Atualizar? [s/N/i=nunca] ", anime, p.Describe())
				answer = ""
				if answers.Scan() {
					answer = strings.ToLower(strings.TrimSpace(answers.Text()))
				}
			}
			switch answer {
			case "s", "sim", "y", "yes":
				to := p.To
				st, err := client.UpdateAnimeStatus(ctx, p.Node.ID, mal.UpdateInput{Status: p.Status, EpisodesWatched: &to})
				if err != nil {
					return fmt.Errorf("MAL: %w", err)
				}
				store.SetMAL(anime, p.Covers, watch.MALDone)
				fmt.Fprintf(out, "  MAL: %s, %d episódio(s)\n", mal.StatusLabelPT(st.Status), st.NumEpisodesWatched)
			case "i", "nunca", "ignorar":
				store.SetMAL(anime, p.Covers, watch.MALSkipped)
			}
		}
	}
	if asked == 0 {
		fmt.Fprintln(out, "Nada a perguntar.")
	}
	return nil
}
