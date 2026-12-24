package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/auth"
	"anicli-tui/internal/bench"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/childproc"
	"anicli-tui/internal/compare"
	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/inspect"
	"anicli-tui/internal/library"
	"anicli-tui/internal/lists"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/notify"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/player"
	"anicli-tui/internal/transfer"
)

// TUILauncher is injected from main/tui to avoid import cycles.
type TUILauncher func(ctx context.Context) error

func NewRootCmd(launchTUI TUILauncher) *cobra.Command {
	root := &cobra.Command{
		Use:   "anicli",
		Short: "Cliente CLI/TUI de alta velocidade para o acervo Anitsu Cloud",
		Long: "aniCLI — port do AniGUI para terminal (CLI + TUI responsiva 9:20).\n" +
			"Suporta autenticação Discord/Anitsu, navegação/catálogo, listas de download,\n" +
			"capas automáticas, downloads paralelos e upload stream criptografado via rclone.",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if launchTUI == nil {
				return cmd.Help()
			}
			return launchTUI(cmd.Context())
		},
	}

	root.AddCommand(
		newTUICmd(launchTUI),
		newLoginCmd(),
		newLogoutCmd(),
		newStatusCmd(),
		newLsCmd(),
		newSearchCmd(),
		newCatalogCmd(),
		newInspectCmd(),
		newPlayCmd(),
		newLibraryCmd(),
		newSizeCmd(),
		newMALCmd(),
		newDownloadCmd(),
		newStreamCmd(),
		newUploadCmd(),
		newMuxCmd(),
		newRemoteCmd(),
		newRemotesCmd(),
		newContinueCmd(),
		newCompareCmd(),
		newBackupCmd(),
		newQueueCmd(),
		newSyncCmd(),
		newNyaaCmd(),
		newToshoCmd(),
		newCoversCmd(),
		newListCmd(),
		newDecryptCmd(),
		newConfigCmd(),
		newBenchCmd(),
	)
	return root
}

func Execute(launchTUI TUILauncher) int {
	archive.EnableWarmServePool(true)
	defer archive.CloseWarmServes()

	ctx, stop := runContext()
	defer stop()

	if settings, err := config.Load(); err == nil {
		archive.SetBackupRemotes(settings.Remotes())
		notify.SetOff(!settings.Sound)
	}
	cmd := NewRootCmd(launchTUI)
	err := cmd.ExecuteContext(ctx)
	if err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintf(os.Stderr, "Erro: %v\n", err)
	}
	ring(ctx, err)
	if err != nil {
		return 1
	}
	return 0
}

func newTUICmd(launchTUI TUILauncher) *cobra.Command {
	return &cobra.Command{
		Use:   "tui",
		Short: "Abre a interface interativa de terminal (TUI)",
		RunE: func(cmd *cobra.Command, args []string) error {
			if launchTUI == nil {
				return errors.New("TUI indisponível")
			}
			return launchTUI(cmd.Context())
		},
	}
}

func requireClient(ctx context.Context) (*anitsu.Client, config.Settings, error) {
	return requireClientForTargets(ctx, nil)
}

func requireClientForTargets(ctx context.Context, targets []string) (*anitsu.Client, config.Settings, error) {
	settings, err := config.Load()
	if err != nil {
		return nil, settings, err
	}
	if config.IsWorldsubBaseURL(settings.BaseURL) {
		return anitsu.NewPublicClient(settings.BaseURL), settings, nil
	}
	sess, err := auth.LoadSession()
	if err != nil {
		if errors.Is(err, auth.ErrNoSess) {
			if len(targets) > 0 && paths.AllWorldsubTargets(targets) {
				return anitsu.NewPublicClient(""), settings, nil
			}
			return nil, settings, errors.New("você não está autenticado; execute `anicli login` primeiro")
		}
		return nil, settings, err
	}
	if auth.NeedsRefresh(sess, time.Now().Unix()) {
		if refreshed, rerr := auth.Refresh(ctx, sess); rerr == nil {
			sess = refreshed
			_ = auth.SaveSession(sess)
		}
	}
	client, err := anitsu.NewClientWithSession(settings.BaseURL, sess, true)
	if err != nil {
		return nil, settings, err
	}
	return client, settings, nil
}

func tryOptionalAnitsuClient(ctx context.Context) *anitsu.Client {
	settings, err := config.Load()
	if err != nil {
		return nil
	}
	sess, err := auth.LoadSession()
	if err != nil {
		return nil
	}
	if auth.NeedsRefresh(sess, time.Now().Unix()) {
		if refreshed, rerr := auth.Refresh(ctx, sess); rerr == nil {
			sess = refreshed
			_ = auth.SaveSession(sess)
		}
	}
	base := settings.BaseURL
	if config.IsWorldsubBaseURL(base) {
		base = ""
	}
	client, err := anitsu.NewClientWithSession(base, sess, true)
	if err != nil {
		return nil
	}
	return client
}

func loadCombinedCatalogForTargets(ctx context.Context, targets []string, refresh bool, onProgress func(done, total int)) []catalog.Entry {
	wantAnitsu := len(targets) == 0
	wantWorldsub := len(targets) == 0
	for _, t := range targets {
		pt := paths.ParseTarget(t)
		switch pt.Kind {
		case paths.TargetRemotePartial, paths.TargetLocal, paths.TargetNyaa:
			wantAnitsu = true
			wantWorldsub = true
		case paths.TargetDir:
			continue
		default:
			if paths.IsWorldsubTarget(t) {
				wantWorldsub = true
			} else if strings.Contains(pt.AnitsuPath, ":") && !strings.HasPrefix(strings.ToLower(pt.AnitsuPath), "http") {
				wantAnitsu = true
				wantWorldsub = true
			} else if strings.TrimSpace(t) != "" {
				wantAnitsu = true
			}
		}
	}
	var anitsuEntries, wsEntries []catalog.Entry
	if wantAnitsu {
		anitsuEntries, _ = catalog.LoadOrFetch(ctx, refresh, onProgress)
	}
	if wantWorldsub {
		var pfn func(done, total int)
		if !wantAnitsu {
			pfn = onProgress
		}
		wsEntries, _ = catalog.LoadOrFetchWorldsub(ctx, refresh, pfn)
	}
	return catalog.MergeEntries(anitsuEntries, wsEntries)
}

// --- Auth commands ---

func newLoginCmd() *cobra.Command {
	var (
		noBrowser bool
		cookieIn  string
	)
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Autentica no Anitsu via Discord OAuth PKCE (com fallback manual)",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if strings.TrimSpace(cookieIn) != "" {
				sess, err := auth.SessionFromCookie(cookieIn)
				if err != nil {
					return fmt.Errorf("cookie inválido: %w", err)
				}
				sess, err = auth.NormalizeSession(sess, time.Now().Unix())
				if err != nil {
					return err
				}
				if err := auth.SaveSession(sess); err != nil {
					return err
				}
				fmt.Printf("Sessão importada com sucesso (%s).\n", auth.DisplayUser(sess))
				return nil
			}

			verifier, challenge, err := auth.PKCEPair()
			if err != nil {
				return err
			}
			authURL := auth.AuthorizeURL(challenge)

			cb, cbErr := auth.StartCallbackServer()
			if cb != nil {
				defer cb.Close()
			}

			fmt.Println("Abra a URL abaixo para entrar com sua conta Discord no Anitsu:")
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
				fmt.Println("Após autorizar no navegador, cole aqui a URL final (localhost:3000/auth/callback?code=...) ou o código:")
			} else {
				fmt.Println("Aguardando retorno automático em http://localhost:3000/auth/callback ...")
				fmt.Println("(Em SSH/Termux/headless, você também pode colar a URL de retorno ou código e pressionar Enter)")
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

			timeout := time.NewTimer(auth.LoginTimeout)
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
					return auth.ErrTimeout
				case err := <-cbErrCh:
					return err
				case c := <-cbCodeCh:
					code = c
				case raw := <-manualCh:
					extracted, err := auth.ExtractCodeFromInput(raw)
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
					code = extracted
				}
			}

			fmt.Println("Trocando código por sessão...")
			sess, err := auth.ExchangeCode(ctx, code, verifier)
			if err != nil {
				return err
			}
			if err := auth.SaveSession(sess); err != nil {
				return err
			}
			fmt.Printf("Login concluído! Conectado como: %s\n", auth.DisplayUser(sess))
			return nil
		},
	}
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "Não tentar abrir o navegador automaticamente")
	cmd.Flags().StringVar(&cookieIn, "cookie", "", "Importar sessão a partir de um cookie sb-auth-auth-token")
	return cmd
}

func newLogoutCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Remove a sessão salva localmente",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := auth.ClearSession(); err != nil {
				return err
			}
			fmt.Println("Sessão removida com sucesso.")
			return nil
		},
	}
}

func newStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Mostra o estado da autenticação, configuração e rclone",
		RunE: func(cmd *cobra.Command, args []string) error {
			settings, _ := config.Load()
			sess, err := auth.LoadSession()
			if err != nil {
				fmt.Println("Autenticação: desconectado (execute `anicli login`)")
			} else {
				expStr := "desconhecida"
				if exp, ok := auth.ExpiresAt(sess); ok {
					expStr = exp.Local().Format("02/01/2006 15:04:05")
				}
				fmt.Printf("Autenticação: conectado (%s)\n", auth.DisplayUser(sess))
				fmt.Printf("Expira em:    %s\n", expStr)
			}
			remote := settings.DefaultRemote
			if remote == "" {
				remote = "(não definido)"
			}
			passStatus := "não definida"
			if os.Getenv(config.EnvPasswordVar) != "" {
				passStatus = "definida via " + config.EnvPasswordVar
			} else if settings.DefaultPassword != "" {
				passStatus = "definida na configuração"
			}
			fmt.Printf("Pasta local:  %s\n", settings.DownloadDir)
			fmt.Printf("Remoto padrão:%s %s\n", "", remote)
			if len(settings.ExtraRemotes) > 0 {
				fmt.Printf("Outros:        %s\n", strings.Join(settings.ExtraRemotes, ", "))
			}
			fmt.Printf("Senha padrão: %s\n", passStatus)
			fmt.Printf("Capas auto:   %v\n", settings.IncludeCovers)
			fmt.Printf("Desempenho:   %d threads | %d simultâneos | RAM %d MiB | drive-chunk %s\n",
				settings.Threads, settings.Concurrency, settings.RAMBufferMB, settings.DriveChunkSize)

			if out, err := childproc.Output(exec.Command(settings.RcloneBin, "version")); err == nil {
				firstLine := strings.SplitN(strings.TrimSpace(string(out)), "\n", 2)[0]
				fmt.Printf("rclone:       %s\n", firstLine)
			} else {
				fmt.Println("rclone:       NÃO ENCONTRADO no PATH")
			}
			if tok, err := mal.LoadToken(); err == nil {
				fmt.Printf("MyAnimeList:  conectado (@%s)\n", nonEmpty(tok.Username, "MAL"))
			} else {
				fmt.Println("MyAnimeList:  desconectado (execute `anicli mal login`)")
			}
			return nil
		},
	}
}

// --- Browse & Catalog commands ---

func newLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ls [caminho]",
		Short: "Lista pastas e arquivos na nuvem Anitsu",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			remotePath := ""
			if len(args) > 0 {
				remotePath = args[0]
			}
			var targetCheck []string
			if strings.TrimSpace(remotePath) != "" {
				targetCheck = []string{remotePath}
			}
			client, _, err := requireClientForTargets(cmd.Context(), targetCheck)
			if err != nil {
				return err
			}
			var listing *anitsu.DirectoryListing
			normWS := paths.NormalizeWorldsubTarget(remotePath)
			if normWS == paths.WorldsubTargetPrefix || normWS == paths.WorldsubTargetPrefix+"/0:" || (remotePath == "" && client.IsPublicOnly()) {
				entries, werr := catalog.LoadOrFetchWorldsub(cmd.Context(), false, nil)
				if werr != nil {
					return werr
				}
				wsFiles := make([]anitsu.FileInfo, 0, len(entries))
				for _, e := range entries {
					rel := strings.TrimPrefix(e.Folder(), paths.WorldsubTargetPrefix+"/0:/")
					wsFiles = append(wsFiles, anitsu.FileInfo{
						Name:        rel,
						IsDirectory: true,
					})
				}
				listing = &anitsu.DirectoryListing{
					Path:  paths.WorldsubTargetPrefix + "/0:",
					Files: wsFiles,
				}
			} else {
				listing, err = client.List(cmd.Context(), remotePath)
				if err != nil {
					return err
				}
			}
			files := append([]anitsu.FileInfo(nil), listing.Files...)
			sort.Slice(files, func(i, j int) bool {
				if files[i].IsDirectory != files[j].IsDirectory {
					return files[i].IsDirectory
				}
				return paths.NaturalCompare(files[i].Name, files[j].Name) < 0
			})
			var totalBytes int64
			fileCount := 0
			for _, f := range files {
				if !f.IsDirectory {
					fileCount++
					if f.Size > 0 {
						totalBytes += f.Size
					}
				}
			}
			sizeNote := ""
			if fileCount > 0 {
				sizeNote = fmt.Sprintf(" • %s em %d arq", transfer.FormatBytes(totalBytes), fileCount)
			}
			if listing.Path != "" {
				fmt.Printf("Pasta: /%s (%d itens%s)\n", listing.Path, len(files), sizeNote)
			} else {
				fmt.Printf("Raiz (%d itens%s)\n", len(files), sizeNote)
			}
			for _, f := range files {
				if f.IsDirectory {
					fmt.Printf("  [DIR]  %s/\n", f.Name)
				} else {
					fmt.Printf("  %7s  %s\n", transfer.FormatBytes(f.Size), f.Name)
				}
			}
			return nil
		},
	}
}

