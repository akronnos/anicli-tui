package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"anicli-tui/internal/appsync"
	"anicli-tui/internal/config"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/watch"
)

type syncCLIOpts struct {
	remoteDir     string
	conflict      string
	noSettings    bool
	noLists       bool
	noSessions    bool
	noWatched     bool
	noReleases    bool
	noStats       bool
	force         bool
	dryRun        bool
	jsonOut       bool
	askPassword   bool
	passwordStdin bool
	rcloneFlags   []string
}

func newSyncCmd() *cobra.Command {
	var flags syncCLIOpts
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Sincroniza listas, configurações, sessões e o que você assistiu, criptografados (.tar.enc), via rclone",
		Long: "Sincroniza dados do aplicativo (listas, preferências portáteis em settings.json,\n" +
			"sessão Anitsu, token MyAnimeList e o que você assistiu) usando um pacote\n" +
			"AES-256-CBC (.tar.enc) no remoto configurado (`sync_remote` ou\n" +
			"`<default_remote>/.anicli`).\n\n" +
			"O que você assistiu nunca é sobrescrito, nem com --force: o de cada dispositivo é\n" +
			"somado ao dos outros, e de cada episódio vale o que aconteceu por último.",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runSyncCLI(cmd.Context(), appsync.ModeMerge, flags)
		},
	}
	bindSyncFlags(cmd, &flags, true, true)

	cmd.AddCommand(
		newSyncSubCmd("status", []string{"diff", "check"}, "Mostra diferenças locais/remotas sem alterar arquivos", appsync.ModeStatus, false, false),
		newSyncSubCmd("merge", []string{"run"}, "Sincronização bidirecional 3-vias (padrão)", appsync.ModeMerge, true, true),
		newSyncSubCmd("push", nil, "Envia listas, configurações, sessões e o que você assistiu para o remoto", appsync.ModePush, false, true),
		newSyncSubCmd("pull", nil, "Baixa listas, configurações, sessões e o que você assistiu do remoto", appsync.ModePull, false, true),
	)
	return cmd
}

func newSyncSubCmd(use string, aliases []string, short string, mode appsync.Mode, withConflict, withForce bool) *cobra.Command {
	var flags syncCLIOpts
	cmd := &cobra.Command{
		Use:     use,
		Aliases: aliases,
		Short:   short,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runSyncCLI(cmd.Context(), mode, flags)
		},
	}
	bindSyncFlags(cmd, &flags, withConflict, withForce)
	return cmd
}

func bindSyncFlags(cmd *cobra.Command, f *syncCLIOpts, withConflict, withForce bool) {
	cmd.Flags().StringVarP(&f.remoteDir, "remote", "r", "", "Remoto rclone para sync (padrão: sync_remote ou default_remote/.anicli)")
	if withConflict {
		cmd.Flags().StringVar(&f.conflict, "conflict", "merge", "Política de conflito: merge, local, remote ou keep-both")
	}
	cmd.Flags().BoolVar(&f.noSettings, "no-settings", false, "Não sincronizar configurações")
	cmd.Flags().BoolVar(&f.noLists, "no-lists", false, "Não sincronizar listas salvas")
	cmd.Flags().BoolVar(&f.noSessions, "no-sessions", false, "Não sincronizar sessões (Anitsu / MAL)")
	cmd.Flags().BoolVar(&f.noWatched, "no-watched", false, "Não sincronizar o que você assistiu")
	cmd.Flags().BoolVar(&f.noReleases, "no-releases", false, "Não sincronizar os lançamentos esperados")
	cmd.Flags().BoolVar(&f.noStats, "no-stats", false, "Não sincronizar as estatísticas")
	if withForce {
		cmd.Flags().BoolVar(&f.force, "force", false, "Sobrescrever destino ignorando aviso de divergência")
	}
	if cmd.Name() != "status" {
		cmd.Flags().BoolVar(&f.dryRun, "dry-run", false, "Simular alterações sem gravar em disco ou enviar")
	}
	cmd.Flags().BoolVar(&f.jsonOut, "json", false, "Saída estruturada em JSON")
	cmd.Flags().BoolVar(&f.askPassword, "ask-password", false, "Perguntar a senha interativamente")
	cmd.Flags().BoolVar(&f.passwordStdin, "password-stdin", false, "Ler a senha da primeira linha do stdin")
	cmd.Flags().StringArrayVar(&f.rcloneFlags, "rclone-flag", nil, "Flag extra repassada ao rclone (repetível)")
}

