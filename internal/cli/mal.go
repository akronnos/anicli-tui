package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/auth"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/lists"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/transfer"
)

func requireMALClient() (*mal.Client, config.Settings, error) {
	settings, err := config.Load()
	if err != nil {
		return nil, settings, err
	}
	tok, err := mal.LoadToken()
	if err != nil {
		return nil, settings, err
	}
	client := mal.NewClient(settings.EffectiveMALClientID(), settings.EffectiveMALClientSecret(), tok, true)
	return client, settings, nil
}

func newMALCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mal",
		Short: "Integração com conta MyAnimeList (OAuth2, lista, sync com Anitsu, download/stream e edição)",
	}
	cmd.AddCommand(
		newMALLoginCmd(),
		newMALLogoutCmd(),
		newMALStatusCmd(),
		newMALListCmd(),
		newMALExportCmd(),
		newMALDownloadCmd(),
		newMALStreamCmd(),
		newMALUpdateCmd(),
		newMALDeleteCmd(),
	)
	return cmd
}

func newMALLoginCmd() *cobra.Command {
	var (
		clientID     string
		clientSecret string
		redirectURI  string
		noBrowser    bool
	)
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Conecta sua conta MyAnimeList via OAuth2 PKCE (com fallback manual para Termux/SSH)",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			settings, err := config.Load()
			if err != nil {
				return err
			}

			if strings.TrimSpace(clientID) == "" {
				clientID = settings.EffectiveMALClientID()
			}
			if strings.TrimSpace(clientSecret) == "" {
				clientSecret = settings.EffectiveMALClientSecret()
			}
			if strings.TrimSpace(redirectURI) == "" {
				redirectURI = settings.MALRedirectURI
			}
			if strings.TrimSpace(redirectURI) == "" {
				redirectURI = config.DefaultMALRedirect
			}

			if strings.TrimSpace(clientID) == "" {
				fmt.Println("Para conectar sua conta MyAnimeList, crie um Client ID gratuito:")
				fmt.Println("  1. Acesse: https://myanimelist.net/apiconfig")
				fmt.Println("  2. Clique em 'Create ID' (App Type: other)")
				fmt.Printf("  3. App Redirect URL: %s\n\n", redirectURI)
				fmt.Print("Cole seu MAL Client ID (ou defina ANICLI_MAL_CLIENT_ID): ")
				sc := bufio.NewScanner(os.Stdin)
				if sc.Scan() {
					clientID = strings.TrimSpace(sc.Text())
				}
				if clientID == "" {
					return mal.ErrNoClient
				}
			}

			settings.MALClientID = strings.TrimSpace(clientID)
			if strings.TrimSpace(clientSecret) != "" {
				settings.MALClientSecret = strings.TrimSpace(clientSecret)
			}
			settings.MALRedirectURI = strings.TrimSpace(redirectURI)
			if err := config.Save(settings); err != nil {
				return err
			}

			verifier, state, err := mal.GeneratePKCE()
			if err != nil {
				return err
			}
			authURL := mal.AuthorizeURL(mal.DefaultOAuthBase, clientID, redirectURI, verifier, state)

			cb, cbErr := mal.StartCallbackServer(redirectURI, state)
			if cb != nil {
				defer cb.Close()
			}

			fmt.Println("\nAbra a URL abaixo para autorizar sua conta MyAnimeList:")
			fmt.Println()
			fmt.Println("  " + authURL)
			fmt.Println()

			if !noBrowser {
				if err := auth.OpenBrowser(authURL); err != nil {
					fmt.Fprintf(os.Stderr, "Aviso: %v\n", err)
				}
			}

			if cbErr != nil {
				fmt.Fprintf(os.Stderr, "Aviso: %v\n", cbErr)
				fmt.Println("Após autorizar no navegador, cole aqui a URL de retorno ou o código:")
			} else {
				fmt.Printf("Aguardando retorno automático em %s ...\n", redirectURI)
				fmt.Println("(Em SSH/Termux/headless, cole a URL final ou o `code` e pressione Enter)")
			}

			manualCh := make(chan string, 1)
			go func() {
				sc := bufio.NewScanner(os.Stdin)
				for sc.Scan() {
					line := strings.TrimSpace(sc.Text())
					if line != "" {
						manualCh <- line
						return
					}
				}
			}()

			timeout := time.NewTimer(mal.LoginTimeout)
			defer timeout.Stop()

			var code string
			var cbCodeCh <-chan string
			var cbErrCh <-chan error
			if cb != nil {
				cbCodeCh = cb.CodeChan()
				cbErrCh = cb.ErrChan()
			}

			for code == "" {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-timeout.C:
					return mal.ErrTimeout
				case err := <-cbErrCh:
					return err
				case c := <-cbCodeCh:
					code = c
				case raw := <-manualCh:
					extracted, gotState, err := mal.ExtractCodeFromInput(raw)
					if err != nil {
						fmt.Fprintf(os.Stderr, "Entrada inválida: %v. Tente novamente:\n", err)
						go func() {
							sc := bufio.NewScanner(os.Stdin)
							if sc.Scan() {
								if l := strings.TrimSpace(sc.Text()); l != "" {
									manualCh <- l
								}
							}
						}()
						continue
					}
					if gotState != "" && gotState != state {
						fmt.Fprintln(os.Stderr, "Aviso: parâmetro state diferente do esperado; continuando com o código informado.")
					}
					code = extracted
				}
			}

			fmt.Println("Trocando código por token MAL...")
			tok, err := mal.ExchangeCode(ctx, mal.DefaultOAuthBase, clientID, clientSecret, redirectURI, code, verifier)
			if err != nil {
				return err
			}
			mc := mal.NewClient(clientID, clientSecret, tok, true)
			if prof, perr := mc.GetMe(ctx); perr == nil {
				tok.Username = prof.Name
				tok.UserID = prof.ID
			}
			if err := mal.SaveToken(tok); err != nil {
				return err
			}
			fmt.Printf("MyAnimeList conectado com sucesso! Usuário: @%s\n", nonEmpty(tok.Username, "MAL"))
			return nil
		},
	}
	cmd.Flags().StringVar(&clientID, "client-id", "", "MAL API v2 Client ID (salvo na configuração 0600)")
	cmd.Flags().StringVar(&clientSecret, "client-secret", "", "MAL Client Secret (opcional; apenas para App Type Web)")
	cmd.Flags().StringVar(&redirectURI, "redirect-uri", "", "URL de redirecionamento cadastrada no MAL (padrão: http://localhost:3001/mal/callback)")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "Não tentar abrir o navegador automaticamente")
	return cmd
}

func newMALLogoutCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Desconecta a conta MyAnimeList salva localmente",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := mal.ClearToken(); err != nil {
				return err
			}
			fmt.Println("Sessão MyAnimeList removida.")
			return nil
		},
	}
}

func newMALStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Mostra o perfil conectado do MyAnimeList e estatísticas da sua lista",
		RunE: func(cmd *cobra.Command, args []string) error {
			mc, settings, err := requireMALClient()
			if err != nil {
				fmt.Printf("MyAnimeList: desconectado (%v)\n", err)
				if cid := settings.EffectiveMALClientID(); cid != "" {
					fmt.Println("Client ID:   configurado")
				} else {
					fmt.Println("Client ID:   não configurado (crie grátis em https://myanimelist.net/apiconfig)")
				}
				return nil
			}
			prof, err := mc.GetMe(cmd.Context())
			if err != nil {
				return err
			}
			tok := mc.CurrentToken()
			expStr := "desconhecida"
			if tok.ExpiresAt > 0 {
				expStr = time.Unix(tok.ExpiresAt, 0).Local().Format("02/01/2006 15:04")
			}
			st := prof.Statistics
			fmt.Printf("MyAnimeList:  @%s (ID %d)\n", prof.Name, prof.ID)
			fmt.Printf("Token expira: %s (renovação automática)\n", expStr)
			fmt.Printf("Total animes: %d (Nota média: %.2f • %d episódios)\n", st.NumItems, st.MeanScore, st.NumEpisodes)
			fmt.Printf("  Assistindo: %d  |  Planejo Ver: %d  |  Completos: %d  |  Pausa: %d  |  Drop: %d\n",
				st.NumItemsWatching, st.NumItemsPlanToWatch, st.NumItemsCompleted, st.NumItemsOnHold, st.NumItemsDropped)
			return nil
		},
	}
}