func newSearchCmd() *cobra.Command {
	var (
		useServer    bool
		useLocal     bool
		worldsubOnly bool
		refresh      bool
		limit        int
	)
	cmd := &cobra.Command{
		Use:   "search <consulta>",
		Short: "Busca global no catálogo local (Anitsu + World Cloud) e /api/search",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			query := strings.Join(args, " ")
			ctx := cmd.Context()

			var localHits []catalog.Entry
			var serverHits []catalog.ServerHit

			if !useServer {
				var entries []catalog.Entry
				var err error
				if worldsubOnly {
					entries, err = catalog.LoadOrFetchWorldsub(ctx, refresh, nil)
				} else {
					entries, err = catalog.LoadOrFetch(ctx, refresh, nil)
					if err != nil {
						if useLocal {
							fmt.Fprintf(os.Stderr, "Aviso: catálogo Anitsu indisponível (%v)\n", err)
						}
					}
					wsEntries, werr := catalog.LoadOrFetchWorldsub(ctx, refresh, nil)
					if werr != nil && len(entries) == 0 {
						err = werr
					} else {
						err = nil
						entries = catalog.MergeEntries(entries, wsEntries)
					}
				}
				if err != nil {
					if useLocal || worldsubOnly {
						return err
					}
					fmt.Fprintf(os.Stderr, "Aviso: catálogo local indisponível (%v)\n", err)
				} else {
					localHits = catalog.Search(entries, query)
				}
			}

			if !useLocal && !worldsubOnly {
				client, _, err := requireClient(ctx)
				if err != nil {
					if useServer {
						return err
					}
				} else if !client.IsPublicOnly() || useServer {
					if res, serr := client.Search(ctx, query); serr != nil {
						if useServer {
							return serr
						}
						fmt.Fprintf(os.Stderr, "Aviso: busca na nuvem falhou (%v)\n", serr)
					} else {
						serverHits = make([]catalog.ServerHit, len(res.Results))
						for i, r := range res.Results {
							serverHits[i] = catalog.ServerHit{Name: r.Name, Path: r.Path, Kind: r.Kind}
						}
					}
				}
			}

			hits := catalog.MergeSearch(query, localHits, serverHits)
			if len(hits) == 0 {
				fmt.Println("Nenhum resultado encontrado.")
				return nil
			}
			shownApproxHeader := false
			for i, h := range hits {
				if limit > 0 && i >= limit {
					fmt.Printf("... (mostrando %d de %d; use --limit 0 para todos)\n", limit, len(hits))
					break
				}
				if h.Approx && !shownApproxHeader {
					shownApproxHeader = true
					fmt.Println("\nOutros resultados (aproximados):")
				}
				var metaParts []string
				if paths.IsWorldsubTarget(h.Path) {
					metaParts = append(metaParts, "World Cloud")
				}
				if h.Kind != "" {
					metaParts = append(metaParts, h.Kind)
				}
				if h.Year != nil {
					metaParts = append(metaParts, strconv.FormatInt(*h.Year, 10))
				}
				if h.Episodes != nil {
					metaParts = append(metaParts, fmt.Sprintf("%d eps", *h.Episodes))
				}
				if h.Score != nil {
					metaParts = append(metaParts, fmt.Sprintf("★%.1f", *h.Score))
				}
				meta := ""
				if len(metaParts) > 0 {
					meta = " (" + strings.Join(metaParts, " • ") + ")"
				}
				fmt.Printf("%3d. %s%s\n     %s\n", i+1, h.Name, meta, h.Path)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&useServer, "server", false, "Consultar apenas /api/search no servidor Anitsu")
	cmd.Flags().BoolVar(&useLocal, "local", false, "Consultar apenas o catálogo local (sem login)")
	cmd.Flags().BoolVar(&worldsubOnly, "worldsub", false, "Buscar apenas no catálogo World Cloud (worldfansub.xyz)")
	cmd.Flags().BoolVar(&refresh, "refresh", false, "Atualizar cache do catálogo antes de buscar")
	cmd.Flags().IntVar(&limit, "limit", 30, "Máximo de resultados exibidos (0 = todos)")
	return cmd
}

func newCatalogCmd() *cobra.Command {
	var (
		letter       string
		refresh      bool
		worldsubOnly bool
		limit        int
	)
	cmd := &cobra.Command{
		Use:   "catalog",
		Short: "Lista o catálogo de animes com metadados (Anitsu / World Cloud)",
		RunE: func(cmd *cobra.Command, args []string) error {
			var (
				entries []catalog.Entry
				err     error
			)
			if worldsubOnly {
				entries, err = catalog.LoadOrFetchWorldsub(cmd.Context(), refresh, func(done, total int) {
					fmt.Fprintf(os.Stderr, "\rCarregando World Cloud: %d/%d", done, total)
				})
			} else {
				entries, err = catalog.LoadOrFetch(cmd.Context(), refresh, func(done, total int) {
					fmt.Fprintf(os.Stderr, "\rCarregando catálogo: %d/%d", done, total)
				})
			}
			if err != nil {
				return err
			}
			fmt.Fprintln(os.Stderr)
			if letter != "" {
				r := []rune(letter)[0]
				entries = catalog.FilterByLetter(entries, r)
			}
			sort.Slice(entries, func(i, j int) bool {
				return strings.ToLower(entries[i].Title) < strings.ToLower(entries[j].Title)
			})
			fmt.Printf("Catálogo: %d anime(s)\n", len(entries))
			for i, e := range entries {
				if limit > 0 && i >= limit {
					fmt.Printf("... (mostrando %d de %d; use --limit 0 para todos)\n", limit, len(entries))
					break
				}
				fmt.Printf("%4d. %s%s\n      %s\n", i+1, e.Title, formatCatalogMeta(e), e.Folder())
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&letter, "letter", "", "Filtrar por letra inicial (A-Z ou #)")
	cmd.Flags().BoolVar(&refresh, "refresh", false, "Forçar atualização do cache do catálogo")
	cmd.Flags().BoolVar(&worldsubOnly, "worldsub", false, "Listar o catálogo do World Cloud (worldfansub.xyz)")
	cmd.Flags().IntVar(&limit, "limit", 40, "Máximo de itens exibidos (0 = todos)")
	return cmd
}

func formatCatalogMeta(e catalog.Entry) string {
	var parts []string
	if e.Year != nil {
		parts = append(parts, strconv.FormatInt(*e.Year, 10))
	}
	if e.Episodes != nil {
		parts = append(parts, fmt.Sprintf("%d eps", *e.Episodes))
	}
	if e.Score != nil {
		parts = append(parts, fmt.Sprintf("★%.1f", *e.Score))
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, " • ") + ")"
}

// --- Inspect video command ---

func newInspectCmd() *cobra.Command {
	var (
		asJSON        bool
		askPassword   bool
		passwordStdin bool
	)
	cmd := &cobra.Command{
		Use:   "inspect <caminho-remoto-ou-local>",
		Short: "Inspeciona vídeo (Anitsu, local, remote:.tar.enc|arq, rclone: ou torrent nyaa:/tosho:/magnet) e calcula nota sem baixar tudo",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			raw := args[0]
			pt := paths.ParseTarget(raw)

			var (
				info inspect.VideoInfo
				err  error
			)
			switch {
			case pt.Kind == paths.TargetLocal:
				info, err = inspect.InspectLocal(ctx, pt.LocalPath)
			case pt.Kind == paths.TargetNyaa:
				settings, _ := config.Load()
				opts, oerr := compareOptions(ctx, settings, []string{raw}, askPassword, passwordStdin)
				if oerr != nil {
					return oerr
				}
				fmt.Fprintln(os.Stderr, "Lendo um episódio do torrent (só os pedaços de que o cabeçalho precisa)...")
				s := compare.Read(ctx, raw, opts)
				if s.Err != "" {
					return errors.New(s.Err)
				}
				fmt.Fprintf(os.Stderr, "Lançamento: %s · %d vídeo(s), %d episódio(s) · %s\n", s.Label, s.Videos, s.Episodes, transfer.FormatBytes(s.Size))
				info = s.Info
			case pt.Kind == paths.TargetRemotePartial:
				settings, _ := config.Load()
				pass, perr := config.ResolvePassword(settings, config.PasswordOptions{
					AskInteractive: askPassword,
					FromStdin:      passwordStdin,
					PromptLabel:    "Senha do contêiner (.tar.enc)",
				})
				if perr != nil {
					return perr
				}
				fmt.Fprintf(os.Stderr, "Inspecionando entrada remota criptografada: %s...\n", pt.Raw)
				info, _, err = archive.InspectRemoteEntry(ctx, pt.RemoteArchive, pt.InnerPath, archive.RemoteInspectOptions{
					Password:    pass,
					FFprobeBin:  settings.FFmpegBin,
					RcloneBin:   settings.RcloneBin,
					RcloneFlags: settings.RcloneFlags,
				})
			default:
				if st, serr := os.Stat(raw); serr == nil && !st.IsDir() {
					info, err = inspect.InspectLocal(ctx, raw)
				} else if strings.Contains(raw, ":") && !strings.HasPrefix(strings.ToLower(raw), "http") && !paths.IsWorldsubTarget(raw) {
					settings, _ := config.Load()
					fmt.Fprintf(os.Stderr, "Inspecionando arquivo remoto rclone: %s...\n", raw)
					info, err = archive.InspectRemotePlainFile(ctx, raw, archive.RemoteInspectOptions{
						FFprobeBin:  settings.FFmpegBin,
						RcloneBin:   settings.RcloneBin,
						RcloneFlags: settings.RcloneFlags,
					})
				} else {
					client, _, cerr := requireClientForTargets(ctx, []string{pt.AnitsuPath})
					if cerr != nil {
						return cerr
					}
					fmt.Fprintf(os.Stderr, "Inspecionando cabeçalho via HTTP Range: %s...\n", pt.AnitsuPath)
					info, err = inspect.InspectRemote(ctx, client, pt.AnitsuPath)
				}
			}
			if err != nil {
				return err
			}

			if asJSON {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(info)
			}

			printVideoReport(info)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Exibir relatório completo em JSON")
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, "Perguntar senha do .tar.enc interativamente")
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "Ler senha do .tar.enc do stdin")
	return cmd
}

func printVideoReport(info inspect.VideoInfo) {
	sc := info.Score
	fmt.Printf("Arquivo:    %s\n", info.Target)
	fmt.Printf("Contêiner:  %s  |  Motor: %s\n", info.Container, info.Engine)
	dur := transfer.FormatDuration(time.Duration(info.DurationSec * float64(time.Second)))
	br := "—"
	if info.OverallBitrateBPS > 0 {
		br = fmt.Sprintf("%.2f Mbps", float64(info.OverallBitrateBPS)/1_000_000.0)
	}
	fmt.Printf("Tamanho:    %s  |  Duração: %s  |  Bitrate: %s\n", transfer.FormatBytes(info.FileSize), dur, br)
	if info.FolderTotalBytes > 0 && info.FolderFileCount > 1 {
		avgStr := ""
		if info.FolderVideoCount > 0 {
			avgStr = fmt.Sprintf(" (~%s/vídeo)", transfer.FormatBytes(info.FolderTotalBytes/int64(info.FolderVideoCount)))
		}
		fmt.Printf("Pasta:      %s em %d arquivo(s) (%d vídeo(s))%s\n",
			transfer.FormatBytes(info.FolderTotalBytes), info.FolderFileCount, info.FolderVideoCount, avgStr)
	}
	if info.FontCount > 0 || info.ChapterCount > 0 {
		fmt.Printf("Extras:     %d fonte(s) embutida(s)  |  %d capítulo(s)\n", info.FontCount, info.ChapterCount)
	}

	bar := renderBar(float64(sc.Total), 20)
	fmt.Printf("\nQualidade:  [%s] %d/100 (Nota %s)\n", bar, sc.Total, sc.Grade)
	fmt.Printf("Avaliação:  %s\n", sc.Summary)
	fmt.Printf("Detalhes:   Res %d/25 • Codec %d/25 • Bitrate %d/20 • Áudio %d/15 • Leg %d/15\n",
		sc.Breakdown.Resolution, sc.Breakdown.CodecAndDepth, sc.Breakdown.Bitrate, sc.Breakdown.Audio, sc.Breakdown.Subtitles)
	if len(sc.Tags) > 0 {
		fmt.Printf("Tags:       [%s]\n", strings.Join(sc.Tags, "] ["))
	}

	if len(info.Video) > 0 {
		fmt.Println("\nVídeo:")
		for i, v := range info.Video {
			var parts []string
			parts = append(parts, v.Codec)
			if v.Profile != "" {
				parts = append(parts, v.Profile)
			}
			if v.Width > 0 && v.Height > 0 {
				parts = append(parts, fmt.Sprintf("%dx%d", v.Width, v.Height))
			}
			if v.BitDepth > 0 {
				parts = append(parts, fmt.Sprintf("%d-bit", v.BitDepth))
			}
			if v.HDR {
				parts = append(parts, "HDR")
			}
			if v.FPS > 0 {
				parts = append(parts, fmt.Sprintf("%.3f fps", v.FPS))
			}
			if v.BitrateBPS > 0 {
				parts = append(parts, fmt.Sprintf("%.2f Mbps", float64(v.BitrateBPS)/1_000_000.0))
			}
			fmt.Printf("  #%d %s\n", i+1, strings.Join(parts, " • "))
		}
	}

	fmt.Printf("\nÁudio (%d):\n", len(info.Audio))
	if len(info.Audio) == 0 {
		fmt.Println("  (nenhuma faixa de áudio)")
	}
	for i, a := range info.Audio {
		var parts []string
		parts = append(parts, nonEmpty(a.Language, "und"))
		parts = append(parts, a.Codec)
		if a.Layout != "" {
			parts = append(parts, a.Layout)
		} else if a.Channels > 0 {
			parts = append(parts, fmt.Sprintf("%dch", a.Channels))
		}
		if a.SampleRate > 0 {
			parts = append(parts, fmt.Sprintf("%.1f kHz", float64(a.SampleRate)/1000.0))
		}
		if a.BitrateBPS > 0 {
			parts = append(parts, fmt.Sprintf("%d kbps", a.BitrateBPS/1000))
		}
		if a.Title != "" {
			parts = append(parts, fmt.Sprintf("%q", a.Title))
		}
		if a.Default {
			parts = append(parts, "[padrão]")
		}
		if a.Forced {
			parts = append(parts, "[forçado]")
		}
		fmt.Printf("  #%d %s\n", i+1, strings.Join(parts, " • "))
	}

	fmt.Printf("\nLegendas (%d):\n", len(info.Subtitles))
	if len(info.Subtitles) == 0 {
		fmt.Println("  (nenhuma faixa de legenda)")
	}
	for i, s := range info.Subtitles {
		var parts []string
		parts = append(parts, nonEmpty(s.Language, "und"))
		parts = append(parts, s.Codec)
		if s.Title != "" {
			parts = append(parts, fmt.Sprintf("%q", s.Title))
		}
		if s.Default {
			parts = append(parts, "[padrão]")
		}
		if s.Forced {
			parts = append(parts, "[forçada]")
		}
		fmt.Printf("  #%d %s\n", i+1, strings.Join(parts, " • "))
	}
}

// --- Size (du) command ---

func newSizeCmd() *cobra.Command {
	var (
		listFile string
		asJSON   bool
	)
	cmd := &cobra.Command{
		Use:   "size [caminhos...]",
		Short: "Calcula o tamanho total de vídeos/pastas/listas (Anitsu, Remoto, Local, Nyaa e AnimeTosho)",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			targets, err := collectTargets(args, listFile)
			if err != nil {
				return err
			}
			tg := paths.PartitionAllTargets(targets)

			var (
				client   *anitsu.Client
				settings config.Settings
			)
			if len(tg.Anitsu) > 0 {
				client, settings, err = requireClientForTargets(ctx, tg.Anitsu)
				if err != nil {
					return err
				}
			} else {
				settings, _ = config.Load()
			}

			fmt.Fprintf(os.Stderr, "Calculando tamanho de %d alvo(s)...\n", len(targets))
			var sum inspect.SizeSummary
			if len(tg.Locals) == 0 && len(tg.Remotes) == 0 && len(tg.Nyaas) == 0 {
				sum, err = inspect.ComputeSize(ctx, client, tg.Anitsu, func(n int) {
					fmt.Fprintf(os.Stderr, "\rItens mapeados: %d", n)
				})
				fmt.Fprintln(os.Stderr)
			} else {
				pass := os.Getenv(config.EnvPasswordVar)
				if pass == "" {
					pass = settings.DefaultPassword
				}
				sum, err = archive.ComputeMixedSize(ctx, client, targets, nil, settings.RcloneBin, settings.RcloneFlags, pass)
			}
			if err != nil {
				return err
			}

			if asJSON {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(sum)
			}

			fmt.Printf("Total:      %s (%d arquivo(s), %d vídeo(s))\n",
				transfer.FormatBytes(sum.TotalBytes), sum.TotalFiles, sum.VideoFiles)
			if sum.VideoFiles > 0 {
				fmt.Printf("Vídeos:     %s total  |  média %s/vídeo  |  min %s  |  max %s\n",
					transfer.FormatBytes(sum.VideoBytes),
					transfer.FormatBytes(sum.AvgVideoBytes),
					transfer.FormatBytes(sum.MinVideoBytes),
					transfer.FormatBytes(sum.MaxVideoBytes),
				)
			}
			fmt.Printf("Contêiner:  ~%s (.tar.enc estimado)\n", transfer.FormatBytes(sum.EstimatedTar))
			if len(sum.Subfolders) > 1 {
				fmt.Println("\nPor pasta:")
				for _, sf := range sum.Subfolders {
					fmt.Printf("  %9s  (%3d arq / %3d víd)  %s\n",
						transfer.FormatBytes(sf.TotalBytes), sf.Files, sf.Videos, sf.Path)
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&listFile, "list", "l", "", "Calcular o tamanho total de uma lista salva")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Exibir resultado em JSON")
	return cmd
}

// --- Shared CLI flags for covers, OST, and FFmpeg re-encode ---

type cliExtrasFlags struct {
	covers   bool
	noCovers bool
	ost      bool
	noOST    bool
}

func (f *cliExtrasFlags) register(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&f.covers, "covers", true, "Incluir a capa (cover.jpg) do anime e a de cada temporada nas pastas deles")
	cmd.Flags().BoolVar(&f.noCovers, "no-covers", false, "Não incluir capas junto aos arquivos")
	cmd.Flags().BoolVar(&f.ost, "ost", false, "Baixar/incluir também a OST do anime quando disponível")
	cmd.Flags().BoolVar(&f.noOST, "no-ost", false, "Não incluir OST junto ao anime")
}

func (f *cliExtrasFlags) resolve(cmd *cobra.Command, settings config.Settings) (includeCovers, includeOST bool) {
	includeCovers = settings.IncludeCovers
	if cmd.Flags().Changed("covers") {
		includeCovers = f.covers
	}
	if f.noCovers {
		includeCovers = false
	}
	includeOST = settings.IncludeOST
	if cmd.Flags().Changed("ost") {
		includeOST = f.ost
	}
	if f.noOST {
		includeOST = false
	}
	return includeCovers, includeOST
}

type cliReencodeFlags struct {
	reencode      bool
	noReencode    bool
	forceReencode bool
	skipSameCodec bool
	skipCodecs    []string
	tempDir       string
	tempRemote    string
	httpInput     bool
	vcodec        string
	crf           int
	preset        string
	threads       int
	acodec        string
	extraArgs     string
}

func (f *cliReencodeFlags) register(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&f.reencode, "reencode", false, "Re-encodar vídeos com FFmpeg antes de salvar/enviar")
	cmd.Flags().BoolVar(&f.noReencode, "no-reencode", false, "Desativar re-encode FFmpeg")
	cmd.Flags().BoolVar(&f.forceReencode, "force-reencode", false, "Forçar re-encode de todos os vídeos e faixas de áudio (ignorar codecs pulados e manter o re-encode mesmo quando ele não fica menor)")
	cmd.Flags().BoolVar(&f.skipSameCodec, "skip-same-codec", true, "Pular re-encode se o vídeo já estiver no codec alvo")
	cmd.Flags().StringSliceVar(&f.skipCodecs, "skip-codecs", nil, "Codecs de vídeo extras p/ pular re-encode (ex.: av1,av2,h266; none limpa)")
	cmd.Flags().StringVar(&f.tempDir, "temp-dir", "", "Pasta temporária para re-encode (padrão: maior disco disponível)")
	cmd.Flags().StringVar(&f.tempRemote, "temp-remote", "", "Remoto rclone temporário p/ staging de lote FFmpeg (ex.: gdrive:.anicli-tmp)")
	cmd.Flags().BoolVar(&f.httpInput, "http-input", true, "Ler entradas remotas/torrent/.tar.enc direto via HTTP loopback no FFmpeg")
	cmd.Flags().StringVar(&f.vcodec, "vcodec", "", "Codec de vídeo FFmpeg (padrão config: libx265)")
	cmd.Flags().IntVar(&f.crf, "crf", -1, "CRF de qualidade FFmpeg (0–51; padrão config: 24)")
	cmd.Flags().StringVar(&f.preset, "preset", "", "Preset FFmpeg (ex.: fast, medium, slow)")
	cmd.Flags().IntVar(&f.threads, "ffmpeg-threads", -1, "Threads FFmpeg (0 = auto c/ folga p/ sistema)")
	cmd.Flags().StringVar(&f.acodec, "acodec", "", "Codec de áudio FFmpeg (padrão config: copy)")
	cmd.Flags().StringVar(&f.extraArgs, "ffmpeg-args", "", "Argumentos extras repassados ao FFmpeg")
}

func (f *cliReencodeFlags) resolve(cmd *cobra.Command, settings config.Settings) transfer.ReencodeOptions {
	out := transfer.ReencodeOptionsFromSettings(settings)
	if cmd.Flags().Changed("reencode") {
		out.Enabled = f.reencode
	}
	if f.noReencode {
		out.Enabled = false
	}
	if cmd.Flags().Changed("skip-same-codec") {
		out.DisableSkipSameCodec = !f.skipSameCodec
	}
	if cmd.Flags().Changed("skip-codecs") {
		out.SkipCodecs = config.ParseSkipCodecs(f.skipCodecs...)
	}
	if f.forceReencode {
		out.ForceSameCodec = true
	}
	if strings.TrimSpace(f.tempDir) != "" {
		out.TempDir = strings.TrimSpace(f.tempDir)
	}
	if cmd.Flags().Changed("temp-remote") {
		out.TempRemote = strings.TrimSpace(f.tempRemote)
	}
	if cmd.Flags().Changed("http-input") {
		out.HTTPInput = f.httpInput
	}
	if strings.TrimSpace(f.vcodec) != "" {
		out.VideoCodec = strings.TrimSpace(f.vcodec)
	}
	if f.crf >= 0 {
		out.CRF = f.crf
	}
	if strings.TrimSpace(f.preset) != "" {
		out.Preset = strings.TrimSpace(f.preset)
	}
	if f.threads >= 0 {
		out.Threads = f.threads
	}
	if strings.TrimSpace(f.acodec) != "" {
		out.AudioCodec = strings.TrimSpace(f.acodec)
	}
	if strings.TrimSpace(f.extraArgs) != "" {
		out.ExtraArgs = strings.Fields(f.extraArgs)
	}
	return out
}

type cliLayoutFlags struct {
	mkdirs  []string
	renames []string
	unwrap  []string
	wrapAll string
}

func (f *cliLayoutFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringArrayVar(&f.mkdirs, "mkdir", nil, "Criar nova(s) pasta(s) vazia(s) no contêiner/destino (repetível)")
	cmd.Flags().StringArrayVar(&f.renames, "rename", nil, "Renomear pasta no layout: pasta_antiga=novo_nome (repetível)")
	cmd.Flags().StringArrayVar(&f.unwrap, "unwrap", nil, "Remover nível de subpasta no layout (repetível)")
	cmd.Flags().StringVar(&f.wrapAll, "wrap", "", "Agrupar todos os itens sob uma pasta raiz comum")
}

func (f cliLayoutFlags) apply(targets []string) ([]string, error) {
	out := append([]string(nil), targets...)
	for _, dir := range f.mkdirs {
		out, _ = paths.LayoutCreateFolder(out, dir)
	}
	for _, spec := range f.renames {
		oldDir, newName, err := paths.ParseRenameSpec(spec)
		if err != nil {
			return nil, err
		}
		out, _ = paths.LayoutRenameFolder(out, oldDir, newName)
	}
	for _, uw := range f.unwrap {
		out, _ = paths.LayoutUnwrapFolder(out, uw)
	}
	if strings.TrimSpace(f.wrapAll) != "" {
		out, _ = paths.LayoutWrapAll(out, f.wrapAll)
	}
	return out, nil
}

// --- Download command ---

func newDownloadCmd() *cobra.Command {
	var (
		listFile      string
		outDir        string
		threads       int
		concurrency   int
		seedRatio     float64
		force         bool
		whatFits      bool
		askPassword   bool
		passwordStdin bool
		extras        cliExtrasFlags
		reencFlags    cliReencodeFlags
		layoutFlags   cliLayoutFlags
	)
	cmd := &cobra.Command{
		Use:   "download [caminhos...]",
		Short: "Baixa pastas/arquivos preservando a primeira pasta comum no topo",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			targets, err := collectTargets(args, listFile)
			if err != nil {
				return err
			}
			targets, err = layoutFlags.apply(targets)
			if err != nil {
				return err
			}
			tg := paths.PartitionAllTargets(targets)
			anitsuT, localT, remoteT, nyaaT, emptyDirs := tg.Anitsu, tg.Locals, tg.Remotes, tg.Nyaas, tg.EmptyDirs

			var (
				client   *anitsu.Client
				settings config.Settings
			)
			if len(anitsuT) > 0 {
				client, settings, err = requireClientForTargets(ctx, anitsuT)
				if err != nil {
					return err
				}
			} else {
				settings, err = config.Load()
				if err != nil {
					return err
				}
				if _, wantOST := extras.resolve(cmd, settings); wantOST {
					client = tryOptionalAnitsuClient(ctx)
				}
			}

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
			if client == nil && includeOST && len(nyaaT) > 0 {
				if c, _, cerr := requireClient(ctx); cerr == nil {
					client = c
				}
			}
			effSeedRatio := settings.TorrentSeedRatio
			if cmd.Flags().Changed("seed-ratio") {
				effSeedRatio = seedRatio
			}

			if len(localT) > 0 || len(remoteT) > 0 || len(nyaaT) > 0 || len(emptyDirs) > 0 || tg.HasCustomLayout() {
				var remotePass string
				if len(remoteT) > 0 {
					remotePass, err = config.ResolvePassword(settings, config.PasswordOptions{
						AskInteractive: askPassword,
						FromStdin:      passwordStdin,
						PromptLabel:    "Senha do contêiner (.tar.enc)",
					})
					if err != nil {
						return err
					}
				}
				var catEntries []catalog.Entry
				if includeCovers || includeOST {
					catEntries = loadCombinedCatalogForTargets(ctx, targets, false, nil)
				}
				renderer := NewProgressRenderer(os.Stderr)
				tracker := transfer.NewTracker("Download", renderer.Update)
				err = archive.DownloadMixed(ctx, client, targets, archive.MixedDownloadOptions{
					DestDir:          outDir,
					RemotePassword:   remotePass,
					IncludeCovers:    includeCovers,
					IncludeOST:       includeOST,
					Force:            force,
					Threads:          threads,
					Concurrency:      concurrency,
					RcloneBin:        settings.RcloneBin,
					RcloneFlags:      settings.RcloneFlags,
					Reencode:         reenc,
					Catalog:          catEntries,
					NyaaBaseURL:      settings.NyaaBaseURL,
					TorrentSeedRatio: effSeedRatio,
					Tracker:          tracker,
					WhatFits:         whatFits,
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
			}

			fmt.Fprintf(os.Stderr, "Mapeando %d alvo(s) na nuvem...\n", len(targets))
			files, err := client.ResolveTargets(ctx, targets, func(n int) {
				fmt.Fprintf(os.Stderr, "\rItens descobertos: %d", n)
			})
			fmt.Fprintln(os.Stderr)
			if err != nil {
				return err
			}
			if len(files) == 0 {
				return errors.New("nenhum arquivo encontrado nos caminhos informados")
			}

			var catEntries []catalog.Entry
			if includeCovers || includeOST {
				catEntries = loadCombinedCatalogForTargets(ctx, targets, false, nil)
			}
			plan := transfer.BuildPlanWithExtras(ctx, files, transfer.PlanExtrasOptions{
				Client:        client,
				Catalog:       catEntries,
				IncludeCovers: includeCovers,
				IncludeOST:    includeOST,
				OnStatus: func(s string) {
					fmt.Fprintln(os.Stderr, s)
				},
			})

			fmt.Fprintf(os.Stderr, "Pasta raiz preservada: %s (%d arquivo(s))\n", nonEmpty(plan.CommonDirName, "(raiz)"), len(plan.Items))

			renderer := NewProgressRenderer(os.Stderr)
			tracker := transfer.NewTracker("Download", renderer.Update)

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
	cmd.Flags().StringVarP(&listFile, "list", "l", "", "Arquivo ou nome de lista de downloads")
	cmd.Flags().StringVarP(&outDir, "out", "o", "", "Diretório de destino local")
	extras.register(cmd)
	reencFlags.register(cmd)
	layoutFlags.register(cmd)
	cmd.Flags().IntVarP(&threads, "threads", "t", 0, "Conexões HTTP Range por arquivo")
	cmd.Flags().IntVarP(&concurrency, "concurrency", "c", 0, "Arquivos simultâneos")
	cmd.Flags().BoolVar(&force, "force", false, "Sobrescrever arquivos já existentes")
	cmd.Flags().BoolVar(&whatFits, "what-fits", false, whatFitsUsage)
	cmd.Flags().Float64Var(&seedRatio, "seed-ratio", 0, "Seed ratio para torrents (Nyaa/AnimeTosho; 0 = parar; -1 = contínuo)")
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, "Perguntar senha interativamente p/ itens remotos")
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "Ler senha via stdin p/ itens remotos")
	return cmd
}

const whatFitsUsage = "Se não couber tudo no disco, trazer os arquivos que couberem (sem isto, nenhum vem)"

// hintWhatFits adds to err, if it is that not everything fits, what can be
// done about it.
func hintWhatFits(err error, given bool) error {
	var full *transfer.NoRoomError
	if errors.As(err, &full) && !given {
		return fmt.Errorf("%w. Com --what-fits vem o que couber", err)
	}
	return err
}

// --- Stream command ---

func newStreamCmd() *cobra.Command {
	var (
		listFile       string
		perEntry       bool
		containerName  string
		remoteDir      string
		threads        int
		chunkMB        int
		ramMB          int
		driveChunkSize string
		rcloneFlags    []string
		askPassword    bool
		passwordStdin  bool
		ifExists       ifExistsFlags
		flat           bool
		stageFirst     bool
		extras         cliExtrasFlags
		reencFlags     cliReencodeFlags
		layoutFlags    cliLayoutFlags
	)
	cmd := &cobra.Command{
		Use:   "stream [caminhos...]",
		Short: "Transmite direto para Google Drive em .tar.enc (OpenSSL AES-256-CBC) via rclone sem gravar em disco",
		RunE: func(cmd *cobra.Command, args []string) error {
			policy, err := ifExists.resolve(cmd)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			targets, err := collectTargets(args, listFile)
			if err != nil {
				return err
			}
			targets, err = layoutFlags.apply(targets)
			if err != nil {
				return err
			}
			anitsuAll, _, _ := paths.PartitionTargets(targets)
			var (
				client   *anitsu.Client
				settings config.Settings
			)
			if len(anitsuAll) > 0 {
				client, settings, err = requireClientForTargets(ctx, anitsuAll)
				if err != nil {
					return err
				}
			} else {
				settings, err = config.Load()
				if err != nil {
					return err
				}
				if _, wantOST := extras.resolve(cmd, settings); wantOST {
					client = tryOptionalAnitsuClient(ctx)
				}
			}

			remoteChosen := strings.TrimSpace(remoteDir) != ""
			if !remoteChosen {
				remoteDir = settings.DefaultRemote
			}
			if strings.TrimSpace(remoteDir) == "" {
				return errors.New("nenhum caminho remoto informado (use --remote ou configure `anicli config set default_remote gdrive:pasta`)")
			}

			pass, err := config.ResolvePassword(settings, config.PasswordOptions{
				AskInteractive: askPassword,
				FromStdin:      passwordStdin,
				PromptLabel:    "Senha do contêiner (.tar.enc)",
			})
			if err != nil {
				return err
			}

			if threads <= 0 {
				threads = settings.Threads
			}
			if chunkMB <= 0 {
				chunkMB = settings.ChunkSizeMB
			}
			if ramMB <= 0 {
				ramMB = settings.RAMBufferMB
			}
			if strings.TrimSpace(driveChunkSize) == "" {
				driveChunkSize = settings.DriveChunkSize
			}
			extraFlags := append([]string(nil), settings.RcloneFlags...)
			extraFlags = append(extraFlags, rcloneFlags...)

			includeCovers, includeOST := extras.resolve(cmd, settings)
			reenc := reencFlags.resolve(cmd, settings)

			var catEntries []catalog.Entry
			if includeCovers || includeOST {
				catEntries = loadCombinedCatalogForTargets(ctx, targets, false, nil)
			}

			// Decide batches: single combined container (default) or one per entry (--per-entry).
			var batches [][]string
			if perEntry && len(targets) > 1 {
				for _, t := range targets {
					batches = append(batches, []string{t})
				}
			} else {
				batches = [][]string{targets}
			}

			for idx, batch := range batches {
				if len(batches) > 1 {
					fmt.Fprintf(os.Stderr, "\n[%d/%d] Preparando: %s\n", idx+1, len(batches), batch[0])
				}

				tgBatch := paths.PartitionAllTargets(batch)
				localPart, remPart, nyaaPart := tgBatch.Locals, tgBatch.Remotes, tgBatch.Nyaas
				cName := containerName
				if perEntry && len(batches) > 1 {
					cName = "" // each entry uses its own LCA dir name
				}

				var res transfer.StreamResult
				if len(localPart) > 0 || len(remPart) > 0 || len(nyaaPart) > 0 || tgBatch.HasCustomLayout() {
					if client == nil && includeOST && len(nyaaPart) > 0 {
						if c, _, cerr := requireClient(ctx); cerr == nil {
							client = c
						}
					}
					fmt.Fprintf(os.Stderr, "Preparando transmissão mista (%d alvo(s))...\n", len(batch))
					renderer := NewProgressRenderer(os.Stderr)
					tracker := transfer.NewTracker(nonEmpty(cName, "Stream"), renderer.Update)
					res, err = archive.StreamMixed(ctx, client, batch, archive.MixedStreamOptions{
						StreamOptions: transfer.StreamOptions{
							RemoteDir:      remoteDir,
							RemoteChosen:   remoteChosen,
							ContainerName:  cName,
							Flat:           flat,
							Password:       pass,
							Threads:        threads,
							ChunkSizeMB:    chunkMB,
							RAMBufferMB:    ramMB,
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
						NyaaBaseURL:    settings.NyaaBaseURL,
						NyaaStageFirst: stageFirst,
					})
					renderer.Finish(tracker.Snapshot())
				} else {
					if len(batches) == 1 {
						fmt.Fprintf(os.Stderr, "Mapeando %d alvo(s) na nuvem...\n", len(batch))
					}

					files, rerr := client.ResolveTargets(ctx, batch, func(n int) {
						fmt.Fprintf(os.Stderr, "\rItens descobertos: %d", n)
					})
					fmt.Fprintln(os.Stderr)
					if rerr != nil {
						return rerr
					}
					if len(files) == 0 {
						fmt.Fprintf(os.Stderr, "Aviso: nenhum arquivo em %v (pulado)\n", batch)
						continue
					}

					plan := transfer.BuildPlanWithExtras(ctx, files, transfer.PlanExtrasOptions{
						Client:        client,
						Catalog:       catEntries,
						IncludeCovers: includeCovers,
						IncludeOST:    includeOST,
						OnStatus: func(s string) {
							fmt.Fprintln(os.Stderr, s)
						},
					})

					finalContainer := paths.ContainerFilename(cName, plan.DefaultContainerName())
					fmt.Fprintf(os.Stderr, "Contêiner: %s | Pasta interna: %s/ | %d arquivo(s)\n",
						finalContainer, nonEmpty(plan.CommonDirName, "."), len(plan.Items))

					renderer := NewProgressRenderer(os.Stderr)
					tracker := transfer.NewTracker(finalContainer, renderer.Update)

					res, err = archive.Upload(ctx, client, plan, transfer.StreamOptions{
						RemoteDir:      remoteDir,
						RemoteChosen:   remoteChosen,
						ContainerName:  cName,
						Flat:           flat,
						Password:       pass,
						Threads:        threads,
						ChunkSizeMB:    chunkMB,
						RAMBufferMB:    ramMB,
						DriveChunkSize: driveChunkSize,
						RcloneBin:      settings.RcloneBin,
						RcloneFlags:    extraFlags,
						Reencode:       reenc,
						Tracker:        tracker,
					}, policy)
					renderer.Finish(tracker.Snapshot())
				}
				if err != nil {
					return err
				}
				printUpload(res)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&listFile, "list", "l", "", "Arquivo ou nome de lista de downloads")
	cmd.Flags().BoolVar(&perEntry, "per-entry", false, "Gerar um contêiner .tar.enc separado para cada item da lista")
	cmd.Flags().StringVarP(&containerName, "container", "n", "", "Nome do contêiner (padrão: nome do anime)")
	cmd.Flags().StringVarP(&remoteDir, "remote", "r", "", "Destino rclone (ex.: gdrive:Animes)")
	extras.register(cmd)
	reencFlags.register(cmd)
	layoutFlags.register(cmd)
	cmd.Flags().IntVarP(&threads, "threads", "t", 0, "Conexões HTTP Range paralelas alimentando o buffer RAM")
	cmd.Flags().IntVar(&chunkMB, "chunk-mb", 0, "Tamanho do bloco HTTP Range em MiB")
	cmd.Flags().IntVar(&ramMB, "ram-mb", 0, "Limite do buffer em RAM em MiB (zero disco)")
	cmd.Flags().StringVar(&driveChunkSize, "drive-chunk-size", "", "Tamanho de chunk Google Drive do rclone (ex.: 64M)")
	cmd.Flags().StringArrayVar(&rcloneFlags, "rclone-flag", nil, "Flag extra repassada ao rclone rcat (repetível)")
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, "Ignorar env/padrão e perguntar a senha interativamente")
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "Ler a senha da primeira linha do stdin")
	ifExists.register(cmd)
	cmd.Flags().BoolVar(&flat, "flat", false, "Enviar direto na pasta remota sem criar subpasta Anitsu (0-9 / Letra X)")
	cmd.Flags().BoolVar(&stageFirst, "stage-first", false, "Para torrents (Nyaa/AnimeTosho): baixar peças completas em temp_dir antes de enviar")
	return cmd
}

// --- Upload local directories/files command ---

func newUploadCmd() *cobra.Command {
	var (
		perEntry       bool
		containerName  string
		remoteDir      string
		driveChunkSize string
		rcloneFlags    []string
		askPassword    bool
		passwordStdin  bool
		ifExists       ifExistsFlags
		flat           bool
		stageFirst     bool
		reencFlags     cliReencodeFlags
		layoutFlags    cliLayoutFlags
	)
	cmd := &cobra.Command{
		Use:   "upload <caminhos-locais...>",
		Short: "Empacota e envia pastas/arquivos locais para o remoto em .tar.enc (AES-256-CBC via rclone)",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			policy, err := ifExists.resolve(cmd)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			settings, _ := config.Load()

			remoteChosen := strings.TrimSpace(remoteDir) != ""
			if !remoteChosen {
				remoteDir = settings.DefaultRemote
			}
			if strings.TrimSpace(remoteDir) == "" {
				return errors.New("nenhum caminho remoto informado (use --remote ou configure `anicli config set default_remote gdrive:pasta`)")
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
			reenc := reencFlags.resolve(cmd, settings)

			var batches [][]string
			if perEntry && len(args) > 1 {
				for _, t := range args {
					batches = append(batches, []string{t})
				}
			} else {
				batches = [][]string{args}
			}

			for idx, batch := range batches {
				cName := containerName
				if perEntry && len(batches) > 1 {
					cName = ""
				}
				rawTargets := make([]string, 0, len(batch))
				for _, b := range batch {
					pt := paths.ParseTarget(b)
					switch pt.Kind {
					case paths.TargetLocal, paths.TargetDir:
						rawTargets = append(rawTargets, pt.Raw)
					default:
						formatted := paths.FormatLocalTarget(pt.AnitsuPath)
						if formatted != "" && pt.DestOverride != "" {
							formatted += " => " + pt.DestOverride
						}
						if formatted != "" {
							rawTargets = append(rawTargets, formatted)
						}
					}
				}
				rawTargets, lerr := layoutFlags.apply(rawTargets)
				if lerr != nil {
					return lerr
				}
				tgBatch := paths.PartitionAllTargets(rawTargets)
				var res transfer.StreamResult
				if tgBatch.HasCustomLayout() {
					tree := paths.BuildLayoutTree(rawTargets)
					finalContainer := paths.ContainerFilename(cName, tree.ContainerName)
					fmt.Fprintf(os.Stderr, "Contêiner personalizado: %s | %d item(ns)\n", finalContainer, len(rawTargets))
					renderer := NewProgressRenderer(os.Stderr)
					tracker := transfer.NewTracker(finalContainer, renderer.Update)
					res, err = archive.StreamMixed(ctx, nil, rawTargets, archive.MixedStreamOptions{
						StreamOptions: transfer.StreamOptions{
							RemoteDir:      remoteDir,
							RemoteChosen:   remoteChosen,
							ContainerName:  cName,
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
						IfExists: policy,
					})
					renderer.Finish(tracker.Snapshot())
				} else {
					plan, perr := transfer.BuildLocalPlan(batch)
					if perr != nil {
						return perr
					}
					finalContainer := paths.ContainerFilename(cName, plan.DefaultContainerName())
					if len(batches) > 1 {
						fmt.Fprintf(os.Stderr, "\n[%d/%d] Enviando: %s (%d arquivo(s))\n", idx+1, len(batches), finalContainer, len(plan.Items))
					} else {
						fmt.Fprintf(os.Stderr, "Contêiner: %s | Pasta interna: %s/ | %d arquivo(s)\n",
							finalContainer, nonEmpty(plan.CommonDirName, "."), len(plan.Items))
					}

					renderer := NewProgressRenderer(os.Stderr)
					tracker := transfer.NewTracker(finalContainer, renderer.Update)

					res, err = archive.Upload(ctx, nil, plan, transfer.StreamOptions{
						RemoteDir:      remoteDir,
						RemoteChosen:   remoteChosen,
						ContainerName:  cName,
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
					}, policy)
					renderer.Finish(tracker.Snapshot())
				}
				if err != nil {
					return err
				}
				printUpload(res)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&perEntry, "per-entry", false, "Gerar um contêiner .tar.enc separado para cada argumento")
	cmd.Flags().StringVarP(&containerName, "container", "n", "", "Nome do contêiner (padrão: nome do anime)")
	cmd.Flags().StringVarP(&remoteDir, "remote", "r", "", "Destino rclone (ex.: gdrive:Animes)")
	reencFlags.register(cmd)
	layoutFlags.register(cmd)
	cmd.Flags().StringVar(&driveChunkSize, "drive-chunk-size", "", "Tamanho de chunk Google Drive do rclone (ex.: 64M)")
	cmd.Flags().StringArrayVar(&rcloneFlags, "rclone-flag", nil, "Flag extra repassada ao rclone rcat (repetível)")
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, "Perguntar a senha interativamente")
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "Ler a senha da primeira linha do stdin")
	ifExists.register(cmd)
	cmd.Flags().BoolVar(&flat, "flat", false, "Enviar direto na pasta remota sem criar subpasta Anitsu (0-9 / Letra X)")
	cmd.Flags().BoolVar(&stageFirst, "stage-first", false, "Para torrents (Nyaa/AnimeTosho): baixar peças completas em temp_dir antes de enviar")
	return cmd
}

// --- Covers standalone command ---

func newCoversCmd() *cobra.Command {
	var (
		listFile string
		outDir   string
		refresh  bool
	)
	cmd := &cobra.Command{
		Use:   "covers [caminhos...]",
		Short: "Baixa apenas as capas (cover.jpg) para Anitsu, World Cloud, Nyaa/AnimeTosho, local ou remoto (.tar.enc / rclone)",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			settings, _ := config.Load()
			targets, err := collectTargets(args, listFile)
			if err != nil {
				return err
			}
			if outDir == "" {
				outDir = settings.DownloadDir
			}
			entries := loadCombinedCatalogForTargets(ctx, targets, refresh, nil)
			if len(entries) == 0 {
				return errors.New("nenhum catálogo disponível para buscar capas")
			}
			saved, err := transfer.DownloadCoversOnly(ctx, targets, entries, outDir, func(done, total int, name string) {
				fmt.Fprintf(os.Stderr, "\rCapas [%d/%d] %s", done, total, truncateStr(name, 40))
			})
			fmt.Fprintln(os.Stderr)
			if err != nil {
				return err
			}
			fmt.Printf("%d capa(s) salva(s) em %s.\n", saved, outDir)
			return nil
		},
	}
	cmd.Flags().StringVarP(&listFile, "list", "l", "", "Lista de caminhos remotos")
	cmd.Flags().StringVarP(&outDir, "out", "o", "", "Pasta de destino local")
	cmd.Flags().BoolVar(&refresh, "refresh", false, "Atualizar catálogo antes de baixar capas")
	return cmd
}

// --- Lists management command ---

func newListCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "Cria, edita e gerencia listas de download em texto simples",
	}

	cmd.AddCommand(
		&cobra.Command{
			Use:   "ls",
			Short: "Lista todas as listas salvas",
			RunE: func(cmd *cobra.Command, args []string) error {
				saved, err := lists.ListSaved()
				if err != nil {
					return err
				}
				if len(saved) == 0 {
					fmt.Printf("Nenhuma lista salva em %s.\n", config.ListsDir())
					return nil
				}
				for _, l := range saved {
					fmt.Printf("  %-24s %3d item(ns)  %s\n", l.Name, l.Count, l.Modified.Format("02/01 15:04"))
				}
				return nil
			},
		},
		&cobra.Command{
			Use:   "create <nome-ou-arquivo> [caminhos...]",
			Short: "Cria ou sobrescreve uma lista de downloads",
			Args:  cobra.MinimumNArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				p, err := lists.Save(args[0], args[1:])
				if err != nil {
					return err
				}
				fmt.Printf("Lista salva em %s (%d item(ns)).\n", p, len(args[1:]))
				return nil
			},
		},
		&cobra.Command{
			Use:   "add <nome-ou-arquivo> <caminhos...>",
			Short: "Adiciona caminhos remotos a uma lista",
			Args:  cobra.MinimumNArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				p, count, err := lists.Add(args[0], args[1:])
				if err != nil {
					return err
				}
				fmt.Printf("Lista atualizada: %s (%d item(ns) no total).\n", p, count)
				return nil
			},
		},
		&cobra.Command{
			Use:   "remove <nome-ou-arquivo> <caminhos...>",
			Short: "Remove caminhos remotos de uma lista",
			Args:  cobra.MinimumNArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				n, err := lists.Remove(args[0], args[1:])
				if err != nil {
					return err
				}
				fmt.Printf("%d item(ns) removido(s).\n", n)
				return nil
			},
		},
		&cobra.Command{
			Use:   "show <nome-ou-arquivo>",
			Short: "Exibe o conteúdo de uma lista",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				items, err := lists.Load(args[0])
				if err != nil {
					return err
				}
				for i, it := range items {
					fmt.Printf("%3d. %s\n", i+1, it)
				}
				return nil
			},
		},
		&cobra.Command{
			Use:   "delete <nome-ou-arquivo>",
			Short: "Exclui uma lista salva",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				if err := lists.Delete(args[0]); err != nil {
					return err
				}
				fmt.Println("Lista excluída.")
				return nil
			},
		},
	)

	var importMerge bool
	impCmd := &cobra.Command{
		Use:   "import <arquivo-origem> [nome-destino]",
		Short: "Importa uma lista externa (.txt/.list) para as listas salvas",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			destName := ""
			if len(args) > 1 {
				destName = args[1]
			}
			savedPath, count, err := lists.Import(args[0], destName, importMerge)
			if err != nil {
				return err
			}
			fmt.Printf("Lista importada em %s (%d item(ns)).\n", savedPath, count)
			return nil
		},
	}
	impCmd.Flags().BoolVar(&importMerge, "merge", false, "Mesclar com a lista existente ao invés de sobrescrever")

	expCmd := &cobra.Command{
		Use:   "export <nome-ou-lista> <arquivo-destino|->",
		Short: "Exporta uma lista salva para arquivo texto simples (ou stdout com '-')",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if args[1] == "-" {
				_, err := lists.ExportToWriter(args[0], os.Stdout)
				return err
			}
			written, count, err := lists.Export(args[0], args[1])
			if err != nil {
				return err
			}
			fmt.Printf("Lista exportada em %s (%d item(ns)).\n", written, count)
			return nil
		},
	}
	cmd.AddCommand(impCmd, expCmd)
	return cmd
}

