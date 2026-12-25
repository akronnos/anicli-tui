package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/nyaa"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

func newNyaaCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "nyaa",
		Short: "Busca, inspeciona, baixa e transmite torrents do Nyaa direto para .tar.enc",
		Long: "Integração completa com Nyaa (motor BitTorrent embutido):\n" +
			"  • `anicli nyaa search <termo>`      Busca releases no Nyaa com filtros/seeders\n" +
			"  • `anicli nyaa peek <id|url|magnet>` Lista os arquivos e tamanhos internos\n" +
			"  • `anicli nyaa download <alvos...>` Baixa para Downloads/<Anime>/\n" +
			"  • `anicli nyaa stream <alvos...>`   Transmite para Google Drive em .tar.enc",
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
		Use:     "search [termo...]",
		Aliases: []string{"s", "find"},
		Short:   "Pesquisa releases/torrents no Nyaa",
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
				fmt.Printf("Nenhum resultado no Nyaa para %q (cat=%s, filtro=%s).\n", res.Query, category, filter)
				return nil
			}
			fmt.Printf("Nyaa [%s · %s · pág %d] (%d resultado(s)):\n",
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
				fmt.Printf("\nUse --page %d para ver a próxima página, ou `nyaa peek <id>` / `nyaa:<id>`.\n", res.Page+1)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&baseURL, "url", "", "Espelho/URL base do Nyaa (padrão config: https://nyaa.si)")
	cmd.Flags().StringVarP(&category, "category", "c", "", "Categoria Nyaa (ex.: 1_0 Anime Todos, 1_2 Inglês, 1_3 Não-Inglês, 2_0 OST)")
	cmd.Flags().StringVarP(&filter, "filter", "f", "", "Filtro: 0=todos, 1=sem remakes, 2=confiáveis")
	cmd.Flags().StringVarP(&sortBy, "sort", "s", "seeders", "Ordenar por: seeders, id, size, downloads")
	cmd.Flags().StringVar(&order, "order", "desc", "Direção: desc ou asc")
	cmd.Flags().IntVarP(&page, "page", "p", 1, "Página de resultados")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Saída em JSON")
	return cmd
}

func newNyaaPeekCmd() *cobra.Command {
	var (
		baseURL string
		jsonOut bool
	)
	cmd := &cobra.Command{
		Use:   "peek <id|url|magnet|.torrent>",
		Short: "Lista arquivos e tamanhos dentro de um torrent/magnet do Nyaa",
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
			fmt.Printf("Tamanho:    %s (%d arquivo(s))\n", transfer.FormatBytes(meta.TotalSize), len(meta.Files))
			for i, f := range meta.Files {
				fmt.Printf("  %3d. [%9s]  %s\n", i+1, transfer.FormatBytes(f.Size), f.Path)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&baseURL, "url", "", "Espelho/URL base do Nyaa")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Saída em JSON")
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
		Short:   "Baixa torrents do " + spec.site + " organizando em Downloads/<Anime>/<Release>/",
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
			fmt.Printf("%s download concluído (%s em %s) em %s\n",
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
	cmd.Flags().StringVarP(&outDir, "out", "o", "", "Diretório de destino local")
	if spec.mirrorFlag {
		cmd.Flags().StringVar(&baseURL, "url", "", "Espelho/URL base do Nyaa")
	}
	cmd.Flags().StringArrayVarP(&selectPaths, "select", "i", nil, "Subpasta ou arquivo específico dentro do torrent (repetível)")
	cmd.Flags().Float64Var(&seedRatio, "seed-ratio", 0, "Seed ratio após concluir (0 = parar; -1 = contínuo)")
	cmd.Flags().BoolVar(&force, "force", false, "Sobrescrever arquivos já existentes")
	cmd.Flags().BoolVar(&whatFits, "what-fits", false, whatFitsUsage)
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
		Short:   "Transmite torrents do " + spec.site + " em .tar.enc direto para Google Drive via rclone",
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
				return errors.New("nenhum caminho remoto informado (use --remote ou configure `anicli config set default_remote gdrive:pasta`)")
			}
			if strings.TrimSpace(baseURL) == "" {
				baseURL = settings.NyaaBaseURL
			}
			pass, err := config.ResolvePassword(settings, config.PasswordOptions{
				AskInteractive: askPassword,
				FromStdin:      passwordStdin,
				PromptLabel:    "Senha do contêiner (.tar.enc)",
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

			res, err := archive.StreamMixed(ctx, client, targets, archive.MixedStreamOptions{
				StreamOptions: transfer.StreamOptions{
					RemoteDir:      remoteDir,
					RemoteChosen:   remoteChosen,
					ContainerName:  containerName,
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
				},
				IfExists:       policy,
				IncludeCovers:  includeCovers,
				IncludeOST:     includeOST,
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
	cmd.Flags().StringVarP(&containerName, "container", "n", "", "Nome do contêiner / pasta anime (opcional)")
	cmd.Flags().StringVarP(&remoteDir, "remote", "r", "", "Destino rclone (ex.: gdrive:Animes)")
	if spec.mirrorFlag {
		cmd.Flags().StringVar(&baseURL, "url", "", "Espelho/URL base do Nyaa")
	}
	cmd.Flags().StringArrayVarP(&selectPaths, "select", "i", nil, "Subpasta ou arquivo específico dentro do torrent (repetível)")
	cmd.Flags().BoolVar(&stageFirst, "stage-first", false, "Baixar peças completas em temp_dir antes do upload rclone")
	cmd.Flags().StringVar(&driveChunkSize, "drive-chunk-size", "", "Tamanho de chunk Google Drive do rclone")
	cmd.Flags().StringArrayVar(&rcloneFlags, "rclone-flag", nil, "Flag extra repassada ao rclone rcat (repetível)")
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, "Perguntar a senha interativamente")
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "Ler a senha da primeira linha do stdin")
	ifExists.register(cmd)
	cmd.Flags().BoolVar(&flat, "flat", false, "Enviar sem criar subpasta Anitsu (0-9 / Letra X)")
	extras.register(cmd)
	reencFlags.register(cmd)
	return cmd
}