func anitsuCloudListFunc(client *anitsu.Client) catalog.CloudListFunc {
	if client == nil {
		return nil
	}
	return func(ctx context.Context, remotePath string) ([]catalog.CloudDirItem, error) {
		listing, err := client.List(ctx, remotePath)
		if err != nil {
			return nil, err
		}
		out := make([]catalog.CloudDirItem, len(listing.Files))
		for i, f := range listing.Files {
			out[i] = catalog.CloudDirItem{Name: f.Name, IsDirectory: f.IsDirectory}
		}
		return out, nil
	}
}

func uniqueMatchedFolders(matched []mal.MatchedAnime) []string {
	seen := make(map[string]struct{}, len(matched))
	out := make([]string, 0, len(matched))
	for _, m := range matched {
		f := strings.Trim(strings.TrimSpace(m.AnitsuFolder()), "/")
		if f == "" {
			continue
		}
		key := strings.ToLower(f)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, f)
	}
	return out
}

// matchingEntries is what titles are recognised by: the catalog, and the
// folders on Anitsu that aren't in it yet.
func matchingEntries(ctx context.Context, forceRefresh bool) []catalog.Entry {
	entries, _ := catalog.LoadOrFetch(ctx, forceRefresh, nil)
	var listFn catalog.CloudListFunc
	if client, _, err := requireClient(ctx); err == nil && client != nil {
		listFn = anitsuCloudListFunc(client)
	}
	cloud, _ := catalog.FetchCloudFolders(ctx, forceRefresh, listFn)
	return catalog.MergeEntries(entries, cloud)
}

func loadMatchedMAL(ctx context.Context, statusRaw, sortBy string, availableOnly, forceRefresh, resolveRelations bool) ([]mal.MatchedAnime, error) {
	status, err := mal.ParseStatus(statusRaw)
	if err != nil {
		return nil, err
	}
	mc, _, err := requireMALClient()
	if err != nil {
		return nil, err
	}
	items, err := mc.GetUserAnimeList(ctx, status, sortBy)
	if err != nil {
		return nil, err
	}
	allEntries := matchingEntries(ctx, forceRefresh)

	rels := mal.LoadRelationsCache()
	matched := mal.MatchAgainstCatalogWithRelations(items, allEntries, rels)
	if resolveRelations {
		if updatedRels, changed := mal.ResolveMissingRelations(ctx, mc, matched, 30); changed {
			matched = mal.MatchAgainstCatalogWithRelations(items, allEntries, updatedRels)
		}
	}
	if !availableOnly {
		return matched, nil
	}
	filtered := make([]mal.MatchedAnime, 0, len(matched))
	for _, m := range matched {
		if m.AvailableInAnitsu() {
			filtered = append(filtered, m)
		}
	}
	return filtered, nil
}

