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
	"anicli-tui/internal/paths"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/transfer"
)

func newQueueCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "fila",
		Aliases: []string{"queue"},
		Short:   "Mostra e roda as transferências que ficaram pela metade",
		Long: "A TUI guarda cada transferência até ela terminar (menos as do mux). Se você\n" +
			"fecha a TUI antes, elas ficam aqui: a próxima TUI pergunta se quer retomá-las,\n" +
			"ou você roda daqui, sem a TUI (no tmux, no Termux, num servidor). Elas continuam\n" +
			"de onde pararam: o que já foi feito é pulado.\n\n" +
			"  anicli fila          lista\n" +
			"  anicli fila run      roda as que nenhum aniCLI aberto está rodando\n" +
			"  anicli fila rm 2     tira a 2ª (all: todas as que ninguém está rodando)\n\n" +
			"As que falham pela rede ou pelo remoto são tentadas de novo depois de 1, 5 e\n" +
			"15 min. As que não cabem no disco nem começam: com --what-fits vem o que couber.\n" +
			"Senhas nunca são guardadas: as digitadas na hora são pedidas de novo.",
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
				fmt.Fprintln(out, "Nenhuma transferência na fila.")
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
		Short: "Roda as transferências que ficaram pela metade, uma de cada vez",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runQueue(cmd.Context(), cmd.OutOrStdout(), cmd.ErrOrStderr(), askPassword, passwordStdin, whatFits)
		},
	}
	run.Flags().BoolVar(&askPassword, "ask-password", false, "Perguntar a senha dos .tar.enc, mesmo com a padrão")
	run.Flags().BoolVar(&passwordStdin, "password-stdin", false, "Ler a senha dos .tar.enc do stdin")
	run.Flags().BoolVar(&whatFits, "what-fits", false, whatFitsUsage)
	rm := &cobra.Command{
		Use:   "rm <n|all>",
		Short: "Tira transferências da fila",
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
					return fmt.Errorf("%q não está na lista (veja `anicli fila`)", args[0])
				}
				if q.Busy(all[n-1]) {
					return fmt.Errorf("%s está rodando em outro aniCLI: cancele lá", all[n-1].Label)
				}
				drop = []queue.Job{all[n-1]}
			}
			for _, j := range drop {
				if err := q.Remove(j.ID); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Tirada: %s\n", j.Label)
			}
			if len(drop) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "Nada a tirar.")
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
		return "Rodando em outro aniCLI aberto"
	case j.Failed() && j.Retry:
		return fmt.Sprintf("Falhou %d vez(es): %s (anicli fila run tenta de novo)", j.Attempts, j.Error)
	case j.NoRoom:
		return "Falhou: " + j.Error + " (anicli fila run --what-fits traz o que couber)"
	case j.Gone:
		return "Falhou: " + j.Error + " (com ele ligado, anicli fila run tenta de novo; se a pasta foi mesmo esvaziada, anicli backup copy --anew)"
	case j.Failed():
		return "Falhou: " + j.Error
	}
	return "Ficou pela metade"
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
		fmt.Fprintln(out, "Nada a rodar: a fila está vazia ou com outro aniCLI.")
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
				PromptLabel:    "Senha do contêiner (.tar.enc) dessas transferências",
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
			fmt.Fprintf(errOut, "Aviso: %v\n", cerr)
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
			fmt.Fprintf(errOut, "Esperando %s para tentar %s de novo…\n", wait.Round(time.Second), pending[next].job.Label)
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
			fmt.Fprintln(errOut, "Interrompida: fica na fila.")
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
			fmt.Fprintf(out, "… %s: %v, e continua depois\n", j.Label, err)
			pending = append(pending, item{job: j, after: time.Now()})
			continue
		}
		queue.Failure(&j, err)
		_ = q.Update(j.ID, func(k *queue.Job) {
			k.Attempts, k.Error, k.Retry, k.NoRoom, k.Gone = j.Attempts, j.Error, j.Retry, j.NoRoom, j.Gone
		})
		if d, ok := queue.RetryIn(j); ok {
			fmt.Fprintf(out, "✗ %s: %v · nova tentativa em %s (%d de %d)\n", j.Label, err, d, j.Attempts, len(queue.Delays))
			pending = append(pending, item{job: j, after: time.Now().Add(d)})
			continue
		}
		failed++
		hint := "fica na fila"
		if j.NoRoom && !j.WhatFits {
			hint += "; --what-fits traz o que couber"
		}
		fmt.Fprintf(out, "✗ %s: %v (%s)\n", j.Label, err, hint)
		ring(ctx, err)
	}
	if failed > 0 {
		return fmt.Errorf("%d transferência(s) falharam e ficaram na fila: %s", failed, "veja `anicli fila`")
	}
	return nil
}
