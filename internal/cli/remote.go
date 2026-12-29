package cli

import (
	"encoding/json"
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
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/transfer"
)

func newRemoteCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "remote",
		Aliases: []string{"backups", "archives"},
		Short:   i18n.T("List, look into (peek), restore (all or a part), get extras for, edit, move, join and delete .tar.enc files of the rclone remote"),
	}
	cmd.AddCommand(
		newRemoteLsCmd(),
		newRemotePeekCmd(),
		newRemoteRestoreCmd(),
		newRemoteExtrasCmd(),
		newRemoteEditCmd(),
		newRemoteMoveCmd(),
		newRemoteJoinCmd(),
		newRemoteDeleteCmd(),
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
		Use:     i18n.T("ls [remote-path]"),
		Aliases: []string{"list"},
		Short:   i18n.T("List the .tar.enc containers of the rclone remote"),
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
				return i18n.Error("no remote was given: name a path, use `--remote`, or set `anicli config set default_remote gdrive:folder`")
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
				i18n.Fprintf(os.Stderr, "Warning: %s\n", warning)
			}

			if jsonOut {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(entries)
			}

			if len(entries) == 0 {
				i18n.Printf("No .tar.enc file found in %s.\n", dir)
				return nil
			}

			var (
				archCount int
				totalSize int64
			)
			_, _, ours := archive.BackupRemoteOf(dir)
			spread := !alone && ours && len(archive.BackupRemotes()) > 1
			if spread {
				i18n.Printf("Backup on %s (%d item(s))\n", strings.Join(archive.BackupRemotes(), " + "), len(entries))
			} else {
				i18n.Printf("Remote: %s (%d item(s))\n", dir, len(entries))
			}
			for _, e := range entries {
				mod := ""
				if !e.ModTime.IsZero() {
					mod = e.ModTime.Local().Format(i18n.T("2006-01-02 15:04##short"))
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
					tag := i18n.T("[FILE]")
					if e.IsArchive {
						tag = "[ENC]"
					}
					if n := len(e.Parts); n > 0 {
						mod += i18n.F("  (%d parts)", n+1)
					}
					fmt.Printf("  %s  %-44s %10s  %s\n", tag, e.RelPath, transfer.FormatBytes(e.TotalSize()), strings.TrimSpace(mod))
				}
			}
			if archCount > 0 {
				i18n.Printf("Total: %d .tar.enc container(s) (%s)\n", archCount, transfer.FormatBytes(totalSize))
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&remoteDir, "remote", "r", "", i18n.T("rclone remote directory (default: default_remote)"))
	cmd.Flags().BoolVarP(&recursive, "recursive", "R", false, i18n.T("List subfolders too"))
	cmd.Flags().BoolVarP(&includeAll, "all", "a", false, i18n.T("Include files that aren't .tar.enc"))
	cmd.Flags().BoolVar(&jsonOut, "json", false, i18n.T("JSON output"))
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
		Use:     i18n.T("peek <file.tar.enc>"),
		Aliases: []string{"index", "cat-index"},
		Short:   i18n.T("Look into a remote .tar.enc without downloading the whole file"),
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			settings, _ := config.Load()

			baseRemote := nonEmpty(remoteDir, settings.DefaultRemote)
			target := archive.ResolveRemoteArchiveTarget(ctx, baseRemote, args[0], settings.RcloneBin, settings.RcloneFlags)

			pass, err := config.ResolvePassword(settings, config.PasswordOptions{
				AskInteractive: askPassword,
				FromStdin:      passwordStdin,
				PromptLabel:    i18n.T("Password of the .tar.enc container"),
			})
			if err != nil {
				return err
			}

			if !jsonOut {
				i18n.Fprintf(os.Stderr, "Reading the index of %s (AES-CBC random access)…\n", target)
			}
			idx, err := archive.Peek(ctx, target, archive.PeekOptions{
				Password:    pass,
				RcloneBin:   settings.RcloneBin,
				RcloneFlags: settings.RcloneFlags,
				OnEntry: func(count int, entry crypto.TarEntryMeta) {
					if !jsonOut && count%25 == 0 {
						i18n.Fprintf(os.Stderr, "  %d file(s) found…\n", count)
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
					i18n.Printf("  [DIR]  %4d files  %10s  %s\n", ag.files, transfer.FormatBytes(ag.bytes), label)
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
				fmt.Fprintln(os.Stderr, i18n.F("Warning: %s", w))
			}
			i18n.Printf("\nContainer: %s", idx.Name)
			if n := len(idx.Parts); n > 0 {
				i18n.Printf(" (%d parts)", n+1)
			}
			fmt.Println()
			i18n.Printf("Files:     %d", shownFiles)
			if len(filters) > 0 {
				i18n.Printf(" of %d", idx.TotalFiles)
			}
			idxTag := ""
			if idx.EmbeddedIndex {
				idxTag = i18n.T(" [index inside]")
			}
			i18n.Printf("  •  Content: %s  •  Encrypted: %s  •  Time: %s%s\n",
				transfer.FormatBytes(shownBytes),
				transfer.FormatBytes(idx.TotalCipherSize()),
				transfer.FormatElapsed(idx.Duration),
				idxTag,
			)
			return nil
		},
	}
	cmd.Flags().StringVarP(&remoteDir, "remote", "r", "", i18n.T("Base rclone remote directory (default: default_remote)"))
	cmd.Flags().StringArrayVarP(&filters, "match", "m", nil, i18n.T("Filter entries by path, folder or glob (repeatable)"))
	cmd.Flags().BoolVarP(&dirsOnly, "dirs", "d", false, i18n.T("Show a summary by folder instead of listing all the files"))
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, i18n.T("Ask for the password"))
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, i18n.T("Read the password from the first line of stdin"))
	cmd.Flags().BoolVar(&jsonOut, "json", false, i18n.T("JSON output"))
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
		Use:     i18n.T("restore <file.tar.enc> [paths-or-globs...]"),
		Aliases: []string{"extract", "pull"},
		Short:   i18n.T("Restore a .tar.enc container of the remote (all of it, or a part by reading ranges)"),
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
				PromptLabel:    i18n.T("Password of the .tar.enc container"),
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
				OSTFormat:     extras.format.or(settings),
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

			mode := i18n.T("Full##restore")
			if res.Partial {
				mode = i18n.T("Partial##restore")
			}
			avg := snap.AvgSpeedBPS
			if avg <= 0 && res.Duration.Seconds() > 0 && res.Bytes > 0 {
				avg = float64(res.Bytes) / res.Duration.Seconds()
			}
			i18n.Printf("%s restore done: %d file(s) (%s in %s • average %s)",
				mode, res.Files, transfer.FormatBytes(res.Bytes),
				transfer.FormatElapsed(res.Duration), transfer.FormatSpeed(avg),
			)
			if res.Skipped > 0 {
				i18n.Printf(", %d existing one(s) skipped", res.Skipped)
			}
			i18n.Printf(" in %s.\n", res.DestDir)
			return nil
		},
	}
	cmd.Flags().StringVarP(&remoteDir, "remote", "r", "", i18n.T("Base rclone remote directory (default: default_remote)"))
	cmd.Flags().StringVarP(&outDir, "out", "o", "", i18n.T("Destination directory (default: the download_dir that is set)"))
	cmd.Flags().StringArrayVar(&only, "only", nil, i18n.T("Restore only certain paths, folders or globs (repeatable)"))
	cmd.Flags().BoolVar(&force, "force", false, i18n.T("Overwrite files that exist with the same size"))
	cmd.Flags().BoolVar(&whatFits, "what-fits", false, i18n.T(whatFitsUsage))
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, i18n.T("Ask for the password"))
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, i18n.T("Read the password from the first line of stdin"))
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
		Use:     i18n.T("extras <remote-targets...>"),
		Aliases: []string{"ost", "cover", "covers"},
		Short:   i18n.T("Get the cover (cover.jpg) and/or OST of remote anime (.tar.enc or rclone folders)"),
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
			if (called == "cover" || called == "covers") && !cmd.Flags().Changed("ost") && !cmd.Flags().Changed("no-ost") && !extras.format.given {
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
				return i18n.Error("no extra was selected (cover and OST are off)")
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
			tracker := transfer.NewTracker(i18n.T("Remote extras"), pr.Update)
			saved, err := transfer.DownloadExtrasOnly(ctx, client, resolvedTargets, transfer.PlanExtrasOptions{
				Client:        client,
				Catalog:       catEntries,
				IncludeCovers: includeCovers,
				IncludeOST:    includeOST,
				OSTFormat:     extras.format.or(settings),
				OnStatus:      tracker.SetActivity,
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
			i18n.Printf("%d extra file(s) saved in %s.\n", saved, dest)
			return nil
		},
	}
	cmd.Flags().StringVarP(&remoteDir, "remote", "r", "", i18n.T("Base rclone remote directory (default: default_remote)"))
	cmd.Flags().StringVarP(&outDir, "out", "o", "", i18n.T("Local destination directory (default: the download_dir that is set)"))
	cmd.Flags().BoolVar(&refresh, "refresh", false, i18n.T("Fetch the catalog again before looking for covers"))
	extras.register(cmd)
	return cmd
}

