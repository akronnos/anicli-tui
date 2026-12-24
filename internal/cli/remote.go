package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/catalog"
	"anicli-tui/internal/config"
	"anicli-tui/internal/crypto"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/transfer"
)

func newRemoteCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "remote",
		Aliases: []string{"backups", "archives"},
		Short:   "Lista, inspeciona (peek), restaura (tudo ou em parte), baixa extras, move e junta arquivos .tar.enc do remoto rclone",
	}
	cmd.AddCommand(
		newRemoteLsCmd(),
		newRemotePeekCmd(),
		newRemoteRestoreCmd(),
		newRemoteExtrasCmd(),
		newRemoteMoveCmd(),
		newRemoteJoinCmd(),
	)
	return cmd
}

func newRemoteLsCmd() *cobra.Command {
	var (
		remoteDir  string
		recursive  bool
		includeAll bool
		jsonOut    bool
	)
	cmd := &cobra.Command{
		Use:     "ls [caminho-remoto]",
		Aliases: []string{"list"},
		Short:   "Lista contêineres .tar.enc disponíveis no remoto rclone",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			settings, _ := config.Load()

			dir := strings.TrimSpace(remoteDir)
			if len(args) > 0 && strings.TrimSpace(args[0]) != "" {
				dir = archive.ResolveRemoteTarget(nonEmpty(dir, settings.DefaultRemote), args[0])
			}
			// A remote that was named is listed by itself.
			alone := strings.TrimSpace(remoteDir) != "" || len(args) > 0 && archive.IsRcloneRemotePath(args[0])
			if dir == "" {
				dir = settings.DefaultRemote
			}
			if dir == "" {
				return errors.New("remoto não especificado: informe um caminho, use `--remote` ou configure `anicli config set default_remote gdrive:pasta`")
			}

			entries, err := archive.ListRemote(ctx, archive.ListOptions{
				RemoteDir:   dir,
				Alone:       alone,
				Recursive:   recursive,
				IncludeAll:  includeAll,
				RcloneBin:   settings.RcloneBin,
				RcloneFlags: settings.RcloneFlags,
			})
			warning, err := archive.Partial(err)
			if err != nil {
				return err
			}
			if warning != "" {
				fmt.Fprintf(os.Stderr, "Aviso: %s\n", warning)
			}

			if jsonOut {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(entries)
			}

			if len(entries) == 0 {
				fmt.Printf("Nenhum arquivo .tar.enc encontrado em %s.\n", dir)
				return nil
			}

			var (
				archCount int
				totalSize int64
			)
			_, _, ours := archive.BackupRemoteOf(dir)
			spread := !alone && ours && len(archive.BackupRemotes()) > 1
			if spread {
				fmt.Printf("Backup em %s (%d item(ns))\n", strings.Join(archive.BackupRemotes(), " + "), len(entries))
			} else {
				fmt.Printf("Remoto: %s (%d item(ns))\n", dir, len(entries))
			}
			for _, e := range entries {
				mod := ""
				if !e.ModTime.IsZero() {
					mod = e.ModTime.Local().Format("02/01/06 15:04")
				}
				if spread && !e.IsDir {
					mod += "  " + strings.Join(e.Remotes(), " + ")
				}
				if e.IsDir {
					fmt.Printf("  [DIR]  %-44s %10s  %s\n", e.RelPath+"/", "-", mod)
				} else {
					if e.IsArchive {
						archCount++
						totalSize += e.TotalSize()
					}
					tag := "[ARQ]"
					if e.IsArchive {
						tag = "[ENC]"
					}
					if n := len(e.Parts); n > 0 {
						mod += fmt.Sprintf("  (%d partes)", n+1)
					}
					fmt.Printf("  %s  %-44s %10s  %s\n", tag, e.RelPath, transfer.FormatBytes(e.TotalSize()), strings.TrimSpace(mod))
				}
			}
			if archCount > 0 {
				fmt.Printf("Total: %d contêiner(es) .tar.enc (%s)\n", archCount, transfer.FormatBytes(totalSize))
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&remoteDir, "remote", "r", "", "Diretório remoto rclone (padrão: default_remote)")
	cmd.Flags().BoolVarP(&recursive, "recursive", "R", false, "Listar subpastas recursivamente")
	cmd.Flags().BoolVarP(&includeAll, "all", "a", false, "Incluir arquivos que não sejam .tar.enc")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Saída em JSON")
	return cmd
}

func newRemotePeekCmd() *cobra.Command {
	var (
		remoteDir     string
		filters       []string
		dirsOnly      bool
		askPassword   bool
		passwordStdin bool
		jsonOut       bool
	)
	cmd := &cobra.Command{
		Use:     "peek <arquivo.tar.enc>",
		Aliases: []string{"index", "cat-index"},
		Short:   "Inspeciona o conteúdo de um .tar.enc remoto sem baixar o arquivo inteiro",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			settings, _ := config.Load()

			baseRemote := nonEmpty(remoteDir, settings.DefaultRemote)
			target := archive.ResolveRemoteArchiveTarget(ctx, baseRemote, args[0], settings.RcloneBin, settings.RcloneFlags)

			pass, err := config.ResolvePassword(settings, config.PasswordOptions{
				AskInteractive: askPassword,
				FromStdin:      passwordStdin,
				PromptLabel:    "Senha do contêiner .tar.enc",
			})
			if err != nil {
				return err
			}

			if !jsonOut {
				fmt.Fprintf(os.Stderr, "Lendo índice de %s (acesso aleatório AES-CBC)…\n", target)
			}
			idx, err := archive.Peek(ctx, target, archive.PeekOptions{
				Password:    pass,
				RcloneBin:   settings.RcloneBin,
				RcloneFlags: settings.RcloneFlags,
				OnEntry: func(count int, entry crypto.TarEntryMeta) {
					if !jsonOut && count%25 == 0 {
						fmt.Fprintf(os.Stderr, "  %d arquivo(s) descoberto(s)…\n", count)
					}
				},
			})
			if err != nil {
				return err
			}

			entries := idx.Entries
			if len(filters) > 0 {
				entries = archive.FilterEntries(idx.Entries, filters)
			}

			if jsonOut {
				out := *idx
				out.Entries = entries
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(out)
			}

			var shownFiles int
			var shownBytes int64
			if dirsOnly {
				type dirAgg struct {
					files int
					bytes int64
				}
				dirMap := make(map[string]*dirAgg)
				var dirs []string
				for _, e := range entries {
					if e.IsDir {
						d := strings.Trim(e.Path, "/")
						if d != "" {
							if _, ok := dirMap[d]; !ok {
								dirMap[d] = &dirAgg{}
								dirs = append(dirs, d)
							}
						}
						continue
					}
					shownFiles++
					shownBytes += e.Size
					d := path.Dir(strings.Trim(e.Path, "/"))
					if d == "." {
						d = "/"
					}
					ag, ok := dirMap[d]
					if !ok {
						ag = &dirAgg{}
						dirMap[d] = ag
						dirs = append(dirs, d)
					}
					ag.files++
					ag.bytes += e.Size
				}
				sort.Slice(dirs, func(i, j int) bool {
					return paths.NaturalCompare(dirs[i], dirs[j]) < 0
				})
				for _, d := range dirs {
					ag := dirMap[d]
					label := d
					if label != "/" {
						label += "/"
					}
					fmt.Printf("  [DIR]  %4d arq  %10s  %s\n", ag.files, transfer.FormatBytes(ag.bytes), label)
				}
			} else {
				for _, e := range entries {
					if e.IsDir {
						fmt.Printf("  [DIR]  %s/\n", e.Path)
						continue
					}
					shownFiles++
					shownBytes += e.Size
					fmt.Printf("  %10s  %s\n", transfer.FormatBytes(e.Size), e.Path)
				}
			}
			for _, w := range idx.Warnings {
				fmt.Fprintln(os.Stderr, "Aviso: "+w)
			}
			fmt.Printf("\nContêiner: %s", idx.Name)
			if n := len(idx.Parts); n > 0 {
				fmt.Printf(" (%d partes)", n+1)
			}
			fmt.Println()
			fmt.Printf("Arquivos:  %d", shownFiles)
			if len(filters) > 0 {
				fmt.Printf(" de %d", idx.TotalFiles)
			}
			idxTag := ""
			if idx.EmbeddedIndex {
				idxTag = " [índice embutido]"
			}
			fmt.Printf("  •  Conteúdo: %s  •  Criptografado: %s  •  Tempo: %s%s\n",
				transfer.FormatBytes(shownBytes),
				transfer.FormatBytes(idx.TotalCipherSize()),
				transfer.FormatElapsed(idx.Duration),
				idxTag,
			)
			return nil
		},
	}
	cmd.Flags().StringVarP(&remoteDir, "remote", "r", "", "Diretório remoto rclone base (padrão: default_remote)")
	cmd.Flags().StringArrayVarP(&filters, "match", "m", nil, "Filtrar entradas por caminho, pasta ou glob (repetível)")
	cmd.Flags().BoolVarP(&dirsOnly, "dirs", "d", false, "Mostrar resumo por pastas em vez de listar todos os arquivos")
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, "Perguntar a senha interativamente")
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "Ler a senha da primeira linha do stdin")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Saída em JSON")
	return cmd
}

