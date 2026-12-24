package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"anicli-tui/internal/archive"
	"anicli-tui/internal/backup"
	"anicli-tui/internal/config"
	"anicli-tui/internal/mal"
	"anicli-tui/internal/queue"
	"anicli-tui/internal/transfer"
)

func newBackupCopyCmd() *cobra.Command {
	var (
		to                                                string
		check, replace, anew, noTrash, askPass, stdinPass bool
	)
	cmd := &cobra.Command{
		Use:     "copy [arquivo.tar.enc|pasta]...",
		Aliases: []string{"copiar"},
		Short:   "Copia o backup para um segundo lugar: um disco, ou outro serviço",
		Long: "Faz uma segunda cópia dos contêineres, com as mesmas pastas, em um disco externo ou\n" +
			"em outro remoto do rclone. Sem dizer quais, copia todos: primeiro os dos animes com\n" +
			"a sua maior nota no MyAnimeList. O que já está lá é pulado, então dá para parar com\n" +
			"Ctrl+C e continuar outro dia com o mesmo comando, até no meio de um arquivo (em\n" +
			"disco).\n\n" +
			"No caminho, cada contêiner é aberto e lido até o fim: um que esteja com defeito já no\n" +
			"backup é copiado assim mesmo, mas avisado. O que vai para um disco é relido dele.\n" +
			"Entre duas contas do Google Drive, o Google pode copiar direto, sem passar por aqui:\n" +
			"é bem mais rápido, mas ninguém olha dentro; com --check, passa por aqui.\n\n" +
			"Nada é apagado de lá porque saiu do backup. Um contêiner que mudou só troca o antigo\n" +
			"depois de copiado e conferido, e se o antigo não tiver nada a mais (--replace troca\n" +
			"mesmo assim).",
		Example: "  anicli config set second_copy /mnt/d/Anime\n" +
			"  anicli backup copy\n" +
			"  anicli backup copy Frieren.tar.enc \"Letra S\"\n" +
			"  anicli backup copy --to outro:Anime",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			settings, err := config.Load()
			if err != nil {
				return err
			}
			archive.SetBackupRemotes(settings.Remotes())
			if len(settings.Remotes()) == 0 {
				return errors.New("nenhum remoto configurado: `anicli config set default_remote gdrive:Animes`")
			}
			if to != "" {
				if err := settings.SetSecondCopy(to); err != nil {
					return err
				}
			}
			if settings.SecondCopy == "" {
				return errors.New("falta dizer onde fica a segunda cópia: `anicli config set second_copy /mnt/d/Anime` (ou remoto:pasta), ou --to")
			}
			if note := settings.SecondCopyNote(); note != "" {
				fmt.Fprintf(cmd.ErrOrStderr(), "Aviso: %s\n", note)
			}
			pass, err := config.ResolvePassword(settings, config.PasswordOptions{AskInteractive: askPass, FromStdin: stdinPass, PromptLabel: "Senha dos contêineres .tar.enc"})
			if err != nil {
				return err
			}
			targets := resolveAll(ctx, settings, settings.DefaultRemote, args)
			if len(args) == 0 {
				rep, listErr, err := readBackup(ctx, cmd.ErrOrStderr(), settings, pass, false, false, mal.StatusAll)
				if err != nil {
					return err
				}
				if listErr != nil && !errors.Is(listErr, mal.ErrNoSession) {
					fmt.Fprintf(cmd.ErrOrStderr(), "Aviso: sem a lista do MyAnimeList, a ordem não é a das suas notas: %v\n", listErr)
				}
				targets = append(rep.Second(settings.SecondCopy).Targets(), settings.DefaultRemote) // and what came since
			}
			return runLong(cmd, "Segunda cópia", func(tracker *transfer.Tracker) error {
				err := archive.CopyToSecond(ctx, targets, archive.SecondOptions{
					DeleteOptions: queue.DeleteOptions(settings, noTrash), To: settings.SecondCopy, Password: pass,
					Replace: replace, Through: check, Anew: anew, DriveChunkSize: settings.DriveChunkSize, Tracker: tracker,
				})
				if gone := (*archive.SecondGoneError)(nil); errors.As(err, &gone) {
					return fmt.Errorf("%w (se ela foi mesmo esvaziada, use --anew)", err)
				}
				return err
			})
		},
	}
	cmd.Flags().StringVar(&to, "to", "", "Onde fica a segunda cópia, só desta vez (padrão: second_copy)")
	cmd.Flags().BoolVar(&check, "check", false, "Ler também o que o Google copiaria direto entre duas contas")
	cmd.Flags().BoolVar(&replace, "replace", false, "Trocar também os contêineres que têm mais coisa lá do que no backup")
	cmd.Flags().BoolVar(&anew, "anew", false, "Copiar tudo de novo, se a pasta de lá foi esvaziada")
	cmd.Flags().BoolVar(&noTrash, "no-trash", false, "Apagar de vez o que é trocado lá, sem passar pela lixeira do Google Drive")
	cmd.Flags().BoolVar(&askPass, "ask-password", false, "Perguntar a senha interativamente")
	cmd.Flags().BoolVar(&stdinPass, "password-stdin", false, "Ler a senha da primeira linha do stdin")
	return cmd
}

