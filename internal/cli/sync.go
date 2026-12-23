package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"anicli-tui/internal/appsync"
	"anicli-tui/internal/config"
)

type syncCLIOpts struct {
	remoteDir     string
	conflict      string
	noSettings    bool
	noLists       bool
	noSessions    bool
	noWatched     bool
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
		Force:           f.force,
		DryRun:          f.dryRun || mode == appsync.ModeStatus,
		RcloneFlags:     f.rcloneFlags,
		Backend:         backend,
	}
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
	return nil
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
