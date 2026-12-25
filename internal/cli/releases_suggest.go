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
	"anicli-tui/internal/mal"
	"anicli-tui/internal/releases"
)

func newSuggestCmd(asJSON *bool) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "suggest",
		Aliases: []string{"sugestoes", "sugestões"},
		Short:   "Sugere o que esperar, pelo que falta no seu backup",
		Long: "Compara o backup com a sua lista do MAL, e sugere o que ele só tem em WEB ou em DVD,\n" +
			"e o que acabou nos últimos 2 anos e não está nele. O que você largou fica de fora.\n" +
			"De que foi feito cada episódio é o que o nome do arquivo ou da pasta diz: o que não\n" +
			"diz nada não é sugerido. O backup é como foi lido da última vez: `anicli backup` lê\n" +
			"de novo.\n\n" +
			"  anicli releases suggest                  mostra as sugestões\n" +
			"  anicli releases suggest add 1 3-5        espera o BD dessas\n" +
			"  anicli releases suggest add all          de todas\n" +
			"  anicli releases suggest rm 2             não sugere mais",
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
		Use:   "add <n, n-n, mal:número ou all>",
		Short: "Espera o BD do que foi sugerido",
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
					fmt.Fprintf(out, "Esperando: %s\n", w.Name())
				}
			}
			if len(ids) > 0 {
				err = checkReleases(ctx, out, cmd.ErrOrStderr(), ids, *asJSON)
			}
			if failed != nil {
				failed = fmt.Errorf("%d de %d não foram para a lista: %w", len(some)-len(added), len(some), failed)
			}
			return errors.Join(failed, err)
		},
	}
	rm := &cobra.Command{
		Use:   "rm <n, n-n, mal:número ou all>",
		Short: "Não sugere mais, neste e nos outros dispositivos",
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
				fmt.Fprintf(cmd.OutOrStdout(), "%s: não será mais sugerido\n", s.Name)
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
		return nil, errors.New("o backup ainda não foi lido neste aparelho: `anicli backup` o lê")
	}
	progress := newLineProgress(os.Stderr, quiet)
	progress("Lendo a sua lista do MyAnimeList")
	list, err := statsList(ctx)
	progress("")
	if errors.Is(err, mal.ErrNoSession) {
		fmt.Fprintln(warn, "Aviso: sem o MyAnimeList conectado (`anicli mal login`), só dá para sugerir o que está no backup")
	} else if err != nil { // most of them would be missing
		return nil, fmt.Errorf("a sua lista do MyAnimeList não veio: %w", err)
	}
	return releases.Suggest(backup.Identify(ctx, cs, matchingEntries(ctx, false), false).Report(list, nil), known, time.Now()), nil
}

func printSuggestions(out io.Writer, found []releases.Suggestion) {
	if len(found) == 0 {
		fmt.Fprintln(out, "Nada a sugerir: tudo o que acabou nos últimos 2 anos está no backup, em BD, ou você já decidiu.")
		return
	}
	for i, s := range found {
		switch away := s.From == releases.Untold; {
		case i == 0 && !away:
			fmt.Fprintln(out, "No backup, sem BD:")
		case away && (i == 0 || found[i-1].From != releases.Untold):
			fmt.Fprintf(out, "%sFora do backup:\n", mark(i > 0, "\n"))
		}
		fmt.Fprintf(out, "%2d. %s\n    %s\n", i+1, s.Name, s.Why())
	}
	fmt.Fprintln(out, "\nPara esperar: anicli releases suggest add 1 (ou 1 3-5, ou all)\nPara não sugerir mais: anicli releases suggest rm 1")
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
				return nil, fmt.Errorf("%s não está entre as sugestões", arg)
			}
			picked[i] = true
			continue
		}
		m := reFromTo.FindStringSubmatch(arg)
		if m == nil {
			return nil, fmt.Errorf("%q não é um número das sugestões, nem all", arg)
		}
		from, _ := strconv.Atoi(m[1])
		to := from
		if m[2] != "" {
			to, _ = strconv.Atoi(m[2])
		}
		if from < 1 || to < from || to > len(found) {
			return nil, fmt.Errorf("%q não está entre as sugestões, que são %d (veja `anicli releases suggest`)", arg, len(found))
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
		return nil, errors.New("nada a sugerir")
	}
	return out, nil
}