// --- Decrypt command ---

func newDecryptCmd() *cobra.Command {
	var (
		outDir        string
		toStdout      bool
		listOnly      bool
		only          []string
		force         bool
		whatFits      bool
		askPassword   bool
		passwordStdin bool
	)
	cmd := &cobra.Command{
		Use:   "decrypt <arquivo.tar.enc | ->",
		Short: "Descriptografa, inspeciona (--list) ou extrai total/parcialmente (--only) um contêiner .tar.enc",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			settings, _ := config.Load()

			inputPath := args[0]
			if inputPath == "-" && passwordStdin {
				return errors.New("não é possível usar `--password-stdin` junto com entrada `-` (stdin); use ANICLI_PASSWORD ou senha padrão")
			}
			if inputPath == "-" && (listOnly || len(only) > 0) {
				return errors.New("`--list` e `--only` requerem um arquivo local ou remoto (não `-` stdin)")
			}

			pass, err := config.ResolvePassword(settings, config.PasswordOptions{
				AskInteractive: askPassword,
				FromStdin:      passwordStdin,
				PromptLabel:    "Senha para descriptografar",
			})
			if err != nil {
				return err
			}

			if listOnly {
				idx, err := archive.Peek(ctx, inputPath, archive.PeekOptions{
					Password:    pass,
					RcloneBin:   settings.RcloneBin,
					RcloneFlags: settings.RcloneFlags,
				})
				if err != nil {
					return err
				}
				entries := idx.Entries
				if len(only) > 0 {
					entries = archive.FilterEntries(entries, only)
				}
				var files int
				var totalBytes int64
				for _, e := range entries {
					if e.IsDir {
						continue
					}
					files++
					totalBytes += e.Size
					fmt.Printf("  %10s  %s\n", transfer.FormatBytes(e.Size), e.Path)
				}
				fmt.Printf("Total: %d arquivo(s), %s (contêiner %s)\n", files, transfer.FormatBytes(totalBytes), transfer.FormatBytes(idx.TotalCipherSize()))
				for _, w := range idx.Warnings {
					fmt.Fprintln(os.Stderr, "Aviso: "+w)
				}
				return nil
			}

			inParts := false // a container with files added later
			if _, serr := os.Stat(inputPath); serr == nil && !toStdout {
				parts, err := archive.ContainerParts(ctx, inputPath, settings.RcloneBin, settings.RcloneFlags)
				if err != nil {
					return err
				}
				inParts = len(parts) > 0
			}
			if outDir == "" {
				outDir = "."
			}
			// What fits, or whether all does once it replaces what is there,
			// takes knowing the files.
			tight := false
			if info, serr := os.Stat(inputPath); serr == nil && !toStdout {
				tight = whatFits || !transfer.RoomAt(outDir).Fits(info.Size())
			}
			if len(only) > 0 || inParts || tight {
				pr := NewProgressRenderer(os.Stderr)
				tracker := transfer.NewTracker(filepath.Base(inputPath), pr.Update)
				res, err := archive.Restore(ctx, inputPath, archive.RestoreOptions{
					DestDir:     outDir,
					Password:    pass,
					SelectPaths: only,
					Force:       force || len(only) == 0 && !whatFits,
					RcloneBin:   settings.RcloneBin,
					RcloneFlags: settings.RcloneFlags,
					Tracker:     tracker,
					WhatFits:    whatFits,
				})
				snap := tracker.Snapshot()
				pr.Finish(snap)
				if err != nil {
					return hintWhatFits(err, whatFits)
				}
				kind := "Extração parcial concluída"
				if len(only) == 0 {
					kind = "Extração concluída"
				}
				fmt.Printf("%s: %d arquivo(s) (%s em %s • média %s) em %s.\n",
					kind,
					res.Files,
					transfer.FormatBytes(res.Bytes),
					transfer.FormatElapsed(res.Duration),
					transfer.FormatSpeed(snap.AvgSpeedBPS),
					res.DestDir,
				)
				return nil
			}

			var src io.Reader
			if inputPath == "-" {
				src = os.Stdin
			} else {
				f, err := os.Open(inputPath)
				if err != nil {
					return err
				}
				defer f.Close()
				src = f
			}

			if toStdout {
				n, err := crypto.DecryptStream(ctx, src, os.Stdout, pass)
				if err != nil {
					return err
				}
				fmt.Fprintf(os.Stderr, "Descriptografados %s para stdout.\n", transfer.FormatBytes(n))
				return nil
			}

			stats, err := crypto.DecryptAndExtractTar(ctx, src, pass, outDir, func(name string, size int64) {
				fmt.Fprintf(os.Stderr, "  extraído: %s (%s)\n", name, transfer.FormatBytes(size))
			})
			if err != nil {
				return err
			}
			absOut, _ := filepath.Abs(outDir)
			fmt.Printf("Extração concluída: %d arquivo(s), %s em %s.\n", stats.Files, transfer.FormatBytes(stats.Bytes), absOut)
			return nil
		},
	}
	cmd.Flags().StringVarP(&outDir, "out", "o", ".", "Diretório de saída para extração do tar")
	cmd.Flags().BoolVar(&toStdout, "to-stdout", false, "Gravar o fluxo tar descriptografado direto no stdout")
	cmd.Flags().BoolVarP(&listOnly, "list", "l", false, "Listar conteúdo do .tar.enc sem extrair (acesso aleatório)")
	cmd.Flags().StringArrayVar(&only, "only", nil, "Extrair/filtrar apenas caminhos, pastas ou globs específicos (repetível)")
	cmd.Flags().BoolVar(&force, "force", false, "Sobrescrever arquivos já existentes (com --only)")
	cmd.Flags().BoolVar(&whatFits, "what-fits", false, whatFitsUsage)
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, "Perguntar a senha interativamente")
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "Ler a senha da primeira linha do stdin")
	return cmd
}