func newBackupCheckCmd() *cobra.Command {
	var second, again, askPass, stdinPass bool
	cmd := &cobra.Command{
		Use:     "check [arquivo.tar.enc|pasta]...",
		Aliases: []string{"conferir"},
		Short:   "Lê os contêineres do backup até o fim, e diz quais estão com defeito",
		Long: "Baixa cada contêiner sem guardar nada, e confere se ele abre, se todos os arquivos\n" +
			"estão nele e inteiros, e se é o mesmo que o serviço diz ter (MD5). Sem dizer quais,\n" +
			"confere todos, o que pode levar dias: dá para parar com Ctrl+C, e o mesmo comando\n" +
			"continua. O que já foi conferido e não mudou é pulado; --again lê de novo, a começar\n" +
			"pelo que foi conferido há mais tempo.\n\n" +
			"Com --second, confere a segunda cópia, inclusive se ainda é igual ao backup.",
		Example: "  anicli backup check Frieren.tar.enc\n" +
			"  anicli backup check --second --again",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			settings, err := config.Load()
			if err != nil {
				return err
			}
			archive.SetBackupRemotes(settings.Remotes())
			root := settings.DefaultRemote
			if second {
				root = settings.SecondCopy
			}
			if root == "" {
				return errors.New(map[bool]string{
					false: "nenhum remoto configurado: `anicli config set default_remote gdrive:Animes`",
					true:  "falta dizer onde fica a segunda cópia: `anicli config set second_copy /mnt/d/Anime` (ou remoto:pasta)",
				}[second])
			}
			pass, err := config.ResolvePassword(settings, config.PasswordOptions{AskInteractive: askPass, FromStdin: stdinPass, PromptLabel: "Senha dos contêineres .tar.enc"})
			if err != nil {
				return err
			}
			targets := resolveAll(ctx, settings, root, args)
			if len(args) == 0 {
				targets = []string{root}
			}
			return runLong(cmd, "Conferir", func(tracker *transfer.Tracker) error {
				return archive.Check(ctx, targets, archive.CheckOptions{
					DeleteOptions: queue.DeleteOptions(settings, false), Password: pass, Second: settings.SecondCopy, Again: again, Tracker: tracker,
				})
			})
		},
	}
	cmd.Flags().BoolVar(&second, "second", false, "Conferir a segunda cópia em vez do backup")
	cmd.Flags().BoolVar(&again, "again", false, "Ler também o que já foi conferido")
	cmd.Flags().BoolVar(&askPass, "ask-password", false, "Perguntar a senha interativamente")
	cmd.Flags().BoolVar(&stdinPass, "password-stdin", false, "Ler a senha da primeira linha do stdin")
	return cmd
}

// resolveAll finds the containers and folders below root that args name.
func resolveAll(ctx context.Context, settings config.Settings, root string, args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = archive.ResolveRemoteArchiveTarget(ctx, root, a, settings.RcloneBin, settings.RcloneFlags)
	}
	return out
}

// runLong runs do, which is about many containers, and tells how it went.
func runLong(cmd *cobra.Command, label string, do func(*transfer.Tracker) error) error {
	pr := NewProgressRenderer(cmd.ErrOrStderr())
	tracker := transfer.NewTracker(label, pr.Update)
	err := do(tracker)
	snap := tracker.Snapshot()
	pr.Finish(snap)
	var trouble *archive.Trouble
	if errors.As(err, &trouble) {
		printTrouble(cmd.ErrOrStderr(), trouble)
		return errors.New("nem tudo deu certo: veja acima")
	}
	if err == nil {
		fmt.Fprintf(cmd.OutOrStdout(), "✓ %s\n", snap.Message)
	}
	return err
}