func newRemoteMoveCmd() *cobra.Command {
	var (
		to      string
		noTrash bool
	)
	cmd := &cobra.Command{
		Use:     i18n.T("move <file.tar.enc|folder>... --to <remote>"),
		Aliases: []string{"mv"},
		Short:   i18n.T("Move containers (with all their parts) or folders to another remote of the backup"),
		Long: i18n.T("Takes a whole container, or a folder, to the same place on another of the backup's\n" +
			"remotes (`anicli remotes`). It needs no password: the files go as they are.\n" +
			"\n" +
			"Each file is copied, checked and only then deleted from where it was, so nothing is\n" +
			"missing midway. If it stops, the same command goes on: files that went don't go again\n" +
			"(the one on its way starts over).\n" +
			"\n" +
			"On Google Drive the originals go to the trash, which still takes up space until it is\n" +
			"emptied (in the TUI: o, then e); with --no-trash they are deleted for good."),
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
			return eachContainer(cmd, args, settings, i18n.T("moved##many"), func(target string, tracker *transfer.Tracker) error {
				return archive.Move(ctx, target, archive.MoveOptions{
					DeleteOptions:  queue.DeleteOptions(settings, noTrash),
					To:             dest,
					DriveChunkSize: settings.DriveChunkSize,
					Tracker:        tracker,
				})
			})
		},
	}
	cmd.Flags().StringVar(&to, "to", "", i18n.T("Remote of the backup to move to (the beginning of its name is enough)"))
	cmd.Flags().BoolVar(&noTrash, "no-trash", false, i18n.T("Delete the originals for good, without Google Drive's trash"))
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
		return i18n.Errorf("%d of %d weren't %s", failed, len(args), done)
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
		Use:     i18n.T("join <file.tar.enc>..."),
		Aliases: []string{"compact"},
		Short:   i18n.T("Join a container that is in parts into a single file"),
		Long: i18n.T(`What is added to a container goes into files beside it (Show.part2.tar.enc). This makes a
single file of them all, without the copies that newer ones replaced.

All of it passes through here: the whole container is downloaded and sent. It needs the
password, and free space on the remote for the new file, which only takes the place of the
old ones once it is checked. If it stops before that, the container stays as it was; if it
stops after, the same command finishes without sending again.

On Google Drive the old ones go to the trash, which still takes up space until it is
emptied (in the TUI: o, then e); with --no-trash they are deleted for good.`),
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
				PromptLabel:    i18n.T("Password of the .tar.enc containers"),
			})
			if err != nil {
				return err
			}
			return eachContainer(cmd, args, settings, i18n.T("joined##many"), func(target string, tracker *transfer.Tracker) error {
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
	cmd.Flags().StringVar(&to, "to", "", i18n.T("Leave the new file on another remote of the backup (the beginning of its name is enough)"))
	cmd.Flags().BoolVar(&noTrash, "no-trash", false, i18n.T("Delete the old ones for good, without Google Drive's trash"))
	cmd.Flags().BoolVar(&askPassword, "ask-password", false, i18n.T("Ask for the password"))
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, i18n.T("Read the password from the first line of stdin"))
	return cmd
}

// backupRemote finds the remote of the backup that name is, or starts: gdrive2
// is gdrive2:Animes.
func backupRemote(name string) (string, error) {
	all := archive.BackupRemotes()
	if len(all) < 2 {
		return "", i18n.Error("the backup is on a single remote: add another with `anicli remotes add gdrive2:Animes`")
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
	return "", i18n.Errorf("%q isn't one of the backup's remotes: %s", name, strings.Join(all, ", "))
}
