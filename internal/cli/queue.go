package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"anicli-tui/internal/anitsu"
	"anicli-tui/internal/archive"
	"anicli-tui/internal/config"
	"anicli-tui/internal/i18n"
	"anicli-tui/internal/paths"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/transfer"
)

func newQueueCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "queue",
		Short: i18n.T("Show and run the transfers that were left unfinished"),
		Long: i18n.T(`The TUI keeps each transfer until it ends (but those of mux). If you close the TUI before
that, they are here: the next TUI asks whether to resume them, or you run them from here,
without the TUI (in tmux, in Termux, on a server). They go on from where they stopped:
what was done is skipped.

  anicli queue          the list
  anicli queue run      runs those that no open aniCLI is running
  anicli queue rm 2     takes the 2nd off (all: all that nobody is running)

Those that fail because of the network or the remote are tried again after 1, 5 and
15 min. Those that don't fit on the disk don't even start: --what-fits brings what does.
Passwords are never kept: those that were typed in are asked for again.`),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			q, err := queue.Open()
			if err != nil {
				return err
			}
			defer q.Close()
			jobs, err := q.Jobs()
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if len(jobs) == 0 {
				fmt.Fprintln(out, i18n.T("No transfer in the queue."))
				return nil
			}
			for i, j := range jobs {
				fmt.Fprintf(out, "%2d. %s\n    %s\n", i+1, j.Label, queueState(q, j))
			}
			return nil
		},
	}
	var askPassword, passwordStdin, whatFits bool
	run := &cobra.Command{
		Use:   "run",
		Short: i18n.T("Run the transfers that were left unfinished, one at a time"),
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runQueue(cmd.Context(), cmd.OutOrStdout(), cmd.ErrOrStderr(), askPassword, passwordStdin, whatFits)
		},
	}
	run.Flags().BoolVar(&askPassword, "ask-password", false, i18n.T("Ask for the password of the .tar.enc, even if there is a default one"))
	run.Flags().BoolVar(&passwordStdin, "password-stdin", false, i18n.T("Read the password of the .tar.enc from stdin"))
	run.Flags().BoolVar(&whatFits, "what-fits", false, i18n.T(whatFitsUsage))
	rm := &cobra.Command{
		Use:   "rm <n|all>",
		Short: i18n.T("Take transfers off the queue"),
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			q, err := queue.Open()
			if err != nil {
				return err
			}
			defer q.Close()
			jobs, err := q.Left()
			if err != nil {
				return err
			}
			all, _ := q.Jobs()
			var drop []queue.Job
			if args[0] == "all" {
				drop = jobs
			} else {
				n, err := strconv.Atoi(args[0])
				if err != nil || n < 1 || n > len(all) {
					return i18n.Errorf("%q isn't on the list (see `anicli queue`)", args[0])
				}
				if q.Busy(all[n-1]) {
					return i18n.Errorf("%s is running in another aniCLI: cancel it there", all[n-1].Label)
				}
				drop = []queue.Job{all[n-1]}
			}
			for _, j := range drop {
				if err := q.Remove(j.ID); err != nil {
					return err
				}
				i18n.Fprintf(cmd.OutOrStdout(), "Taken off: %s\n", j.Label)
			}
			if len(drop) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), i18n.T("Nothing to take off."))
			}
			return nil
		},
	}
	cmd.AddCommand(run, rm)
	return cmd
}

func queueState(q *queue.Store, j queue.Job) string {
	switch {
	case q.Busy(j):
		return i18n.T("Running in another open aniCLI")
	case j.Failed() && j.Retry:
		return i18n.F("Failed %d time(s): %s (anicli queue run tries again)", j.Attempts, j.Error)
	case j.NoRoom:
		return i18n.F("Failed: %s (anicli queue run --what-fits brings what fits)", j.Error)
	case j.Gone:
		return i18n.F("Failed: %s (with it connected, anicli queue run tries again; if the folder really was emptied, anicli backup copy --anew)", j.Error)
	case j.Failed():
		return i18n.F("Failed: %s", j.Error)
	}
	return i18n.T("Left unfinished")
}

