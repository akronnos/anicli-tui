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
	"anicli-tui/internal/i18n"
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
		Short: i18n.T("Sync lists, settings, sessions and what you watched, encrypted (.tar.enc), with rclone"),
		Long: i18n.T("Syncs the app's data (lists, portable settings in settings.json, the Anitsu session, the\n" +
			"MyAnimeList token and what you watched) in an AES-256-CBC package (.tar.enc) on the\n" +
			"remote that is set (`sync_remote` or `<default_remote>/.anicli`).\n" +
			"\n" +
			"What you watched is never overwritten, not even with --force: that of each device is\n" +
			"added to that of the others, and for each episode what happened last counts."),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runSyncCLI(cmd.Context(), appsync.ModeMerge, flags)
		},
	}
	bindSyncFlags(cmd, &flags, true, true)

	cmd.AddCommand(
		newSyncSubCmd("status", []string{"diff", "check"}, i18n.T("Show the local/remote differences without changing files"), appsync.ModeStatus, false, false),
		newSyncSubCmd("merge", []string{"run"}, i18n.T("Sync both ways, 3-way (default)"), appsync.ModeMerge, true, true),
		newSyncSubCmd("push", nil, i18n.T("Send lists, settings, sessions and what you watched to the remote"), appsync.ModePush, false, true),
		newSyncSubCmd("pull", nil, i18n.T("Get lists, settings, sessions and what you watched from the remote"), appsync.ModePull, false, true),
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
	cmd.Flags().StringVarP(&f.remoteDir, "remote", "r", "", i18n.T("rclone remote for the sync (default: sync_remote or default_remote/.anicli)"))
	if withConflict {
		cmd.Flags().StringVar(&f.conflict, "conflict", "merge", i18n.T("What wins in a conflict: merge, local, remote or keep-both"))
	}
	cmd.Flags().BoolVar(&f.noSettings, "no-settings", false, i18n.T("Don't sync settings"))
	cmd.Flags().BoolVar(&f.noLists, "no-lists", false, i18n.T("Don't sync saved lists"))
	cmd.Flags().BoolVar(&f.noSessions, "no-sessions", false, i18n.T("Don't sync sessions (Anitsu / MAL)"))
	cmd.Flags().BoolVar(&f.noWatched, "no-watched", false, i18n.T("Don't sync what you watched"))
	cmd.Flags().BoolVar(&f.noReleases, "no-releases", false, i18n.T("Don't sync the awaited releases"))
	cmd.Flags().BoolVar(&f.noStats, "no-stats", false, i18n.T("Don't sync statistics"))
	if withForce {
		cmd.Flags().BoolVar(&f.force, "force", false, i18n.T("Overwrite the destination, whatever it diverges"))
	}
	if cmd.Name() != "status" {
		cmd.Flags().BoolVar(&f.dryRun, "dry-run", false, i18n.T("Only tell what would change, without writing or sending anything"))
	}
	cmd.Flags().BoolVar(&f.jsonOut, "json", false, i18n.T("Structured output in JSON"))
	cmd.Flags().BoolVar(&f.askPassword, "ask-password", false, i18n.T("Ask for the password"))
	cmd.Flags().BoolVar(&f.passwordStdin, "password-stdin", false, i18n.T("Read the password from the first line of stdin"))
	cmd.Flags().StringArrayVar(&f.rcloneFlags, "rclone-flag", nil, i18n.T("Extra flag given to rclone (repeatable)"))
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
		PromptLabel:    i18n.T("Password of the sync (.tar.enc)"),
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
		fmt.Println(i18n.T("Automatic sync: on"))
	case mode == appsync.ModeStatus:
		fmt.Println(i18n.F("Automatic sync: off, %s", whyNot))
	case was != "" && whyNot == "":
		fmt.Println(i18n.T("From now on it happens by itself: as aniCLI opens, after changes and as it closes.\nTo turn it off: anicli config set auto_sync false"))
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
	status.Set(i18n.T("Syncing…"))
	_, err := appsync.Automatic(ctx, appsync.AWhile)
	status.Clear()
	if err != nil && !errors.Is(err, context.Canceled) {
		why, _, _ := strings.Cut(err.Error(), "\n")
		i18n.Fprintf(os.Stderr, "Warning: couldn't sync, so what changed on another device may be missing (%s)\n", why)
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
	status.Set(i18n.T("Syncing (Ctrl+C leaves it for later)…"))
	_, err := appsync.Automatic(ctx, appsync.Never)
	status.Clear()
	if err != nil {
		fmt.Fprintln(os.Stderr, i18n.T("Couldn't sync: it waits for the next time."))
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
			text = i18n.F("Warning: automatic sync: %s", told)
		case rep != nil && rep.Brought() != "":
			text = i18n.F("Came from another device: %s", rep.Brought())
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
	statusLabel := i18n.T("not on the remote")
	if rep.RemoteExists {
		statusLabel = i18n.T("on the remote")
		if !rep.RemoteUpdatedAt.IsZero() {
			statusLabel = rep.RemoteUpdatedAt.Local().Format(i18n.T("2006-01-02 15:04##short"))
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
		i18n.Printf("Summary (preview): push=%d pull=%d merge=%d del-local=%d del-remote=%d same=%d\n",
			push, pull, merge, delLoc, delRem, same)
		return
	}
	i18n.Printf("Done: localUpdated=%v remoteSent=%v | push=%d pull=%d merge=%d del=%d same=%d\n",
		rep.Pulled, rep.Pushed, push, pull, merge, delLoc+delRem, same)
}

func syncActionBadge(a appsync.ActionKind) string {
	switch a {
	case appsync.ActionPush:
		return "[↑ PUSH]"
	case appsync.ActionPull:
		return "[↓ PULL]"
	case appsync.ActionMerge:
		return i18n.T("[⇄ MERG]")
	case appsync.ActionDeleteLocal:
		return "[- LOC ]"
	case appsync.ActionDeleteRemote:
		return "[- REM ]"
	case appsync.ActionConflict:
		return "[! CONF]"
	default:
		return i18n.T("[= SAME]")
	}
}