func newRemoteRestoreCmd() *cobra.Command {
	var (
		remoteDir     string
		outDir        string
		only          []string
		force         bool
		whatFits      bool
		askPassword   bool
		passwordStdin bool
		reencFlags    cliReencodeFlags
		extras        cliExtrasFlags
	)
	cmd := &cobra.Command{
		Use:     "restore <arquivo.tar.enc> [caminhos-ou-globs...]",
		Aliases: []string{"extract", "pull"},
		Short:   "Restaura um contêiner .tar.enc do remoto (total ou parcial via leitura de intervalos)",
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			settings, _ := config.Load()

			baseRemote := nonEmpty(remoteDir, settings.DefaultRemote)
			target := archive.ResolveRemoteArchiveTarget(ctx, baseRemote, args[0], settings.RcloneBin, settings.RcloneFlags)

			selectors := append([]string(nil), only...)
			if len(args) > 1 {
				selectors = append(selectors, args[1:]...)
			}

			dest := strings.TrimSpace(outDir)
			if dest == "" {
				dest = settings.DownloadDir
			}

			pass, err := config.ResolvePassword(settings, config.PasswordOptions{
				AskInteractive: askPassword,
				FromStdin:      passwordStdin,
				PromptLabel:    "Senha do contêiner .tar.enc",
			})
			if err != nil {
				return err
			}
			reenc := reencFlags.resolve(cmd, settings)
			includeCovers, includeOST := extras.resolve(cmd, settings)
			var (
				client     *anitsu.Client
				catEntries []catalog.Entry
			)
			if includeCovers || includeOST {
				catEntries = loadCombinedCatalogForTargets(ctx, []string{"remote:" + target}, false)
			}
			if includeOST {
				client = tryOptionalAnitsuClient(ctx)
			}

			pr := NewProgressRenderer(os.Stderr)
			tracker := transfer.NewTracker(filepath.Base(target), pr.Update)

			res, err := archive.Restore(ctx, target, archive.RestoreOptions{
				DestDir:       dest,
				Password:      pass,
				SelectPaths:   selectors,
				Force:         force,
				RcloneBin:     settings.RcloneBin,
				RcloneFlags:   settings.RcloneFlags,
				Reencode:      reenc,
				IncludeCovers: includeCovers,
				IncludeOST:    includeOST,
				Client:        client,
				Catalog:       catEntries,
				Tracker:       tracker,
				WhatFits:      whatFits,
			})
			snap := tracker.Snapshot()
			pr.Finish(snap)
			if err != nil {
				return hintWhatFits(err, whatFits)
			}

			mode := "completa"
			if res.Partial {
				mode = "parcial"
			}
			avg := snap.AvgSpeedBPS
			if avg <= 0 && res.Duration.Seconds() > 0 && res.Bytes > 0 {
				avg = float64(res.Bytes) / res.Duration.Seconds()
			}
			fmt.Printf("Restauração %s concluída: %d arquivo(s) (%s em %s • média %s)",
				mode, res.Files, transfer.FormatBytes(res.Bytes),
				transfer.FormatElapsed(res.Duration), transfer.FormatSpeed(avg),
			)
			if res.Skipped > 0 {
				fmt.Printf(", %d já existente(s) pulado(s)", res.Skipped)
			}
			fmt.Printf(" em %s.\n", res.DestDir)
			return nil
		},
	}
	cmd.Flags().StringVarP(&remoteDir, "remote", "r", "", "Diretório remoto rclone base (padrão: default_remote)")
	cmd.Flags().StringVarP(&outDir, "out", "o", "", "Diretório de destino (padrão: download_dir configurado)")
	cmd.Flags().StringArrayVar(&only, "only", nil, "Restaurar apenas caminhos, pastas ou globs específicos (repetível)")
	cmd.Flags().BoolVar(&force, "force", false, "Sobrescrever arquivos já existentes com mesmo tamanho")
	cmd.Flags().BoolVar(&whatFits, "what-fits", false, whatFitsUsage)
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, "Perguntar a senha interativamente")
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "Ler a senha da primeira linha do stdin")
	reencFlags.register(cmd)
	extras.register(cmd)
	return cmd
}

