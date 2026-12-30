package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

func newNyaaCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "nyaa",
		Short: i18n.T("Search, inspect, download and stream Nyaa torrents directly to .tar.enc"),
		Long: i18n.T("Nyaa inside aniCLI (with its own BitTorrent engine):\n" +
			"  • `anicli nyaa search <term>`       Searches releases on Nyaa with filters/seeders\n" +
			"  • `anicli nyaa peek <id|url|magnet>` Lists the files inside and their sizes\n" +
			"  • `anicli nyaa download <targets...>` Downloads to Downloads/<Anime>/\n" +
			"  • `anicli nyaa stream <targets...>` Streams to Google Drive as .tar.enc"),
	}
	cmd.AddCommand(
		newNyaaSearchCmd(),
		newNyaaPeekCmd(),
		newNyaaDownloadCmd(),
		newNyaaStreamCmd(),
	)
	return cmd
}

func newNyaaSearchCmd() *cobra.Command {
	var (
		baseURL  string
		category string
		filter   string
		sortBy   string
		order    string
		page     int
		jsonOut  bool
	)
	cmd := &cobra.Command{
		Use:     i18n.T("search [term...]"),
		Aliases: []string{"s", "find"},
		Short:   i18n.T("Search releases/torrents on Nyaa"),
		Args:    cobra.MinimumNArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			settings, _ := config.Load()
			if strings.TrimSpace(baseURL) == "" {
				baseURL = settings.NyaaBaseURL
			}
			if strings.TrimSpace(category) == "" {
				category = settings.NyaaCategory
			}
			if strings.TrimSpace(filter) == "" {
				filter = settings.NyaaFilter
			}
			res, err := nyaa.Search(cmd.Context(), nyaa.SearchOptions{
				Query:    strings.Join(args, " "),
				BaseURL:  baseURL,
				Category: category,
				Filter:   filter,
				Sort:     sortBy,
				Order:    order,
				Page:     page,
			})
			if err != nil {
				return err
			}
			if jsonOut {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(res)
			}
			if len(res.Items) == 0 {
				i18n.Printf("No result on Nyaa for %q (cat=%s, filter=%s).\n", res.Query, category, filter)
				return nil
			}
			i18n.Printf("Nyaa [%s · %s · page %d] (%d result(s)):\n",
				nyaa.CategoryLabel(category), nyaa.FilterLabel(filter), res.Page, len(res.Items))
			for _, it := range res.Items {
				badge := "  "
				if it.Trusted {
					badge = "★ "
				} else if it.Remake {
					badge = "! "
				}
				fmt.Printf("  %s%-9s  %9s  S:%-4d L:%-3d  %s\n",
					badge, nonEmpty(it.ID, "-"), it.SizeText, it.Seeders, it.Leechers, it.Title)
			}
			if res.HasNextPage {
				i18n.Printf("\nUse --page %d to see the next page, or `nyaa peek <id>` / `nyaa:<id>`.\n", res.Page+1)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&baseURL, "url", "", i18n.T("Mirror/base URL of Nyaa (default setting: https://nyaa.si)"))
	cmd.Flags().StringVarP(&category, "category", "c", "", i18n.T("Nyaa category (e.g. 1_0 all anime, 1_2 English, 1_3 non-English, 2_0 OST)"))
	cmd.Flags().StringVarP(&filter, "filter", "f", "", i18n.T("Filter: 0=all, 1=no remakes, 2=trusted"))
	cmd.Flags().StringVarP(&sortBy, "sort", "s", "seeders", i18n.T("Sort by: seeders, id, size, downloads"))
	cmd.Flags().StringVar(&order, "order", "desc", i18n.T("Direction: desc or asc"))
	cmd.Flags().IntVarP(&page, "page", "p", 1, i18n.T("Page of results"))
	cmd.Flags().BoolVar(&jsonOut, "json", false, i18n.T("JSON output"))
	return cmd
}

func newNyaaPeekCmd() *cobra.Command {
	var (
		baseURL string
		jsonOut bool
	)
	cmd := &cobra.Command{
		Use:   "peek <id|url|magnet|.torrent>",
		Short: i18n.T("List the files inside a Nyaa torrent/magnet and their sizes"),
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			settings, _ := config.Load()
			if strings.TrimSpace(baseURL) == "" {
				baseURL = settings.NyaaBaseURL
			}
			meta, err := nyaa.FetchTorrentMeta(cmd.Context(), args[0], nyaa.MetaOptions{BaseURL: baseURL})
			if err != nil {
				return err
			}
			if jsonOut {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(meta)
			}
			animeGuess := nyaa.ExtractCleanAnimeTitle(meta.Title)
			fmt.Printf("Torrent:    %s\n", meta.Title)
			fmt.Printf("Anime dir:  %s/\n", animeGuess)
			fmt.Printf("InfoHash:   %s\n", meta.InfoHash)
			i18n.Printf("Size:       %s (%d file(s))\n", transfer.FormatBytes(meta.TotalSize), len(meta.Files))
			for i, f := range meta.Files {
				fmt.Printf("  %3d. [%9s]  %s\n", i+1, transfer.FormatBytes(f.Size), f.Path)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&baseURL, "url", "", i18n.T("Mirror/base URL of Nyaa"))
	cmd.Flags().BoolVar(&jsonOut, "json", false, i18n.T("JSON output"))
	return cmd
}

func normalizeNyaaCLIArgs(rawArgs, selectPaths []string) []string {
	if len(selectPaths) == 0 {
		out := make([]string, 0, len(rawArgs))
		for _, a := range rawArgs {
			pt := paths.ParseTarget(a)
			if pt.Kind == paths.TargetNyaa {
				out = append(out, pt.Raw)
			} else {
				out = append(out, paths.FormatNyaaTarget(a, ""))
			}
		}
		return out
	}
	var out []string
	for _, a := range rawArgs {
		src := strings.TrimSpace(a)
		if pt := paths.ParseTarget(src); pt.Kind == paths.TargetNyaa && pt.NyaaSource != "" {
			src = pt.NyaaSource
		}
		for _, sel := range selectPaths {
			out = append(out, paths.FormatNyaaTarget(src, sel))
		}
	}
	return out
}

// torrentSiteCLI describes a torrent site's download/stream subcommands.
// Nyaa and AnimeTosho releases are both torrents, so they share flags and
// the BitTorrent pipeline; only the argument spelling differs.
type torrentSiteCLI struct {
	site       string // "Nyaa", "AnimeTosho"
	argsUse    string // e.g. "<id|url|magnet|.torrent>"
	mirrorFlag bool   // offer --url (Nyaa mirror)
	normalize  func(args, selectPaths []string) []string
}

var nyaaSiteCLI = torrentSiteCLI{
	site:       "Nyaa",
	argsUse:    "<id|url|magnet|.torrent>",
	mirrorFlag: true,
	normalize:  normalizeNyaaCLIArgs,
}

func newNyaaDownloadCmd() *cobra.Command { return newTorrentDownloadCmd(nyaaSiteCLI) }

func newNyaaStreamCmd() *cobra.Command { return newTorrentStreamCmd(nyaaSiteCLI) }

func newTorrentDownloadCmd(spec torrentSiteCLI) *cobra.Command {
	var (
		outDir      string
		baseURL     string
		selectPaths []string
		seedRatio   float64
		force       bool
		whatFits    bool
		extras      cliExtrasFlags
		reencFlags  cliReencodeFlags
	)
	cmd := &cobra.Command{
		Use:     "download " + spec.argsUse + "...",
		Aliases: []string{"dl"},
		Short:   i18n.F("Download %s torrents, laid out as Downloads/<Anime>/<Release>/", spec.site),
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			settings, err := config.Load()
			if err != nil {
				return err
			}
			if outDir == "" {
				outDir = settings.DownloadDir
			}
			if strings.TrimSpace(baseURL) == "" {
				baseURL = settings.NyaaBaseURL
			}
			if !cmd.Flags().Changed("seed-ratio") {
				seedRatio = settings.TorrentSeedRatio
			}
			includeCovers, includeOST := extras.resolve(cmd, settings)
			reenc := reencFlags.resolve(cmd, settings)

			var client *anitsu.Client
			if includeOST {
				if c, _, cerr := requireClient(ctx); cerr == nil {
					client = c
				}
			}
			var catEntries []catalog.Entry
			if includeCovers || includeOST {
				catEntries, _ = loadCatalog(ctx, false)
			}

			targets := spec.normalize(args, selectPaths)
			renderer := NewProgressRenderer(os.Stderr)
			tracker := transfer.NewTracker(spec.site+" Download", renderer.Update)
			err = archive.DownloadMixed(ctx, client, targets, archive.MixedDownloadOptions{
				DestDir:          outDir,
				IncludeCovers:    includeCovers,
				IncludeOST:       includeOST,
				OSTFormat:        extras.format.or(settings),
				Force:            force,
				Threads:          settings.Threads,
				Concurrency:      settings.Concurrency,
				RcloneBin:        settings.RcloneBin,
				RcloneFlags:      settings.RcloneFlags,
				Reencode:         reenc,
				Catalog:          catEntries,
				NyaaBaseURL:      baseURL,
				TorrentSeedRatio: seedRatio,
				Tracker:          tracker,
				WhatFits:         whatFits,
			})
			snap := tracker.Snapshot()
			renderer.Finish(snap)
			if err != nil {
				return hintWhatFits(err, whatFits)
			}
			i18n.Printf("%s download done (%s in %s) in %s\n",
				spec.site,
				transfer.FormatBytes(snap.DoneBytes),
				transfer.FormatElapsed(snap.Elapsed),
				outDir,
			)
			if !whatFits {
				gotReleases(os.Stdout, targets)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&outDir, "out", "o", "", i18n.T("Local destination directory"))
	if spec.mirrorFlag {
		cmd.Flags().StringVar(&baseURL, "url", "", i18n.T("Mirror/base URL of Nyaa"))
	}
	cmd.Flags().StringArrayVarP(&selectPaths, "select", "i", nil, i18n.T("Subfolder or file inside the torrent (repeatable)"))
	cmd.Flags().Float64Var(&seedRatio, "seed-ratio", 0, i18n.T("Seed ratio after it is done (0 = stop; -1 = go on)"))
	cmd.Flags().BoolVar(&force, "force", false, i18n.T("Overwrite files that exist already"))
	cmd.Flags().BoolVar(&whatFits, "what-fits", false, i18n.T(whatFitsUsage))
	extras.register(cmd)
	reencFlags.register(cmd)
	return cmd
}

func newTorrentStreamCmd(spec torrentSiteCLI) *cobra.Command {
	var (
		containerName  string
		remoteDir      string
		baseURL        string
		selectPaths    []string
		stageFirst     bool
		driveChunkSize string
		rcloneFlags    []string
		askPassword    bool
		passwordStdin  bool
		ifExists       ifExistsFlags
		flat           bool
		extras         cliExtrasFlags
		reencFlags     cliReencodeFlags
	)
	cmd := &cobra.Command{
		Use:     "stream " + spec.argsUse + "...",
		Aliases: []string{"str"},
		Short:   i18n.F("Stream %s torrents as .tar.enc directly to Google Drive with rclone", spec.site),
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			policy, err := ifExists.resolve(cmd)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			settings, err := config.Load()
			if err != nil {
				return err
			}
			remoteChosen := strings.TrimSpace(remoteDir) != ""
			if !remoteChosen {
				remoteDir = settings.DefaultRemote
			}
			if strings.TrimSpace(remoteDir) == "" {
				return i18n.Error("no remote path was given (use --remote, or set `anicli config set default_remote gdrive:folder`)")
			}
			if strings.TrimSpace(baseURL) == "" {
				baseURL = settings.NyaaBaseURL
			}
			pass, err := config.ResolvePassword(settings, config.PasswordOptions{
				AskInteractive: askPassword,
				FromStdin:      passwordStdin,
				PromptLabel:    i18n.T("Password of the container (.tar.enc)"),
			})
			if err != nil {
				return err
			}
			if strings.TrimSpace(driveChunkSize) == "" {
				driveChunkSize = settings.DriveChunkSize
			}
			extraFlags := append([]string(nil), settings.RcloneFlags...)
			extraFlags = append(extraFlags, rcloneFlags...)

			includeCovers, includeOST := extras.resolve(cmd, settings)
			reenc := reencFlags.resolve(cmd, settings)

			var client *anitsu.Client
			if includeOST {
				if c, _, cerr := requireClient(ctx); cerr == nil {
					client = c
				}
			}
			var catEntries []catalog.Entry
			if includeCovers || includeOST {
				catEntries, _ = loadCatalog(ctx, false)
			}

			targets := spec.normalize(args, selectPaths)
			renderer := NewProgressRenderer(os.Stderr)
			tracker := transfer.NewTracker(nonEmpty(containerName, spec.site+" Stream"), renderer.Update)
			auto := ""
			if containerName == "" {
				named := settings
				named.NyaaBaseURL = baseURL
				auto = automatic(ctx, targets, named)
			}

			res, err := archive.StreamMixed(ctx, client, targets, archive.MixedStreamOptions{
				StreamOptions: transfer.StreamOptions{
					RemoteDir:      remoteDir,
					RemoteChosen:   remoteChosen,
					ContainerName:  containerName,
					Automatic:      auto,
					Flat:           flat,
					Password:       pass,
					Threads:        settings.Threads,
					ChunkSizeMB:    settings.ChunkSizeMB,
					RAMBufferMB:    settings.RAMBufferMB,
					DriveChunkSize: driveChunkSize,
					RcloneBin:      settings.RcloneBin,
					RcloneFlags:    extraFlags,
					Reencode:       reenc,
					Tracker:        tracker,
					OnNew:          tellHomes(ctx, homes(ctx), targets, true, renderer.Say),
				},
				IfExists:       policy,
				IncludeCovers:  includeCovers,
				IncludeOST:     includeOST,
				OSTFormat:      extras.format.or(settings),
				Catalog:        catEntries,
				NyaaBaseURL:    baseURL,
				NyaaStageFirst: stageFirst,
			})
			renderer.Finish(tracker.Snapshot())
			if err != nil {
				return err
			}
			printUpload(res)
			gotReleases(os.Stdout, targets)
			return nil
		},
	}
	cmd.Flags().StringVarP(&containerName, "container", "n", "", i18n.T("Container name / anime folder (optional)"))
	cmd.Flags().StringVarP(&remoteDir, "remote", "r", "", i18n.T("rclone destination (e.g. gdrive:Animes)"))
	if spec.mirrorFlag {
		cmd.Flags().StringVar(&baseURL, "url", "", i18n.T("Mirror/base URL of Nyaa"))
	}
	cmd.Flags().StringArrayVarP(&selectPaths, "select", "i", nil, i18n.T("Subfolder or file inside the torrent (repeatable)"))
	cmd.Flags().BoolVar(&stageFirst, "stage-first", false, i18n.T("Download whole pieces to temp_dir before the rclone upload"))
	cmd.Flags().StringVar(&driveChunkSize, "drive-chunk-size", "", i18n.T("Size of rclone's Google Drive chunk"))
	cmd.Flags().StringArrayVar(&rcloneFlags, "rclone-flag", nil, i18n.T("Extra flag given to rclone rcat (repeatable)"))
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, i18n.T("Ask for the password"))
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, i18n.T("Read the password from the first line of stdin"))
	ifExists.register(cmd)
	cmd.Flags().BoolVar(&flat, "flat", false, i18n.T("Send without making Anitsu's subfolder (0-9 / Letra X)"))
	extras.register(cmd)
	reencFlags.register(cmd)
	return cmd
}