func runSyncCLI(ctx context.Context, mode appsync.Mode, f syncCLIOpts) error {
	settings, err := config.Load()
	if err != nil {
		return err
	}
	conflictPolicy, err := appsync.ParseConflictPolicy(f.conflict)
	if err != nil {
		return err
	}

	backend := appsync.NewRcloneBackend(settings, "", f.rcloneFlags, "")
	_, _, remoteExists, err := appsync.ProbeSyncTarget(ctx, backend, settings, f.remoteDir)
	if err != nil {
		return err
	}

	confirmNew := !remoteExists && (mode == appsync.ModePush || (mode == appsync.ModeMerge && !f.dryRun))
	pass, err := config.ResolvePassword(settings, config.PasswordOptions{
		AskInteractive: f.askPassword,
		FromStdin:      f.passwordStdin,
		Confirm:        confirmNew,
		PromptLabel:    "Senha do sync (.tar.enc)",
	})
	if err != nil {
		return err
	}

	opts := appsync.Options{
		RemoteOverride:  f.remoteDir,
		Password:        pass,
		Mode:            mode,
		Conflict:        conflictPolicy,
		IncludeSettings: !f.noSettings,
		IncludeLists:    !f.noLists,
		IncludeSessions: !f.noSessions,
		IncludeWatched:  !f.noWatched,
		IncludeReleases: !f.noReleases,
		IncludeStats:    !f.noStats,
		Force:           f.force,
		DryRun:          f.dryRun || mode == appsync.ModeStatus,
		RcloneFlags:     f.rcloneFlags,
		Backend:         backend,
	}
	_, was := appsync.AutomaticStatus(settings)
	rep, err := appsync.Run(ctx, opts)
	if err != nil {
		return err
	}

	if f.jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}

	printSyncReport(rep)
	switch _, whyNot := appsync.AutomaticStatus(settings); {
	case mode == appsync.ModeStatus && whyNot == "":
		fmt.Println("Sync automático: sim")
	case mode == appsync.ModeStatus:
		fmt.Println("Sync automático: não, " + whyNot)
	case was != "" && whyNot == "":
		fmt.Println("Daqui em diante ele acontece sozinho: ao abrir o aniCLI, depois de mudanças e ao fechar.\nPara desligar: anicli config set auto_sync false")
	}
	return nil
}

// syncBefore brings what was watched on other devices, before a command that
// tells of it, if syncs are done by themselves here and the last one is a
// while ago.
func syncBefore(ctx context.Context) {
	if !appsync.Due(appsync.AWhile) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	status := newStatusLine(os.Stderr)
	status.Set("Sincronizando…")
	_, err := appsync.Automatic(ctx, appsync.AWhile)
	status.Clear()
	if err != nil && !errors.Is(err, context.Canceled) {
		why, _, _ := strings.Cut(err.Error(), "\n")
		fmt.Fprintf(os.Stderr, "Aviso: não deu para sincronizar, e o que mudou em outro aparelho pode faltar (%s)\n", why)
	}
}

// syncAfter sends what a command noted of what was watched, if syncs are done
// by themselves here. It may take some seconds: Ctrl+C leaves that for the
// next time. ctx is the command's: after a Ctrl+C, which is how some end,
// there is still a sync, but not after the terminal was closed.
func syncAfter(ctx context.Context) {
	if ctx.Err() != nil && !strings.HasPrefix(context.Cause(ctx).Error(), os.Interrupt.String()) || !appsync.Due(appsync.Never) {
		return
	}
	ctx, stop := signal.NotifyContext(context.WithoutCancel(ctx), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	status := newStatusLine(os.Stderr)
	status.Set("Sincronizando (Ctrl+C deixa para depois)…")
	_, err := appsync.Automatic(ctx, appsync.Never)
	status.Clear()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Não deu para sincronizar: fica para a próxima vez.")
	}
}

// keepSynced syncs by itself while a command that runs for long does. What is
// worth telling goes to say.
func keepSynced(ctx context.Context, store *watch.Store, say chan<- string) {
	var auto appsync.Auto
	told := ""
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for n := 1; ; n++ {
		_ = store.Flush()
		rep, err := auto.Look(ctx, n%30 == 0) // others are asked twice an hour
		text := ""
		switch {
		case ctx.Err() != nil:
			return
		case err != nil && !queue.Retryable(err) && err.Error() != told:
			told = err.Error()
			text = "Aviso: sync automático: " + told
		case rep != nil && rep.Brought() != "":
			text = "Veio de outro aparelho: " + rep.Brought()
		}
		if text != "" {
			select {
			case say <- text:
			case <-ctx.Done():
				return
			}
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			return
		}
	}
}

func printSyncReport(rep appsync.Report) {
	statusLabel := "inexistente no remoto"
	if rep.RemoteExists {
		statusLabel = "presente no remoto"
		if !rep.RemoteUpdatedAt.IsZero() {
			statusLabel = rep.RemoteUpdatedAt.Local().Format("02/01/06 15:04")
			if rep.RemoteHost != "" {
				statusLabel += " (" + rep.RemoteHost + ")"
			}
		}
	}
	fmt.Printf("Sync [%s] · %s (%s)\n", strings.ToUpper(string(rep.Mode)), rep.RemoteTarget, statusLabel)
	for _, it := range rep.Items {
		tag := syncActionBadge(it.Action)
		if it.Detail != "" {
			fmt.Printf("  %-8s %-34s (%s)\n", tag, it.Key, it.Detail)
		} else {
			fmt.Printf("  %-8s %s\n", tag, it.Key)
		}
	}
	push, pull, merge, delLoc, delRem, same := rep.SummaryCounts()
	if rep.DryRun || rep.Mode == appsync.ModeStatus {
		fmt.Printf("Resumo (preview): push=%d pull=%d merge=%d del-local=%d del-remoto=%d iguais=%d\n",
			push, pull, merge, delLoc, delRem, same)
		return
	}
	fmt.Printf("Concluído: localAtualizado=%v remotoEnviado=%v | push=%d pull=%d merge=%d del=%d iguais=%d\n",
		rep.Pulled, rep.Pushed, push, pull, merge, delLoc+delRem, same)
}

func syncActionBadge(a appsync.ActionKind) string {
	switch a {
	case appsync.ActionPush:
		return "[↑ PUSH]"
	case appsync.ActionPull:
		return "[↓ PULL]"
	case appsync.ActionMerge:
		return "[⇄ MERG]"
	case appsync.ActionDeleteLocal:
		return "[- LOC ]"
	case appsync.ActionDeleteRemote:
		return "[- REM ]"
	case appsync.ActionConflict:
		return "[! CONF]"
	default:
		return "[= IGUA]"
	}
}