func newRemoteExtrasCmd() *cobra.Command {
	var (
		remoteDir string
		outDir    string
		refresh   bool
		extras    cliExtrasFlags
	)
	cmd := &cobra.Command{
		Use:     "extras <alvos-remotos...>",
		Aliases: []string{"ost", "cover", "covers"},
		Short:   "Baixa capa (cover.jpg) e/ou OST para animes remotos (.tar.enc ou pastas rclone)",
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			settings, _ := config.Load()

			baseRemote := nonEmpty(remoteDir, settings.DefaultRemote)
			dest := strings.TrimSpace(outDir)
			if dest == "" {
				dest = settings.DownloadDir
			}

			includeCovers := true
			includeOST := true
			called := strings.ToLower(cmd.CalledAs())
			if (called == "cover" || called == "covers") && !cmd.Flags().Changed("ost") && !cmd.Flags().Changed("no-ost") {
				includeOST = false
			}
			if called == "ost" && !cmd.Flags().Changed("covers") && !cmd.Flags().Changed("no-covers") {
				includeCovers = false
			}
			if cmd.Flags().Changed("covers") {
				includeCovers = extras.covers
			}
			if extras.noCovers {
				includeCovers = false
			}
			if cmd.Flags().Changed("ost") {
				includeOST = extras.ost
			}
			if extras.noOST {
				includeOST = false
			}
			if !includeCovers && !includeOST {
				return errors.New("nenhum extra selecionado (capa e OST desativados)")
			}

			resolvedTargets := make([]string, 0, len(args))
			for _, raw := range args {
				pt := paths.ParseTarget(raw)
				switch pt.Kind {
				case paths.TargetRemotePartial, paths.TargetLocal, paths.TargetNyaa:
					resolvedTargets = append(resolvedTargets, raw)
				case paths.TargetDir:
					continue
				default:
					if paths.IsWorldsubTarget(raw) {
						resolvedTargets = append(resolvedTargets, raw)
						continue
					}
					resolved := archive.ResolveRemoteArchiveTarget(ctx, baseRemote, raw, settings.RcloneBin, settings.RcloneFlags)
					if strings.HasSuffix(strings.ToLower(resolved), ".tar.enc") {
						resolved = "remote:" + resolved
					}
					resolvedTargets = append(resolvedTargets, resolved)
				}
			}

			catEntries := loadCombinedCatalogForTargets(ctx, resolvedTargets, refresh)
			var client *anitsu.Client
			if includeOST {
				client = tryOptionalAnitsuClient(ctx)
			}

			pr := NewProgressRenderer(os.Stderr)
			tracker := transfer.NewTracker("Extras remotos", pr.Update)
			saved, err := transfer.DownloadExtrasOnly(ctx, client, resolvedTargets, transfer.PlanExtrasOptions{
				Client:        client,
				Catalog:       catEntries,
				IncludeCovers: includeCovers,
				IncludeOST:    includeOST,
			}, transfer.LocalDownloadOptions{
				DestDir:     dest,
				Threads:     settings.Threads,
				Concurrency: 3,
				Tracker:     tracker,
			})
			snap := tracker.Snapshot()
			pr.Finish(snap)
			if err != nil {
				return err
			}
			fmt.Printf("%d arquivo(s) de extras salvo(s) em %s.\n", saved, dest)
			return nil
		},
	}
	cmd.Flags().StringVarP(&remoteDir, "remote", "r", "", "Diretório remoto rclone base (padrão: default_remote)")
	cmd.Flags().StringVarP(&outDir, "out", "o", "", "Diretório de destino local (padrão: download_dir configurado)")
	cmd.Flags().BoolVar(&refresh, "refresh", false, "Atualizar catálogo antes de buscar capas")
	extras.register(cmd)
	return cmd
}

