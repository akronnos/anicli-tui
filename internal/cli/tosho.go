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
	"anicli-tui/internal/i18n"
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
		Short:   i18n.T("Search, inspect, download and stream AnimeTosho releases (animetosho.net) to .tar.enc"),
		Long: i18n.T("AnimeTosho (a mirror of Nyaa, TokyoTosho, AniDex, nekoBT and AniTracker) inside aniCLI,\n" +
			"with its own BitTorrent engine. Releases become targets `tosho:<id>`:\n" +
			"  • `anicli tosho search <term>`    Searches releases (aid:<n> filters by AniDB anime)\n" +
			"  • `anicli tosho peek <id|link>`   Lists the files inside and their sizes\n" +
			"  • `anicli tosho download <id>...` Downloads to Downloads/<Anime>/\n" +
			"  • `anicli tosho stream <id>...`   Streams to Google Drive as .tar.enc\n" +
			"\n" +
			"Targets `tosho:<id>` also work in `download`, `stream`, `play`, `size` and lists."),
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
		Use:     i18n.T("search [term...]"),
		Aliases: []string{"s", "find"},
		Short:   i18n.T("Search releases on AnimeTosho (without a term: the latest)"),
		Args:    cobra.MinimumNArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !jsonOut {
				fmt.Fprintln(os.Stderr, i18n.T("Asking AnimeTosho (a search may take up to ~30 s)…"))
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
				scope += i18n.F(" (AniDB anime %d)", res.AniDBID)
			}
			if len(res.Items) == 0 {
				i18n.Printf("No result on AnimeTosho for %s.\n", scope)
				return nil
			}
			i18n.Printf("AnimeTosho [%s · page %d] (%d result(s)):\n", tosho.SortLabel(res.Sort), res.Page, len(res.Items))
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
				i18n.Printf("\nUse --page %d for the next page; `tosho peek <id>` lists the files; target: `tosho:<id>`.\n", res.Page+1)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&sortBy, "sort", "s", "", i18n.T("Sort: date-d (default), seeders (within the page), size-d, size-a, date-a"))
	cmd.Flags().Int64Var(&aid, "aid", 0, i18n.T("Only releases of this anime (AniDB ID)"))
	cmd.Flags().IntVarP(&page, "page", "p", 1, i18n.T("Page of results (75 per page)"))
	cmd.Flags().BoolVar(&jsonOut, "json", false, i18n.T("JSON output"))
	return cmd
}

func newToshoPeekCmd() *cobra.Command {
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "peek <id|link>",
		Short: i18n.T("List the files inside an AnimeTosho release and their sizes"),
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
				i18n.Printf("AnimeTosho: %s  (target: %s)\n", tosho.ViewURL(ts.ID), ts.Canonical())
			}
			fmt.Printf("Anime dir:  %s/\n", nyaa.ExtractCleanAnimeTitle(meta.Title))
			fmt.Printf("InfoHash:   %s\n", meta.InfoHash)
			i18n.Printf("Size:       %s (%d file(s))\n", transfer.FormatBytes(meta.TotalSize), len(meta.Files))
			for i, f := range meta.Files {
				fmt.Printf("  %3d. [%9s]  %s\n", i+1, transfer.FormatBytes(f.Size), f.Path)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, i18n.T("JSON output"))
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