// runQueue runs the jobs no running aniCLI has, in their order, trying
// again by itself those that fail from the network or a remote.
func runQueue(ctx context.Context, out, errOut io.Writer, askPassword, passwordStdin, whatFits bool) error {
	q, err := queue.Open()
	if err != nil {
		return err
	}
	defer q.Close()
	left, err := q.Left()
	if err != nil {
		return err
	}
	ids := make([]string, len(left))
	for i, j := range left {
		ids[i] = j.ID
	}
	jobs, err := q.Claim(ids...)
	if err != nil {
		return err
	}
	if len(jobs) == 0 {
		fmt.Fprintln(out, i18n.T("Nothing to run: the queue is empty, or another aniCLI has it."))
		return nil
	}
	settings, err := config.Load()
	if err != nil {
		return err
	}
	archive.SetBackupRemotes(settings.Remotes())

	// One password for all: the one aniCLI finds by itself, or one asked for
	// those that were sent with one typed.
	found := cmp.Or(os.Getenv(config.EnvPasswordVar), settings.DefaultPassword)
	typed := ""
	for _, j := range jobs {
		if j.Password && (j.Typed || found == "" || askPassword) {
			typed, err = config.ResolvePassword(settings, config.PasswordOptions{
				AskInteractive: !passwordStdin,
				FromStdin:      passwordStdin,
				PromptLabel:    i18n.T("Password of the container (.tar.enc) of these transfers"),
				Stderr:         errOut,
			})
			if err != nil {
				return err
			}
			break
		}
	}
	var anitsuTargets []string
	for _, j := range jobs {
		for _, t := range j.Targets {
			if paths.ParseTarget(t).Kind == paths.TargetAnitsu {
				anitsuTargets = append(anitsuTargets, t)
			}
		}
	}
	var client *anitsu.Client
	if len(anitsuTargets) > 0 {
		c, _, cerr := requireClientForTargets(ctx, anitsuTargets)
		if cerr != nil {
			i18n.Fprintf(errOut, "Warning: %v\n", cerr)
		}
		client = c
	}

	type item struct {
		job   queue.Job
		after time.Time
	}
	pending := make([]item, len(jobs))
	for i, j := range jobs {
		if j.ByHand(); !j.Tried.IsZero() {
			_ = q.Update(j.ID, func(k *queue.Job) { k.Tried = j.Tried })
		}
		j.WhatFits = j.WhatFits || whatFits
		pending[i] = item{job: j}
	}
	failed := 0
	for len(pending) > 0 {
		next, at := -1, time.Time{}
		for i, it := range pending {
			if next < 0 || it.after.Before(at) {
				next, at = i, it.after
			}
		}
		if wait := time.Until(at); wait > 0 {
			i18n.Fprintf(errOut, "Waiting %s to try %s again…\n", wait.Round(time.Second), pending[next].job.Label)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
		}
		it := pending[next]
		pending = append(pending[:next], pending[next+1:]...)
		j := it.job

		pass := typed
		if !j.Typed && found != "" && !askPassword {
			pass = found
		}
		fmt.Fprintf(errOut, "▶ %s\n", j.Label)
		renderer := NewProgressRenderer(errOut)
		tracker := transfer.NewTracker(j.Label, renderer.Update)
		aside := func() bool { // one that failed may be due by now
			return slices.ContainsFunc(pending, func(o item) bool { return !queue.Long(o.job.Kind) && !o.after.After(time.Now()) })
		}
		err := queue.Run(ctx, j, queue.Env{Client: client, Settings: settings, Password: pass, SourcePassword: cmp.Or(found, typed), Aside: aside}, tracker)
		renderer.Finish(tracker.Snapshot())
		if ctx.Err() != nil {
			fmt.Fprintln(errOut, i18n.T("Interrupted: it stays in the queue."))
			return ctx.Err()
		}
		if err == nil {
			_ = q.Remove(j.ID)
			fmt.Fprintf(out, "✓ %s\n", j.Label)
			if (j.Kind == queue.Download || j.Kind == queue.Stream) && !j.WhatFits {
				gotReleases(out, j.Targets)
			}
			ring(ctx, nil)
			continue
		}
		if errors.Is(err, archive.ErrAside) {
			i18n.Fprintf(out, "… %s: %v, and goes on later\n", j.Label, err)
			pending = append(pending, item{job: j, after: time.Now()})
			continue
		}
		queue.Failure(&j, err)
		_ = q.Update(j.ID, func(k *queue.Job) {
			k.Attempts, k.Error, k.Retry, k.NoRoom, k.Gone = j.Attempts, j.Error, j.Retry, j.NoRoom, j.Gone
		})
		if d, ok := queue.RetryIn(j); ok {
			i18n.Fprintf(out, "✗ %s: %v · next try in %s (%d of %d)\n", j.Label, err, d, j.Attempts, len(queue.Delays))
			pending = append(pending, item{job: j, after: time.Now().Add(d)})
			continue
		}
		failed++
		hint := i18n.T("it stays in the queue")
		if j.NoRoom && !j.WhatFits {
			hint += i18n.T("; --what-fits brings what fits")
		}
		fmt.Fprintf(out, "✗ %s: %v (%s)\n", j.Label, err, hint)
		ring(ctx, err)
	}
	if failed > 0 {
		return i18n.Errorf("%d transfer(s) failed and stayed in the queue: %s", failed, i18n.T("see `anicli queue`"))
	}
	return nil
}