func newRemoteMoveCmd() *cobra.Command {
	var (
		to      string
		noTrash bool
	)
	cmd := &cobra.Command{
		Use:     "move <arquivo.tar.enc|pasta>... --to <remoto>",
		Aliases: []string{"mv"},
		Short:   "Move contêineres (com todas as partes) ou pastas para outro remoto do backup",
		Long: "Leva um contêiner inteiro, ou uma pasta, para o mesmo lugar em outro dos remotos do\n" +
			"backup (`anicli remotes`). Não precisa da senha: os arquivos vão como estão.\n\n" +
			"Cada arquivo é copiado, conferido e só então apagado de onde estava, então nada fica\n" +
			"faltando no meio do caminho. Se parar, o mesmo comando continua: os arquivos que já\n" +
			"foram não vão de novo (o que estava indo recomeça).\n\n" +
			"No Google Drive os originais vão para a lixeira, que ainda ocupa espaço até ser\n" +
			"esvaziada (na TUI: o, depois e); com --no-trash são apagados de vez.",
		Example: "  anicli remote move Frieren.tar.enc --to gdrive2:Animes\n" +
			"  anicli remote move \"Letra F/Frieren.tar.enc\" \"Letra S\" --to gdrive2",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			settings, err := config.Load()
			if err != nil {
				return err
			}
			archive.SetBackupRemotes(settings.Remotes())
			dest, err := backupRemote(to)
			if err != nil {
				return err
			}
			return eachContainer(cmd, args, settings, "movidos", func(target string, tracker *transfer.Tracker) error {
				return archive.Move(ctx, target, archive.MoveOptions{
					DeleteOptions:  queue.DeleteOptions(settings, noTrash),
					To:             dest,
					DriveChunkSize: settings.DriveChunkSize,
					Tracker:        tracker,
				})
			})
		},
	}
	cmd.Flags().StringVar(&to, "to", "", "Remoto do backup para onde vai (o começo do nome basta)")
	cmd.Flags().BoolVar(&noTrash, "no-trash", false, "Apagar os originais de vez, sem passar pela lixeira do Google Drive")
	_ = cmd.MarkFlagRequired("to")
	return cmd
}