// --- Config command ---

func newConfigCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Visualiza e altera configurações, remoto padrão e senha padrão",
	}

	cmd.AddCommand(
		&cobra.Command{
			Use:   "path",
			Short: "Mostra os caminhos dos arquivos de configuração e dados",
			Run: func(cmd *cobra.Command, args []string) {
				fmt.Printf("Configuração: %s\n", config.SettingsPath())
				fmt.Printf("Sessão:       %s\n", config.SessionPath())
				fmt.Printf("Listas:       %s\n", config.ListsDir())
				fmt.Printf("Cache:        %s\n", config.CacheDir())
			},
		},
		&cobra.Command{
			Use:   "show",
			Short: "Exibe todas as configurações atuais",
			RunE: func(cmd *cobra.Command, args []string) error {
				s, err := config.Load()
				if err != nil {
					return err
				}
				passMask := "(não definida)"
				if s.DefaultPassword != "" {
					passMask = "******** (salva em 0600)"
				}
				fmt.Printf("download_dir     = %s\n", s.DownloadDir)
				fmt.Printf("temp_dir         = %s\n", nonEmpty(s.TempDir, "(automática — maior disco)"))
				fmt.Printf("temp_remote      = %s\n", nonEmpty(s.TempRemote, "(desativado)"))
				fmt.Printf("mux_tag          = %s\n", nonEmpty(s.MuxTag, "(sem tag)"))
				fmt.Printf("default_remote   = %s\n", nonEmpty(s.DefaultRemote, "(não definido)"))
				fmt.Printf("extra_remotes    = %s\n", nonEmpty(strings.Join(s.ExtraRemotes, ", "), "(nenhum — veja `anicli remotes`)"))
				syncDisplay := s.SyncRemote
				if syncDisplay == "" && s.DefaultRemote != "" {
					syncDisplay = transfer.JoinRclonePath(s.DefaultRemote, ".anicli") + " (auto)"
				}
				fmt.Printf("sync_remote      = %s\n", nonEmpty(syncDisplay, "(não definido)"))
				fmt.Printf("default_password = %s\n", passMask)
				fmt.Printf("include_covers    = %v\n", s.IncludeCovers)
				fmt.Printf("show_covers       = %v\n", s.ShowCovers)
				fmt.Printf("player_first      = %v\n", s.PlayerFirst)
				fmt.Printf("sound             = %v\n", s.Sound)
				fmt.Printf("auto_sync         = %v\n", s.AutoSync)
				fmt.Printf("cover_half_blocks = %v\n", s.CoverHalfBlocks)
				coverGraphics, _ := config.NormalizeCoverGraphics(s.CoverGraphics)
				fmt.Printf("cover_graphics    = %s\n", coverGraphics)
				fmt.Printf("include_ost       = %v\n", s.IncludeOST)
				fmt.Printf("ffmpeg_reencode        = %v\n", s.FFmpegReencode)
				fmt.Printf("ffmpeg_http_input      = %v\n", s.FFmpegHTTPInput)
				fmt.Printf("ffmpeg_skip_same_codec = %v\n", s.FFmpegSkipSameCodec)
				fmt.Printf("ffmpeg_skip_codecs     = %s\n", nonEmpty(config.FormatSkipCodecs(s.FFmpegSkipCodecs), "(nenhum)"))
				fmt.Printf("ffmpeg_bin             = %s\n", s.FFmpegBin)
				fmt.Printf("ffmpeg_codec      = %s\n", s.FFmpegCodec)
				fmt.Printf("ffmpeg_crf        = %d\n", s.FFmpegCRF)
				fmt.Printf("ffmpeg_preset     = %s\n", s.FFmpegPreset)
				fmt.Printf("ffmpeg_threads    = %d\n", s.FFmpegThreads)
				fmt.Printf("ffmpeg_audio      = %s\n", s.FFmpegAudio)
				fmt.Printf("ffmpeg_extra_args = %s\n", s.FFmpegExtraArgs)
				fmt.Printf("threads          = %d\n", s.Threads)
				fmt.Printf("concurrency      = %d\n", s.Concurrency)
				fmt.Printf("chunk_size_mb    = %d\n", s.ChunkSizeMB)
				fmt.Printf("ram_buffer_mb    = %d\n", s.RAMBufferMB)
				fmt.Printf("drive_chunk_size = %s\n", s.DriveChunkSize)
				fmt.Printf("rclone_bin       = %s\n", s.RcloneBin)
				fmt.Printf("rclone_flags     = %s\n", strings.Join(s.RcloneFlags, " "))
				fmt.Printf("base_url           = %s\n", s.BaseURL)
				fmt.Printf("nyaa_base_url      = %s\n", s.NyaaBaseURL)
				fmt.Printf("nyaa_category      = %s\n", s.NyaaCategory)
				fmt.Printf("nyaa_filter        = %s\n", s.NyaaFilter)
				fmt.Printf("torrent_seed_ratio = %.2f\n", s.TorrentSeedRatio)
				malIDMask := "(não definido)"
				if s.EffectiveMALClientID() != "" {
					malIDMask = "configurado"
				}
				fmt.Printf("mal_client_id    = %s\n", malIDMask)
				fmt.Printf("mal_redirect_uri = %s\n", s.MALRedirectURI)
				fmt.Printf("player_cmd       = %s\n", nonEmpty(s.PlayerCmd, "auto"))
				fmt.Printf("player_bind      = %s\n", nonEmpty(s.PlayerBind, "(somente este dispositivo)"))
				playerPort := "(aleatória)"
				if s.PlayerPort > 0 {
					playerPort = strconv.Itoa(s.PlayerPort)
				}
				fmt.Printf("player_port      = %s\n", playerPort)
				fmt.Printf("player_share_ip  = %s\n", nonEmpty(player.ShareAddr{IP: s.PlayerShareIP, Iface: s.PlayerShareIface}.String(), "auto (rota padrão)"))
				libPort := library.DefaultPort
				if s.LibraryPort > 0 {
					libPort = s.LibraryPort
				}
				fmt.Printf("library_enabled  = %v\n", s.LibraryEnabled)
				fmt.Printf("library_port     = %d\n", libPort)
				fmt.Printf("library_password = %s\n", nonEmpty(s.LibraryPassword, "(criada ao ligar a biblioteca)"))
				return nil
			},
		},
		&cobra.Command{
			Use:   "set <chave> <valor>",
			Short: "Altera uma configuração (ex.: default_remote gdrive:Animes)",
			Args:  cobra.ExactArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				s, err := config.Load()
				if err != nil {
					return err
				}
				key := strings.ToLower(strings.TrimSpace(args[0]))
				val := args[1]
				switch key {
				case "download_dir":
					s.DownloadDir = val
				case "temp_dir":
					s.TempDir = val
				case "temp_remote":
					s.TempRemote = val
				case "mux_tag":
					s.MuxTag = val
				case "default_remote", "remote":
					s.EditDefaultRemote(val)
				case "extra_remotes":
					s.ExtraRemotes = nil
					for r := range strings.SplitSeq(val, ",") {
						if r = strings.TrimSpace(r); r == "" {
							continue
						}
						if err := s.AddRemote(r); err != nil {
							return err
						}
					}
				case "sync_remote", "sync_dir":
					s.SyncRemote = val
				case "default_password", "password":
					s.DefaultPassword = val
				case "include_covers", "covers":
					b, err := strconv.ParseBool(val)
					if err != nil {
						return fmt.Errorf("valor booleano inválido: %w", err)
					}
					s.IncludeCovers = b
				case "show_covers":
					b, err := strconv.ParseBool(val)
					if err != nil {
						return fmt.Errorf("valor booleano inválido: %w", err)
					}
					s.ShowCovers = b
				case "player_first":
					b, err := strconv.ParseBool(val)
					if err != nil {
						return fmt.Errorf("valor booleano inválido: %w", err)
					}
					s.PlayerFirst = b
				case "sound":
					b, err := strconv.ParseBool(val)
					if err != nil {
						return fmt.Errorf("valor booleano inválido: %w", err)
					}
					s.Sound = b
				case "auto_sync":
					b, err := strconv.ParseBool(val)
					if err != nil {
						return fmt.Errorf("valor booleano inválido: %w", err)
					}
					s.AutoSync = b
				case "cover_half_blocks":
					b, err := strconv.ParseBool(val)
					if err != nil {
						return fmt.Errorf("valor booleano inválido: %w", err)
					}
					s.CoverHalfBlocks = b
				case "cover_graphics":
					mode, ok := config.NormalizeCoverGraphics(val)
					if !ok {
						return fmt.Errorf("cover_graphics: use %s", strings.Join(config.CoverGraphicsModes, ", "))
					}
					if mode == "auto" {
						mode = ""
					}
					s.CoverGraphics = mode
				case "include_ost", "ost":
					b, err := strconv.ParseBool(val)
					if err != nil {
						return fmt.Errorf("valor booleano inválido: %w", err)
					}
					s.IncludeOST = b
				case "ffmpeg_reencode", "reencode":
					b, err := strconv.ParseBool(val)
					if err != nil {
						return fmt.Errorf("valor booleano inválido: %w", err)
					}
					s.FFmpegReencode = b
				case "ffmpeg_http_input", "http_input":
					b, err := strconv.ParseBool(val)
					if err != nil {
						return fmt.Errorf("valor booleano inválido: %w", err)
					}
					s.FFmpegHTTPInput = b
				case "ffmpeg_skip_same_codec", "skip_same_codec":
					b, err := strconv.ParseBool(val)
					if err != nil {
						return fmt.Errorf("valor booleano inválido: %w", err)
					}
					s.FFmpegSkipSameCodec = b
				case "ffmpeg_skip_codecs", "skip_codecs", "ffmpeg_skip_codec":
					s.FFmpegSkipCodecs = config.ParseSkipCodecs(val)
				case "ffmpeg_bin":
					s.FFmpegBin = val
				case "ffmpeg_codec", "vcodec":
					s.FFmpegCodec = val
				case "ffmpeg_crf", "crf":
					n, err := strconv.Atoi(val)
					if err != nil {
						return err
					}
					s.FFmpegCRF = n
				case "ffmpeg_preset", "preset":
					s.FFmpegPreset = val
				case "ffmpeg_threads":
					n, err := strconv.Atoi(val)
					if err != nil {
						return err
					}
					s.FFmpegThreads = n
				case "ffmpeg_audio", "acodec":
					s.FFmpegAudio = val
				case "ffmpeg_extra_args", "ffmpeg_args":
					s.FFmpegExtraArgs = val
				case "threads":
					n, err := strconv.Atoi(val)
					if err != nil {
						return err
					}
					s.Threads = n
				case "concurrency":
					n, err := strconv.Atoi(val)
					if err != nil {
						return err
					}
					s.Concurrency = n
				case "chunk_size_mb":
					n, err := strconv.Atoi(val)
					if err != nil {
						return err
					}
					s.ChunkSizeMB = n
				case "ram_buffer_mb":
					n, err := strconv.Atoi(val)
					if err != nil {
						return err
					}
					s.RAMBufferMB = n
				case "drive_chunk_size":
					s.DriveChunkSize = val
				case "rclone_bin":
					s.RcloneBin = val
				case "rclone_flags":
					if strings.TrimSpace(val) == "" {
						s.RcloneFlags = nil
					} else {
						s.RcloneFlags = strings.Fields(val)
					}
				case "base_url":
					s.BaseURL = val
				case "nyaa_base_url", "nyaa_url":
					s.NyaaBaseURL = val
				case "nyaa_category":
					s.NyaaCategory = val
				case "nyaa_filter":
					s.NyaaFilter = val
				case "torrent_seed_ratio", "seed_ratio":
					f, err := strconv.ParseFloat(val, 64)
					if err != nil {
						return fmt.Errorf("valor numérico inválido: %w", err)
					}
					s.TorrentSeedRatio = f
				case "mal_client_id":
					s.MALClientID = val
				case "mal_client_secret":
					s.MALClientSecret = val
				case "mal_redirect_uri":
					s.MALRedirectURI = val
				case "player_cmd", "player":
					s.PlayerCmd = val
				case "player_bind", "bind":
					s.PlayerBind = val
				case "player_port":
					n, err := strconv.Atoi(strings.TrimSpace(val))
					if err != nil || n < 0 || n > 65535 {
						return fmt.Errorf("porta inválida %q (0 = aleatória, 1–65535)", val)
					}
					s.PlayerPort = n
				case "library_enabled", "library":
					b, err := strconv.ParseBool(val)
					if err != nil {
						return fmt.Errorf("valor booleano inválido: %w", err)
					}
					s.LibraryEnabled = b
				case "library_port":
					n, err := strconv.Atoi(strings.TrimSpace(val))
					if err != nil || n < 0 || n > 65535 {
						return fmt.Errorf("porta inválida %q (0 = %d, 1–65535)", val, library.DefaultPort)
					}
					s.LibraryPort = n
				case "library_password":
					if v := strings.TrimSpace(val); v != "" {
						if err := library.CheckPassword(v); err != nil {
							return fmt.Errorf("library_password: %w", err)
						}
					}
					s.LibraryPassword = val
				case "player_share_ip", "share_ip", "ip":
					v := strings.TrimSpace(val)
					if v == "" || strings.EqualFold(v, "auto") {
						s.PlayerShareIP, s.PlayerShareIface = "", ""
						break
					}
					addrs := player.LANAddrs()
					ip, err := resolveShareIP(v, addrs)
					if err != nil {
						return fmt.Errorf("player_share_ip: use auto, um IP ou uma interface ativa (%s)", shareAddrList(addrs))
					}
					s.PlayerShareIP, s.PlayerShareIface = ip, ""
					if i := player.ShareAddrIndex(addrs, ip, ""); i >= 0 {
						s.PlayerShareIface = addrs[i].Iface // keeps the choice when DHCP changes the address
					}
				default:
					return fmt.Errorf("chave desconhecida %q (use `anicli config show` para ver as chaves)", key)
				}
				if err := config.Save(s); err != nil {
					return err
				}
				fmt.Printf("Configuração `%s` atualizada.\n", key)
				return nil
			},
		},
		newSetPasswordCmd(),
		newConfigResetCmd(),
		&cobra.Command{
			Use:   "clear-password",
			Short: "Remove a senha padrão salva na configuração",
			RunE: func(cmd *cobra.Command, args []string) error {
				s, err := config.Load()
				if err != nil {
					return err
				}
				s.DefaultPassword = ""
				if err := config.Save(s); err != nil {
					return err
				}
				fmt.Println("Senha padrão removida.")
				return nil
			},
		},
	)
	return cmd
}