func printTrouble(w io.Writer, t *archive.Trouble) {
	say := func(what string, names []string) {
		if len(names) > 0 {
			fmt.Fprintf(w, "%s:\n", what)
			for _, n := range names {
				fmt.Fprintf(w, "  %s\n", n)
			}
		}
	}
	failed := make([]string, len(t.Failed))
	for i, err := range t.Failed {
		failed[i] = err.Error()
	}
	say("Com defeito", t.Damaged)
	say("Sem espaço para", t.NoRoom)
	say(archive.TooLarge, t.Large)
	say("Ficaram como estavam na segunda cópia", t.Stayed)
	if t.More {
		fmt.Fprintln(w, "  (--replace troca também os que têm mais coisa lá)")
	}
	say("Falharam", failed)
	if t.Did != "" {
		fmt.Fprintf(w, "De resto: %s\n", t.Did)
	}
}

const secondShown = 15 // of what has no second copy

// printSecond tells what has no second copy, and what is damaged.
func printSecond(w io.Writer, s *backup.Second) {
	if len(s.Damaged) > 0 {
		fmt.Fprintf(w, "\nCom defeito: %d\n", len(s.Damaged))
		for _, d := range s.Damaged {
			where := ""
			if d.Second {
				where = ", na segunda cópia"
			}
			fmt.Fprintf(w, "  %s%s: %s\n", d.Target, where, d.Defect)
		}
	}
	if s.Root == "" {
		return
	}
	if s.At.IsZero() {
		fmt.Fprintf(w, "\nSegunda cópia em %s: nada ainda\n", s.Root)
	} else {
		fmt.Fprintf(w, "\nSegunda cópia em %s: %d contêiner(es), %s (visto em %s)\n", s.Root, s.Have, transfer.FormatBytes(s.Size), s.At.Local().Format("02/01 15:04"))
	}
	if len(s.Lacks) == 0 {
		return
	}
	fmt.Fprintf(w, "Sem segunda cópia: %d, com %s\n", len(s.Lacks), transfer.FormatBytes(s.Need))
	for i, l := range s.Lacks {
		if i == secondShown && len(s.Lacks) > secondShown+1 {
			fmt.Fprintf(w, "  … e mais %d\n", len(s.Lacks)-i)
			break
		}
		fmt.Fprintf(w, "  %s\n", strings.Join(slices.DeleteFunc([]string{
			map[bool]string{true: fmt.Sprintf("★ %d", l.Score)}[l.Score > 0],
			l.Target, transfer.FormatBytes(l.Need), map[bool]string{true: "lá há outra versão, ou só parte"}[l.Old],
		}, func(s string) bool { return s == "" }), " · "))
	}
	fmt.Fprintln(w, "  `anicli backup copy` copia todos, nesta ordem")
}

type damagedJSON struct {
	Container string `json:"container"`
	Defect    string `json:"defect"`
	Second    bool   `json:"second_copy,omitempty"`
}

func damagedOf(s *backup.Second) []damagedJSON {
	out := make([]damagedJSON, len(s.Damaged))
	for i, d := range s.Damaged {
		out[i] = damagedJSON{d.Target, d.Defect, d.Second}
	}
	return out
}

func secondJSON(s *backup.Second) any {
	if s.Root == "" {
		return nil
	}
	type lackJSON struct {
		Container string `json:"container"`
		Anime     string `json:"anime,omitempty"`
		Score     int    `json:"score,omitempty"`
		Size      int64  `json:"size"`
		Outdated  bool   `json:"outdated,omitempty"`
	}
	lacks := make([]lackJSON, len(s.Lacks))
	for i, l := range s.Lacks {
		lacks[i] = lackJSON{l.Target, l.Anime, l.Score, l.Need, l.Old}
	}
	var at *time.Time
	if !s.At.IsZero() {
		at = &s.At
	}
	return struct {
		Place      string     `json:"place"`
		SeenAt     *time.Time `json:"seen_at,omitempty"`
		Containers int        `json:"containers"`
		Size       int64      `json:"size"`
		Lacks      []lackJSON `json:"lacks"`
	}{s.Root, at, s.Have, s.Size, lacks}
}