func newMALListCmd() *cobra.Command {
	var (
		status        string
		sortBy        string
		availableOnly bool
		unmatchedOnly bool
		noRelations   bool
		forceRefresh  bool
		limit         int
		asJSON        bool
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "Lista animes da sua conta MAL cruzados com o acervo Anitsu",
		RunE: func(cmd *cobra.Command, args []string) error {
			matched, err := loadMatchedMAL(cmd.Context(), status, sortBy, availableOnly, forceRefresh, !noRelations)
			if err != nil {
				return err
			}
			counts := make(map[string]int, len(mal.EditableStatuses))
			availCount := 0
			for _, m := range matched {
				counts[m.Item.ListStatus.Status]++
				if m.AvailableInAnitsu() {
					availCount++
				}
			}
			viewList := matched
			if unmatchedOnly && !availableOnly {
				viewList = make([]mal.MatchedAnime, 0, len(matched)-availCount)
				for _, m := range matched {
					if !m.AvailableInAnitsu() {
						viewList = append(viewList, m)
					}
				}
			}
			if asJSON {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(viewList)
			}
			fmt.Printf("MAL [%s]: %d anime(s) (%d disponíveis no Anitsu)\n",
				mal.StatusLabelPT(status), len(matched), availCount)
			if status == "all" || status == "" {
				fmt.Printf("  Assistindo: %d | Planejo Ver: %d | Completos: %d | Pausa: %d | Drop: %d\n",
					counts[mal.StatusWatching], counts[mal.StatusPlanToWatch], counts[mal.StatusCompleted],
					counts[mal.StatusOnHold], counts[mal.StatusDropped])
			}
			for i, m := range viewList {
				if limit > 0 && i >= limit {
					fmt.Printf("... (mostrando %d de %d; use --limit 0 para todos)\n", limit, len(viewList))
					break
				}
				it := m.Item
				avail := "—"
				if m.AvailableInAnitsu() {
					avail = "✓"
				}
				epStr := fmt.Sprintf("%d/?", it.ListStatus.NumEpisodesWatched)
				if it.Node.NumEpisodes > 0 {
					epStr = fmt.Sprintf("%d/%d", it.ListStatus.NumEpisodesWatched, it.Node.NumEpisodes)
				}
				scStr := ""
				if it.ListStatus.Score > 0 {
					scStr = fmt.Sprintf(" ★%d", it.ListStatus.Score)
				}
				fmt.Printf("%3d. [%s] %s (%s • %s%s) [MAL:%d]\n",
					i+1, avail, it.Node.Title, mal.StatusShortTag(it.ListStatus.Status), epStr, scStr, it.Node.ID)
				if m.AvailableInAnitsu() {
					extra := ""
					if m.IsFranchiseMatch() {
						extra = " (pasta da franquia)"
					}
					fmt.Printf("     %s%s\n", m.AnitsuFolder(), extra)
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&status, "status", "s", "all", "Filtrar status (all, watching, plan_to_watch, completed, on_hold, dropped)")
	cmd.Flags().StringVar(&sortBy, "sort", "list_updated_at", "Ordenação MAL (list_updated_at, list_score, anime_title, anime_start_date)")
	cmd.Flags().BoolVarP(&availableOnly, "available-only", "a", false, "Mostrar apenas animes encontrados no acervo Anitsu")
	cmd.Flags().BoolVar(&unmatchedOnly, "unmatched", false, "Mostrar apenas animes ainda não encontrados no Anitsu")
	cmd.Flags().BoolVar(&noRelations, "no-relations", false, "Não consultar relações do MAL para ligar sequências/especiais")
	cmd.Flags().BoolVar(&forceRefresh, "refresh", false, "Atualizar catálogo e índice de pastas da nuvem Anitsu")
	cmd.Flags().IntVar(&limit, "limit", 50, "Máximo de itens exibidos (0 = todos)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Exibir em JSON")
	return cmd
}

func newMALExportCmd() *cobra.Command {
	var status string
	cmd := &cobra.Command{
		Use:   "export <nome-ou-arquivo-lista>",
		Short: "Exporta animes da sua lista MAL disponíveis no Anitsu para uma lista de downloads aniCLI",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			matched, err := loadMatchedMAL(cmd.Context(), status, "anime_title", true, false, true)
			if err != nil {
				return err
			}
			folders := uniqueMatchedFolders(matched)
			if len(folders) == 0 {
				return fmt.Errorf("nenhum anime em MAL [%s] foi encontrado no acervo Anitsu", mal.StatusLabelPT(status))
			}
			savedPath, err := lists.Save(args[0], folders)
			if err != nil {
				return err
			}
			fmt.Printf("Exportados %d pasta(s) de MAL [%s] para %s.\n", len(folders), mal.StatusLabelPT(status), savedPath)
			return nil
		},
	}
	cmd.Flags().StringVarP(&status, "status", "s", "plan_to_watch", "Status MAL para exportar (plan_to_watch, watching, completed, on_hold, dropped, all)")
	return cmd
}

func newMALDownloadCmd() *cobra.Command {
	var (
		status      string
		outDir      string
		threads     int
		concurrency int
		force       bool
		whatFits    bool
		extras      cliExtrasFlags
		reencFlags  cliReencodeFlags
	)
	cmd := &cobra.Command{
		Use:   "download",
		Short: "Baixa localmente todos os animes de um status da sua lista MAL disponíveis no Anitsu",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			client, settings, err := requireClient(ctx)
			if err != nil {
				return err
			}
			matched, err := loadMatchedMAL(ctx, status, "anime_title", true, false, true)
			if err != nil {
				return err
			}
			targets := uniqueMatchedFolders(matched)
			if len(targets) == 0 {
				return fmt.Errorf("nenhum anime em MAL [%s] disponível no Anitsu", mal.StatusLabelPT(status))
			}
			fmt.Fprintf(os.Stderr, "MAL [%s]: %d anime(s) encontrados no Anitsu. Mapeando arquivos...\n",
				mal.StatusLabelPT(status), len(targets))

			if outDir == "" {
				outDir = settings.DownloadDir
			}
			if threads <= 0 {
				threads = settings.Threads
			}
			if concurrency <= 0 {
				concurrency = settings.Concurrency
			}
			includeCovers, includeOST := extras.resolve(cmd, settings)
			reenc := reencFlags.resolve(cmd, settings)

			files, err := client.ResolveTargets(ctx, targets, func(n int) {
				fmt.Fprintf(os.Stderr, "\rItens descobertos: %d", n)
			})
			fmt.Fprintln(os.Stderr)
			if err != nil {
				return err
			}
			var catEntries []catalog.Entry
			if includeCovers || includeOST {
				catEntries, _ = catalog.LoadOrFetch(ctx, false, nil)
			}
			plan := transfer.BuildPlanWithExtras(ctx, files, transfer.PlanExtrasOptions{
				Client:        client,
				Catalog:       catEntries,
				IncludeCovers: includeCovers,
				IncludeOST:    includeOST,
			})
			renderer := NewProgressRenderer(os.Stderr)
			tracker := transfer.NewTracker("MAL Download", renderer.Update)
			err = transfer.DownloadLocal(ctx, client, plan, transfer.LocalDownloadOptions{
				DestDir:     outDir,
				Threads:     threads,
				Concurrency: concurrency,
				Force:       force,
				Reencode:    reenc,
				Tracker:     tracker,
				WhatFits:    whatFits,
			})
			snap := tracker.Snapshot()
			renderer.Finish(snap)
			if err != nil {
				return hintWhatFits(err, whatFits)
			}
			fmt.Printf("Download concluído: %d arquivo(s) (%s em %s • média %s) em %s\n",
				snap.DoneFiles,
				transfer.FormatBytes(snap.DoneBytes),
				transfer.FormatElapsed(snap.Elapsed),
				transfer.FormatSpeed(snap.AvgSpeedBPS),
				outDir,
			)
			return nil
		},
	}
	cmd.Flags().StringVarP(&status, "status", "s", "plan_to_watch", "Status MAL para baixar (plan_to_watch, watching, completed, ...)")
	cmd.Flags().StringVarP(&outDir, "out", "o", "", "Diretório de destino local")
	extras.register(cmd)
	reencFlags.register(cmd)
	cmd.Flags().IntVarP(&threads, "threads", "t", 0, "Threads HTTP Range por arquivo")
	cmd.Flags().IntVarP(&concurrency, "concurrency", "c", 0, "Arquivos simultâneos")
	cmd.Flags().BoolVar(&force, "force", false, "Sobrescrever existentes")
	cmd.Flags().BoolVar(&whatFits, "what-fits", false, whatFitsUsage)
	return cmd
}

func newMALStreamCmd() *cobra.Command {
	var (
		status         string
		perEntry       bool
		containerName  string
		remoteDir      string
		threads        int
		ramMB          int
		driveChunkSize string
		askPassword    bool
		passwordStdin  bool
		ifExists       ifExistsFlags
		flat           bool
		extras         cliExtrasFlags
		reencFlags     cliReencodeFlags
	)
	cmd := &cobra.Command{
		Use:   "stream",
		Short: "Transmite animes da sua lista MAL direto para Google Drive (.tar.enc via rclone)",
		RunE: func(cmd *cobra.Command, args []string) error {
			policy, err := ifExists.resolve(cmd)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			client, settings, err := requireClient(ctx)
			if err != nil {
				return err
			}
			remoteChosen := strings.TrimSpace(remoteDir) != ""
			if !remoteChosen {
				remoteDir = settings.DefaultRemote
			}
			if strings.TrimSpace(remoteDir) == "" {
				return errors.New("defina `--remote` ou `anicli config set default_remote gdrive:pasta`")
			}
			pass, err := config.ResolvePassword(settings, config.PasswordOptions{
				AskInteractive: askPassword,
				FromStdin:      passwordStdin,
				PromptLabel:    "Senha do contêiner (.tar.enc)",
			})
			if err != nil {
				return err
			}
			matched, err := loadMatchedMAL(ctx, status, "anime_title", true, false, true)
			if err != nil {
				return err
			}
			targets := uniqueMatchedFolders(matched)
			if len(targets) == 0 {
				return fmt.Errorf("nenhum anime em MAL [%s] disponível no Anitsu", mal.StatusLabelPT(status))
			}

			if threads <= 0 {
				threads = settings.Threads
			}
			if ramMB <= 0 {
				ramMB = settings.RAMBufferMB
			}
			if driveChunkSize == "" {
				driveChunkSize = settings.DriveChunkSize
			}
			includeCovers, includeOST := extras.resolve(cmd, settings)
			reenc := reencFlags.resolve(cmd, settings)
			var catEntries []catalog.Entry
			if includeCovers || includeOST {
				catEntries, _ = catalog.LoadOrFetch(ctx, false, nil)
			}

			var batches [][]string
			if perEntry && len(targets) > 1 {
				for _, t := range targets {
					batches = append(batches, []string{t})
				}
			} else {
				batches = [][]string{targets}
			}

			for idx, batch := range batches {
				fmt.Fprintf(os.Stderr, "\n[%d/%d] Mapeando: %s\n", idx+1, len(batches), batch[0])
				files, err := client.ResolveTargets(ctx, batch, nil)
				if err != nil {
					return err
				}
				if len(files) == 0 {
					continue
				}
				plan := transfer.BuildPlanWithExtras(ctx, files, transfer.PlanExtrasOptions{
					Client:        client,
					Catalog:       catEntries,
					IncludeCovers: includeCovers,
					IncludeOST:    includeOST,
				})
				cName := containerName
				if perEntry && len(batches) > 1 {
					cName = ""
				}
				finalName := paths.ContainerFilename(cName, plan.DefaultContainerName())
				renderer := NewProgressRenderer(os.Stderr)
				tracker := transfer.NewTracker(finalName, renderer.Update)
				res, err := archive.Upload(ctx, client, plan, transfer.StreamOptions{
					RemoteDir:      remoteDir,
					RemoteChosen:   remoteChosen,
					ContainerName:  cName,
					Flat:           flat,
					Password:       pass,
					Threads:        threads,
					ChunkSizeMB:    settings.ChunkSizeMB,
					RAMBufferMB:    ramMB,
					DriveChunkSize: driveChunkSize,
					RcloneBin:      settings.RcloneBin,
					RcloneFlags:    settings.RcloneFlags,
					Reencode:       reenc,
					Tracker:        tracker,
				}, policy)
				renderer.Finish(tracker.Snapshot())
				if err != nil {
					return err
				}
				printUpload(res)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&status, "status", "s", "plan_to_watch", "Status MAL para transmitir")
	cmd.Flags().BoolVar(&perEntry, "per-entry", true, "Um contêiner .tar.enc separado por anime (use --per-entry=false para combinar)")
	cmd.Flags().StringVarP(&containerName, "container", "n", "", "Nome do contêiner (quando combinado)")
	cmd.Flags().StringVarP(&remoteDir, "remote", "r", "", "Destino rclone (ex.: gdrive:Animes)")
	extras.register(cmd)
	reencFlags.register(cmd)
	cmd.Flags().IntVarP(&threads, "threads", "t", 0, "Threads HTTP Range")
	cmd.Flags().IntVar(&ramMB, "ram-mb", 0, "Limite RAM em MiB")
	cmd.Flags().StringVar(&driveChunkSize, "drive-chunk-size", "", "Chunk Google Drive")
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, "Perguntar senha interativamente")
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "Ler senha via stdin")
	ifExists.register(cmd)
	cmd.Flags().BoolVar(&flat, "flat", false, "Enviar direto na pasta remota sem subpasta Anitsu (0-9 / Letra X)")
	return cmd
}

func resolveMALIDArg(ctx context.Context, arg string) (int64, string, error) {
	if id, err := strconv.ParseInt(strings.TrimSpace(arg), 10, 64); err == nil && id > 0 {
		return id, fmt.Sprintf("MAL #%d", id), nil
	}
	entries, err := catalog.LoadOrFetch(ctx, false, nil)
	if err == nil {
		// Try exact folder match first
		clean := strings.ToLower(strings.Trim(arg, "/"))
		for _, e := range entries {
			if e.MALID > 0 && strings.ToLower(strings.Trim(e.Folder(), "/")) == clean {
				return e.MALID, e.Title, nil
			}
		}
		hits := catalog.Search(entries, arg)
		for _, h := range hits {
			if h.MALID > 0 {
				return h.MALID, h.Title, nil
			}
		}
	}
	return 0, "", fmt.Errorf("não foi possível encontrar o MAL ID para %q (informe o número do MAL ID ou atualize o catálogo com `anicli catalog --refresh`)", arg)
}

func newMALUpdateCmd() *cobra.Command {
	var (
		status   string
		score    int
		episodes int
	)
	cmd := &cobra.Command{
		Use:   "update <mal-id-ou-titulo>",
		Short: "Atualiza status, nota (0–10) ou episódios assistidos no MyAnimeList",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			mc, _, err := requireMALClient()
			if err != nil {
				return err
			}
			malID, label, err := resolveMALIDArg(ctx, args[0])
			if err != nil {
				return err
			}
			var input mal.UpdateInput
			if cmd.Flags().Changed("status") {
				parsed, err := mal.ParseStatus(status)
				if err != nil || parsed == "" {
					return fmt.Errorf("status inválido: %q", status)
				}
				input.Status = parsed
			}
			if cmd.Flags().Changed("score") {
				input.Score = &score
			}
			if cmd.Flags().Changed("episodes") {
				input.EpisodesWatched = &episodes
			}
			st, err := mc.UpdateAnimeStatus(ctx, malID, input)
			if err != nil {
				return err
			}
			fmt.Printf("MAL atualizado (%s • #%d): %s | ★%d | %d ep(s)\n",
				label, malID, mal.StatusLabelPT(st.Status), st.Score, st.NumEpisodesWatched)
			return nil
		},
	}
	cmd.Flags().StringVarP(&status, "status", "s", "", "Novo status (watching, plan_to_watch, completed, on_hold, dropped)")
	cmd.Flags().IntVar(&score, "score", 0, "Nota de 0 a 10")
	cmd.Flags().IntVarP(&episodes, "episodes", "e", 0, "Episódios assistidos")
	return cmd
}

func newMALDeleteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <mal-id-ou-titulo>",
		Short: "Remove um anime da sua lista do MyAnimeList",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			mc, _, err := requireMALClient()
			if err != nil {
				return err
			}
			malID, label, err := resolveMALIDArg(ctx, args[0])
			if err != nil {
				return err
			}
			if err := mc.DeleteAnimeStatus(ctx, malID); err != nil {
				return err
			}
			fmt.Printf("Removido da sua lista MAL: %s (#%d).\n", label, malID)
			return nil
		},
	}
}