func newConfigResetCmd() *cobra.Command {
	var all bool
	cmd := &cobra.Command{
		Use:   "reset",
		Short: "Restaura os parâmetros de desempenho (ou tudo com --all) para os padrões recomendados",
		RunE: func(cmd *cobra.Command, args []string) error {
			def := config.DefaultSettings()
			if all {
				if err := os.Remove(config.SettingsPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
				if err := config.Save(def); err != nil {
					return err
				}
				fmt.Println("Todas as configurações foram restauradas para o padrão.")
			} else {
				s, err := config.Load()
				if err != nil {
					return err
				}
				s.Threads = def.Threads
				s.Concurrency = def.Concurrency
				s.ChunkSizeMB = def.ChunkSizeMB
				s.RAMBufferMB = def.RAMBufferMB
				s.DriveChunkSize = def.DriveChunkSize
				if err := config.Save(s); err != nil {
					return err
				}
				fmt.Println("Parâmetros de velocidade restaurados para o padrão (conta/remoto/senha preservados):")
			}
			fmt.Printf("  threads          = %d\n", def.Threads)
			fmt.Printf("  concurrency      = %d\n", def.Concurrency)
			fmt.Printf("  chunk_size_mb    = %d\n", def.ChunkSizeMB)
			fmt.Printf("  ram_buffer_mb    = %d\n", def.RAMBufferMB)
			fmt.Printf("  drive_chunk_size = %s\n", def.DriveChunkSize)
			return nil
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "Restaurar todas as configurações (incluindo remoto, pasta e senha padrão)")
	return cmd
}

func newSetPasswordCmd() *cobra.Command {
	var fromStdin bool
	cmd := &cobra.Command{
		Use:   "set-password",
		Short: "Define a senha padrão de criptografia (salva em arquivo 0600)",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := config.Load()
			if err != nil {
				return err
			}
			var pass string
			if fromStdin {
				pass, err = config.ResolvePassword(s, config.PasswordOptions{FromStdin: true})
			} else {
				pass, err = config.PromptPassword("Nova senha padrão", true, os.Stderr)
			}
			if err != nil {
				return err
			}
			s.DefaultPassword = pass
			if err := config.Save(s); err != nil {
				return err
			}
			fmt.Printf("Senha padrão salva com segurança (0600) em %s.\n", config.SettingsPath())
			return nil
		},
	}
	cmd.Flags().BoolVar(&fromStdin, "stdin", false, "Ler a nova senha via stdin")
	return cmd
}

// --- Bench command ---

func newBenchCmd() *cobra.Command {
	var (
		sizeMB      int
		live        bool
		skipOffline bool
		liveMB      int
		uploadMB    int
		liveFile    string
		remoteDir   string
		applyBest   bool
	)
	cmd := &cobra.Command{
		Use:   "bench",
		Short: "Executa benchmarks de velocidade (offline sintético + opcional --live no Anitsu/GDrive)",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			settings, _ := config.Load()

			if !skipOffline || !live {
				fmt.Printf("=== Benchmark Offline (%d MiB sintéticos) ===\n", sizeMB)
				off, err := bench.RunOffline(ctx, sizeMB, settings.RcloneBin, func(step string) {
					fmt.Fprintf(os.Stderr, "› %s\n", step)
				})
				if err != nil {
					return err
				}
				printMeasurements("Criptografia OpenSSL AES-256-CBC", off.CryptoResults)
				printMeasurements("Download paralelo local (WriteAt)", off.DownloadResults)
				printMeasurements("Stream zero-disco (RAM ring -> tar -> AES)", off.StreamResults)
				if off.RcloneResult != nil {
					printMeasurements("Pipeline completo com rclone rcat (local)", []bench.Measurement{*off.RcloneResult})
				}
				fmt.Printf("\nSugestão offline: threads=%d | ram_buffer_mb=%d\n", off.BestThreads, off.BestRAMMB)
			}

			if !live {
				return nil
			}

			effUploadMB := uploadMB
			if effUploadMB <= 0 {
				effUploadMB = liveMB
			}
			fmt.Printf("\n=== Benchmark Live (Download %d MiB / Upload %d MiB) ===\n", liveMB, effUploadMB)
			var client *anitsu.Client
			if liveFile != "" {
				c, _, cerr := requireClient(ctx)
				if cerr != nil {
					fmt.Fprintf(os.Stderr, "Aviso (Anitsu live ignorado): %v\n", cerr)
				} else {
					client = c
				}
			}
			if remoteDir == "" {
				remoteDir = settings.DefaultRemote
			}
			if client == nil && remoteDir == "" {
				return errors.New("para `--live`, informe `--file <caminho_remoto_anitsu>` e/ou `--remote <gdrive:pasta>` (ou configure default_remote)")
			}

			liveRep, err := bench.RunLive(ctx, bench.LiveOptions{
				Client:      client,
				RemoteFile:  liveFile,
				RemoteDir:   remoteDir,
				RcloneBin:   settings.RcloneBin,
				RcloneFlags: settings.RcloneFlags,
				DownloadMB:  liveMB,
				UploadMB:    effUploadMB,
				ChunkSizeMB: settings.ChunkSizeMB,
				OnStep: func(step string) {
					fmt.Fprintf(os.Stderr, "› %s\n", step)
				},
			})
			if err != nil {
				return err
			}
			if len(liveRep.AnitsuResults) > 0 {
				printMeasurements(fmt.Sprintf("Anitsu Download Live (%d MiB)", liveRep.DownloadMB), liveRep.AnitsuResults)
			}
			if len(liveRep.RcloneDriveResults) > 0 {
				printMeasurements(fmt.Sprintf("rclone Upload Live (%d MiB)", liveRep.UploadMB), liveRep.RcloneDriveResults)
			}
			if liveRep.RecommendedThreads > 0 || liveRep.RecommendedChunk != "" {
				recThreads := settings.Threads
				if liveRep.RecommendedThreads > 0 {
					recThreads = liveRep.RecommendedThreads
				}
				recChunk := nonEmpty(liveRep.RecommendedChunk, settings.DriveChunkSize)
				fmt.Printf("\nRecomendação live: threads=%d | drive_chunk_size=%s\n", recThreads, recChunk)
				if applyBest {
					oldThreads := settings.Threads
					oldChunk := settings.DriveChunkSize
					settings.Threads = recThreads
					settings.DriveChunkSize = recChunk
					if err := config.Save(settings); err != nil {
						return err
					}
					fmt.Printf("Aplicado: threads %d -> %d | drive_chunk_size %s -> %s\n", oldThreads, settings.Threads, oldChunk, settings.DriveChunkSize)
					fmt.Println("(Use `anicli config reset` para restaurar os padrões.)")
				}
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&sizeMB, "size-mb", 32, "Tamanho em MiB para o benchmark offline")
	cmd.Flags().BoolVar(&live, "live", false, "Executar também testes reais no Anitsu e/ou Google Drive")
	cmd.Flags().BoolVar(&skipOffline, "skip-offline", false, "Pular o benchmark offline ao rodar `--live`")
	cmd.Flags().IntVar(&liveMB, "live-mb", 64, "Tamanho da amostra em MiB para download/upload live (use 128+ para testar chunks maiores)")
	cmd.Flags().IntVar(&uploadMB, "upload-mb", 0, "Tamanho da amostra em MiB só para o teste de upload rclone (padrão: --live-mb)")
	cmd.Flags().StringVar(&liveFile, "file", "", "Arquivo remoto no Anitsu para testar threads de download")
	cmd.Flags().StringVar(&remoteDir, "remote", "", "Remoto rclone para testar --drive-chunk-size (arquivo temporário é apagado após o teste)")
	cmd.Flags().BoolVar(&applyBest, "apply", false, "Salvar automaticamente os parâmetros recomendados na configuração")
	return cmd
}

func printMeasurements(title string, list []bench.Measurement) {
	if len(list) == 0 {
		return
	}
	fmt.Printf("\n[%s]\n", title)
	for _, m := range list {
		fmt.Printf("  %-36s %8.1f MiB/s  (%s)\n", m.Name, m.MBPerSec, m.Duration.Round(time.Millisecond))
	}
}

func collectTargets(args []string, listFile string) ([]string, error) {
	var targets []string
	if strings.TrimSpace(listFile) != "" {
		items, err := lists.Load(listFile)
		if err != nil {
			return nil, err
		}
		targets = append(targets, items...)
	}
	for _, a := range args {
		if strings.TrimSpace(a) != "" {
			targets = append(targets, a)
		}
	}
	if len(targets) == 0 {
		return nil, errors.New("informe ao menos um caminho remoto ou use `--list <lista>`")
	}
	return targets, nil
}

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