// eachContainer runs do on each of the backup's containers in args, and tells how
// it went. done is what those that failed weren't.
func eachContainer(cmd *cobra.Command, args []string, settings config.Settings, done string, do func(target string, tracker *transfer.Tracker) error) error {
	ctx, failed := cmd.Context(), 0
	for _, a := range args {
		target := archive.ResolveRemoteArchiveTarget(ctx, settings.DefaultRemote, a, settings.RcloneBin, settings.RcloneFlags)
		pr := NewProgressRenderer(cmd.ErrOrStderr())
		tracker := transfer.NewTracker(path.Base(target), pr.Update)
		err := do(target, tracker)
		snap := tracker.Snapshot()
		pr.Finish(snap)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil:
			failed++
			fmt.Fprintf(cmd.ErrOrStderr(), "✗ %s: %v\n", a, err)
		default:
			fmt.Fprintf(cmd.OutOrStdout(), "✓ %s: %s\n", a, snap.Message)
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d de %d não foram %s", failed, len(args), done)
	}
	return nil
}

func newRemoteJoinCmd() *cobra.Command {
	var (
		to            string
		noTrash       bool
		askPassword   bool
		passwordStdin bool
	)
	cmd := &cobra.Command{
		Use:     "join <arquivo.tar.enc>...",
		Aliases: []string{"juntar", "compact"},
		Short:   "Junta em um arquivo só um contêiner que está em partes",
		Long: "O que é acrescentado a um contêiner fica em arquivos ao lado dele (Show.part2.tar.enc).\n" +
			"Isto faz de todos um arquivo só, sem as cópias que foram trocadas por mais novas.\n\n" +
			"Tudo passa por aqui: o contêiner inteiro é baixado e enviado. Precisa da senha, e de\n" +
			"espaço livre no remoto para o arquivo novo. Ele só toma o lugar dos antigos depois de\n" +
			"conferido. Se parar antes disso, o contêiner fica como estava; se parar depois, o mesmo\n" +
			"comando termina sem enviar de novo.\n\n" +
			"No Google Drive os antigos vão para a lixeira, que ainda ocupa espaço até ser\n" +
			"esvaziada (na TUI: o, depois e); com --no-trash são apagados de vez.",
		Example: "  anicli remote join Frieren.tar.enc\n" +
			"  anicli remote join \"Letra F/Frieren.tar.enc\" --to gdrive2 --no-trash",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			settings, err := config.Load()
			if err != nil {
				return err
			}
			archive.SetBackupRemotes(settings.Remotes())
			if to != "" {
				if to, err = backupRemote(to); err != nil {
					return err
				}
			}
			pass, err := config.ResolvePassword(settings, config.PasswordOptions{
				AskInteractive: askPassword,
				FromStdin:      passwordStdin,
				PromptLabel:    "Senha dos contêineres .tar.enc",
			})
			if err != nil {
				return err
			}
			return eachContainer(cmd, args, settings, "juntados", func(target string, tracker *transfer.Tracker) error {
				return archive.Join(ctx, target, archive.JoinOptions{
					DeleteOptions:  queue.DeleteOptions(settings, noTrash),
					Password:       pass,
					To:             to,
					DriveChunkSize: settings.DriveChunkSize,
					Tracker:        tracker,
				})
			})
		},
	}
	cmd.Flags().StringVar(&to, "to", "", "Deixar o arquivo novo em outro remoto do backup (o começo do nome basta)")
	cmd.Flags().BoolVar(&noTrash, "no-trash", false, "Apagar os antigos de vez, sem passar pela lixeira do Google Drive")
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, "Perguntar a senha interativamente")
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "Ler a senha da primeira linha do stdin")
	return cmd
}

// backupRemote finds the remote of the backup that name is, or starts: gdrive2
// is gdrive2:Animes.
func backupRemote(name string) (string, error) {
	all := archive.BackupRemotes()
	if len(all) < 2 {
		return "", errors.New("o backup está em um remoto só: adicione outro com `anicli remotes add gdrive2:Animes`")
	}
	if name = strings.TrimSpace(name); name != "" {
		for _, is := range []func(string) bool{
			func(r string) bool { return strings.TrimSuffix(r, "/") == strings.TrimSuffix(name, "/") },
			func(r string) bool { return strings.HasPrefix(r, name+":") },
			func(r string) bool { return strings.HasPrefix(r, name) },
		} {
			if i := slices.IndexFunc(all, is); i >= 0 && !slices.ContainsFunc(all[i+1:], is) {
				return all[i], nil
			}
		}
	}
	return "", fmt.Errorf("%q não é um dos remotos do backup: %s", name, strings.Join(all, ", "))
}
