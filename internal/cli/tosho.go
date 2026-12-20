package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"anicli-tui/internal/config"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/tosho"
	"anicli-tui/internal/transfer"
)

var toshoSiteCLI = torrentSiteCLI{
	site:      "AnimeTosho",
	argsUse:   "<id|link|magnet>",
	normalize: normalizeToshoCLIArgs,
}

func newToshoCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "tosho",
		Aliases: []string{"animetosho", "at"},
		Short:   "Busca, inspeciona, baixa e transmite releases do AnimeTosho (animetosho.net) para .tar.enc",
		Long: "Integração com o AnimeTosho (espelho de Nyaa, TokyoTosho, AniDex, nekoBT e AniTracker),\n" +
			"usando o motor BitTorrent embutido. Releases viram alvos `tosho:<id>`:\n" +
			"  • `anicli tosho search <termo>`   Busca releases (aid:<n> filtra por anime AniDB)\n" +
			"  • `anicli tosho peek <id|link>`   Lista os arquivos e tamanhos internos\n" +
			"  • `anicli tosho download <id>...` Baixa para Downloads/<Anime>/\n" +
			"  • `anicli tosho stream <id>...`   Transmite para Google Drive em .tar.enc\n\n" +
			"Os alvos `tosho:<id>` também funcionam em `download`, `stream`, `play`, `size` e listas.",
	}
	cmd.AddCommand(
		newToshoSearchCmd(),
		newToshoPeekCmd(),
		newTorrentDownloadCmd(toshoSiteCLI),
		newTorrentStreamCmd(toshoSiteCLI),
	)
	return cmd
}

func newToshoSearchCmd() *cobra.Command {
	var (
		sortBy  string
		aid     int64
		page    int
		jsonOut bool
	)
	cmd := &cobra.Command{
		Use:     "search [termo...]",
		Aliases: []string{"s", "find"},
		Short:   "Pesquisa releases no AnimeTosho (sem termo: as mais recentes)",
		Args:    cobra.MinimumNArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !jsonOut {
				fmt.Fprintln(os.Stderr, "Consultando o AnimeTosho (a busca pode levar até ~30 s)…")
			}
			res, err := tosho.Search(cmd.Context(), tosho.SearchOptions{
				Query:   strings.Join(args, " "),
				AniDBID: aid,
				Sort:    sortBy,
				Page:    page,
			})
			if err != nil {
				return err
			}
			if jsonOut {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(res)
			}
			scope := fmt.Sprintf("%q", res.Query)
			if res.AniDBID > 0 {
				scope += fmt.Sprintf(" (anime AniDB %d)", res.AniDBID)
			}
			if len(res.Items) == 0 {
				fmt.Printf("Nenhum resultado no AnimeTosho para %s.\n", scope)
				return nil
			}
			fmt.Printf("AnimeTosho [%s · pág %d] (%d resultado(s)):\n", tosho.SortLabel(res.Sort), res.Page, len(res.Items))
			for _, it := range res.Items {
				badge := "  "
				if it.SeaDex {
					badge = "★ " // SeaDex: best release
				}
				fmt.Printf("  %s%-7d  %9s  S:%-4d L:%-3d %-10s  %s\n",
					badge, it.ID, transfer.FormatBytes(it.SizeBytes), it.Seeders, it.Leechers,
					nonEmpty(it.Origin, "-"), it.Title)
			}
			if res.HasNextPage {
				fmt.Printf("\nUse --page %d para a próxima página; `tosho peek <id>` lista os arquivos; alvo: `tosho:<id>`.\n", res.Page+1)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&sortBy, "sort", "s", "", "Ordenar: recentes (padrão), seeders (na página), size-d, size-a, date-a")
	cmd.Flags().Int64Var(&aid, "aid", 0, "Só releases deste anime (ID do AniDB)")
	cmd.Flags().IntVarP(&page, "page", "p", 1, "Página de resultados (75 por página)")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Saída em JSON")
	return cmd
}

func newToshoPeekCmd() *cobra.Command {
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "peek <id|link>",
		Short: "Lista arquivos e tamanhos dentro de uma release do AnimeTosho",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			settings, _ := config.Load()
			src := toshoCLISource(args[0])
			meta, err := nyaa.FetchTorrentMeta(cmd.Context(), src, nyaa.MetaOptions{BaseURL: settings.NyaaBaseURL})
			if err != nil {
				return err
			}
			if jsonOut {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(meta)
			}
			fmt.Printf("Torrent:    %s\n", meta.Title)
			if ts, ok := paths.ParseToshoSource(src); ok && ts.ID > 0 {
				fmt.Printf("AnimeTosho: %s  (alvo: %s)\n", tosho.ViewURL(ts.ID), ts.Canonical())
			}
			fmt.Printf("Anime dir:  %s/\n", nyaa.ExtractCleanAnimeTitle(meta.Title))
			fmt.Printf("InfoHash:   %s\n", meta.InfoHash)
			fmt.Printf("Tamanho:    %s (%d arquivo(s))\n", transfer.FormatBytes(meta.TotalSize), len(meta.Files))
			for i, f := range meta.Files {
				fmt.Printf("  %3d. [%9s]  %s\n", i+1, transfer.FormatBytes(f.Size), f.Path)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Saída em JSON")
	return cmd
}

var reBareToshoID = regexp.MustCompile(`^\d{1,12}$`)

// toshoCLISource turns one `anicli tosho` argument into a torrent source: a
// bare number is an AnimeTosho ID here (a Nyaa ID elsewhere); links,
// "tosho:" specs, magnets and .torrent files pass through.
func toshoCLISource(arg string) string {
	a := strings.TrimSpace(arg)
	if pt := paths.ParseTarget(a); pt.Kind == paths.TargetNyaa && pt.NyaaSource != "" {
		a = pt.NyaaSource
	}
	if reBareToshoID.MatchString(a) {
		if id, err := strconv.ParseInt(a, 10, 64); err == nil && id > 0 {
			return paths.ToshoSource{ID: id}.Canonical()
		}
	}
	return a
}

func normalizeToshoCLIArgs(rawArgs, selectPaths []string) []string {
	var out []string
	for _, a := range rawArgs {
		if len(selectPaths) == 0 {
			if pt := paths.ParseTarget(a); pt.Kind == paths.TargetNyaa && pt.InnerPath != "" {
				out = append(out, pt.Raw) // already "tosho:<id>|<file>"
				continue
			}
			out = append(out, paths.FormatNyaaTarget(toshoCLISource(a), ""))
			continue
		}
		src := toshoCLISource(a)
		for _, sel := range selectPaths {
			out = append(out, paths.FormatNyaaTarget(src, sel))
		}
	}
	return out
}
